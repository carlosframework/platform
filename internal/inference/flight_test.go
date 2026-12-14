package inference

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendortest"
	"github.com/carlosframework/platform/internal/inference/wire"
)

func TestSlotsGiveOnce(t *testing.T) {
	c := newSlots()
	if !c.take("r1", "acme", 2) {
		t.Fatal("take on an empty account refused")
	}
	if c.take("r1", "acme", 2) {
		t.Fatal("one id took two slots")
	}
	c.give("r1")
	c.give("r1")
	if n := c.count("acme"); n != 0 {
		t.Fatalf("count %d after give twice, want 0", n)
	}
	c.give("never") // an unknown id is a no-op
	if !c.take("a", "acme", 2) || !c.take("b", "acme", 2) {
		t.Fatal("two takes under max refused")
	}
	if c.take("c", "acme", 2) {
		t.Fatal("a take over max admitted")
	}
	c.give("c") // the refused take recorded nothing to give
	if n := c.count("acme"); n != 2 {
		t.Fatalf("count %d, want 2", n)
	}
	if !c.take("d", "beta", 1) {
		t.Fatal("another account's slots are separate")
	}
	c.give("a")
	c.give("b")
	c.give("d")
	if c.count("acme") != 0 || c.count("beta") != 0 || len(c.owner) != 0 || len(c.taken) != 0 {
		t.Fatalf("slots left: %v %v", c.taken, c.owner)
	}
}

func TestTokenAliasNotAllowed403(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1","models":["fast"]}`)
	f, e := ts.tokenFlight(g.Token, "slow")
	if e == nil {
		t.Fatal("a model outside the grant registered")
	}
	w := httptest.NewRecorder()
	wire.WriteError(w, *e)
	wantError(t, w, wire.MsgPermissionModel.Err(""))
	if ts.registered() != 0 || ts.s.slots.count("acme") != 0 || len(ts.s.gateFor(g.Grant).flights) != 0 {
		t.Fatal("a refused registration kept something")
	}
	if cutNow(f) {
		t.Fatal("a refused flight was cut; it was never registered")
	}
	ts.mustFlight(g.Token, "fast")
	// A grant without models allows every alias.
	all := ts.mint(key, `{"cap":"1"}`)
	ts.mustFlight(all.Token, "slow")
	if n := ts.registered(); n != 2 {
		t.Fatalf("%d registered, want 2", n)
	}
}

// Register's slots: the grant slot refuses past max_inflight and gives the
// account slot back; finish releases everything once.
func TestGrantFlightSlotsAndFinish(t *testing.T) {
	ts, key := newGrantServer(t, withConfig(func(c *Config) { c.AccountInflight = 3 }))
	g := ts.mint(key, `{"cap":"1","max_inflight":2}`)
	f1 := ts.mustFlight(g.Token, "fast")
	f2 := ts.mustFlight(g.Token, "fast")
	_, e := ts.tokenFlight(g.Token, "fast")
	if e == nil || e.Message != wire.MsgRateGrantInflight.Err("").Message {
		t.Fatalf("third flight on max_inflight 2: %+v", e)
	}
	if n := ts.s.slots.count("acme"); n != 2 {
		t.Fatalf("account slots %d after a grant-slot refusal, want 2", n)
	}
	// The account slot is taken before the grant slot.
	g2 := ts.mint(key, `{"cap":"1"}`)
	f3 := ts.mustFlight(g2.Token, "fast")
	_, e = ts.tokenFlight(g2.Token, "fast")
	if e == nil || e.Message != wire.MsgRateAccountInflight.Err("").Message {
		t.Fatalf("flight over the account limit: %+v", e)
	}

	f2.held.Store(true) // its hold committed: the account slot is settlement's
	for _, f := range []*flight{f1, f2, f3, f1} {
		ts.s.finish(f)
	}
	for _, f := range []*flight{f1, f2, f3} {
		select {
		case <-f.done:
		default:
			t.Fatal("finish did not close done")
		}
		if !cutNow(f) {
			t.Fatal("finish did not cut")
		}
	}
	if ts.registered() != 0 || len(ts.s.gateFor(g.Grant).flights) != 0 || len(ts.s.gateFor(g2.Grant).flights) != 0 {
		t.Fatal("finish left a registration")
	}
	if n := ts.s.slots.count("acme"); n != 1 {
		t.Fatalf("account slots %d, want 1 (the held flight's)", n)
	}
	ts.s.slots.give(f2.id) // what settle does
	if n := ts.s.slots.count("acme"); n != 0 {
		t.Fatalf("account slots %d, want 0", n)
	}
}

