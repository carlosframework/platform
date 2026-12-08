package inference

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/inference/creds"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// The management plane (§4.2): mint, renew, read and revoke a grant. Every
// path takes the app key; a task token never reaches here (serveHTTP
// refuses it first). Another app's grant answers exactly as an unknown one.

// §4.2's grant limits and defaults.
const (
	defaultMaxInflight = 2
	maxMaxInflight     = 16
	maxExpiresIn       = 86400 // seconds, also the default
	maxTokenTTL        = 900   // seconds, also the default
	maxLiveTokens      = 2
)

// retryRevoke is revoke_not_saved's Retry-After: a repeat DELETE retries
// the commit.
const retryRevoke = 5 * time.Second

// capRe is a cap's form (reading 10): digits, then optionally a point and
// one to six digits. No sign, exponent or space.
var capRe = regexp.MustCompile(`^[0-9]+(\.[0-9]{1,6})?$`)

// labelRe is one label value (§4.2, reading 11).
var labelRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

// mintRequest is a checked POST /carlos/v1/grants body. models are still
// to be checked against the account's currency.
type mintRequest struct {
	cap         Micro
	labels      store.Labels
	models      []string
	maxInflight int
	expiresIn   time.Duration
	tokenTTL    time.Duration
}

var (
	mintKeys  = []string{"cap", "labels", "models", "max_inflight", "expires_in", "token_ttl"}
	renewKeys = []string{"token_ttl"}
)

func badParam(m wire.Msg, param string) *wire.Error {
	e := m.Err(param)
	return &e
}

