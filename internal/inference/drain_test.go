package inference

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/vendortest"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// The drain's invariants (Drain's doc comment), each pinned here:
//
//	D1  a selected or completed outcome is never replaced by an at-hold exit;
//	D2  every committed hold is in Drain's snapshot, or never dials;
//	D3  Drain waits for the admissions registered before it, as for pumps;
//	D4  the flush always gets its own budget, whatever ctx Drain is given;
//	D5  revocation keeps working while the server drains, and says so truly.

// trailVendor passes inner's answers through but withholds each body's
// end: once the vendor's last byte is read, the next read waits until
// release closes or the call's ctx ends. A vendor that sends [DONE] and
// keeps the connection open.
type trailVendor struct {
	inner   vendor.Vendor
	held    chan struct{} // one signal per body that reached its withheld end
	release chan struct{}
}

func (v *trailVendor) Caps() wire.Caps { return v.inner.Caps() }

func (v *trailVendor) Send(ctx context.Context, req vendor.Request) (*vendor.Response, error) {
	resp, err := v.inner.Send(ctx, req)
	if err != nil {
		return nil, err
	}
	resp.Body = &heldEOF{ReadCloser: resp.Body, ctx: ctx, v: v}
	return resp, nil
}

type heldEOF struct {
	io.ReadCloser
	ctx  context.Context
	v    *trailVendor
	once sync.Once
}

func (b *heldEOF) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if !errors.Is(err, io.EOF) {
		return n, err
	}
	if n > 0 {
		return n, nil // the end comes on the next read
	}
	b.once.Do(func() { b.v.held <- struct{}{} })
	select {
	case <-b.v.release:
		return 0, io.EOF
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	}
}

// stuckStream opens a stream whose vendor holds after its first event, so
// Drain has an upstream to wait for, and returns it with its flight.
func (rs *relayServer) stuckStream(bearer string, seen ...*flight) (*stream, *flight) {
	rs.t.Helper()
	rs.fake.Push(vendortest.Script{Gate: 1, Release: make(chan struct{})})
	s := rs.startStream(bearer, streamBody(true))
	s.next(rs.t)
	recv(rs.t, rs.fake.Gated(), "the stuck stream's gate")
	return s, rs.otherFlight(seen...)
}

// startDrain runs Drain(ctx) in the background; the channel closes when
// it returns.
func (rs *relayServer) startDrain(ctx context.Context) <-chan struct{} {
	drained := make(chan struct{})
	go func() { rs.s.Drain(ctx); close(drained) }()
	return drained
}

// D1 (Astra final 1): a stream whose usage and [DONE] arrived, but whose
// vendor keeps the connection open, has a completed outcome. A Drain that
// decides while the pump waits on the vendor's EOF keeps it: the usage is
// charged, never exit at the hold.
func TestDrainKeepsUsageBeforeVendorEOF(t *testing.T) {
	tv := &trailVendor{held: make(chan struct{}, 1), release: make(chan struct{})}
	rs := newRelayServer(t, relayConfig(func(c *Config) {
		tv.inner = c.Vendors["v"]
		c.Vendors["v"] = tv
	}))
	stuck, fs := rs.stuckStream(rs.key)

	a := rs.startStream(rs.key, streamBody(true))
	a.wantCleanEnd(t)
	recv(t, tv.held, "A's withheld EOF")

	drained := rs.startDrain(t.Context())
	rs.clock.advanceTo(t, DrainFor)
	recv(t, drained, "Drain")
	stuck.wantStreamAborted(t)
	rs.quiesce()

	var aID string
	for id := range rs.settlements() {
		if id != fs.id {
			aID = id
		}
	}
	wantUsage75(t, rs.settledFor(&flight{id: aID}))
	wantAtHold(t, rs.settledFor(fs), store.ReasonExit)
	if got := rs.available("acme"); got != startBalance-75-rs.settledFor(fs).Charge {
		t.Fatalf("available %d", got)
	}
}