// F28: a registration paused at afterRevalidate holds the gate's mutex,
// so a DELETE that has passed readiness and authentication waits on it; the
// flight registers, and the revoke cuts it.
//
// The DELETE is staged past readiness first: readiness takes reg.mu, which
// the paused registration also holds, so a DELETE started later would wait
// there and prove nothing about the gate (Astra r1 I2, Fable r1 I2).
func TestRevokeAtRevalidateCutsFlight(t *testing.T) {
	h := &hooks{}
	ts, key := newGrantServer(t, withHooks(h))
	g := ts.mint(key, `{"cap":"1"}`)
	gt := ts.s.gateFor(g.Grant)

	delAtAuth, delGo := make(chan struct{}), make(chan struct{})
	paused, release := make(chan struct{}), make(chan struct{})
	atGate, closed := make(chan struct{}), make(chan struct{})
	gateHeld := false
	var authOnce, regOnce sync.Once
	h.afterAuth = func() { authOnce.Do(func() { close(delAtAuth); <-delGo }) }
	h.afterRevalidate = func() {
		regOnce.Do(func() {
			// Lock ownership at the seam: this goroutine holds g.mu, so
			// TryLock from it fails.
			if gt.mu.TryLock() {
				gt.mu.Unlock()
			} else {
				gateHeld = true
			}
			close(paused)
			<-release
		})
	}
	h.beforeRevokeClose = func() { close(atGate) }
	h.afterRevokeClose = func() { close(closed) }

	// 1. DELETE past readiness and authentication, holding no lock.
	del := make(chan *httptest.ResponseRecorder, 1)
	go func() { del <- ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key) }()
	<-delAtAuth

	// 2. The registration pauses inside g.mu and reg.mu.
	type result struct {
		f *flight
		e *wire.Error
	}
	reg := make(chan result, 1)
	go func() {
		f, e := ts.tokenFlight(g.Token, "fast")
		reg <- result{f, e}
	}()
	<-paused
	if !gateHeld {
		t.Fatal("register does not hold the gate's mutex at afterRevalidate")
	}

	// 3. The DELETE reaches the gate's mutex and must wait there.
	close(delGo)
	<-atGate
	select {
	case <-closed:
		t.Fatal("DELETE closed the gate while a registration held it")
	case <-time.After(100 * time.Millisecond):
	}

	// 4. The registration completes first, so the revoke's walk finds it.
	close(release)
	r := <-reg
	if r.e != nil {
		t.Fatalf("register: %+v", r.e)
	}
	w := <-del
	var body revokeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK || body.Cut != 1 {
		t.Fatalf("DELETE: %d %s, want 200 with cut 1", w.Code, w.Body)
	}
	if !cutNow(r.f) {
		t.Fatal("the flight registered under the gate was not cut")
	}
	ts.s.finish(r.f)
	if ts.registered() != 0 || ts.s.slots.count("acme") != 0 {
		t.Fatal("finish left something")
	}
}

