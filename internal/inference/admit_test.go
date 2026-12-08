package inference

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/vendortest"
	"github.com/carlosframework/platform/internal/inference/wire"
)

var errBoom = errors.New("injected store failure")

// padTo pads body with trailing spaces (still one JSON object) to n bytes.
func padTo(t *testing.T, body string, n int) string {
	t.Helper()
	if len(body) > n {
		t.Fatalf("body of %d bytes is over %d", len(body), n)
	}
	return body + strings.Repeat(" ", n-len(body))
}

// holdOf is fast's hold for a body of n bytes and maxTokens: 2 micro per
// estimated input token and 4 per output token, exactly.
func holdOf(n int, maxTokens int64) Micro {
	return Micro(2*((int64(n)+3)/4) + 4*maxTokens)
}

// settlements is a copy of every settlement the ledger has returned.
func (rs *relayServer) settlements() map[string]store.Settlement {
	rs.ledger.mu.Lock()
	defer rs.ledger.mu.Unlock()
	return maps.Clone(rs.ledger.settled)
}

// settledOnly is the one settlement there is.
func (rs *relayServer) settledOnly() store.Settlement {
	rs.t.Helper()
	all := rs.settlements()
	if len(all) != 1 {
		rs.t.Fatalf("%d settlements, want 1", len(all))
	}
	for _, st := range all {
		return st
	}
	return store.Settlement{}
}

func wantOK(t *testing.T, r response) {
	t.Helper()
	if r.err != nil || r.status != http.StatusOK {
		t.Fatalf("got %d %v %s, want 200", r.status, r.err, r.body)
	}
}

// Reading 1's order: in each pair, the first fault answers.
func TestAdmissionOrder(t *testing.T) {
	rel := make(chan struct{})
	rs := newRelayServer(t, relayConfig(func(c *Config) { c.MaxBody = 1024; c.AccountInflight = 1 }))
	big := padTo(t, chatBody("fast", ""), 1025)

	// Bad key + oversize: 401.
	wantRefusal(t, rs.post("garbage", big), wire.MsgKeyInvalid.Err(""))
	// Oversize + unknown field: 413; the unknown field alone is 400.
	bogus := chatBody("fast", `"bogus":1`)
	wantRefusal(t, rs.post(rs.key, padTo(t, bogus, 1025)), wire.MsgRequestTooLarge.Err(""))
	wantRefusal(t, rs.post(rs.key, bogus), wire.MsgUnknownField.Err("bogus"))
	// Unknown field + unknown alias: 400; the alias alone is 404.
	wantRefusal(t, rs.post(rs.key, chatBody("nope", `"bogus":1`)), wire.MsgUnknownField.Err("bogus"))
	wantRefusal(t, rs.post(rs.key, chatBody("nope", "")), wire.MsgModelNotFound.Err("model"))

	// Fill the account's one slot with a request held at the vendor.
	rs.fake.Push(vendortest.Script{NonStream: true, Gate: vendortest.BeforeHeaders, Release: rel})
	gated := rs.postAsync(rs.key, chatBody("fast", ""))
	recv(t, rs.fake.Gated(), "the gated request")
	// Spend everything: available is now below any hold.
	rs.credit("acme", "eur", -startBalance)

	// Unknown alias + full account cap: 404; the cap alone is 429.
	wantRefusal(t, rs.post(rs.key, chatBody("nope", "")), wire.MsgModelNotFound.Err("model"))
	full := wire.MsgRateAccountInflight.Err("")
	wantRefusal(t, rs.post(rs.key, chatBody("fast", "")), full)
	// Full account cap + no balance: 429; no balance alone is 402.
	wantRefusal(t, rs.post(rs.key, chatBody("fast", `"max_completion_tokens":4000`)), full)
	close(rel)
	wantOK(t, recv(t, gated, "the gated response"))
	r := rs.post(rs.key, chatBody("fast", `"max_completion_tokens":4000`))
	if r.status != http.StatusPaymentRequired || !strings.Contains(string(r.body), `"insufficient_balance"`) {
		t.Fatalf("no balance alone: %d %s, want 402", r.status, r.body)
	}
	if n := len(rs.fake.Requests()); n != 1 {
		t.Fatalf("the fake saw %d requests, want only the gated one", n)
	}
	rs.quiesce()
}

// Exactly MaxBody reaches the parser; one byte more is 413.
func TestBodyCapBoundary(t *testing.T) {
	rs := newRelayServer(t)
	at := padTo(t, chatBody("nope", ""), DefaultMaxBody)
	// The parser ran: an unknown alias is only known after the parse.
	wantRefusal(t, rs.post(rs.key, at), wire.MsgModelNotFound.Err("model"))
	wantRefusal(t, rs.post(rs.key, at+" "), wire.MsgRequestTooLarge.Err(""))
	rs.quiesce()
}