// absent: the member is missing or JSON null.
func absent(raw json.RawMessage) bool {
	return raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// topObject decodes the body as one JSON object with only keys, checked
// in sorted order so a body with several faults always names the same one.
// An empty body is {} when emptyOK.
func topObject(body []byte, emptyOK bool, keys []string) (map[string]json.RawMessage, *wire.Error) {
	if emptyOK && len(bytes.TrimSpace(body)) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	var o map[string]json.RawMessage
	if err := json.Unmarshal(body, &o); err != nil || o == nil {
		return nil, badParam(wire.MsgNotJSON, "")
	}
	names := make([]string, 0, len(o))
	for k := range o {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if !slices.Contains(keys, k) {
			return nil, badParam(wire.MsgUnknownField, wire.EchoName(k))
		}
	}
	return o, nil
}

// seconds reads an optional whole number of seconds in 1..max (def when
// absent); anything else is m.
func seconds(raw json.RawMessage, param string, def, max int64, m wire.Msg) (time.Duration, *wire.Error) {
	n, e := wholeNumber(raw, param, def, 1, max, m)
	return time.Duration(n) * time.Second, e
}

// wholeNumber reads an optional JSON integer in lo..hi: 1.5, 1e3, a string
// and anything out of range are m.
func wholeNumber(raw json.RawMessage, param string, def, lo, hi int64, m wire.Msg) (int64, *wire.Error) {
	if absent(raw) {
		return def, nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil || n < lo || n > hi {
		return 0, badParam(m, param)
	}
	return n, nil
}

// parseMint checks a mint body (§4.2; readings 10, 11).
func parseMint(body []byte) (mintRequest, *wire.Error) {
	var req mintRequest
	o, e := topObject(body, false, mintKeys)
	if e != nil {
		return req, e
	}
	if req.cap, e = parseCap(o["cap"]); e != nil {
		return req, e
	}
	if req.labels, e = parseLabels(o["labels"]); e != nil {
		return req, e
	}
	if req.models, e = parseModels(o["models"]); e != nil {
		return req, e
	}
	n, e := wholeNumber(o["max_inflight"], "max_inflight", defaultMaxInflight, 1, maxMaxInflight, wire.MsgGrantMaxInflight)
	if e != nil {
		return req, e
	}
	req.maxInflight = int(n)
	if req.expiresIn, e = seconds(o["expires_in"], "expires_in", maxExpiresIn, maxExpiresIn, wire.MsgGrantExpiresIn); e != nil {
		return req, e
	}
	req.tokenTTL, e = seconds(o["token_ttl"], "token_ttl", maxTokenTTL, maxTokenTTL, wire.MsgGrantTokenTTL)
	return req, e
}

// parseRenew checks a renewal body: {} or empty, or {"token_ttl"}.
func parseRenew(body []byte) (time.Duration, *wire.Error) {
	o, e := topObject(body, true, renewKeys)
	if e != nil {
		return 0, e
	}
	return seconds(o["token_ttl"], "token_ttl", maxTokenTTL, maxTokenTTL, wire.MsgGrantTokenTTL)
}

// parseCap reads the required cap: a decimal string from 0.000001 to
// 1,000,000 with at most six places (reading 10).
func parseCap(raw json.RawMessage) (Micro, *wire.Error) {
	if absent(raw) {
		return 0, badParam(wire.MsgRequired, "cap")
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil || !capRe.MatchString(s) {
		return 0, badParam(wire.MsgGrantCap, "cap")
	}
	m, err := store.ParseDecimal(s)
	switch {
	case err == nil:
		return m, nil
	case strings.Trim(s, "0.") == "": // zero in any spelling
		return 0, badParam(wire.MsgGrantCap, "cap")
	}
	return 0, badParam(wire.MsgGrantCapTooLarge, "cap") // the form is right, so it is over the maximum
}

// parseLabels reads the optional labels object: keys person and task, each
// a value of 1-64 bytes of [A-Za-z0-9._:-]; null is no label.
func parseLabels(raw json.RawMessage) (store.Labels, *wire.Error) {
	var l store.Labels
	if absent(raw) {
		return l, nil
	}
	var o map[string]json.RawMessage
	if err := json.Unmarshal(raw, &o); err != nil || o == nil {
		return l, badParam(wire.MsgInvalidValue, "labels")
	}
	names := make([]string, 0, len(o))
	for k := range o {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		var dst *string
		switch k {
		case "person":
			dst = &l.Person
		case "task":
			dst = &l.Task
		default:
			return l, badParam(wire.MsgGrantLabelKey, "labels."+wire.EchoName(k))
		}
		if absent(o[k]) {
			continue
		}
		if err := json.Unmarshal(o[k], dst); err != nil || !labelRe.MatchString(*dst) {
			return l, badParam(wire.MsgGrantLabelValue, "labels."+k)
		}
	}
	return l, nil
}

// parseModels reads the optional models list: absent or null is every
// alias; otherwise a non-empty array of names, duplicates dropped. Whether
// each name is offered is checked once the currency is known (reading 17).
func parseModels(raw json.RawMessage) ([]string, *wire.Error) {
	if absent(raw) {
		return nil, nil
	}
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil || len(names) == 0 {
		return nil, badParam(wire.MsgInvalidValue, "models")
	}
	// A set, not a scan of out: a list near the body limit holds hundreds
	// of thousands of names, and this runs before the limiter.
	out := make([]string, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, n := range names {
		if n == "" {
			return nil, badParam(wire.MsgGrantModels, "models")
		}
		if _, dup := seen[n]; !dup {
			seen[n] = struct{}{}
			out = append(out, n)
		}
	}
	return out, nil
}

// checkModels requires every name to be an alias priced in currency
// (reading 17).
func (s *Server) checkModels(names []string, currency string) *wire.Error {
	for _, n := range names {
		if _, ok := s.auth.Alias(n); !ok {
			return badParam(wire.MsgGrantModels, "models")
		}
		if _, ok := s.auth.SellPrice(n, currency); !ok {
			return badParam(wire.MsgGrantModels, "models")
		}
	}
	return nil
}

// readBody reads the whole request body, at most cfg.MaxBody bytes.
func (s *Server) readBody(w http.ResponseWriter, r *http.Request) ([]byte, *wire.Error) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxBody))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		return nil, badParam(wire.MsgRequestTooLarge, "")
	case err != nil:
		return nil, badParam(wire.MsgNotJSON, "")
	}
	return b, nil
}