// TestFlightLifecycle is the lifecycle table ("The request lifecycle"):
// each row pauses a request at a hook, injects an event, checks the
// row's outcome, then quiescence. Bytes are per row (R3 P2-3): a refusal
// row asserts its response exactly, no vendor byte in it; every other row
// asserts the client's raw-connection byte counter unchanged from its
// cut's return. Rows L1-L9 are Task 11's, L10-L13 Task 12's; L9's
// recovery half, L14 and L15 are Task 13's.
func TestFlightLifecycle(t *testing.T) {
	isShop := func(p Parent) bool { return p.Account == "acme" && p.App == "shop" }
	all := func(Parent) bool { return true }
	noVendor := func(rs *relayServer) {
		rs.t.Helper()
		if n := len(rs.fake.Requests()); n != 0 {
			rs.t.Fatalf("the fake recorded %d requests, want none", n)
		}
	}
	// noCharge: nothing settled, or only vendor_refused at 0; the balance
	// untouched.
	noCharge := func(rs *relayServer) {
		rs.t.Helper()
		for id, st := range rs.settlements() {
			if st.Reason != store.ReasonVendorRefused || st.Charge != 0 {
				rs.t.Fatalf("%s settled %s charge %d", id, st.Reason, st.Charge)
			}
		}
		if got := rs.available("acme"); got != startBalance {
			rs.t.Fatalf("available %d, want %d", got, startBalance)
		}
	}

	t.Run("L1 afterAuth, app key, half the body: RemoveApp, CutWhere, the rest", func(t *testing.T) {
		h := &hooks{}
		p := newPause(t)
		h.afterAuth = p.hook
		rs := newRelayServer(t, relayHooks(h))
		body := chatBody("fast", "")
		pr, pw := io.Pipe()
		ch := make(chan response, 1)
		go func() { ch <- newClient().send(t.Context(), rs.url, rs.key, pr, nil) }()
		// Taken by the client before the rest is offered: two writers racing
		// into the pipe could send the halves in either order.
		if _, err := pw.Write([]byte(body[:len(body)/2])); err != nil {
			t.Fatal(err)
		}
		p.reached(t)
		rs.auth.RemoveApp("acme", "shop")
		if n := rs.s.CutWhere("app_removed", isShop); n != 0 {
			t.Fatalf("CutWhere cut %d before any registration", n)
		}
		p.let()
		go func() {
			_, _ = pw.Write([]byte(body[len(body)/2:]))
			_ = pw.Close()
		}()
		wantRefusal(t, recv(t, ch, "the response"), wire.MsgKeyInvalid.Err(""))
		noVendor(rs)
		rs.quiesce()
	})

	t.Run("L2 afterRevalidate then beforeSend, app key: RemoveApp, CutWhere blocks", func(t *testing.T) {
		h := &hooks{}
		p := newPause(t)
		h.afterRevalidate = p.hook
		atLock := make(chan struct{})
		var lockOnce sync.Once
		h.beforeCutWhereLock = func() { lockOnce.Do(func() { close(atLock) }) }
		cutDone := make(chan struct{})
		h.beforeSend = func() { // held until CutWhere returns (R3 P2-4)
			select {
			case <-cutDone:
			case <-t.Context().Done():
			}
		}
		rs := newRelayServer(t, relayHooks(h))
		c := newClient()
		ch := make(chan response, 1)
		go func() { ch <- c.send(t.Context(), rs.url, rs.key, strings.NewReader(chatBody("fast", "")), nil) }()
		p.reached(t) // inside reg.mu
		rs.auth.RemoveApp("acme", "shop")
		cut := make(chan int, 1)
		go func() { cut <- rs.s.CutWhere("app_removed", isShop) }()
		recv(t, atLock, "CutWhere at reg.mu")
		p.let()
		n := recv(t, cut, "CutWhere")
		mark := c.read.Load()
		close(cutDone)
		if n != 1 {
			t.Fatalf("CutWhere cut %d, want 1: the registration finished before its walk", n)
		}
		wantAborted(t, recv(t, ch, "the response"))
		if got := c.read.Load(); got != mark {
			t.Fatalf("the client read %d bytes after the cut", got-mark)
		}
		noVendor(rs)
		rs.quiesce()
		noCharge(rs)
	})

	t.Run("L3 beforeRegister: Serving lapses, CutWhere(all)", func(t *testing.T) {
		h := &hooks{}
		p := newPause(t)
		h.beforeRegister = p.hook
		rs := newRelayServer(t, relayHooks(h))
		ch := rs.postAsync(rs.key, chatBody("fast", ""))
		p.reached(t)
		rs.auth.SetServing(errors.New("lease lapsed"))
		if n := rs.s.CutWhere("lease", all); n != 0 {
			t.Fatalf("CutWhere cut %d", n)
		}
		p.let()
		e := wire.MsgAuthorityStale.Err("")
		e.RetryAfter = retryStale
		wantRefusal(t, recv(t, ch, "the response"), e)
		noVendor(rs)
		rs.quiesce()
	})

	t.Run("L4 beforeRegister, token: DELETE to 200", func(t *testing.T) {
		h := &hooks{}
		p := newPause(t)
		h.beforeRegister = p.hook
		rs := newRelayServer(t, relayHooks(h))
		g := rs.mint(rs.key, `{"cap":"1"}`)
		ch := rs.postAsync(g.Token, chatBody("fast", ""))
		p.reached(t)
		if w := rs.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, rs.key); w.Code != http.StatusOK {
			t.Fatalf("DELETE: %d %s", w.Code, w.Body)
		}
		p.let()
		wantRefusal(t, recv(t, ch, "the response"), wire.MsgKeyInvalid.Err(""))
		noVendor(rs)
		rs.quiesce()
	})

	t.Run("L5 beforeOpenHold, token: DELETE to 200", func(t *testing.T) {
		h := &hooks{}
		p := newPause(t)
		h.beforeOpenHold = p.hook
		rs := newRelayServer(t, relayHooks(h))
		g := rs.mint(rs.key, `{"cap":"1"}`)
		c := newClient()
		ch := make(chan response, 1)
		go func() { ch <- c.send(t.Context(), rs.url, g.Token, strings.NewReader(chatBody("fast", "")), nil) }()
		p.reached(t)
		w := rs.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, rs.key)
		var rv revokeResponse
		if err := json.Unmarshal(w.Body.Bytes(), &rv); err != nil || w.Code != http.StatusOK || rv.Cut != 1 {
			t.Fatalf("DELETE: %d %s, want 200 with cut 1", w.Code, w.Body)
		}
		p.let()
		wantAborted(t, recv(t, ch, "the response"))
		if n := c.read.Load(); n != 0 {
			t.Fatalf("the client read %d bytes", n)
		}
		rs.quiesce()
		rs.ledger.mu.Lock()
		errs := append([]error(nil), rs.ledger.openHoldErrs...)
		rs.ledger.mu.Unlock()
		var ref *store.Refusal
		if len(errs) != 1 || !errors.As(errs[0], &ref) || ref.Code != "grant_revoked" {
			t.Fatalf("OpenHold results %v, want one grant_revoked refusal", errs)
		}
		if n := rs.ledger.count("Settle"); n != 0 {
			t.Fatalf("%d settlements attempted, want none", n)
		}
		noVendor(rs)
		noCharge(rs)
	})

	t.Run("L6 beforeSend: CutWhere", func(t *testing.T) {
		h := &hooks{}
		p := newPause(t)
		h.beforeSend = p.hook
		rs := newRelayServer(t, relayHooks(h))
		c := newClient()
		ch := make(chan response, 1)
		go func() { ch <- c.send(t.Context(), rs.url, rs.key, strings.NewReader(chatBody("fast", "")), nil) }()
		p.reached(t)
		if n := rs.s.CutWhere("app_removed", isShop); n != 1 {
			t.Fatalf("CutWhere cut %d, want 1", n)
		}
		mark := c.read.Load()
		p.let()
		wantAborted(t, recv(t, ch, "the response"))
		if got := c.read.Load(); got != mark {
			t.Fatalf("the client read %d bytes after the cut", got-mark)
		}
		rs.quiesce()
		noVendor(rs)
		if st := rs.settledOnly(); st.Reason != store.ReasonVendorRefused || st.Charge != 0 {
			t.Fatalf("settled %s charge %d, want vendor_refused 0", st.Reason, st.Charge)
		}
		noCharge(rs)
	})

	t.Run("L7 every refusal releases its slots", func(t *testing.T) {
		rs := newRelayServer(t, relayConfig(func(c *Config) { c.AccountInflight = 2 }))
		pricey := fastAlias()
		pricey.Name = "pricey"
		rs.auth.SetAlias(pricey, fastVendor, map[string]Price{"eur": {Version: "x", Input: 1, Output: 1_000_000_000_000}}, "vp1")
		ghost := fastAlias()
		ghost.Name, ghost.Vendor = "ghost", "nowhere"
		rs.auth.SetAlias(ghost, fastVendor, map[string]Price{"eur": fastSell}, "vp1")
		one := rs.mint(rs.key, `{"cap":"1","max_inflight":1}`)
		tiny := rs.mint(rs.key, `{"cap":"0.000001"}`)

		// One request holds a slot of each kind at the vendor.
		rel := make(chan struct{})
		rs.fake.Push(vendortest.Script{NonStream: true, Gate: vendortest.BeforeHeaders, Release: rel})
		gated := rs.postAsync(one.Token, chatBody("fast", ""))
		recv(t, rs.fake.Gated(), "the gated request")

		retry := wire.MsgRetry.Err("")
		retry.RetryAfter = retryHold
		poor := wire.MsgInsufficientBalance.Err("")
		capped := wire.MsgSpendCapReached.Err("")
		capped.Extra = map[string]string{"remaining": "0.000001", "currency": "eur"}
		cases := []struct {
			name  string
			send  func() response
			check func(response)
		}{
			{"grant slot", func() response { return rs.post(one.Token, chatBody("fast", "")) },
				func(r response) { wantRefusal(t, r, wire.MsgRateGrantInflight.Err("")) }},
			{"402 balance", func() response {
				// What the 402 must carry: available now, the gated hold
				// counted and every earlier ordinary request charged.
				poor.Extra = map[string]string{"available": FormatMicro(rs.available("acme")), "currency": "eur"}
				return rs.post(rs.key, chatBody("pricey", ""))
			}, func(r response) { wantRefusal(t, r, poor) }},
			{"402 cap", func() response { return rs.post(tiny.Token, chatBody("fast", "")) },
				func(r response) { wantRefusal(t, r, capped) }},
			{"OpenHold fault", func() response {
				rs.ledger.failTimes("OpenHold", 1, errBoom)
				return rs.post(rs.key, chatBody("fast", ""))
			}, func(r response) { wantRefusal(t, r, retry) }},
			{"missing vendor", func() response { return rs.post(rs.key, chatBody("ghost", "")) },
				func(r response) { wantRefusal(t, r, wire.MsgModelUnavailable.Err("")) }},
		}
		for _, tc := range cases {
			for i := range 40 {
				tc.check(tc.send())
				if r := rs.post(rs.key, chatBody("fast", "")); r.err != nil || r.status != http.StatusOK {
					t.Fatalf("%s #%d: the ordinary request after it: %d %v %s", tc.name, i, r.status, r.err, r.body)
				}
			}
		}
		close(rel)
		wantOK(t, recv(t, gated, "the gated response"))
		rs.quiesce()
	})

	t.Run("L8 afterSettle, non-streaming app key: RemoveApp, CutWhere", func(t *testing.T) {
		h := &hooks{}
		p := newPause(t)
		h.afterSettle = p.hook
		rs := newRelayServer(t, relayHooks(h))
		c := newClient()
		ch := make(chan response, 1)
		go func() { ch <- c.send(t.Context(), rs.url, rs.key, strings.NewReader(chatBody("fast", "")), nil) }()
		p.reached(t)
		rs.auth.RemoveApp("acme", "shop")
		if n := rs.s.CutWhere("app_removed", isShop); n != 1 {
			t.Fatalf("CutWhere cut %d, want 1: the flight stays registered past its settlement", n)
		}
		mark := c.read.Load()
		p.let()
		wantAborted(t, recv(t, ch, "the response"))
		if got := c.read.Load(); got != mark || got != 0 {
			t.Fatalf("the client read %d bytes (%d at the cut), want none", got, mark)
		}
		rs.quiesce()
		if st := rs.settledOnly(); st.Reason != store.ReasonUsage || st.Charge != 75 {
			t.Fatalf("settled %s charge %d, want usage 75", st.Reason, st.Charge)
		}
	})

	t.Run("L9 MarkFirstByte failing every try; pump at beforeSettle", func(t *testing.T) {
		h := &hooks{}
		p := newPause(t)
		h.beforeSettle = p.hook
		rs := newRelayServer(t, relayHooks(h))
		rs.ledger.fail("MarkFirstByte", errBoom)
		ch := rs.postAsync(rs.key, chatBody("fast", ""))
		rs.clock.advanceTo(t, 100*time.Millisecond)
		rs.clock.advanceTo(t, 200*time.Millisecond)
		p.reached(t)
		r := recv(t, ch, "the response")
		wantRefusal(t, r, retryLater())
		if strings.Contains(string(r.body), "Hello") {
			t.Fatal("a vendor byte reached the client")
		}
		if hs := rs.openHolds(); len(hs) != 1 || hs[0].FirstByte {
			t.Fatalf("holds %+v, want one without its first byte", hs)
		}
		if n := rs.ledger.count("MarkFirstByte"); n != 3 {
			t.Fatalf("%d MarkFirstByte tries, want 3", n)
		}
		lifecycleL9Recovery(t, rs, p) // the server dropped here
	})

	// L10 and L11: a client that leaves is a cut. Its grant slot frees at
	// once, so the next request on a max_inflight 1 grant reaches the
	// vendor while the first's is still held at its gate; the first's
	// vendor is read to the end and settled on its figures.
	t.Run("L10 stream gated before headers: the client cancels", lifecycleL10)

	t.Run("L11 stream gated after chunk 2: the client cancels", lifecycleL11)

	t.Run("L12 a write blocked on a paused client, 300 ms of token life left: the token expires", lifecycleL12)

	t.Run("L13 a write blocked on a paused client: DELETE", lifecycleL13)

	t.Run("L14 stream after chunk 2: CutWhere", lifecycleL14)

	t.Run("L15 stream gated: Drain past DrainFor", lifecycleL15)
}