// The estimate is ceil(body bytes / 4): a body of 4k+1 bytes is k+1 tokens.
func TestInputCapEstimate(t *testing.T) {
	rs := newRelayServer(t)
	body := chatBody("fast", "")
	k := (len(body) + 3) / 4
	body = padTo(t, body, 4*k+1)
	al := fastAlias()
	al.InputCap = int64(k) // floor would admit; ceil is k+1
	rs.auth.SetAlias(al, fastVendor, map[string]Price{"eur": fastSell}, "vp1")
	wantRefusal(t, rs.post(rs.key, body), wire.MsgInputCap.Err("messages"))
	if n := len(rs.fake.Requests()); n != 0 {
		t.Fatalf("the fake saw %d requests", n)
	}
	al.InputCap = int64(k) + 1
	rs.auth.SetAlias(al, fastVendor, map[string]Price{"eur": fastSell}, "vp1")
	wantOK(t, rs.post(rs.key, body))
	if st := rs.settledOnly(); st.EstInputTokens != int64(k)+1 {
		t.Fatalf("estimate %d, want %d", st.EstInputTokens, k+1)
	}
	rs.quiesce()
}

// maxTokensSent is the token cap the fake received in request i.
func maxTokensSent(t *testing.T, rec vendortest.Recorded) int64 {
	t.Helper()
	var b struct {
		MCT *int64 `json:"max_completion_tokens"`
	}
	if err := json.Unmarshal(rec.Body, &b); err != nil || b.MCT == nil {
		t.Fatalf("upstream body %s: no max_completion_tokens", rec.Body)
	}
	return *b.MCT
}

// The default reaches the hold and the vendor; over the cap is 400 naming
// the field the client used, never clamped, and the vendor sees nothing.
func TestMaxTokensDefaultAndCap(t *testing.T) {
	rs := newRelayServer(t)
	wantOK(t, rs.post(rs.key, chatBody("fast", "")))
	if st := rs.settledOnly(); st.MaxOutputTokens != 1000 {
		t.Fatalf("hold max output %d, want the default 1000", st.MaxOutputTokens)
	}
	if got := maxTokensSent(t, rs.fake.Requests()[0]); got != 1000 {
		t.Fatalf("upstream cap %d, want 1000", got)
	}
	wantOK(t, rs.post(rs.key, chatBody("fast", `"max_completion_tokens":4000`)))
	if got := maxTokensSent(t, rs.fake.Requests()[1]); got != 4000 {
		t.Fatalf("upstream cap %d, want 4000", got)
	}
	wantRefusal(t, rs.post(rs.key, chatBody("fast", `"max_completion_tokens":4001`)), wire.MsgTokenCap.Err("max_completion_tokens"))
	wantRefusal(t, rs.post(rs.key, chatBody("fast", `"max_tokens":4001`)), wire.MsgTokenCap.Err("max_tokens"))
	if n := len(rs.fake.Requests()); n != 2 {
		t.Fatalf("the fake saw %d requests, want 2", n)
	}
	rs.quiesce()
}

func TestReasoningEffortRules(t *testing.T) {
	rs := newRelayServer(t)
	sell := map[string]Price{"eur": fastSell}
	plain := fastAlias()
	plain.Name = "plain"
	think := fastAlias()
	think.Name, think.Reasoning, think.ReasoningInCap, think.ReasoningEfforts = "think", true, true, []string{"low", "high"}
	nocap := think
	nocap.Name, nocap.ReasoningInCap = "nocap", false
	for _, al := range []Alias{plain, think, nocap} {
		rs.auth.SetAlias(al, fastVendor, sell, "vp1")
	}
	notSupported := wire.MsgReasoningNotSupported.Err("reasoning_effort")
	wantRefusal(t, rs.post(rs.key, chatBody("plain", `"reasoning_effort":"low"`)), notSupported)
	wantRefusal(t, rs.post(rs.key, chatBody("nocap", `"reasoning_effort":"low"`)), notSupported)
	wantRefusal(t, rs.post(rs.key, chatBody("think", `"reasoning_effort":"medium"`)), wire.MsgReasoningValue.Err("reasoning_effort"))
	if n := len(rs.fake.Requests()); n != 0 {
		t.Fatalf("the fake saw %d requests", n)
	}
	wantOK(t, rs.post(rs.key, chatBody("think", `"reasoning_effort":"high"`)))
	wantOK(t, rs.post(rs.key, chatBody("think", "")))
	reqs := rs.fake.Requests()
	if !strings.Contains(string(reqs[0].Body), `"reasoning_effort":"high"`) || strings.Contains(string(reqs[1].Body), "reasoning_effort") {
		t.Fatalf("upstream bodies: %s / %s", reqs[0].Body, reqs[1].Body)
	}
	rs.quiesce()
}