// stamp is a time on the management plane: RFC 3339 in UTC.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// writeManaged sends a management-plane JSON body. These carry secrets or
// account state, so nothing may cache them.
func writeManaged(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, v)
}

func (s *Server) refuse(w http.ResponseWriter, e *wire.Error) { wire.WriteError(w, *e) }

// retryLater is the 503 for a store failure on the management plane.
func (s *Server) retryLater(w http.ResponseWriter, op, account, grant string, err error) {
	s.logf("inference: %s: account %s grant %s: %v", op, account, grant, err)
	wire.WriteError(w, wire.MsgRetry.Err(""))
}

func notFoundGrant() *wire.Error { return badParam(wire.MsgNotFoundGrant, "") }

type mintResponse struct {
	Grant          string `json:"grant"`
	Token          string `json:"token"`
	TokenExpiresAt string `json:"token_expires_at"`
	GrantExpiresAt string `json:"grant_expires_at"`
	Currency       string `json:"currency"`
}

// serveMint is POST /carlos/v1/grants: check the body, take a mint from
// the limiter, require an inference currency (reading 12) and offered
// models (reading 17), then create the grant and its first token in one
// commit, which also enforces the open-grant limit, and install its gate.
func (s *Server) serveMint(w http.ResponseWriter, r *http.Request, c caller) {
	ctx := r.Context()
	body, e := s.readBody(w, r)
	var req mintRequest
	if e == nil {
		req, e = parseMint(body)
	}
	if e != nil {
		s.refuse(w, e)
		return
	}
	now := s.clock.Now()
	if !s.mints.allow(now, s.cfg.MintsPerSecond, c.parent.Account, c.parent.App) {
		s.refuse(w, badParam(wire.MsgRateMint, ""))
		return
	}
	cur, ok, err := s.accountCurrency(ctx, c.parent.Account)
	if err != nil {
		s.retryLater(w, "mint", c.parent.Account, "", err)
		return
	}
	if !ok {
		e := wire.MsgInsufficientBalance.Err("")
		e.Extra = map[string]string{"available": FormatMicro(0)}
		wire.WriteError(w, e)
		return
	}
	if e := s.checkModels(req.models, cur); e != nil {
		s.refuse(w, e)
		return
	}
	id, err := creds.NewGrantID()
	if err != nil {
		s.retryLater(w, "mint", c.parent.Account, "", err)
		return
	}
	tok, hash, err := creds.NewTaskToken(id)
	if err != nil {
		s.retryLater(w, "mint", c.parent.Account, id, err)
		return
	}
	deadline := now.Add(req.expiresIn)
	g := store.Grant{
		ID: id, Account: c.parent.Account, App: c.parent.App, Incarnation: c.parent.Incarnation,
		Box: s.cfg.BoxLabel, Labels: req.labels, Models: req.models, Cap: req.cap,
		MaxInflight: req.maxInflight, Deadline: deadline, CreatedAt: now,
	}
	// CreatedAt is the now the gate's live-token test uses too (Task 5).
	first := store.Token{Grant: id, Hash: hash, CreatedAt: now, ExpiresAt: minTime(now.Add(req.tokenTTL), deadline)}
	err = s.ledger.CreateGrant(ctx, g, first, s.cfg.OpenGrantsPerApp)
	switch {
	case errors.Is(err, store.ErrOpenGrantLimit):
		s.refuse(w, badParam(wire.MsgRateOpenGrants, ""))
		return
	case err != nil:
		s.retryLater(w, "mint", c.parent.Account, id, err)
		return
	}
	s.installGate(newGate(g, []store.Token{first}))
	writeManaged(w, http.StatusCreated, mintResponse{
		Grant: id, Token: tok, TokenExpiresAt: stamp(first.ExpiresAt), GrantExpiresAt: stamp(deadline), Currency: cur,
	})
}

type renewResponse struct {
	Token          string `json:"token"`
	TokenExpiresAt string `json:"token_expires_at"`
}