// D2 and D3 (Astra final 3): a request registered before SIGTERM, paused
// before its hold or between the hold's commit and its pump's entry. If it
// moves on while Drain waits, Drain waits for it and it completes. If
// DrainFor passes first, Drain's decision closes s.pumps: the request
// never dials, answers 503 draining, and a hold that committed is released
// by its own admission as Drain's exit: exit_release, charge 0 (F25,
// Astra r1 P2-2; never vendor_refused, which blames the vendor).
func TestDrainAccountsForAdmissions(t *testing.T) {
	rows := []struct {
		name      string
		at        func(h *hooks) *func()
		committed bool // the hold commits before the pause
	}{
		{"before OpenHold", func(h *hooks) *func() { return &h.beforeOpenHold }, false},
		{"after the hold's commit, before s.pumps", func(h *hooks) *func() { return &h.afterOpenHold }, true},
	}
	for _, row := range rows {
		for _, expire := range []bool{false, true} {
			name := row.name + map[bool]string{false: ", released within DrainFor", true: ", past DrainFor"}[expire]
			t.Run(name, func(t *testing.T) {
				h := &hooks{}
				p := newPause(t)
				*row.at(h) = p.hook
				rs := newRelayServer(t, relayHooks(h))
				ch := rs.postAsync(rs.key, chatBody("fast", ""))
				p.reached(t)
				f := rs.onlyFlight()
				drained := rs.startDrain(t.Context())
				rs.clock.waitTimer(t, DrainFor) // Drain is waiting, the admission counted
				if !expire {
					p.let()
					wantOK(t, recv(t, ch, "the response"))
					recv(t, drained, "Drain")
					rs.quiesce()
					wantUsage75(t, rs.settledFor(f))
					return
				}
				rs.clock.Advance(DrainFor)
				recv(t, drained, "Drain")
				p.let()
				wantRefusal(t, recv(t, ch, "the response"), drainingErr())
				rs.quiesce()
				if n := len(rs.fake.Requests()); n != 0 {
					t.Fatalf("the fake recorded %d requests after Drain's decision", n)
				}
				if row.committed {
					wantSettled(t, rs.testServer, f.id, store.ReasonExitRelease, 0)
				} else if n := rs.ledger.count("OpenHold"); n != 0 {
					t.Fatalf("%d OpenHold calls after Drain's decision", n)
				}
				if got := rs.available("acme"); got != startBalance {
					t.Fatalf("available %d, want %d", got, startBalance)
				}
			})
		}
	}
}

// D4 (Astra final 6, Fable final I2): whatever ctx plan 3 passes, the
// flush gets its own budget. A queued usage (its first settle failed) and
// a stuck upstream: under a ctx already ended, one whose deadline leaves
// less than drainReserve, and plan 3's DrainBudget, the usage is charged
// and the stuck request settles exit, both committed by Drain itself.
func TestDrainCtxKeepsFlushBudget(t *testing.T) {
	rows := []struct {
		name  string
		ctx   func(t *testing.T) context.Context
		waits bool // Drain waits the whole DrainFor
	}{
		{"a ctx already ended", func(t *testing.T) context.Context {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			return ctx
		}, false},
		{"a deadline inside the reserve", func(t *testing.T) context.Context {
			ctx, cancel := context.WithTimeout(t.Context(), drainReserve/2)
			t.Cleanup(cancel)
			return ctx
		}, false},
		{"plan 3's DrainBudget", func(t *testing.T) context.Context {
			ctx, cancel := context.WithTimeout(t.Context(), DrainBudget)
			t.Cleanup(cancel)
			return ctx
		}, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rs := newRelayServer(t)
			rs.ledger.failTimes("Settle", 1, errBoom)
			wantOK(t, rs.post(rs.key, chatBody("fast", "")))
			calls := rs.ledger.settleCalls()
			if len(calls) != 1 || calls[0].Reason != store.ReasonUsage || !rs.queued(calls[0].RequestID) {
				t.Fatalf("Settle calls %+v, want one usage, queued", calls)
			}
			a := calls[0].RequestID
			stuck, fs := rs.stuckStream(rs.key)

			ctx := row.ctx(t)
			drained := rs.startDrain(ctx)
			if row.waits {
				rs.clock.advanceTo(t, DrainFor)
			}
			recv(t, drained, "Drain")
			if _, ok := ctx.Deadline(); ok && ctx.Err() != nil {
				t.Fatal("Drain returned after its ctx's deadline: the wait kept no reserve")
			}
			stuck.wantStreamAborted(t)
			rs.quiesce()
			wantUsage75(t, rs.settledFor(&flight{id: a}))
			wantAtHold(t, rs.settledFor(fs), store.ReasonExit)
		})
	}
}