// An unknown alias, one not sold in the account's currency, and any alias
// for an account with no currency are the same 404 (reading 12).
func TestModelNotPricedInCurrency404(t *testing.T) {
	rs := newRelayServer(t)
	rs.auth.SetAlias(Alias{Name: "dollar", Vendor: "v", Model: "m", InputCap: 1000, MaxTokensDefault: 10, MaxTokensCap: 10},
		fastVendor, map[string]Price{"usd": fastSell}, "vp1")
	nf := wire.MsgModelNotFound.Err("model")
	wantRefusal(t, rs.post(rs.key, chatBody("dollar", "")), nf)
	wantRefusal(t, rs.post(rs.key, chatBody("nope", "")), nf)
	beta := rs.addApp("beta", "shop") // never credited: no currency
	wantRefusal(t, rs.post(beta, chatBody("fast", "")), nf)
	if n := len(rs.fake.Requests()); n != 0 {
		t.Fatalf("the fake saw %d requests", n)
	}
	rs.quiesce()
}

// An alias whose vendor is not configured is 503 before anything is
// taken.
func TestVendorMissing503(t *testing.T) {
	rs := newRelayServer(t)
	ghost := fastAlias()
	ghost.Name, ghost.Vendor = "ghost", "nowhere"
	rs.auth.SetAlias(ghost, fastVendor, map[string]Price{"eur": fastSell}, "vp1")
	wantRefusal(t, rs.post(rs.key, chatBody("ghost", "")), wire.MsgModelUnavailable.Err(""))
	if rs.ledger.count("OpenHold") != 0 {
		t.Fatal("a hold was attempted")
	}
	rs.quiesce()
}

// The 33rd concurrent request on one account is 429.
func TestAccountInflightCap(t *testing.T) {
	rs := newRelayServer(t)
	rel := make(chan struct{})
	var done []<-chan response
	for range DefaultAccountInflight {
		rs.fake.Push(vendortest.Script{NonStream: true, Gate: vendortest.BeforeHeaders, Release: rel})
		done = append(done, rs.postAsync(rs.key, chatBody("fast", "")))
	}
	for range DefaultAccountInflight {
		recv(t, rs.fake.Gated(), "a gated request")
	}
	if n := rs.s.slots.count("acme"); n != DefaultAccountInflight {
		t.Fatalf("%d slots taken, want %d", n, DefaultAccountInflight)
	}
	wantRefusal(t, rs.post(rs.key, chatBody("fast", "")), wire.MsgRateAccountInflight.Err(""))
	// Another account is not affected.
	other := rs.addApp("other", "app")
	rs.credit("other", "eur", startBalance)
	rs.fake.Push(vendortest.Script{NonStream: true})
	wantOK(t, rs.post(other, chatBody("fast", "")))
	close(rel)
	for _, ch := range done {
		wantOK(t, recv(t, ch, "a released request"))
	}
	rs.quiesce()
}

// The hold is ceil((ceil(bytes/4) x input + max x output) / 1e6), rounded
// once, and it is what available loses while the request runs.
func TestHoldFormula(t *testing.T) {
	h := &hooks{}
	p := newPause(t)
	h.beforeSend = p.hook
	rs := newRelayServer(t, relayHooks(h))
	odd := Price{Version: "odd", Input: 333_333, CachedInput: 1, Output: 777_777}
	rs.auth.SetAlias(fastAlias(), fastVendor, map[string]Price{"eur": odd}, "vp1")
	body := padTo(t, chatBody("fast", `"max_completion_tokens":7`), 401)
	est := int64(101) // ceil(401 / 4)
	want := Micro((est*333_333 + 7*777_777 + 999_999) / 1_000_000)

	ch := rs.postAsync(rs.key, body)
	p.reached(t)
	if got := rs.available("acme"); got != startBalance-want {
		t.Fatalf("available %d while held, want %d - %d", got, startBalance, want)
	}
	p.let()
	wantOK(t, recv(t, ch, "the response"))
	st := rs.settledOnly()
	if st.Hold != want || st.EstInputTokens != est || st.MaxOutputTokens != 7 {
		t.Fatalf("hold %d est %d max %d, want %d %d 7", st.Hold, st.EstInputTokens, st.MaxOutputTokens, want, est)
	}
	rs.quiesce()
}