// serveRenew is POST /carlos/v1/grants/{grant}/tokens: a new secret on an
// open grant, never an extension of an old one (§4.2).
func (s *Server) serveRenew(w http.ResponseWriter, r *http.Request, c caller, id string) {
	body, e := s.readBody(w, r)
	if e != nil {
		s.refuse(w, e)
		return
	}
	ttl, e := parseRenew(body)
	if e != nil {
		s.refuse(w, e)
		return
	}
	// Renewals count with mints (reading 13).
	if !s.mints.allow(s.clock.Now(), s.cfg.MintsPerSecond, c.parent.Account, c.parent.App) {
		s.refuse(w, badParam(wire.MsgRateMint, ""))
		return
	}
	g := s.gateFor(id)
	if g == nil {
		s.renewNoGate(r.Context(), w, c, id)
		return
	}
	tok, exp, retired, e := s.renewGate(r.Context(), g, c, ttl)
	// The retired token's flights are cut after the gate is unlocked (F4),
	// and before the 201: from it on, the old token has nothing running.
	cutAll(retired, "retired")
	if e != nil {
		s.refuse(w, e)
		return
	}
	writeManaged(w, http.StatusCreated, renewResponse{Token: tok, TokenExpiresAt: stamp(exp)})
}

// renewGate mints a token on g under g.mu. With two live tokens the oldest
// is retired, in the same commit (§4.2). The commit is made with the mutex
// held, so a revoke either sees the new token or the renewal sees closing.
// It returns the retired token's flights to cut once unlocked.
func (s *Server) renewGate(ctx context.Context, g *gate, c caller, ttl time.Duration) (string, time.Time, []*flight, *wire.Error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !ownedBy(g.g, c.parent) {
		return "", time.Time{}, nil, notFoundGrant()
	}
	now := s.clock.Now()
	// The grant's own parent must be live too: a grant from an earlier
	// incarnation is ended (§4.3), so its tokens would be refused anyway.
	if !g.openAt(now) || !s.auth.ParentLive(g.parent()) {
		return "", time.Time{}, nil, badParam(wire.MsgGrantClosed, "")
	}
	retire := ""
	if live := g.liveTokens(now); len(live) >= maxLiveTokens {
		retire = live[0].Hash
	}
	tok, hash, err := creds.NewTaskToken(g.g.ID)
	if err != nil {
		s.logf("inference: renew: account %s grant %s: %v", g.g.Account, g.g.ID, err)
		return "", time.Time{}, nil, badParam(wire.MsgRetry, "")
	}
	t := store.Token{Grant: g.g.ID, Hash: hash, CreatedAt: now, ExpiresAt: minTime(now.Add(ttl), g.g.Deadline)}
	s.pause(func(h *hooks) func() { return h.beforeRenewCommit })
	if err := s.ledger.AddToken(ctx, t, retire); err != nil {
		s.logf("inference: renew: account %s grant %s: %v", g.g.Account, g.g.ID, err)
		return "", time.Time{}, nil, badParam(wire.MsgRetry, "")
	}
	return tok, t.ExpiresAt, g.swapTokens(t, retire, now), nil
}

// renewNoGate answers a renewal on a grant with no gate in memory from the
// store (F27): revoked or past its deadline is grant_closed.
func (s *Server) renewNoGate(ctx context.Context, w http.ResponseWriter, c caller, id string) {
	gs, _, ok, err := s.ledger.Grant(ctx, id)
	gr := gs.Grant
	switch {
	case err != nil:
		s.retryLater(w, "renew", c.parent.Account, id, err)
	case !ok || !ownedBy(gr, c.parent):
		s.refuse(w, notFoundGrant())
	case !gr.RevokedAt.IsZero() || !s.clock.Now().Before(gr.Deadline):
		s.refuse(w, badParam(wire.MsgGrantClosed, ""))
	default:
		// Open in the store with no gate: only between a mint's commit and
		// its gate, before anyone holds the id. Refuse, retryably.
		s.retryLater(w, "renew", c.parent.Account, id, errors.New("open grant has no gate"))
	}
}

type revokeResponse struct {
	RevokedAt string `json:"revoked_at"`
	Cut       int    `json:"cut"`
	Settling  int    `json:"settling"`
}