// lifecycleL9Recovery is row L9's recovery half: with the pump paused at
// beforeSettle, the 503 sent and no vendor byte delivered, the server is
// dropped; a new server on the same store recovers the hold
// restart_release, once, and the old pump settles nothing.
func lifecycleL9Recovery(t *testing.T, rs *relayServer, p *pauseAt) {
	id := rs.openHolds()[0].RequestID
	nrs := rs.restart()
	p.let()
	rs.handlers.Wait()
	rs.s.bg.Wait()
	if n := rs.ledger.settledCount(); n != 0 {
		t.Fatalf("the dropped server settled %d requests", n)
	}
	nrs.quiesce()
	wantSettled(t, nrs.testServer, id, store.ReasonRestartRelease, 0)
	if got := nrs.available("acme"); got != startBalance {
		t.Fatalf("available %d, want %d", got, startBalance)
	}
}

// lifecycleL14 is TestFlightLifecycle's row L14: CutWhere mid-stream. The
// client is aborted with no byte after the cut, and the upstream is read
// to its end and settled on its figures.
func lifecycleL14(t *testing.T) {
	rs := newRelayServer(t)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Chunks: []string{"one", "two", "three"}, Gate: 2, Release: rel})
	s := rs.startStream(rs.key, streamBody(true))
	s.next(t)
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate after chunk 2")
	f := rs.onlyFlight()
	conn := rs.conns.conn(t, 0)
	if n := rs.s.CutWhere("app_removed", func(p Parent) bool { return p.App == "shop" }); n != 1 {
		t.Fatalf("CutWhere cut %d, want 1", n)
	}
	mark := conn.written.Load()
	close(rel)
	s.wantStreamAborted(t)
	rs.quiesce()
	if got := conn.written.Load(); got != mark {
		t.Fatalf("%d bytes reached the client after the cut", got-mark)
	}
	if f.cutReason != "app_removed" {
		t.Fatalf("cut reason %q", f.cutReason)
	}
	wantUsage75(t, rs.settledOnly())
}