// A 402 for the balance carries available and the currency; one micro
// more is admitted.
func TestInsufficientBalance402Body(t *testing.T) {
	rs := newRelayServer(t)
	body := chatBody("fast", `"max_completion_tokens":4000`)
	hold := holdOf(len(body), 4000)
	rs.credit("acme", "eur", -(startBalance - (hold - 1)))
	e := wire.MsgInsufficientBalance.Err("")
	e.Extra = map[string]string{"available": FormatMicro(hold - 1), "currency": "eur"}
	wantRefusal(t, rs.post(rs.key, body), e)
	if hs := rs.openHolds(); len(hs) != 0 || len(rs.fake.Requests()) != 0 {
		t.Fatal("a refused hold left a row or reached the vendor")
	}
	rs.credit("acme", "eur", 1)
	wantOK(t, rs.post(rs.key, body))
	rs.quiesce()
}

// A 402 for a grant's cap carries what remains of it and the currency.
func TestSpendCap402Body(t *testing.T) {
	rs := newRelayServer(t)
	g := rs.mint(rs.key, `{"cap":"0.000100"}`)
	e := wire.MsgSpendCapReached.Err("")
	e.Extra = map[string]string{"remaining": "0.000100", "currency": "eur"}
	wantRefusal(t, rs.post(g.Token, chatBody("fast", "")), e)
	if len(rs.fake.Requests()) != 0 {
		t.Fatal("a refused hold reached the vendor")
	}
	rs.quiesce()
}

// A vendor 429, 500 or dial failure before any byte releases the hold in
// full: 503 with Retry-After, vendor_refused charge 0.
func TestVendorRefusedReleases(t *testing.T) {
	rs := newRelayServer(t)
	dead := vendortest.New(t)
	dv := dead.Vendor(wire.Caps{})
	dead.Close()
	rs.s.vendors["dead"] = dv // before any request: nothing reads the map yet
	gone := fastAlias()
	gone.Name, gone.Vendor = "gone", "dead"
	rs.auth.SetAlias(gone, fastVendor, map[string]Price{"eur": fastSell}, "vp1")

	refused := func(ra time.Duration) wire.Error {
		e := wire.MsgVendorRefused.Err("")
		e.RetryAfter = ra
		return e
	}
	rs.fake.Push(vendortest.Script{Status: http.StatusTooManyRequests, RetryAfter: "7"})
	wantRefusal(t, rs.post(rs.key, chatBody("fast", "")), refused(7*time.Second))
	rs.fake.Push(vendortest.Script{Status: http.StatusInternalServerError})
	wantRefusal(t, rs.post(rs.key, chatBody("fast", "")), refused(5*time.Second))
	wantRefusal(t, rs.post(rs.key, chatBody("gone", "")), refused(5*time.Second))
	rs.quiesce()

	if n := rs.ledger.settledCount(); n != 3 {
		t.Fatalf("%d settlements, want 3", n)
	}
	for id, st := range rs.settlements() {
		if st.Reason != store.ReasonVendorRefused || st.Charge != 0 || st.VendorCostUSD != 0 {
			t.Fatalf("%s: %s charge %d cost %d, want vendor_refused 0", id, st.Reason, st.Charge, st.VendorCostUSD)
		}
	}
	if got := rs.available("acme"); got != startBalance {
		t.Fatalf("available %d, want %d", got, startBalance)
	}
	for _, line := range rs.logs.Lines() {
		if strings.Contains(line, vendortest.Canary) {
			t.Fatalf("a vendor body reached the log: %s", line)
		}
	}
}

// A vendor 400 or 422 is our 400, naming its param only when it is a
// forwarded top-level field; it releases.
func TestVendor400Maps400(t *testing.T) {
	rs := newRelayServer(t)
	rs.fake.Push(vendortest.Script{Status: http.StatusBadRequest, Param: "temperature"})
	wantRefusal(t, rs.post(rs.key, chatBody("fast", "")), wire.MsgVendorRejected.Err("temperature"))
	rs.fake.Push(vendortest.Script{Status: http.StatusUnprocessableEntity, Param: "secret_knob"})
	wantRefusal(t, rs.post(rs.key, chatBody("fast", "")), wire.MsgVendorRejected.Err(""))
	rs.quiesce()
	for id, st := range rs.settlements() {
		if st.Reason != store.ReasonVendorRefused || st.Charge != 0 {
			t.Fatalf("%s: %s charge %d", id, st.Reason, st.Charge)
		}
	}
	if got := rs.available("acme"); got != startBalance {
		t.Fatalf("available %d, want %d", got, startBalance)
	}
}