// D5 (Fable final I1): DELETE works while the server drains. With a
// grant's stream still open and Drain waiting on it, DELETE answers 200
// and cuts the stream, GET reports the grant revoked, and renewal is
// refused as draining. The cut stream's usage still settles, and GET then
// shows settling 0 with the final spend.
func TestRevokeWhileDraining(t *testing.T) {
	rs := newRelayServer(t)
	g := rs.mint(rs.key, `{"cap":"1"}`)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
	s := rs.startStream(g.Token, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	f := rs.onlyFlight()
	drained := rs.startDrain(t.Context())
	rs.clock.waitTimer(t, DrainFor)

	wantError(t, rs.renewW(rs.key, g.Grant, ""), drainingErr())
	w := rs.doBody(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, rs.key, "")
	var rv revokeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &rv); err != nil || w.Code != http.StatusOK || rv.Cut != 1 || rv.Settling != 1 {
		t.Fatalf("DELETE while draining: %d %s, want 200 with cut 1, settling 1", w.Code, w.Body)
	}
	s.wantStreamAborted(t)
	if v := rs.grantView(rs.key, g.Grant); v["state"] != "revoked" {
		t.Fatalf("GET while draining: state %v, want revoked", v["state"])
	}
	close(rel)
	recv(t, drained, "Drain")
	rs.quiesce()
	wantUsage75(t, rs.settledFor(f))
	if v := rs.grantView(rs.key, g.Grant); v["settling"] != float64(0) || v["spent"] != "0.000075" || v["held"] != "0.000000" {
		t.Fatalf("GET after the drain: %v, want settling 0, spent 0.000075, held 0", v)
	}
}