// lifecycleL15 is TestFlightLifecycle's row L15: a stream still gated
// when Drain's DrainFor ends is cut and settles exit at the hold, with no
// byte after the cut.
func lifecycleL15(t *testing.T) {
	rs := newRelayServer(t)
	rs.fake.Push(vendortest.Script{Gate: 1, Release: make(chan struct{})})
	s := rs.startStream(rs.key, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	f := rs.onlyFlight()
	conn := rs.conns.conn(t, 0)
	drained := make(chan struct{})
	go func() { rs.s.Drain(t.Context()); close(drained) }()
	rs.clock.advanceTo(t, DrainFor)
	recv(t, drained, "Drain")
	mark := conn.written.Load() // Drain returns after the pump's cut has
	if !cutNow(f) || f.cutReason != "exit" {
		t.Fatalf("cut %v (%q), want exit", cutNow(f), f.cutReason)
	}
	s.wantStreamAborted(t)
	rs.quiesce()
	if got := conn.written.Load(); got != mark {
		t.Fatalf("%d bytes reached the client after the cut", got-mark)
	}
	wantAtHold(t, rs.settledOnly(), store.ReasonExit)
}

// lifecycleL10 is TestFlightLifecycle's row L10: a stream gated before
// headers whose client cancels.
func lifecycleL10(t *testing.T) {
	rs := newRelayServer(t)
	g := rs.mint(rs.key, `{"cap":"1","max_inflight":1}`)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: vendortest.BeforeHeaders, Release: rel})
	s1 := rs.startStream(g.Token, streamBody(true))
	recv(t, rs.fake.Gated(), "the gated request")
	f1 := rs.onlyFlight()
	s1.cancel()
	if r := recv(t, s1.resp, "the cancelled request"); r.err == nil {
		t.Fatalf("got %d, want the request cancelled", r.status)
	}
	mark := s1.c.read.Load()
	recv(t, f1.done, "the handler's finish")
	if f1.cutReason != "client" {
		t.Fatalf("cut reason %q, want client", f1.cutReason)
	}
	s2 := rs.startStream(g.Token, streamBody(true))
	s2.wantCleanEnd(t)
	if n := len(rs.fake.Requests()); n != 2 {
		t.Fatalf("the fake recorded %d requests, want 2", n)
	}
	if _, ok := rs.ledger.settlement(f1.id); ok {
		t.Fatal("the first request settled while its vendor was held")
	}
	close(rel)
	rs.quiesce()
	wantUsage75(t, rs.settledFor(f1))
	if got := s1.c.read.Load(); got != mark || got != 0 {
		t.Fatalf("the client read %d bytes (%d at its cancel), want none", got, mark)
	}
}