// The non-streaming body goes back with the alias as model, never the
// vendor's, and settles usage on the vendor's figures.
func TestNonStreamingSettlesOnUsage(t *testing.T) {
	rs := newRelayServer(t)
	r := rs.post(rs.key, chatBody("fast", ""))
	wantOK(t, r)
	if strings.Contains(string(r.body), "vendor-model-1") || !strings.Contains(string(r.body), `"model":"fast"`) {
		t.Fatalf("body %s: want model fast and no vendor model", r.body)
	}
	if r.header.Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type %q", r.header.Get("Content-Type"))
	}
	rs.quiesce()
	st := rs.settledOnly()
	// DefaultUsage: 20 prompt (5 cached), 10 completion (3 reasoning).
	// Sell: 15 x 2 + 5 x 1 + 10 x 4 = 75. Vendor: 15 x 1 + 5 x 0.5 + 10 x 3 = 47.5, up to 48.
	if st.Reason != store.ReasonUsage || st.Usage != (store.Usage{Input: 20, CachedInput: 5, Output: 10, Reasoning: 3}) ||
		st.Charge != 75 || st.VendorCostUSD != 48 {
		t.Fatalf("settlement %+v", st)
	}
	if id := rs.fake.Requests()[0].ID; st.VendorRequestID != id {
		t.Fatalf("vendor request id %q, want %q", st.VendorRequestID, id)
	}
	if st.FirstByteAt.IsZero() {
		t.Fatal("first byte not recorded")
	}
	if got := rs.available("acme"); got != startBalance-75 {
		t.Fatalf("available %d, want %d", got, startBalance-75)
	}
}

func TestNonStreamingNoUsageAtHold(t *testing.T) {
	rs := newRelayServer(t)
	rs.fake.Push(vendortest.Script{NonStream: true, OmitUsage: true})
	wantOK(t, rs.post(rs.key, chatBody("fast", "")))
	rs.quiesce()
	st := rs.settledOnly()
	if st.Reason != store.ReasonNoUsage || st.Charge != st.Hold || st.Hold == 0 {
		t.Fatalf("settlement %s charge %d hold %d, want no_usage at the hold", st.Reason, st.Charge, st.Hold)
	}
}

// bigVendor answers 200 with a body of size bytes and counts what is read.
type bigVendor struct {
	size   int64
	read   atomic.Int64
	closed atomic.Bool
}

func (v *bigVendor) Caps() wire.Caps { return wire.Caps{} }

func (v *bigVendor) Send(context.Context, vendor.Request) (*vendor.Response, error) {
	return &vendor.Response{Body: bigBody{v}, RequestID: "big-1"}, nil
}

type bigBody struct{ v *bigVendor }

func (b bigBody) Read(p []byte) (int, error) {
	left := b.v.size - b.v.read.Load()
	if left <= 0 {
		return 0, io.EOF
	}
	n := int(min(int64(len(p)), left))
	for i := range n {
		p[i] = 'x'
	}
	b.v.read.Add(int64(n))
	return n, nil
}

func (b bigBody) Close() error { b.v.closed.Store(true); return nil }

// A vendor failure after the first byte is 502 vendor_error at the hold:
// a read failure, an error body, figures that cannot be charged, and a
// body over 32 MiB, which is still read to the end (F30).
func TestNonStreamingVendorFailure502(t *testing.T) {
	rs := newRelayServer(t)
	big := &bigVendor{size: maxResponseBody + 3<<20}
	rs.s.vendors["big"] = big // before any request
	huge := fastAlias()
	huge.Name, huge.Vendor = "huge", "big"
	rs.auth.SetAlias(huge, fastVendor, map[string]Price{"eur": fastSell}, "vp1")

	failed := wire.MsgVendorError.Err("")
	rs.fake.Push(vendortest.Script{NonStream: true, FailAfter: 10})
	wantRefusal(t, rs.post(rs.key, chatBody("fast", "")), failed)
	rs.fake.Push(vendortest.Script{NonStream: true, ErrorEvent: true})
	wantRefusal(t, rs.post(rs.key, chatBody("fast", "")), failed)
	rs.fake.Push(vendortest.Script{NonStream: true, Usage: &wire.Usage{Prompt: math.MaxInt64 / 2, Completion: math.MaxInt64 / 2}})
	wantRefusal(t, rs.post(rs.key, chatBody("fast", "")), failed)
	wantRefusal(t, rs.post(rs.key, chatBody("huge", "")), failed)
	rs.quiesce()

	if big.read.Load() != big.size || !big.closed.Load() {
		t.Fatalf("over 32 MiB: read %d of %d, closed %v; want all of it", big.read.Load(), big.size, big.closed.Load())
	}
	if n := rs.ledger.settledCount(); n != 4 {
		t.Fatalf("%d settlements, want 4", n)
	}
	if n := rs.ledger.count("Settle"); n != 4 {
		t.Fatalf("%d Settle calls, want 4: an unchargeable usage must not reach the store", n)
	}
	for id, st := range rs.settlements() {
		if st.Reason != store.ReasonVendorError || st.Charge != st.Hold {
			t.Fatalf("%s: %s charge %d hold %d, want vendor_error at the hold", id, st.Reason, st.Charge, st.Hold)
		}
	}
}

