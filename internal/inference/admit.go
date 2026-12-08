package inference

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// admitted is a completion past admission: registered as f and, unless f
// was cut first, holding h. maxTokens is the effective maximum (the
// client's, else the alias's default); v is the alias's vendor.
type admitted struct {
	f         *flight
	hold      store.Hold
	alias     Alias
	req       *wire.Request
	maxTokens int64
	v         vendor.Vendor
	start     time.Time  // admission began: the pump's bound is start + MaxStream
	entry     *pumpEntry // the request's s.pumps entry, from the hold's commit
}

// retryHold is the Retry-After of a hold that failed for any reason but a
// refusal: the store will likely take the next one.
const retryHold = 5 * time.Second

// serveCompletions is POST /v1/chat/completions, past authentication. A
// refusal before registration is written plainly; from registration on,
// every byte goes through the flight's writer, and finish is deferred
// the moment a flight exists (F3).
func (s *Server) serveCompletions(w http.ResponseWriter, r *http.Request, c caller) {
	a, e := s.admit(w, r, c)
	if a == nil {
		wire.WriteError(w, *e)
		return
	}
	defer s.finish(a.f)
	if e != nil {
		s.respondError(a.f, *e)
		return
	}
	if !a.f.held.Load() {
		// Cut before the hold, so never held and never dialled (reading
		// 20): a cut sends nothing.
		panic(http.ErrAbortHandler)
	}
	s.relay(r, a)
}

// respondError writes e through f's writer. A writer already cut (or past
// its deadline) refuses, and the connection is aborted with nothing sent.
func (s *Server) respondError(f *flight, e wire.Error) {
	res := errorResult(e)
	if err := f.dw.Respond(res.status, res.header, res.body); err != nil {
		panic(http.ErrAbortHandler)
	}
}

// admit runs admission in reading 1's order; the first failure answers.
// The bearer was checked by serveHTTP (401/403). Then: the body cap 413,
// the parse 400, the alias 404, the alias's 400s (reasoning_effort, the
// input estimate, the token cap), the vendor 503, register (401/403/503,
// then the account and grant slots 429) and, unless the flight is cut by
// then, the hold (402, 503).
//
// It returns nil and the refusal while no flight is registered. Once
// register succeeds it returns the admitted request with f set, alone or
// with a refusal the caller writes through f.dw (F3); the caller defers
// finish(f) either way. A request returned without a refusal and not held
// was cut before its hold.
func (s *Server) admit(w http.ResponseWriter, r *http.Request, c caller) (*admitted, *wire.Error) {
	start := s.clock.Now()
	body, e := readBody(w, r, s.cfg.MaxBody)
	if e != nil {
		return nil, e
	}
	req, err := wire.Parse(body)
	if err != nil {
		var fe *wire.FieldError
		if errors.As(err, &fe) {
			re := fe.Refusal()
			return nil, &re
		}
		e := wire.MsgNotJSON.Err("") // Parse returns only *FieldError
		return nil, &e
	}
	of, cur, e := s.pricedAlias(r.Context(), c.parent.Account, req.Model)
	if e != nil {
		return nil, e
	}
	al := of.Alias
	if e := reasoningAllowed(al, req.ReasoningEffort); e != nil {
		return nil, e
	}
	est := estimateTokens(req.BodyBytes)
	if est > al.InputCap {
		e := wire.MsgInputCap.Err("messages")
		return nil, &e
	}
	maxTokens, e := effectiveMaxTokens(al, req)
	if e != nil {
		return nil, e
	}
	v := s.vendors[al.Vendor]
	if v == nil {
		e := wire.MsgModelUnavailable.Err("")
		return nil, &e
	}

	f := s.newFlight(newRequestID(), c, w)
	if e := s.register(f, al.Name); e != nil {
		return nil, e
	}
	a := &admitted{f: f, alias: al, req: req, maxTokens: maxTokens, v: v, start: start}
	if f.isCut() {
		return a, nil
	}
	h, e := s.buildHold(f, of, cur, est, maxTokens)
	if e != nil {
		return a, e
	}
	a.hold = h
	a.entry, e = s.hold(r.Context(), f, h)
	return a, e
}