// lifecycleL11 is TestFlightLifecycle's row L11: a stream gated after
// chunk 2 whose client cancels; the account slot is held until the
// settlement commits.
func lifecycleL11(t *testing.T) {
	h := &hooks{}
	settled := make(chan struct{}, 4)
	h.afterSettle = func() { settled <- struct{}{} }
	rs := newRelayServer(t, relayHooks(h))
	g := rs.mint(rs.key, `{"cap":"1","max_inflight":1}`)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 2, Release: rel})
	s1 := rs.startStream(g.Token, streamBody(true))
	s1.next(t)
	s1.next(t)
	vendorID := recv(t, rs.fake.Gated(), "the gate after chunk 2")
	f1 := rs.onlyFlight()
	s1.cancel()
	mark := s1.c.read.Load()
	recv(t, f1.done, "the handler's finish")
	if f1.cutReason != "client" {
		t.Fatalf("cut reason %q, want client", f1.cutReason)
	}
	s2 := rs.startStream(g.Token, streamBody(true))
	s2.wantCleanEnd(t)
	recv(t, settled, "the second request's settlement")
	if n := len(rs.fake.Requests()); n != 2 {
		t.Fatalf("the fake recorded %d requests, want 2", n)
	}
	if _, ok := rs.ledger.settlement(f1.id); ok {
		t.Fatal("the first request settled while its vendor was held")
	}
	if n := rs.s.slots.count("acme"); n != 1 {
		t.Fatalf("%d account slots, want the first request's, held past its cut", n)
	}
	p := newPause(t)
	rs.ledger.pauseAt("Settle", p)
	close(rel)
	for id := ""; id != vendorID; {
		id = recv(t, rs.fake.Finished(), "the first vendor response finished")
	}
	p.reached(t)
	if n := rs.s.slots.count("acme"); n != 1 {
		t.Fatalf("%d account slots after the vendor finished, want 1 until the settlement commits", n)
	}
	p.let()
	recv(t, settled, "the first request's settlement")
	if n := rs.s.slots.count("acme"); n != 0 {
		t.Fatalf("%d account slots after the commit, want 0", n)
	}
	rs.quiesce()
	wantUsage75(t, rs.settledFor(f1))
	if got := s1.c.read.Load(); got != mark {
		t.Fatalf("the client read %d bytes after its cancel", got-mark)
	}
}