// The snapshot taken at admission is what is charged, whatever the
// authority says by the settlement.
func TestPricesPinnedAtAdmission(t *testing.T) {
	h := &hooks{}
	p := newPause(t)
	h.beforeSend = p.hook
	rs := newRelayServer(t, relayHooks(h))
	ch := rs.postAsync(rs.key, chatBody("fast", ""))
	p.reached(t)
	dear := Price{Version: "s2", Input: 20_000_000, CachedInput: 10_000_000, Output: 40_000_000}
	rs.auth.SetAlias(fastAlias(), VendorPrice{Input: 9_000_000, CachedInput: 9_000_000, Output: 9_000_000},
		map[string]Price{"eur": dear}, "vp2")
	p.let()
	wantOK(t, recv(t, ch, "the response"))
	rs.quiesce()
	st := rs.settledOnly()
	if st.Price != fastSnapshot() || st.Charge != 75 || st.VendorCostUSD != 48 {
		t.Fatalf("price %+v charge %d cost %d, want the admission snapshot, 75 and 48", st.Price, st.Charge, st.VendorCostUSD)
	}
}

// No header the client sent reaches the vendor.
func TestNoClientHeaderForwarded(t *testing.T) {
	rs := newRelayServer(t)
	hdr := http.Header{
		"Session_id":          {"sess-1"},
		"X-Client-Request-Id": {"client-1"},
		"Cookie":              {"a=b"},
		"X-Forwarded-For":     {"203.0.113.9"},
	}
	r := newClient().send(t.Context(), rs.url, rs.key, strings.NewReader(chatBody("fast", "")), hdr)
	wantOK(t, r)
	rs.quiesce()
	got := rs.fake.Requests()[0].Header
	allowed := map[string]bool{"Authorization": true, "Content-Type": true, "Content-Length": true}
	for k := range got {
		if !allowed[k] {
			t.Fatalf("header %s reached the vendor (%v)", k, got)
		}
	}
	if got.Get("Authorization") != "Bearer "+vendortest.Key {
		t.Fatalf("Authorization %q, want the vendor key", got.Get("Authorization"))
	}
}

// Nothing reaches the client until MarkFirstByte has committed.
func TestFirstByteCommittedBeforeRelay(t *testing.T) {
	rs := newRelayServer(t)
	p := newPause(t)
	rs.ledger.pauseAt("MarkFirstByte", p)
	c := newClient()
	ch := make(chan response, 1)
	go func() { ch <- c.send(t.Context(), rs.url, rs.key, strings.NewReader(chatBody("fast", "")), nil) }()
	p.reached(t)
	if n := c.read.Load(); n != 0 {
		t.Fatalf("the client read %d bytes before the first byte committed", n)
	}
	if hs := rs.openHolds(); len(hs) != 1 || hs[0].FirstByte {
		t.Fatalf("holds %+v, want one without its first byte", hs)
	}
	p.let()
	wantOK(t, recv(t, ch, "the response"))
	rs.quiesce()
	if st := rs.settledOnly(); st.FirstByteAt.IsZero() {
		t.Fatal("first byte not recorded")
	}
}

// MarkFirstByte failing twice, then committing at 200 ms: the body is
// delivered and the first byte is set.
func TestFirstByteRetried(t *testing.T) {
	rs := newRelayServer(t)
	rs.ledger.failTimes("MarkFirstByte", 2, errBoom)
	ch := rs.postAsync(rs.key, chatBody("fast", ""))
	rs.clock.advanceTo(t, 100*time.Millisecond)
	rs.clock.advanceTo(t, 200*time.Millisecond)
	r := recv(t, ch, "the response")
	wantOK(t, r)
	if !strings.Contains(string(r.body), "Hello") {
		t.Fatalf("body %s", r.body)
	}
	rs.quiesce()
	if n := rs.ledger.count("MarkFirstByte"); n != 3 {
		t.Fatalf("%d MarkFirstByte calls, want 3", n)
	}
	if st := rs.settledOnly(); st.FirstByteAt.IsZero() || st.Reason != store.ReasonUsage {
		t.Fatalf("settlement %s first byte %v", st.Reason, st.FirstByteAt)
	}
}