// readBody reads the whole body, at most limit bytes: over it is 413. A
// body that cannot be read (the client stalled or left) is not one JSON
// object.
func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, *wire.Error) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err == nil {
		return b, nil
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		e := wire.MsgRequestTooLarge.Err("")
		return nil, &e
	}
	e := wire.MsgNotJSON.Err("")
	return nil, &e
}

// pricedAlias finds the alias's offer in the account's currency: the
// alias, its sell price and its vendor price, from one authority read
// (Offer), which the request then dials, holds and settles by. An unknown
// alias, an account with no currency (reading 12) and an alias not sold in
// the account's currency are all 404 model_not_found; a currency read
// failure is 503. An alias with no vendor price cannot be priced, so it is
// unavailable like one whose vendor is missing.
func (s *Server) pricedAlias(ctx context.Context, account, name string) (Offer, string, *wire.Error) {
	notFound := wire.MsgModelNotFound.Err("model")
	if _, ok := s.auth.Alias(name); !ok { // reading 1: an unknown alias answers before the currency read
		return Offer{}, "", &notFound
	}
	cur, ok, err := s.accountCurrency(ctx, account)
	if err != nil {
		s.logf("inference: completion: account %s: currency: %v", account, err)
		e := wire.MsgRetry.Err("")
		e.RetryAfter = retryHold
		return Offer{}, "", &e
	}
	if !ok {
		return Offer{}, "", &notFound
	}
	of, ok := s.auth.Offer(name, cur)
	if !ok || !of.Sold {
		return Offer{}, "", &notFound
	}
	if !of.Priced {
		e := wire.MsgModelUnavailable.Err("")
		return Offer{}, "", &e
	}
	of.Alias.Name = name
	return of, cur, nil
}

// reasoningAllowed: reasoning_effort only on an alias marked reasoning
// whose vendor counts reasoning inside the token cap, and only with a
// value the alias lists.
func reasoningAllowed(al Alias, effort string) *wire.Error {
	if effort == "" {
		return nil
	}
	if !al.Reasoning || !al.ReasoningInCap {
		e := wire.MsgReasoningNotSupported.Err("reasoning_effort")
		return &e
	}
	if !slices.Contains(al.ReasoningEfforts, effort) {
		e := wire.MsgReasoningValue.Err("reasoning_effort")
		return &e
	}
	return nil
}

// estimateTokens is §8.3's prompt estimate, the body's bytes / 4 rounded
// up, so a body one byte over a multiple of four counts one more token.
func estimateTokens(bodyBytes int) int64 {
	return (int64(bodyBytes) + 3) / 4
}

// effectiveMaxTokens is the client's maximum, else the alias's default.
// Over the alias's cap is 400 naming the field the client used: never
// clamped (§8.3).
func effectiveMaxTokens(al Alias, req *wire.Request) (int64, *wire.Error) {
	n, param := al.MaxTokensDefault, "max_completion_tokens"
	if req.MaxTokens != nil {
		n, param = *req.MaxTokens, req.MaxTokensParam
	}
	if n > al.MaxTokensCap || n < 1 {
		e := wire.MsgTokenCap.Err(param)
		return 0, &e
	}
	return n, nil
}

// newRequestID is 16 random lower-case hex digits.
func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails (Go 1.24+)
	return hex.EncodeToString(b[:])
}