// serveRevoke is DELETE /carlos/v1/grants/{grant}, synchronous (§4.2):
// (1) the gate goes closing under its mutex, a tombstone no failure
// clears, and its flights are snapshotted; (2) revoked_at is committed;
// (3) every snapshotted flight is cut, each cut returning only once it
// holds that flight's writer; (4) the gate is closed and 200 answered. A
// failed commit still cuts (reading 8) and answers 503, leaving the gate
// closing; a repeat DELETE retries the commit.
func (s *Server) serveRevoke(w http.ResponseWriter, r *http.Request, c caller, id string) {
	// The revocation finishes even if the client goes away: once closing,
	// a half-done revoke helps nobody.
	ctx := context.WithoutCancel(r.Context())
	g := s.gateFor(id)
	if g == nil {
		s.revokeNoGate(ctx, w, c, id)
		return
	}
	s.pause(func(h *hooks) func() { return h.beforeRevokeClose })
	fs, stored, e := closeGate(g, c)
	if e != nil {
		s.refuse(w, e)
		return
	}
	if !stored.IsZero() {
		writeManaged(w, http.StatusOK, revokeResponse{RevokedAt: stamp(stored), Settling: s.settlingOf(id)})
		return
	}
	s.pause(func(h *hooks) func() { return h.afterRevokeClose })
	at, err := s.ledger.RevokeGrant(ctx, id, s.clock.Now())
	s.pause(func(h *hooks) func() { return h.afterRevokeCommit })
	cutAll(fs, "revoke")
	if err != nil {
		s.logf("inference: revoke: account %s grant %s: not saved: %v", c.parent.Account, id, err)
		e := wire.MsgRevokeNotSaved.Err("")
		e.RetryAfter = retryRevoke
		wire.WriteError(w, e)
		return
	}
	g.mu.Lock()
	g.state = gateClosed
	g.g.RevokedAt = at
	g.mu.Unlock()
	s.evictGate(g)
	writeManaged(w, http.StatusOK, revokeResponse{RevokedAt: stamp(at), Cut: len(fs), Settling: s.settlingOf(id)})
}

// evictGate drops a revoked grant's gate from memory (Astra final 5), so
// mint-and-revoke churn cannot grow the gateway: revoked grants no longer
// count against the open-grant limit, so nothing else bounds their gates.
// It is safe once the revoke is durable and its flights are cut: a
// registration holding the gate sees it closed, and from now on the
// grant has no gate, so its tokens are refused and DELETE, GET and renew
// answer from the store (F27). A failed revoke keeps its closing gate.
func (s *Server) evictGate(g *gate) {
	s.gatesMu.Lock()
	defer s.gatesMu.Unlock()
	if s.gates[g.g.ID] == g {
		delete(s.gates, g.g.ID)
	}
}

// closeGate is revocation's step 1 under g.mu: the owner check, then
// closing and the snapshot of the flights to cut. A grant already revoked
// returns its stored revoked_at and nothing to cut.
func closeGate(g *gate, c caller) ([]*flight, time.Time, *wire.Error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !ownedBy(g.g, c.parent) {
		return nil, time.Time{}, notFoundGrant()
	}
	if g.state == gateClosed && !g.g.RevokedAt.IsZero() {
		return nil, g.g.RevokedAt, nil
	}
	g.state = gateClosing
	return g.snapshotFlights(), time.Time{}, nil
}

// revokeNoGate revokes a grant with no gate in memory through the store
// (F27): nothing of it is registered, so there is nothing to cut.
func (s *Server) revokeNoGate(ctx context.Context, w http.ResponseWriter, c caller, id string) {
	gs, _, ok, err := s.ledger.Grant(ctx, id)
	gr := gs.Grant
	switch {
	case err != nil:
		s.retryLater(w, "revoke", c.parent.Account, id, err)
		return
	case !ok || !ownedBy(gr, c.parent):
		s.refuse(w, notFoundGrant())
		return
	case !gr.RevokedAt.IsZero():
		// Already revoked (an evicted gate's grant): answered from the
		// read, with no write.
		writeManaged(w, http.StatusOK, revokeResponse{RevokedAt: stamp(gr.RevokedAt), Settling: s.settlingOf(id)})
		return
	}
	at, err := s.ledger.RevokeGrant(ctx, id, s.clock.Now())
	if err != nil {
		s.logf("inference: revoke: account %s grant %s: not saved: %v", c.parent.Account, id, err)
		e := wire.MsgRevokeNotSaved.Err("")
		e.RetryAfter = retryRevoke
		wire.WriteError(w, e)
		return
	}
	writeManaged(w, http.StatusOK, revokeResponse{RevokedAt: stamp(at), Settling: s.settlingOf(id)})
}