// A client that leaves while the vendor prepares is a cut, and the vendor
// request goes on: it is read to the end and settled on its figures
// (§8.5). The pump's context is never the request's.
func TestVendorContextOutlivesClient(t *testing.T) {
	rs := newRelayServer(t)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{NonStream: true, Gate: vendortest.BeforeHeaders, Release: rel})
	ctx, cancel := context.WithCancel(t.Context())
	ch := make(chan response, 1)
	go func() { ch <- newClient().send(ctx, rs.url, rs.key, strings.NewReader(chatBody("fast", "")), nil) }()
	recv(t, rs.fake.Gated(), "the gated request")
	f := rs.onlyFlight()
	cancel()
	wantAborted(t, recv(t, ch, "the cancelled request"))
	recv(t, f.done, "the handler's finish")
	if f.cutReason != "client" {
		t.Fatalf("cut reason %q, want client", f.cutReason)
	}
	if n := rs.s.slots.count("acme"); n != 1 {
		t.Fatalf("%d account slots, want 1: held until the settlement", n)
	}
	close(rel)
	rs.quiesce()
	if st := rs.settledOnly(); st.Reason != store.ReasonUsage || st.Charge != 75 {
		t.Fatalf("settlement %s charge %d, want usage 75", st.Reason, st.Charge)
	}
}

// storeUsage refuses what the store could not charge.
func TestVendorUsageConversion(t *testing.T) {
	p := fastSnapshot()
	got, err := storeUsage(wire.Usage{Prompt: 20, Cached: 5, Completion: 10, Reasoning: 3}, p)
	if err != nil || got != (store.Usage{Input: 20, CachedInput: 5, Output: 10, Reasoning: 3}) {
		t.Fatalf("storeUsage: %+v %v", got, err)
	}
	for _, u := range []wire.Usage{
		{Prompt: -1}, {Cached: -1}, {Completion: -1}, {Reasoning: -1},
		{Prompt: 1, Cached: 2}, {Completion: 1, Reasoning: 2},
		{Prompt: math.MaxInt64, Completion: math.MaxInt64},
	} {
		if _, err := storeUsage(u, p); err == nil {
			t.Errorf("storeUsage(%+v) accepted", u)
		}
	}
}

// The pump's own bound, start + MaxStream on the server clock: the vendor
// request is cancelled, the client cut, and the request settles at the
// hold as max_stream (§8.5). The flight's deadline is put a second later
// than the pump's bound, so the pump's timer alone does it.
func TestNonStreamingMaxStream(t *testing.T) {
	h := &hooks{}
	p := newPause(t)
	h.beforeRegister = p.hook
	rs := newRelayServer(t, relayHooks(h))
	rs.fake.Push(vendortest.Script{NonStream: true, Gate: vendortest.BeforeHeaders, Release: make(chan struct{})})
	c := newClient()
	ch := make(chan response, 1)
	go func() { ch <- c.send(t.Context(), rs.url, rs.key, strings.NewReader(chatBody("fast", "")), nil) }()
	p.reached(t)
	rs.clock.Advance(time.Second) // admission began a second ago
	p.let()
	recv(t, rs.fake.Gated(), "the gated request")
	f := rs.onlyFlight()

	rs.clock.advanceTo(t, DefaultMaxStream-time.Second)
	wantAborted(t, recv(t, ch, "the response"))
	recv(t, f.done, "the handler's finish")
	if f.cutReason != "max_stream" {
		t.Fatalf("cut reason %q, want max_stream", f.cutReason)
	}
	if n := c.read.Load(); n != 0 {
		t.Fatalf("the client read %d bytes", n)
	}
	rs.quiesce()
	if st := rs.settledOnly(); st.Reason != store.ReasonMaxStream || st.Hold == 0 || st.Charge != st.Hold {
		t.Fatalf("settled %s charge %d hold %d, want max_stream at the hold", st.Reason, st.Charge, st.Hold)
	}
}