// lifecycleL12 is TestFlightLifecycle's row L12: a write blocked on a
// paused client with 300 ms of token life left, then the token expires.
func lifecycleL12(t *testing.T) {
	if writeTimeout <= 2*time.Second {
		t.Fatalf("writeTimeout %v: this row needs it above 2 s to tell the two deadlines apart", writeTimeout)
	}
	rs := newRelayServer(t)
	g := rs.mint(rs.key, `{"cap":"1","token_ttl":60}`)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Chunks: []string{"one", "two", "three"}, Gate: 1, Release: rel})
	s := rs.startStream(g.Token, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	f := rs.onlyFlight()
	conn := rs.conns.conn(t, 0)
	rs.clock.Advance(60*time.Second - 300*time.Millisecond)
	conn.stall()
	close(rel)
	recv(t, conn.blocked, "a write blocked on the paused client")
	mark := conn.written.Load()
	start := time.Now()
	rs.clock.Advance(300 * time.Millisecond) // the token expires; the timer's cut waits out the write
	took := time.Since(start)
	if !cutNow(f) || f.cutReason != "deadline" {
		t.Fatalf("cut %v (%q), want cut at the deadline", cutNow(f), f.cutReason)
	}
	if took > 2*time.Second {
		t.Fatalf("the blocked write and the cut took %v; want the token's 300 ms, not writeTimeout %v", took, writeTimeout)
	}
	conn.unstall()
	s.wantStreamAborted(t)
	rs.quiesce()
	if got := conn.written.Load(); got != mark {
		t.Fatalf("%d bytes reached the client after the token expired", got-mark)
	}
	wantUsage75(t, rs.settledOnly())
}

// lifecycleL13 is TestFlightLifecycle's row L13: a write blocked on a
// paused client, then DELETE (Review Focus 1).
func lifecycleL13(t *testing.T) {
	lowerWriteTimeout(t, 500*time.Millisecond)
	rs := newRelayServer(t)
	g := rs.mint(rs.key, `{"cap":"1"}`)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Chunks: []string{"one", "two", "three"}, Gate: 1, Release: rel})
	s := rs.startStream(g.Token, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	conn := rs.conns.conn(t, 0)
	conn.stall()
	close(rel)
	recv(t, conn.blocked, "a write blocked on the paused client")
	code, body := rs.revokeTimed(g.Grant, revokeBound())
	mark := conn.written.Load()
	var rv revokeResponse
	if err := json.Unmarshal(body, &rv); err != nil || code != http.StatusOK || rv.Cut != 1 {
		t.Fatalf("DELETE: %d %s, want 200 with cut 1", code, body)
	}
	conn.unstall()
	s.wantStreamAborted(t)
	rs.quiesce()
	if got := conn.written.Load(); got != mark {
		t.Fatalf("%d bytes reached the client after the 200", got-mark)
	}
	wantUsage75(t, rs.settledOnly())
}