type grantLabels struct {
	Person string `json:"person,omitempty"`
	Task   string `json:"task,omitempty"`
}

type grantToken struct {
	ExpiresAt string `json:"expires_at"`
}

type grantView struct {
	Grant          string       `json:"grant"`
	State          string       `json:"state"`
	Cap            string       `json:"cap"`
	Spent          string       `json:"spent"`
	Held           string       `json:"held"`
	InFlight       int          `json:"in_flight"`
	Settling       int          `json:"settling"`
	Labels         grantLabels  `json:"labels"`
	Models         []string     `json:"models"` // null: every alias
	Tokens         []grantToken `json:"tokens"`
	GrantExpiresAt string       `json:"grant_expires_at"`
	RevokedAt      *string      `json:"revoked_at"`
}

// serveGrant is GET /carlos/v1/grants/{grant}: the grant's state and
// money, its live tokens' expiries, never a hash or a secret. It answers
// from one store snapshot (store.Grant, one statement) and reads no gate
// (rereview 2): state from revoked_at and the deadline; spent, held and
// settling, the open-hold count; labels, models and the token rows.
// RevokeGrant commits revoked_at before any cut, and a hold stays open
// until its settlement commits, adding its charge to spent in the same
// transaction. So a snapshot that is revoked with settling 0 has its
// final spend (§4.2). in_flight, the registered requests, is read from
// the registry and is not part of that promise.
func (s *Server) serveGrant(w http.ResponseWriter, r *http.Request, c caller, id string) {
	gs, holds, ok, err := s.ledger.Grant(r.Context(), id)
	gr := gs.Grant
	switch {
	case err != nil:
		s.retryLater(w, "grant", c.parent.Account, id, err)
		return
	case !ok || !ownedBy(gr, c.parent):
		s.refuse(w, notFoundGrant())
		return
	}
	s.pause(func(h *hooks) func() { return h.afterGrantRead })
	now := s.clock.Now()
	v := grantView{
		Grant: id, State: grantState(gr, now), Cap: FormatMicro(gr.Cap), Spent: FormatMicro(gr.Spent),
		Held: FormatMicro(holds.Sum), InFlight: s.inFlightOf(id), Settling: holds.Count,
		Labels: grantLabels{Person: gr.Labels.Person, Task: gr.Labels.Task}, Models: gr.Models,
		Tokens: []grantToken{}, GrantExpiresAt: stamp(gr.Deadline),
	}
	for _, t := range gs.Tokens {
		if now.Before(t.ExpiresAt) {
			v.Tokens = append(v.Tokens, grantToken{ExpiresAt: stamp(t.ExpiresAt)})
		}
	}
	if !gr.RevokedAt.IsZero() {
		at := stamp(gr.RevokedAt)
		v.RevokedAt = &at
	}
	writeManaged(w, http.StatusOK, v)
}

// grantState is a stored grant's state at now: revoked once revoked_at is
// committed, else expired at or past its deadline, else open.
func grantState(g store.Grant, now time.Time) string {
	switch {
	case !g.RevokedAt.IsZero():
		return "revoked"
	case !now.Before(g.Deadline):
		return "expired"
	}
	return "open"
}

// inFlightOf is how many registered requests grant id has.
func (s *Server) inFlightOf(id string) int {
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	n := 0
	for f := range s.reg.flights {
		if f.grant == id {
			n++
		}
	}
	return n
}