// D5, the recovery edge: a Drain that lands while recovery runs leaves
// draining, and a DELETE then revokes through the store. Recovery's later
// loadGates must not bring the revoked grant back as an open gate: GET
// says revoked and the old token is refused.
func TestRevokeWhileDrainingMidRecovery(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1"}`)
	killServer(t, ts)
	ts2 := newTestServer(t, restartOf(ts), withoutRecover())
	ts2.ledger.after("LiveGrants", func() {
		ts2.s.Drain(t.Context())
		if w := ts2.doBody(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key, ""); w.Code != http.StatusOK {
			t.Errorf("DELETE while draining mid-recovery: %d %s, want 200", w.Code, w.Body)
		}
	})
	if err := ts2.s.Recover(t.Context()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if s := ts2.s.state(); s != draining {
		t.Fatalf("state %v, want draining", s)
	}
	if v := ts2.grantView(key, g.Grant); v["state"] != "revoked" {
		t.Fatalf("GET: state %v, want revoked", v["state"])
	}
	if ts2.s.gateFor(g.Grant) != nil {
		t.Fatal("recovery loaded a gate for a grant revoked while draining")
	}
}

// D1, the other side: once Drain has given an upstream exit, its pump's
// own ending loses and sends the client nothing. A vendor refusal that
// arrives on the call Drain cancelled leaves the client cut, matching
// Drain's exit. Before the first byte that exit releases the hold (F25,
// Paul 2026-12-08): exit_release, charge 0.
func TestDrainExitWinsOverLateReply(t *testing.T) {
	lv := &lateRefusal{entered: make(chan struct{}, 1)}
	rs := newRelayServer(t, relayConfig(func(c *Config) { c.Vendors["late"] = lv }))
	late := fastAlias()
	late.Name, late.Vendor = "late", "late"
	rs.auth.SetAlias(late, fastVendor, map[string]Price{"eur": fastSell}, "vp1")
	ch := rs.postAsync(rs.key, chatBody("late", ""))
	recv(t, lv.entered, "the vendor call")
	f := rs.onlyFlight()
	drained := rs.startDrain(t.Context())
	rs.clock.advanceTo(t, DrainFor)
	recv(t, drained, "Drain")
	wantAborted(t, recv(t, ch, "the response"))
	rs.quiesce()
	wantSettled(t, rs.testServer, f.id, store.ReasonExitRelease, 0)
	if got := rs.available("acme"); got != startBalance {
		t.Fatalf("available %d, want %d", got, startBalance)
	}
}

// F25 (Paul 2026-12-08, §8.5): the gateway's own drain ends a request
// before its first byte charges nothing. A stream and a non-streaming
// request (on a grant) both held by the vendor before any header, and a
// stream past its first byte, all open when DrainFor ends: each is cut
// with exit. The two before the first byte settle exit_release at 0, the
// hold released in full; the one past it charges at the hold. The
// balance is back to the start less that one hold, the grant's spent and
// held are 0, and quiesce checks every slot and hold is freed.
func TestDrainBeforeFirstByteReleases(t *testing.T) {
	rs := newRelayServer(t)
	g := rs.mint(rs.key, `{"cap":"1"}`)
	stuck, fPast := rs.stuckStream(rs.key)

	rs.fake.Push(vendortest.Script{Gate: vendortest.BeforeHeaders, Release: make(chan struct{})})
	s := rs.startStream(rs.key, streamBody(true))
	recv(t, rs.fake.Gated(), "the stream's gate before its headers")
	fStream := rs.otherFlight(fPast)

	rs.fake.Push(vendortest.Script{NonStream: true, Gate: vendortest.BeforeHeaders, Release: make(chan struct{})})
	ch := rs.postAsync(g.Token, chatBody("fast", ""))
	recv(t, rs.fake.Gated(), "the body's gate before its headers")
	fBody := rs.otherFlight(fPast, fStream)

	drained := rs.startDrain(t.Context())
	rs.clock.advanceTo(t, DrainFor)
	recv(t, drained, "Drain")
	stuck.wantStreamAborted(t)
	if r := recv(t, s.resp, "the gated stream's response"); r.err == nil {
		t.Fatalf("the gated stream got %d, want the connection aborted", r.status)
	}
	wantAborted(t, recv(t, ch, "the gated body's response"))
	rs.quiesce()

	for _, f := range []*flight{fPast, fStream, fBody} {
		if f.cutReason != "exit" {
			t.Fatalf("cut reason %q, want exit", f.cutReason)
		}
	}
	wantAtHold(t, rs.settledFor(fPast), store.ReasonExit)
	wantSettled(t, rs.testServer, fStream.id, store.ReasonExitRelease, 0)
	wantSettled(t, rs.testServer, fBody.id, store.ReasonExitRelease, 0)
	for _, f := range []*flight{fStream, fBody} {
		if st := rs.settledFor(f); st.Hold == 0 || st.VendorCostUSD != 0 || st.Usage != (store.Usage{}) || !st.FirstByteAt.IsZero() {
			t.Fatalf("released settlement %+v, want the hold recorded, no tokens, no vendor cost, no first byte", st)
		}
	}
	if got, want := rs.available("acme"), startBalance-rs.settledFor(fPast).Charge; got != want {
		t.Fatalf("available %d, want %d: the start less the one hold past its first byte", got, want)
	}
	if v := rs.grantView(rs.key, g.Grant); v["spent"] != "0.000000" || v["held"] != "0.000000" || v["settling"] != float64(0) {
		t.Fatalf("grant after the drain: %v, want spent 0, held 0, settling 0", v)
	}
}