// The server's life ending cancels the pump: the client is cut, the pump
// selects exit (at the hold) and settles it under s.life, which has
// ended, so it is queued and not rescheduled; the hold stays for Drain's
// flush or the next start's recovery (Task 13).
func TestNonStreamingExit(t *testing.T) {
	rs := newRelayServer(t)
	rs.fake.Push(vendortest.Script{NonStream: true, Gate: vendortest.BeforeHeaders, Release: make(chan struct{})})
	c := newClient()
	ch := make(chan response, 1)
	go func() { ch <- c.send(t.Context(), rs.url, rs.key, strings.NewReader(chatBody("fast", "")), nil) }()
	recv(t, rs.fake.Gated(), "the gated request")
	f := rs.onlyFlight()
	id := f.id

	rs.s.stopLife()
	wantAborted(t, recv(t, ch, "the response"))
	recv(t, f.done, "the handler's finish")
	if f.cutReason != "exit" {
		t.Fatalf("cut reason %q, want exit", f.cutReason)
	}
	if n := c.read.Load(); n != 0 {
		t.Fatalf("the client read %d bytes", n)
	}
	rs.handlers.Wait()
	rs.s.bg.Wait()

	rs.s.pumpsMu.Lock()
	e := rs.s.pumps[id]
	rs.s.pumpsMu.Unlock()
	if e == nil || e.o == nil || e.o.Reason != store.ReasonExit {
		t.Fatalf("pump entry %+v, want the selected outcome exit", e)
	}
	rs.ledger.mu.Lock()
	errs := append([]error(nil), rs.ledger.settleErrs...)
	rs.ledger.mu.Unlock()
	if len(errs) != 1 || !errors.Is(errs[0], context.Canceled) {
		t.Fatalf("Settle results %v, want one, cancelled with s.life", errs)
	}
	rs.s.queue.mu.Lock()
	q := rs.s.queue.pending[id]
	rs.s.queue.mu.Unlock()
	if q == nil || q.o.Reason != store.ReasonExit || q.timer != nil {
		t.Fatalf("queue entry %+v, want exit queued with no retry scheduled", q)
	}
	if hs := rs.openHolds(); len(hs) != 1 || rs.s.slots.count("acme") != 1 {
		t.Fatalf("holds %+v slots %d, want the hold and its slot kept", hs, rs.s.slots.count("acme"))
	}
}

// swapAuthority republishes alias fast once, right after the first lookup
// of it through Alias or Offer has returned: a plan 2 tick landing between
// two of admission's authority reads.
type swapAuthority struct {
	*StaticAuthority
	armed atomic.Bool
	swap  func()
}

func (a *swapAuthority) after(name string) {
	if name == "fast" && a.armed.CompareAndSwap(true, false) {
		a.swap()
	}
}

func (a *swapAuthority) Alias(name string) (Alias, bool) {
	al, ok := a.StaticAuthority.Alias(name)
	a.after(name)
	return al, ok
}

func (a *swapAuthority) Offer(alias, currency string) (Offer, bool) {
	o, ok := a.StaticAuthority.Offer(alias, currency)
	a.after(alias)
	return o, ok
}

// Astra final 2: an authority update between admission's reads repoints
// fast to a cheaper model with cheaper prices. Whichever view admission
// used, the model it dials, the model it records and both price versions
// it holds and settles at are one offer's.
func TestAdmissionReadsOneOffer(t *testing.T) {
	var sa *swapAuthority
	rs := newRelayServer(t, relayConfig(func(c *Config) {
		sa = &swapAuthority{StaticAuthority: c.Authority.(*StaticAuthority)}
		c.Authority = sa
	}))
	cheap := fastAlias()
	cheap.Model = "vendor-model-2"
	cheapSell := Price{Version: "s2", Input: 1_000_000, CachedInput: 500_000, Output: 2_000_000}
	cheapVendor := VendorPrice{Input: 500_000, CachedInput: 250_000, Output: 1_000_000}
	sa.swap = func() { rs.auth.SetAlias(cheap, cheapVendor, map[string]Price{"eur": cheapSell}, "vp2") }
	sa.armed.Store(true)

	wantOK(t, rs.post(rs.key, chatBody("fast", "")))
	rs.quiesce()
	reqs := rs.fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("the fake recorded %d requests", len(reqs))
	}
	var body struct{ Model string }
	if err := json.Unmarshal(reqs[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	st := rs.settledOnly()
	offers := map[string][2]string{"vendor-model-1": {fastSell.Version, "vp1"}, "vendor-model-2": {cheapSell.Version, "vp2"}}
	if got := [2]string{st.Price.Version, st.Price.VendorVersion}; body.Model != st.VendorModel || offers[body.Model] != got {
		t.Fatalf("dialled %s, recorded %s, prices %v: want one offer's model and prices", body.Model, st.VendorModel, got)
	}
}