// buildHold prices f's hold with of, the offer admission read: the sell
// price in the account's currency and the vendor's, beside the model the
// request dials. The settlement charges this snapshot whatever the
// authority says later.
func (s *Server) buildHold(f *flight, of Offer, cur string, est, maxTokens int64) (store.Hold, *wire.Error) {
	al, sell, vp, vver := of.Alias, of.Sell, of.Vendor, of.VendorVersion
	snap := store.PriceSnapshot{
		Version: sell.Version, Input: sell.Input, CachedInput: sell.CachedInput, Output: sell.Output,
		VendorVersion: vver, VendorInput: vp.Input, VendorCachedInput: vp.CachedInput, VendorOutput: vp.Output,
	}
	amount, err := store.HoldAmount(est, maxTokens, snap)
	if err != nil {
		s.logf("inference: completion: request %s: hold amount: %v", f.id, err)
		e := wire.MsgRetry.Err("")
		e.RetryAfter = retryHold
		return store.Hold{}, &e
	}
	now := s.clock.Now()
	return store.Hold{
		RequestID: f.id, Account: f.parent.Account, App: f.parent.App, Grant: f.grantID(),
		Alias: al.Name, Vendor: al.Vendor, VendorModel: al.Model, Currency: cur,
		Amount: amount, EstInputTokens: est, MaxOutputTokens: maxTokens, Price: snap,
		OpenedAt: now, ExpiresAt: now.Add(s.cfg.HoldTTL),
	}, nil
}

// grantID is the id of the grant whose token admitted f, "" for an app
// key.
func (f *flight) grantID() string {
	if f.gate == nil {
		return ""
	}
	f.gate.mu.Lock()
	defer f.gate.mu.Unlock()
	return f.gate.g.ID
}

// hold is the lifecycle's hold transition: one OpenHold transaction. On
// commit f is held, so its account slot is settlement's, and the request
// joins s.pumps, its entry returned for the pump. Either way its admission
// ends here (D3). Once Drain has decided nothing joins s.pumps (D2): before
// the commit the request is refused 503 draining with no hold; after it,
// the hold is released, never dialled, and the answer is the same 503.
func (s *Server) hold(ctx context.Context, f *flight, h store.Hold) (*pumpEntry, *wire.Error) {
	s.pause(func(h *hooks) func() { return h.beforeOpenHold })
	if !s.startHold(f.id) {
		s.endAdmission(f.id)
		e := drainingRefusal()
		return nil, &e
	}
	if err := s.ledger.OpenHold(ctx, h); err != nil {
		s.endAdmission(f.id)
		return nil, s.holdRefused(f, h, err)
	}
	s.pause(func(h *hooks) func() { return h.afterOpenHold })
	f.held.Store(true)
	e := s.publish(h.RequestID, h.Grant)
	if e == nil {
		s.releaseUnsent(ctx, h.RequestID)
		r := drainingRefusal()
		return nil, &r
	}
	return e, nil
}

// releaseUnsent settles a committed hold that Drain's decision left out of
// s.pumps: Drain's exit, never dialled, so no first byte and the store
// records exit_release, charge 0 (F25; not vendor_refused, which would
// blame the vendor). It runs
// detached from the client, bounded by retryTimeout; one that fails stays
// queued, and the next start's recovery releases the hold (no first byte).
func (s *Server) releaseUnsent(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), retryTimeout)
	defer cancel()
	s.settle(ctx, store.Outcome{RequestID: id, Reason: store.ReasonExit, At: s.clock.Now()})
}

// holdRefused maps OpenHold's error to its status: grant_revoked is 401
// invalid_api_key (F26), and since a revoked grant's flights are cut, f is
// cut here too, so nothing is written; the balance and the cap are 402
// with what remains; anything else is 503, since an ambiguous commit
// leaves at worst a row the sweeper releases.
func (s *Server) holdRefused(f *flight, h store.Hold, err error) *wire.Error {
	var ref *store.Refusal
	if errors.As(err, &ref) {
		switch ref.Code {
		case "grant_revoked":
			f.cut("revoked")
			e := wire.MsgKeyInvalid.Err("")
			return &e
		case "insufficient_balance":
			e := wire.MsgInsufficientBalance.Err("")
			e.Extra = map[string]string{"available": FormatMicro(ref.Remaining), "currency": ref.Currency}
			return &e
		case "spend_cap_reached":
			e := wire.MsgSpendCapReached.Err("")
			e.Extra = map[string]string{"remaining": FormatMicro(ref.Remaining), "currency": ref.Currency}
			return &e
		}
	}
	s.logf("inference: completion: account %s request %s: hold: %v", h.Account, h.RequestID, err)
	e := wire.MsgRetry.Err("")
	e.RetryAfter = retryHold
	return &e
}
