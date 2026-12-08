package inference

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/vendortest"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// ---- helpers ----

// directAmount is a directHold's amount.
const directAmount Micro = 1000

// directHold opens a hold for id on acme/shop straight in the store,
// expiring ttl from now, its first byte marked if firstByte: a request no
// handler, pump or queue of this process owns (an ambiguous OpenHold
// commit, or one a dropped process left).
func (ts *testServer) directHold(id string, firstByte bool, ttl time.Duration) {
	ts.t.Helper()
	ctx, now := ts.t.Context(), ts.clock.Now()
	err := ts.st.OpenHold(ctx, store.Hold{
		RequestID: id, Account: "acme", App: "shop", Alias: "fast", Vendor: "v", VendorModel: "vendor-model-1",
		Currency: "eur", Amount: directAmount, EstInputTokens: 10, MaxOutputTokens: 10, Price: fastSnapshot(),
		OpenedAt: now, ExpiresAt: now.Add(ttl),
	})
	if err != nil {
		ts.t.Fatalf("OpenHold %s: %v", id, err)
	}
	if firstByte {
		if err := ts.st.MarkFirstByte(ctx, id, now); err != nil {
			ts.t.Fatalf("MarkFirstByte %s: %v", id, err)
		}
	}
}

// settleCount is how many times Settle was called for id.
func settleCount(l *faultLedger, id string) int {
	n := 0
	for _, o := range l.settleCalls() {
		if o.RequestID == id {
			n++
		}
	}
	return n
}

// wantSettled fails unless id settled reason, charging charge, after
// exactly one Settle call.
func wantSettled(t *testing.T, ts *testServer, id, reason string, charge Micro) {
	t.Helper()
	st, ok := ts.ledger.settlement(id)
	if !ok || st.Reason != reason || st.Charge != charge {
		t.Fatalf("%s settled %v: %s charge %d, want %s charge %d", id, ok, st.Reason, st.Charge, reason, charge)
	}
	if n := settleCount(ts.ledger, id); n != 1 {
		t.Fatalf("%s: %d Settle calls, want exactly 1", id, n)
	}
}

// noSettleWith fails if Settle was ever called with one of reasons.
func noSettleWith(t *testing.T, l *faultLedger, reasons ...string) {
	t.Helper()
	for _, o := range l.settleCalls() {
		for _, r := range reasons {
			if o.Reason == r {
				t.Fatalf("Settle called with %s for %s", r, o.RequestID)
			}
		}
	}
}

// settleSignal reports every outcome Settle is called with, after the
// call.
func settleSignal(l *faultLedger) <-chan store.Outcome {
	ch := make(chan store.Outcome, 64)
	l.mu.Lock()
	l.onSettle = func(o store.Outcome, _ error) { ch <- o }
	l.mu.Unlock()
	return ch
}

// settleResult is one Settle call's outcome and result.
type settleResult struct {
	o   store.Outcome
	err error
}

// settleResults reports every Settle call with its result, after it.
func settleResults(l *faultLedger) <-chan settleResult {
	ch := make(chan settleResult, 64)
	l.mu.Lock()
	l.onSettle = func(o store.Outcome, err error) { ch <- settleResult{o, err} }
	l.mu.Unlock()
	return ch
}

// newHoldID is the one open hold not in before.
func (ts *testServer) newHoldID(before []store.OpenHoldRow) store.OpenHoldRow {
	ts.t.Helper()
	seen := map[string]bool{}
	for _, h := range before {
		seen[h.RequestID] = true
	}
	var out []store.OpenHoldRow
	for _, h := range ts.openHolds() {
		if !seen[h.RequestID] {
			out = append(out, h)
		}
	}
	if len(out) != 1 {
		ts.t.Fatalf("%d new holds, want 1", len(out))
	}
	return out[0]
}

// notReady is the readiness 503 the server answers while starting or
// recovering.
func notReadyErr() wire.Error { return refusal(wire.MsgNotReady, retryNotReady) }

// drainingErr is the 503 a draining server answers.
func drainingErr() wire.Error { return refusal(wire.MsgNotReady, retryDraining) }

// ---- recovery ----

// A restart charges every open hold that reached its first byte at the
// hold, reason restart: a stream mid-flight when the server died, and a
// hold no request of this process owned.
func TestRecoverChargesFirstByteHolds(t *testing.T) {
	rs := newRelayServer(t)
	rs.fake.Push(vendortest.Script{Gate: 1, Release: make(chan struct{})})
	s := rs.startStream(rs.key, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	streamID := rs.onlyFlight().id
	rs.directHold("orphan", true, DefaultHoldTTL)

	nrs := rs.restart()
	if hs := nrs.openHolds(); len(hs) != 0 {
		t.Fatalf("holds after Recover: %+v", hs)
	}
	st := nrs.settledFor(&flight{id: streamID})
	wantAtHold(t, st, store.ReasonRestart)
	if want := holdOf(len(streamBody(true)), 1000); st.Hold != want {
		t.Fatalf("the stream's hold %d, want %d", st.Hold, want)
	}
	if n := settleCount(nrs.ledger, streamID); n != 1 {
		t.Fatalf("%d Settle calls for the stream, want 1", n)
	}
	wantSettled(t, nrs.testServer, "orphan", store.ReasonRestart, directAmount)
	if got, want := nrs.available("acme"), startBalance-st.Hold-directAmount; got != want {
		t.Fatalf("available %d, want %d", got, want)
	}
	nrs.quiesce()
}

// A restart releases every open hold that never reached its first byte,
// reason restart_release: one paused before its dial, and one no request
// owned.
func TestRecoverReleasesOthers(t *testing.T) {
	h := &hooks{}
	p := newPause(t)
	h.beforeSend = p.hook
	rs := newRelayServer(t, relayHooks(h))
	ch := rs.postAsync(rs.key, chatBody("fast", ""))
	p.reached(t)
	pausedID := rs.onlyFlight().id
	rs.directHold("orphan", false, DefaultHoldTTL)

	nrs := rs.restart()
	p.let() // the dropped server's pump dials nothing and settles nothing
	recv(t, ch, "the dropped server's response")
	wantSettled(t, nrs.testServer, pausedID, store.ReasonRestartRelease, 0)
	wantSettled(t, nrs.testServer, "orphan", store.ReasonRestartRelease, 0)
	if got := nrs.available("acme"); got != startBalance {
		t.Fatalf("available %d, want %d", got, startBalance)
	}
	if n := len(rs.fake.Requests()); n != 0 {
		t.Fatalf("the fake recorded %d requests", n)
	}
	nrs.quiesce()
}

// Review Focus 4: a settlement that fails is queued; the server is dropped
// without Drain; the next server recovers that hold at the hold (restart),
// exactly once, and a third finds nothing to do.
func TestRestartWithQueuedSettlement(t *testing.T) {
	rs := newRelayServer(t)
	rs.ledger.fail("Settle", errBoom)
	wantOK(t, rs.post(rs.key, chatBody("fast", "")))
	calls := rs.ledger.settleCalls()
	if len(calls) != 1 || calls[0].Reason != store.ReasonUsage {
		t.Fatalf("Settle calls %+v, want one usage", calls)
	}
	id := calls[0].RequestID
	if !rs.queued(id) {
		t.Fatal("the failed settlement is not queued")
	}

	nrs := rs.restart()
	want := holdOf(len(chatBody("fast", "")), 1000)
	wantSettled(t, nrs.testServer, id, store.ReasonRestart, want)
	if got := nrs.available("acme"); got != startBalance-want {
		t.Fatalf("available %d, want %d", got, startBalance-want)
	}
	nrs.quiesce()

	third := nrs.restart()
	if n := len(third.ledger.settleCalls()); n != 0 || len(third.openHolds()) != 0 {
		t.Fatalf("a second restart: %d Settle calls, holds %+v", n, third.openHolds())
	}
	if got := third.available("acme"); got != startBalance-want {
		t.Fatalf("available after a second restart %d, want %d", got, startBalance-want)
	}
}

// Live tokens work after a restart, and grants revoked or past their
// deadline before it stay refused (F7's "revoked across restart" row).
// Recovery's gates load before ready: a request while LiveGrants runs is
// 503, never a 401 for a missing gate.
func TestRecoverLoadsGates(t *testing.T) {
	rs := newRelayServer(t)
	live := rs.mint(rs.key, `{"cap":"1"}`)
	revoked := rs.mint(rs.key, `{"cap":"1"}`)
	short := rs.mint(rs.key, `{"cap":"1","expires_in":60}`)
	if w := rs.do(http.MethodDelete, "/carlos/v1/grants/"+revoked.Grant, rs.key); w.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", w.Code, w.Body)
	}
	rs.clock.Advance(61 * time.Second)

	nrs := rs.restart(relayBuild(withoutRecover()))
	p := newPause(t)
	nrs.ledger.pauseAt("LiveGrants", p)
	done := make(chan error, 1)
	go func() { done <- nrs.s.Recover(t.Context()) }()
	p.reached(t)
	wantError(t, nrs.authStatus(live.Token), notReadyErr())
	p.let()
	if err := recv(t, done, "Recover"); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	if w := nrs.authStatus(live.Token); w.Code != http.StatusOK {
		t.Fatalf("the live grant's token after a restart: %d %s", w.Code, w.Body)
	}
	wantOK(t, nrs.post(live.Token, chatBody("fast", "")))
	wantUsage75(t, nrs.settledOnly())
	for _, g := range []minted{revoked, short} {
		wantError(t, nrs.authStatus(g.Token), wire.MsgKeyInvalid.Err(""))
		wantRefusal(t, nrs.post(g.Token, chatBody("fast", "")), wire.MsgKeyInvalid.Err(""))
		if nrs.s.gateFor(g.Grant) != nil {
			t.Fatalf("grant %s, revoked or past its deadline, has a gate", g.Grant)
		}
	}
	if st := nrs.grantView(rs.key, revoked.Grant)["state"]; st != "revoked" {
		t.Fatalf("the revoked grant reads %v after a restart", st)
	}
	nrs.s.curMu.Lock()
	cur := nrs.s.currency["acme"]
	nrs.s.curMu.Unlock()
	if cur != "eur" {
		t.Fatalf("currency cache %q after recovery, want eur warmed", cur)
	}
	nrs.quiesce()
}

// While the store awaits restore confirm, Recover and the sweeper's ticks
// write nothing and the server answers 503; after store.ConfirmRestore the
// next tick recovers and the server serves.
func TestRecoverWaitsForRestoreConfirm(t *testing.T) {
	rs := newRelayServer(t)
	rs.directHold("h0", true, DefaultHoldTTL)
	rs.directHold("h1", false, DefaultHoldTTL)
	if err := rs.st.SetRestorePending(t.Context()); err != nil {
		t.Fatal(err)
	}
	h := &hooks{}
	ticked := make(chan struct{}, 4)
	h.afterTick = func() { ticked <- struct{}{} }
	nrs := rs.restart(relayHooks(h), relayBuild(withoutRecover()))
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	if err := nrs.s.Recover(ctx); err != nil {
		t.Fatalf("Recover on a pending store: %v", err)
	}
	unchanged := func(when string) {
		t.Helper()
		if s := nrs.s.state(); s != starting || !nrs.s.RestorePending() {
			t.Fatalf("%s: state %v pending %v", when, s, nrs.s.RestorePending())
		}
		if hs := nrs.openHolds(); len(hs) != 2 || !hs[0].FirstByte || hs[1].FirstByte {
			t.Fatalf("%s: holds %+v", when, hs)
		}
		if got := nrs.available("acme"); got != startBalance-2*directAmount {
			t.Fatalf("%s: available %d", when, got)
		}
		if n := nrs.ledger.count("Settle") + nrs.ledger.count("OpenHolds"); n != 0 {
			t.Fatalf("%s: %d Settle and OpenHolds calls", when, n)
		}
		wantRefusal(t, nrs.post(nrs.key, chatBody("fast", "")), notReadyErr())
	}
	unchanged("after Recover")
	swept := make(chan struct{})
	go func() { nrs.s.RunSweeper(ctx); close(swept) }()
	for i := range 2 {
		nrs.clock.advanceTo(t, sweepEvery)
		recv(t, ticked, "a tick")
		unchanged(fmt.Sprintf("after tick %d", i+1))
	}
	if err := nrs.st.ConfirmRestore(t.Context()); err != nil {
		t.Fatal(err)
	}
	nrs.clock.advanceTo(t, sweepEvery)
	recv(t, ticked, "the tick after confirm")
	if s := nrs.s.state(); s != ready || nrs.s.RestorePending() {
		t.Fatalf("after the confirm's tick: state %v pending %v", s, nrs.s.RestorePending())
	}
	wantSettled(t, nrs.testServer, "h0", store.ReasonRestart, directAmount)
	wantSettled(t, nrs.testServer, "h1", store.ReasonRestartRelease, 0)
	wantOK(t, nrs.post(nrs.key, chatBody("fast", "")))
	stop()
	recv(t, swept, "RunSweeper's return")
	nrs.quiesce()
}

// ConfirmRestore recovers at once: no restart and no sweeper tick. The
// in-memory flag (F8) is the last read's, true when that read failed, and
// reading it does no I/O.
func TestServerConfirmRestoreServesAtOnce(t *testing.T) {
	t.Run("confirm", func(t *testing.T) {
		rs := newRelayServer(t)
		rs.directHold("h0", true, DefaultHoldTTL)
		if err := rs.st.SetRestorePending(t.Context()); err != nil {
			t.Fatal(err)
		}
		nrs := rs.restart(relayBuild(withoutRecover()))
		if err := nrs.s.Recover(t.Context()); err != nil {
			t.Fatal(err)
		}
		nrs.ledger.reset()
		if !nrs.s.RestorePending() || nrs.ledger.total() != 0 {
			t.Fatalf("RestorePending %v with %d store calls, want true and none", nrs.s.RestorePending(), nrs.ledger.total())
		}
		wantRefusal(t, nrs.post(nrs.key, chatBody("fast", "")), notReadyErr())
		if err := nrs.s.ConfirmRestore(t.Context()); err != nil {
			t.Fatalf("ConfirmRestore: %v", err)
		}
		if nrs.s.RestorePending() || nrs.s.state() != ready {
			t.Fatalf("after ConfirmRestore: pending %v state %v", nrs.s.RestorePending(), nrs.s.state())
		}
		wantSettled(t, nrs.testServer, "h0", store.ReasonRestart, directAmount)
		wantOK(t, nrs.post(nrs.key, chatBody("fast", "")))
		if pending, err := nrs.st.RestorePending(t.Context()); err != nil || pending {
			t.Fatalf("the store's flag after ConfirmRestore: %v %v", pending, err)
		}
		nrs.quiesce()
	})
	t.Run("read failed", func(t *testing.T) {
		ts := newTestServer(t, withoutRecover())
		if ts.s.RestorePending() {
			t.Fatal("RestorePending before any attempt")
		}
		ts.ledger.fail("RestorePending", errBoom)
		if err := ts.s.Recover(t.Context()); !errors.Is(err, errBoom) {
			t.Fatalf("Recover: %v", err)
		}
		if !ts.s.RestorePending() || ts.s.state() != starting {
			t.Fatalf("an unreadable flag: pending %v state %v, want true and starting", ts.s.RestorePending(), ts.s.state())
		}
		ts.ledger.fail("RestorePending", nil)
		if err := ts.s.Recover(t.Context()); err != nil || ts.s.RestorePending() || ts.s.state() != ready {
			t.Fatalf("the next attempt: %v pending %v state %v", err, ts.s.RestorePending(), ts.s.state())
		}
	})
}

// ---- the sweeper ----

// The sweeper charges an expired hold past its first byte at the hold,
// reason sweep, and leaves an unexpired one.
func TestSweeperChargesExpiredFirstByte(t *testing.T) {
	rs := newRelayServer(t)
	rs.directHold("old", true, time.Minute)
	rs.directHold("young", true, time.Hour)
	rs.clock.Advance(time.Minute)
	rs.s.sweepTick(t.Context())
	if n := settleCount(rs.ledger, "old"); n != 0 {
		t.Fatal("a hold at exactly its expiry was swept")
	}
	rs.clock.Advance(time.Nanosecond)
	rs.s.sweepTick(t.Context())
	wantSettled(t, rs.testServer, "old", store.ReasonSweep, directAmount)
	if hs := rs.openHolds(); len(hs) != 1 || hs[0].RequestID != "young" {
		t.Fatalf("holds %+v, want young alone", hs)
	}
	if got := rs.available("acme"); got != startBalance-2*directAmount {
		t.Fatalf("available %d", got)
	}
}

// The sweeper releases an expired hold before its first byte, reason
// sweep_release, charge 0.
func TestSweeperReleasesExpiredBeforeFirstByte(t *testing.T) {
	rs := newRelayServer(t)
	rs.directHold("old", false, time.Minute)
	rs.clock.Advance(time.Minute + time.Nanosecond)
	rs.s.sweepTick(t.Context())
	wantSettled(t, rs.testServer, "old", store.ReasonSweepRelease, 0)
	if got := rs.available("acme"); got != startBalance {
		t.Fatalf("available %d, want %d", got, startBalance)
	}
	rs.quiesce()
}

// The sweeper leaves alone, past their TTL, a live handler (a stream
// relaying), a draining pump (its client gone, the vendor still read) and
// a queued settlement (§8.6, fable R7-C): none is settled sweep, and each
// settles its own outcome later.
func TestSweeperSkipsLive(t *testing.T) {
	rs := newRelayServer(t, relayConfig(func(c *Config) { c.HoldTTL = time.Millisecond }))
	relA, relB := make(chan struct{}), make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 1, Release: relA})
	a := rs.startStream(rs.key, streamBody(true))
	a.next(t)
	recv(t, rs.fake.Gated(), "A's gate")
	fa := rs.onlyFlight()
	rs.fake.Push(vendortest.Script{Gate: 1, Release: relB})
	b := rs.startStream(rs.key, streamBody(true))
	b.next(t)
	recv(t, rs.fake.Gated(), "B's gate")
	fb := rs.otherFlight(fa)
	b.cancel()
	recv(t, fb.done, "B's handler")

	rs.directHold("c", false, time.Millisecond)
	rs.ledger.fail("Settle", errBoom)
	cOut := store.Outcome{RequestID: "c", Reason: store.ReasonUsage, Usage: &store.Usage{Input: 1, Output: 1}, At: rs.clock.Now()}
	rs.s.settle(t.Context(), cOut)
	if !rs.queued("c") {
		t.Fatal("c is not queued")
	}
	rs.clock.Advance(2 * time.Millisecond) // every hold past its TTL; no timer due
	if hs := rs.openHolds(); len(hs) != 3 {
		t.Fatalf("holds %+v, want 3", hs)
	}
	rs.s.sweepTick(t.Context())
	noSettleWith(t, rs.ledger, store.ReasonSweep, store.ReasonSweepRelease)
	if hs := rs.openHolds(); len(hs) != 3 || !rs.queued("c") {
		t.Fatalf("after the tick: holds %+v, c queued %v", hs, rs.queued("c"))
	}

	rs.ledger.fail("Settle", nil)
	close(relA)
	close(relB)
	a.wantCleanEnd(t)
	rs.clock.advanceTo(t, 2*time.Second) // c's retry: the tick's own retry of it failed, doubling the wait
	rs.quiesce()
	wantUsage75(t, rs.settledFor(fa))
	wantUsage75(t, rs.settledFor(fb))
	if st, ok := rs.ledger.settlement("c"); !ok || st.Reason != store.ReasonUsage {
		t.Fatalf("c settled %v %s, want its queued usage", ok, st.Reason)
	}
	noSettleWith(t, rs.ledger, store.ReasonSweep, store.ReasonSweepRelease)
}

// The sweeper never drops a hold without a settlement row (§8.6): a sweep
// that fails to commit is queued, its hold still open, and the retry
// commits the same sweep.
func TestSweeperNeverDropsRow(t *testing.T) {
	rs := newRelayServer(t)
	rs.directHold("x", true, time.Minute)
	rs.clock.Advance(2 * time.Minute)
	rs.ledger.failTimes("Settle", 2, errBoom) // the sweep, and the tick's own retry of the queue
	rs.s.sweepTick(t.Context())
	if hs := rs.openHolds(); len(hs) != 1 || !rs.queued("x") {
		t.Fatalf("after a failed sweep: holds %+v, queued %v", hs, rs.queued("x"))
	}
	if held, settled, err := rs.st.RequestState(t.Context(), "x"); err != nil || !held || settled {
		t.Fatalf("x held %v settled %v (%v), want held and unsettled", held, settled, err)
	}
	if got := rs.available("acme"); got != startBalance-directAmount {
		t.Fatalf("available %d: the hold must stay counted", got)
	}
	rs.clock.advanceTo(t, 2*time.Second) // the backoff doubled at the tick's failed retry
	rs.s.bg.Wait()
	if st, ok := rs.ledger.settlement("x"); !ok || st.Reason != store.ReasonSweep || st.Charge != directAmount {
		t.Fatalf("x settled %v %s %d, want sweep at the hold", ok, st.Reason, st.Charge)
	}
	if n := settleCount(rs.ledger, "x"); n != 3 {
		t.Fatalf("%d Settle calls, want the two failures and the retry", n)
	}
	rs.quiesce()
}

// The sweeper closes and evicts a gate past its grant's deadline, cutting
// its flights, and drops token rows past their grace, in memory and in the
// store.
func TestSweeperClosesExpiredGrants(t *testing.T) {
	ts, key := newGrantServer(t)
	ending := ts.mint(key, `{"cap":"1","expires_in":60}`)
	lasting := ts.mint(key, `{"cap":"1","expires_in":7200,"token_ttl":60}`)
	f := ts.mustFlight(ending.Token, "fast")
	ts.clock.Advance(tokenGrace + 2*time.Minute)
	wantError(t, ts.authStatus(lasting.Token), wire.MsgTokenExpired.Err(""))
	if cutNow(f) {
		t.Fatal("the flight was cut before the tick")
	}

	ts.s.sweepTick(t.Context())
	if !cutNow(f) || f.cutReason != "expired" {
		t.Fatalf("the expired grant's flight: cut %v (%q)", cutNow(f), f.cutReason)
	}
	ts.s.finish(f)
	if ts.s.gateFor(ending.Grant) != nil {
		t.Fatal("the expired grant's gate is still held")
	}
	if g := ts.s.gateFor(lasting.Grant); g == nil {
		t.Fatal("the open grant's gate was evicted")
	} else {
		g.mu.Lock()
		n := len(g.tokens)
		g.mu.Unlock()
		if n != 0 {
			t.Fatalf("the open grant keeps %d token rows past their grace", n)
		}
	}
	wantError(t, ts.authStatus(lasting.Token), wire.MsgKeyInvalid.Err(""))
	gs, err := ts.st.LiveGrants(t.Context(), ts.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(gs) != 1 || gs[0].Grant.ID != lasting.Grant || len(gs[0].Tokens) != 0 {
		t.Fatalf("live grants %+v, want lasting with no token rows", gs)
	}
	if st := ts.grantView(key, ending.Grant)["state"]; st != "expired" {
		t.Fatalf("the expired grant reads %v", st)
	}
}

// ---- one recovery path against live traffic (round 2, P1) ----

// recoveryRace is one server for TestRecoveryOnceAgainstLiveTraffic: H0,
// a hold with its first byte, and the restore flag set; Recover nil.
type recoveryRace struct {
	rs    *relayServer
	h     *hooks
	steps atomic.Int32
}

func newRecoveryRace(t *testing.T) *recoveryRace {
	old := newRelayServer(t)
	old.directHold("h0", true, DefaultHoldTTL)
	if err := old.st.SetRestorePending(t.Context()); err != nil {
		t.Fatal(err)
	}
	rr := &recoveryRace{h: &hooks{}}
	rr.rs = old.restart(relayHooks(rr.h), relayBuild(withoutRecover()))
	if err := rr.rs.s.Recover(t.Context()); err != nil || rr.rs.s.state() != starting {
		t.Fatalf("Recover on a pending store: %v, state %v", err, rr.rs.s.state())
	}
	return rr
}

// tick runs one sweeper tick in its own goroutine.
func (rr *recoveryRace) tick(t *testing.T) <-chan struct{} {
	done := make(chan struct{})
	go func() { rr.rs.s.sweepTick(t.Context()); close(done) }()
	return done
}

// admitR is step (c): R admitted once ready, its stream gated after chunk
// 1. It returns R's stream, flight and gate.
func (rr *recoveryRace) admitR(t *testing.T) (*stream, *flight, chan struct{}) {
	t.Helper()
	rel := make(chan struct{})
	rr.rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
	s := rr.rs.startStream(rr.rs.key, streamBody(true))
	s.next(t)
	recv(t, rr.rs.fake.Gated(), "R's gate")
	return s, rr.rs.onlyFlight(), rel
}

// finishR is steps (d) and (e)'s checks once both passes have returned:
// the steps ran once, R's hold is open with no settlement, then R settles
// usage on the vendor's figures, its account slot given only then, and
// H0 has one settlement.
func (rr *recoveryRace) finishR(t *testing.T, s *stream, f *flight, rel chan struct{}) {
	t.Helper()
	rs := rr.rs
	if n := rr.steps.Load(); n != 1 {
		t.Fatalf("recovery's steps ran %d times, want once", n)
	}
	if hs := rs.openHolds(); len(hs) != 1 || hs[0].RequestID != f.id {
		t.Fatalf("holds %+v, want R's alone", hs)
	}
	if n := settleCount(rs.ledger, f.id); n != 0 {
		t.Fatalf("R had %d Settle calls while live", n)
	}
	if n := rs.s.slots.count("acme"); n != 1 {
		t.Fatalf("%d account slots while R streams, want 1", n)
	}
	close(rel)
	s.wantCleanEnd(t)
	rs.quiesce()
	wantUsage75(t, rs.settledFor(f))
	if n := rs.s.slots.count("acme"); n != 0 {
		t.Fatalf("%d account slots after R settled", n)
	}
	wantSettled(t, rs.testServer, "h0", store.ReasonRestart, directAmount)
}

// TestRecoveryOnceAgainstLiveTraffic: recovery's steps run once, before
// any admission, whichever of ConfirmRestore (A) and a sweeper tick (B)
// gets there first; the other's pass finds the server ready and does
// nothing, so a live request's hold is never settled restart.
func TestRecoveryOnceAgainstLiveTraffic(t *testing.T) {
	t.Run("the tick recovers while ConfirmRestore waits", func(t *testing.T) {
		rr := newRecoveryRace(t)
		rs := rr.rs
		pA, pB := newPause(t), newPause(t)
		rr.h.afterConfirmCommit = pA.hook
		rr.h.duringRecover = func() {
			if rr.steps.Add(1) == 1 {
				pB.hook()
			}
		}
		aDone := make(chan error, 1)
		go func() { aDone <- rs.s.ConfirmRestore(t.Context()) }()
		pA.reached(t) // (a)
		bDone := rr.tick(t)
		pB.reached(t) // (b)
		wantRefusal(t, rs.post(rs.key, chatBody("fast", "")), notReadyErr())
		if n := len(rs.fake.Requests()); n != 0 {
			t.Fatalf("R0 reached the fake: %d requests", n)
		}
		pB.let()
		recv(t, bDone, "B's tick")
		wantSettled(t, rs.testServer, "h0", store.ReasonRestart, directAmount)
		s, f, rel := rr.admitR(t) // (c)
		pA.let()                  // (d)
		if err := recv(t, aDone, "ConfirmRestore"); err != nil {
			t.Fatalf("ConfirmRestore: %v", err)
		}
		rr.finishR(t, s, f, rel) // (e)
	})
	t.Run("ConfirmRestore recovers while the tick waits for the lock", func(t *testing.T) {
		rr := newRecoveryRace(t)
		rs := rr.rs
		pB := newPause(t)
		var callers atomic.Int32
		rr.h.beforeRecoverLock = func() { // B, the first caller, alone pauses
			if callers.Add(1) == 1 {
				pB.hook()
			}
		}
		rr.h.duringRecover = func() { rr.steps.Add(1) }
		bDone := rr.tick(t)
		pB.reached(t) // B has seen starting
		if err := rs.s.ConfirmRestore(t.Context()); err != nil {
			t.Fatalf("ConfirmRestore: %v", err)
		}
		wantSettled(t, rs.testServer, "h0", store.ReasonRestart, directAmount)
		s, f, rel := rr.admitR(t)
		pB.let()
		recv(t, bDone, "B's tick")
		rr.finishR(t, s, f, rel)
	})
}

// ---- contexts bound recovery and drain (round 2, P2) ----

// Settle blocks until its ctx is done: Recover's deadline and Drain's
// cancelled ctx each bound their settles, and what they could not settle
// is the next start's.
func TestSettleBoundByDrainAndRecover(t *testing.T) {
	t.Run("Recover", func(t *testing.T) {
		old := newRelayServer(t)
		old.directHold("h0", true, DefaultHoldTTL)
		rs := old.restart(relayBuild(withoutRecover()))
		rs.ledger.mu.Lock()
		rs.ledger.blockSettle = true
		rs.ledger.mu.Unlock()
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := rs.s.Recover(ctx)
		if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || took > 2*time.Second {
			t.Fatalf("Recover: %v after %v, want DeadlineExceeded within 2 s", err, took)
		}
		if s := rs.s.state(); s != starting {
			t.Fatalf("state %v, want starting", s)
		}
		rs.ledger.mu.Lock()
		rs.ledger.blockSettle = false
		rs.ledger.mu.Unlock()
		if err := rs.s.Recover(t.Context()); err != nil || rs.s.state() != ready {
			t.Fatalf("the retry: %v, state %v", err, rs.s.state())
		}
		if st, ok := rs.ledger.settlement("h0"); !ok || st.Reason != store.ReasonRestart {
			t.Fatalf("h0 settled %v %s", ok, st.Reason)
		}
		rs.quiesce()
	})
	t.Run("Drain", func(t *testing.T) {
		rs := newRelayServer(t)
		rs.fake.Push(vendortest.Script{Gate: 1, Release: make(chan struct{})})
		s := rs.startStream(rs.key, streamBody(true))
		s.next(t)
		recv(t, rs.fake.Gated(), "the gate")
		id := rs.onlyFlight().id
		rs.ledger.mu.Lock()
		rs.ledger.blockSettle = true
		rs.ledger.mu.Unlock()
		// D4: a cancelled ctx ends the wait at once, but the flush runs
		// under its own bound, drainFlush on the server clock.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		drained := rs.startDrain(ctx)
		rs.clock.advanceTo(t, drainFlush)
		recv(t, drained, "Drain, at drainFlush")
		rs.s.queue.mu.Lock()
		q := rs.s.queue.pending[id]
		rs.s.queue.mu.Unlock()
		if q == nil || q.o.Reason != store.ReasonExit {
			t.Fatalf("queue entry %+v, want exit", q)
		}
		s.wantStreamAborted(t)
		rs.handlers.Wait()
		rs.s.bg.Wait()

		nrs := rs.restart()
		wantSettled(t, nrs.testServer, id, store.ReasonRestart, holdOf(len(streamBody(true)), 1000))
		nrs.quiesce()
	})
}

// ---- drain ----

// R3 P1-1: Drain keeps an outcome a pump already selected and queued. A's
// usage (below its hold) and B's vendor refusal fail to commit and stay in
// s.pumps; past DrainFor, with storage back, the flush settles each as its
// pump chose: A its usage, B 0. No exit.
func TestDrainKeepsSelectedOutcome(t *testing.T) {
	h := &hooks{}
	rs := newRelayServer(t, relayHooks(h))
	h.afterDrainWait = func() {
		// The queue's retries the advance started fail first; then storage
		// is back for the flush.
		rs.s.bg.Wait()
		rs.ledger.fail("Settle", nil)
	}
	rs.ledger.fail("Settle", errBoom)
	wantOK(t, rs.post(rs.key, chatBody("fast", "")))
	rs.fake.Push(vendortest.Script{Status: http.StatusTooManyRequests})
	if r := rs.post(rs.key, chatBody("fast", "")); r.status != http.StatusServiceUnavailable {
		t.Fatalf("B: %d %s, want 503", r.status, r.body)
	}
	calls := rs.ledger.settleCalls()
	if len(calls) != 2 || calls[0].Reason != store.ReasonUsage || calls[1].Reason != store.ReasonVendorRefused {
		t.Fatalf("Settle calls %+v, want usage then vendor_refused", calls)
	}
	a, b := calls[0].RequestID, calls[1].RequestID
	rs.s.pumpsMu.Lock()
	inPumps := rs.s.pumps[a] != nil && rs.s.pumps[b] != nil
	rs.s.pumpsMu.Unlock()
	if !inPumps || !rs.queued(a) || !rs.queued(b) {
		t.Fatalf("A and B in s.pumps %v, queued %v %v", inPumps, rs.queued(a), rs.queued(b))
	}

	drained := make(chan struct{})
	go func() { rs.s.Drain(t.Context()); close(drained) }()
	rs.clock.advanceTo(t, DrainFor)
	recv(t, drained, "Drain")
	rs.quiesce()
	wantUsage75(t, rs.settledFor(&flight{id: a}))
	if st := rs.settledFor(&flight{id: b}); st.Reason != store.ReasonVendorRefused || st.Charge != 0 {
		t.Fatalf("B settled %s charge %d, want vendor_refused 0", st.Reason, st.Charge)
	}
	noSettleWith(t, rs.ledger, store.ReasonExit)
	for _, id := range []string{a, b} {
		if held, settled, err := rs.st.RequestState(t.Context(), id); err != nil || held || !settled {
			t.Fatalf("%s held %v settled %v (%v)", id, held, settled, err)
		}
	}
	if got := rs.available("acme"); got != startBalance-75 {
		t.Fatalf("available %d, want %d", got, startBalance-75)
	}
}

// firstPause makes a hook that pauses its first caller alone at p; later
// callers (Drain's own settles, say) pass. sync.Once would hold them until
// the first returned.
func firstPause(p *pauseAt) func() {
	var n atomic.Int32
	return func() {
		if n.Add(1) == 1 {
			p.hook()
		}
	}
}

// commitsOf waits for a committed Settle of each of ids, in any order,
// and returns them by id.
func commitsOf(t *testing.T, ch <-chan settleResult, ids ...string) map[string]store.Outcome {
	t.Helper()
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	got := map[string]store.Outcome{}
	for len(got) < len(want) {
		r := recv(t, ch, fmt.Sprintf("settlements of %v", ids))
		if want[r.o.RequestID] && r.err == nil {
			got[r.o.RequestID] = r.o
		}
	}
	return got
}

// R3 P1-1, Astra r1 I1, Fable r1 I1: a pump that has selected usage and
// not yet settled it (paused at beforeSettle, so not queued) meets Drain's
// decision. Drain keeps the usage and settles it in its flush, whether the
// pump's own settle runs alongside (released at afterDrainWait) or not at
// all until the flush has committed. The usage charge stands, no exit is
// written, and the next start finds nothing to recover.
func TestDrainFlushesSelectedOutcome(t *testing.T) {
	for _, alongside := range []bool{true, false} {
		t.Run(map[bool]string{true: "the pump settles alongside", false: "the pump held through the flush"}[alongside], func(t *testing.T) {
			h := &hooks{}
			p := newPause(t)
			h.beforeSettle = firstPause(p)
			if alongside {
				h.afterDrainWait = p.let
			}
			rs := newRelayServer(t, relayHooks(h))
			c := newClient()
			ch := make(chan response, 1)
			go func() { ch <- c.send(t.Context(), rs.url, rs.key, strings.NewReader(chatBody("fast", "")), nil) }()
			p.reached(t)
			id := rs.onlyFlight().id
			settles := settleResults(rs.ledger)

			drained := make(chan struct{})
			go func() { rs.s.Drain(t.Context()); close(drained) }()
			rs.clock.advanceTo(t, DrainFor)
			if o := commitsOf(t, settles, id)[id]; o.Reason != store.ReasonUsage {
				t.Fatalf("committed %s, want the selected usage", o.Reason)
			}
			if !alongside {
				p.let() // only now: the flush committed with the pump still paused
			}
			recv(t, drained, "Drain")
			wantOK(t, recv(t, ch, "the response"))
			rs.quiesce()
			wantUsage75(t, rs.settledFor(&flight{id: id}))
			noSettleWith(t, rs.ledger, store.ReasonExit)

			nrs := rs.restart()
			if n := len(nrs.ledger.settleCalls()); n != 0 {
				t.Fatalf("the next start settled %d requests", n)
			}
			if got := nrs.available("acme"); got != startBalance-75 {
				t.Fatalf("available %d, want %d", got, startBalance-75)
			}
		})
	}
}

// stuckVendor's Send ignores its ctx and returns only when release
// closes: a pump that never returns while Drain waits.
type stuckVendor struct {
	entered chan struct{}
	release chan struct{}
}

func (v *stuckVendor) Caps() wire.Caps { return wire.Caps{} }

func (v *stuckVendor) Send(context.Context, vendor.Request) (*vendor.Response, error) {
	v.entered <- struct{}{}
	<-v.release
	return nil, errors.New("stuck vendor released")
}

// Astra r1 I2: Drain's flush comes before its wait for the pumps, and that
// wait is its own bounded slice (drainJoin). With one pump that never
// returns, the flush still settles both a selected usage and the stuck
// request's exit, and Drain returns at drainJoin. The stuck request never
// had a first byte, so its exit releases (F25).
func TestDrainJoinIsBounded(t *testing.T) {
	sv := &stuckVendor{entered: make(chan struct{}, 1), release: make(chan struct{})}
	h := &hooks{}
	p := newPause(t)
	h.beforeSettle = firstPause(p)
	rs := newRelayServer(t, relayHooks(h), relayConfig(func(c *Config) { c.Vendors["stuck"] = sv }))
	t.Cleanup(func() { close(sv.release) }) // runs before the relay's cleanup
	stuck := fastAlias()
	stuck.Name, stuck.Vendor = "stuck", "stuck"
	rs.auth.SetAlias(stuck, fastVendor, map[string]Price{"eur": fastSell}, "vp1")

	rs.postAsync(rs.key, chatBody("stuck", ""))
	recv(t, sv.entered, "the stuck vendor call")
	fs := rs.onlyFlight()
	rs.postAsync(rs.key, chatBody("fast", ""))
	p.reached(t) // B selected usage; its pump paused before its settle
	fb := rs.otherFlight(fs)
	settles := settleResults(rs.ledger)

	drained := make(chan struct{})
	go func() { rs.s.Drain(t.Context()); close(drained) }()
	rs.clock.advanceTo(t, DrainFor)
	got := commitsOf(t, settles, fb.id, fs.id)
	if got[fb.id].Reason != store.ReasonUsage || got[fs.id].Reason != store.ReasonExit {
		t.Fatalf("committed B %s, the stuck request %s; want usage and exit", got[fb.id].Reason, got[fs.id].Reason)
	}
	select {
	case <-drained:
		t.Fatal("Drain returned before drainJoin with a pump still running")
	default:
	}
	// The flush's bound and the join's fall due together (drainFlush ==
	// drainJoin), and the commits above arrive before settle returns, so
	// the flush's may still be armed. Drain makes the join's only after it
	// stops the flush's: wait for both, then advance, firing the join's alone.
	tms := rs.clock.waitTimers(t, drainJoin, 2)
	if tms[0].Stop() {
		t.Fatal("the flush's bound was armed when the join's was made")
	}
	rs.clock.advanceTo(t, drainJoin)
	recv(t, drained, "Drain, at drainJoin")
	wantUsage75(t, rs.settledFor(fb))
	if st := rs.settledFor(fs); st.Reason != store.ReasonExitRelease || st.Charge != 0 {
		t.Fatalf("the stuck request settled %s charge %d, want exit_release 0", st.Reason, st.Charge)
	}
	p.let()
}

// D4 (Astra final 6, Fable final I2; this replaces Fable r1 I2's
// premise): a ctx already done ends Drain's wait, never its flush. The
// flush commits Drain's exit for both open upstreams, the cancelled pumps
// settle nothing of their own (Drain's exit is Drain's, one Settle call
// each), and the next start finds nothing to recover. Exit charges at the
// hold past the first byte (the stream) and releases before it (the body
// held before its headers: exit_release, F25, Paul 2026-12-08, §8.5).
func TestDrainExitUnderDoneCtx(t *testing.T) {
	for i := range 5 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			rs := newRelayServer(t)
			rs.fake.Push(vendortest.Script{Gate: 1, Release: make(chan struct{})})
			s := rs.startStream(rs.key, streamBody(true))
			s.next(t)
			recv(t, rs.fake.Gated(), "the stream's gate")
			streamF := rs.onlyFlight()
			rs.fake.Push(vendortest.Script{NonStream: true, Gate: vendortest.BeforeHeaders, Release: make(chan struct{})})
			ch := rs.postAsync(rs.key, chatBody("fast", ""))
			recv(t, rs.fake.Gated(), "the body's gate")
			bodyF := rs.otherFlight(streamF)

			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			rs.s.Drain(ctx)
			s.wantStreamAborted(t)
			wantAborted(t, recv(t, ch, "the response"))
			rs.quiesce()
			for _, f := range []*flight{streamF, bodyF} {
				if f.cutReason != "exit" {
					t.Fatalf("cut reason %q, want exit", f.cutReason)
				}
			}
			wantSettled(t, rs.testServer, streamF.id, store.ReasonExit, rs.settledFor(streamF).Hold)
			wantSettled(t, rs.testServer, bodyF.id, store.ReasonExitRelease, 0)
			noSettleWith(t, rs.ledger, store.ReasonUsage, store.ReasonVendorError, store.ReasonVendorRefused)

			nrs := rs.restart()
			if n := len(nrs.ledger.settleCalls()); n != 0 {
				t.Fatalf("the next start settled %d requests", n)
			}
			nrs.quiesce()
		})
	}
}

// R3 P1-2: a failed recovery moves only recovering to starting. A Drain
// while recovery runs leaves draining, which nothing undoes: a failed
// OpenHolds, a later Recover, ConfirmRestore or tick. Every request is 503
// with Retry-After 5.
func TestFailedRecoveryStaysDraining(t *testing.T) {
	h := &hooks{}
	p := newPause(t)
	h.duringRecover = p.hook
	ts := newTestServer(t, withoutRecover(), withHooks(h))
	key := ts.addApp("acme", "shop")
	done := make(chan error, 1)
	go func() { done <- ts.s.Recover(t.Context()) }()
	p.reached(t)
	ts.ledger.fail("OpenHolds", errBoom)
	ts.s.Drain(t.Context())
	if s := ts.s.state(); s != draining {
		t.Fatalf("after Drain: %v", s)
	}
	p.let()
	if err := recv(t, done, "Recover"); !errors.Is(err, errBoom) {
		t.Fatalf("Recover: %v, want the OpenHolds failure", err)
	}
	ts.ledger.fail("OpenHolds", nil)
	steps := map[string]func(){
		"the failure":    func() {},
		"Recover":        func() { _ = ts.s.Recover(t.Context()) },
		"ConfirmRestore": func() { _ = ts.s.ConfirmRestore(t.Context()) },
		"a sweeper tick": func() { ts.s.sweepTick(t.Context()) },
	}
	for _, name := range []string{"the failure", "Recover", "ConfirmRestore", "a sweeper tick"} {
		steps[name]()
		if s := ts.s.state(); s != draining {
			t.Fatalf("after %s: %v, want draining", name, s)
		}
		wantError(t, ts.do(http.MethodGet, "/v1/models", key), drainingErr())
		wantError(t, ts.doBody(http.MethodPost, "/v1/chat/completions", key, chatBody("fast", "")), drainingErr())
	}
	if n := ts.ledger.count("OpenHolds"); n != 1 {
		t.Fatalf("%d OpenHolds calls, want the failed one alone", n)
	}
}

// Drain refuses every registration that follows it, one paused before
// register included: 503, Retry-After 5, nothing dialled.
func TestDrainStopsAdmitting(t *testing.T) {
	h := &hooks{}
	p := newPause(t)
	h.beforeRegister = p.hook
	rs := newRelayServer(t, relayHooks(h))
	ch := rs.postAsync(rs.key, chatBody("fast", ""))
	p.reached(t)
	rs.s.Drain(t.Context())
	p.let()
	wantRefusal(t, recv(t, ch, "the paused request"), drainingErr())
	wantRefusal(t, rs.post(rs.key, chatBody("fast", "")), drainingErr())
	wantError(t, rs.do(http.MethodGet, "/v1/models", rs.key), drainingErr())
	if n := len(rs.fake.Requests()); n != 0 {
		t.Fatalf("the fake recorded %d requests", n)
	}
	rs.quiesce()
}

// Drain waits up to DrainFor for open upstreams: one that ends meanwhile
// settles its usage; one still open after DrainFor is cut and settles exit
// at the hold (§5.4, §8.5).
func TestDrainWaitsThenSettlesExit(t *testing.T) {
	rs := newRelayServer(t)
	rel1 := make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel1})
	s1 := rs.startStream(rs.key, streamBody(true))
	s1.next(t)
	recv(t, rs.fake.Gated(), "stream 1's gate")
	f1 := rs.onlyFlight()
	rs.fake.Push(vendortest.Script{Gate: 1, Release: make(chan struct{})})
	s2 := rs.startStream(rs.key, streamBody(true))
	s2.next(t)
	recv(t, rs.fake.Gated(), "stream 2's gate")
	f2 := rs.otherFlight(f1)
	settles := settleSignal(rs.ledger)

	drained := make(chan struct{})
	go func() { rs.s.Drain(t.Context()); close(drained) }()
	rs.clock.waitTimer(t, DrainFor)
	wantRefusal(t, rs.post(rs.key, chatBody("fast", "")), drainingErr())
	close(rel1)
	s1.wantCleanEnd(t)
	if o := recv(t, settles, "stream 1's settlement"); o.RequestID != f1.id || o.Reason != store.ReasonUsage {
		t.Fatalf("settled %+v, want stream 1's usage", o)
	}
	select {
	case <-drained:
		t.Fatal("Drain returned before DrainFor with an upstream open")
	default:
	}
	rs.clock.Advance(DrainFor)
	recv(t, drained, "Drain")
	if !cutNow(f2) || f2.cutReason != "exit" {
		t.Fatalf("stream 2 cut %v (%q), want exit", cutNow(f2), f2.cutReason)
	}
	s2.wantStreamAborted(t)
	rs.quiesce()
	wantUsage75(t, rs.settledFor(f1))
	wantAtHold(t, rs.settledFor(f2), store.ReasonExit)
}

// ---- CutWhere ----

// CutWhere cuts only the flights whose parent matches, returns their
// number, and each upstream is still read to its end and settled on its
// figures.
func TestCutWhereByParent(t *testing.T) {
	rs := newRelayServer(t)
	blog := rs.addApp("acme", "blog")
	shopRel, blogRel := make(chan struct{}), make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 2, Release: shopRel})
	shop := rs.startStream(rs.key, streamBody(true))
	shop.next(t)
	recv(t, rs.fake.Gated(), "shop's gate")
	fShop := rs.onlyFlight()
	rs.fake.Push(vendortest.Script{Gate: 2, Release: blogRel})
	other := rs.startStream(blog, streamBody(true))
	other.next(t)
	recv(t, rs.fake.Gated(), "blog's gate")
	fBlog := rs.otherFlight(fShop)

	if n := rs.s.CutWhere("app_removed", func(p Parent) bool { return p.App == "shop" }); n != 1 {
		t.Fatalf("CutWhere cut %d, want 1", n)
	}
	if !cutNow(fShop) || cutNow(fBlog) {
		t.Fatalf("cut: shop %v, blog %v; want shop alone", cutNow(fShop), cutNow(fBlog))
	}
	close(shopRel)
	close(blogRel)
	shop.wantStreamAborted(t)
	other.wantCleanEnd(t)
	rs.quiesce()
	wantUsage75(t, rs.settledFor(fShop))
	wantUsage75(t, rs.settledFor(fBlog))
}

// CutWhere(all) cuts every registered flight, app-key and token alike.
func TestCutWhereAll(t *testing.T) {
	rs := newRelayServer(t)
	blog := rs.addApp("acme", "blog")
	g := rs.mint(rs.key, `{"cap":"1"}`)
	rel := make(chan struct{})
	var streams []*stream
	var flights []*flight
	for _, bearer := range []string{rs.key, blog, g.Token} {
		rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
		s := rs.startStream(bearer, streamBody(true))
		s.next(t)
		recv(t, rs.fake.Gated(), "a gate")
		streams = append(streams, s)
		flights = append(flights, rs.otherFlight(flights...))
	}
	if n := rs.s.CutWhere("lease", func(Parent) bool { return true }); n != 3 {
		t.Fatalf("CutWhere cut %d, want 3", n)
	}
	close(rel)
	for i, s := range streams {
		if !cutNow(flights[i]) {
			t.Fatalf("flight %d not cut", i)
		}
		s.wantStreamAborted(t)
	}
	rs.quiesce()
	for _, f := range flights {
		wantUsage75(t, rs.settledFor(f))
	}
}

// ---- one settle path ----

// TestOneSettlePath: only settle.go calls the ledger's Settle (§8.6, one
// settlement path), and only recoverOnce calls OpenHolds ("Readiness").
func TestOneSettlePath(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var settles, openHolds int
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "Settle":
					if recv, ok := sel.X.(*ast.SelectorExpr); ok && recv.Sel.Name == "ledger" {
						settles++
						if name != "settle.go" {
							t.Errorf("%s: %s calls the ledger's Settle", fset.Position(call.Pos()), fn.Name.Name)
						}
					}
				case "OpenHolds":
					openHolds++
					if fn.Name.Name != "recoverOnce" {
						t.Errorf("%s: %s calls OpenHolds", fset.Position(call.Pos()), fn.Name.Name)
					}
				}
				return true
			})
		}
	}
	if settles == 0 || openHolds == 0 {
		t.Fatalf("found %d Settle and %d OpenHolds calls; the check sees nothing", settles, openHolds)
	}
}

// ---- the kill property ----

// The kill points of TestKillBetweenHoldAndSettle.
const (
	killBeforeHold = iota
	killAfterHold
	killAfterFirstByte
	killMidStream
	killAfterUsage // usage read, its settlement failing
	killPoints
)

// killReq is one request of a kill run.
type killReq struct {
	point   int
	id      string
	held    bool
	sawByte bool // its client received a vendor byte
}

// TestKillBetweenHoldAndSettle is the kill property (seeded): requests
// stopped at random points (before the hold, after it, after the first
// byte, mid-stream, after usage with the settlement failing), with
// MarkFirstByte failing in a share of runs; the server is dropped and a
// new one recovers. Every hold is settled exactly once, none remains, the
// balance is the start less the charges, and no request whose client
// received a vendor byte is restart_release.
func TestKillBetweenHoldAndSettle(t *testing.T) {
	// 100 runs with or without -short: CI runs without it, and each run
	// is two store opens (about 0.13 s).
	const seed, runs = 20261201, 100
	for run := range runs {
		t.Run(fmt.Sprintf("seed %d run %d", seed, run), func(t *testing.T) {
			killRun(t, rand.New(rand.NewPCG(seed, uint64(run))))
		})
	}
}

func killRun(t *testing.T, r *rand.Rand) {
	h := &hooks{}
	var cur atomic.Int32
	cur.Store(-1)
	arrived, killed := make(chan struct{}, 8), make(chan struct{})
	block := func(point int32) func() {
		return func() {
			if cur.Load() != point {
				return
			}
			arrived <- struct{}{}
			select {
			case <-killed:
			case <-t.Context().Done():
			}
		}
	}
	h.beforeOpenHold, h.beforeSend, h.afterFirstByte = block(killBeforeHold), block(killAfterHold), block(killAfterFirstByte)
	rs := newRelayServer(t, relayHooks(h))
	settles := settleSignal(rs.ledger)
	mfbFail := r.IntN(4) == 0
	if mfbFail {
		rs.ledger.fail("MarkFirstByte", errBoom)
	}
	barrier := func() { // MarkFirstByte's three tries, all failing
		rs.clock.advanceTo(t, 100*time.Millisecond)
		rs.clock.advanceTo(t, 200*time.Millisecond)
	}
	known := map[string]bool{}
	var reqs []*killReq
	for range 1 + r.IntN(4) {
		kr := &killReq{point: r.IntN(killPoints)}
		reqs = append(reqs, kr)
		cur.Store(int32(kr.point))
		before := rs.openHolds()
		switch kr.point {
		case killBeforeHold, killAfterHold:
			rs.startStream(rs.key, streamBody(true))
			recv(t, arrived, "the kill point")
		case killAfterFirstByte, killMidStream:
			rs.fake.Push(vendortest.Script{Gate: 1, Release: make(chan struct{})})
			s := rs.startStream(rs.key, streamBody(true))
			switch {
			case mfbFail:
				barrier()
				if got := recv(t, s.resp, "the 503"); got.status != http.StatusServiceUnavailable {
					t.Fatalf("with MarkFirstByte failing: %d, want 503", got.status)
				}
				recv(t, rs.fake.Gated(), "the gate")
			case kr.point == killAfterFirstByte:
				recv(t, arrived, "the first byte")
			default:
				s.next(t)
				kr.sawByte = true
				recv(t, rs.fake.Gated(), "the gate")
			}
		case killAfterUsage:
			rs.ledger.fail("Settle", errBoom)
			ch := rs.postAsync(rs.key, chatBody("fast", ""))
			if mfbFail {
				barrier()
			}
			kr.sawByte = recv(t, ch, "the response").status == http.StatusOK
		}
		if kr.point == killBeforeHold {
			kr.id = newFlightID(t, rs.testServer, known)
		} else {
			kr.id, kr.held = rs.newHoldID(before).RequestID, true
		}
		known[kr.id] = true
		for kr.point == killAfterUsage {
			if o := recv(t, settles, "the failed settlement"); o.RequestID == kr.id {
				break
			}
		}
	}
	holds := map[string]bool{}
	for _, hr := range rs.openHolds() {
		holds[hr.RequestID] = hr.FirstByte
	}

	nrs := rs.restart()
	close(killed)
	checkKillRun(t, nrs, reqs, holds, mfbFail)
}

// newFlightID is the id of the one registered flight not in known.
func newFlightID(t *testing.T, ts *testServer, known map[string]bool) string {
	t.Helper()
	ts.s.reg.mu.Lock()
	defer ts.s.reg.mu.Unlock()
	for f := range ts.s.reg.flights {
		if !known[f.id] {
			return f.id
		}
	}
	t.Fatal("no new flight registered")
	return ""
}

// checkKillRun asserts the kill property on the recovered server.
func checkKillRun(t *testing.T, nrs *relayServer, reqs []*killReq, holds map[string]bool, mfbFail bool) {
	t.Helper()
	if hs := nrs.openHolds(); len(hs) != 0 {
		t.Fatalf("holds after Recover: %+v", hs)
	}
	var charged Micro
	for _, kr := range reqs {
		fb, held := holds[kr.id]
		st, settled := nrs.ledger.settlement(kr.id)
		n := settleCount(nrs.ledger, kr.id)
		if held != kr.held {
			t.Fatalf("request at point %d: held %v, want %v", kr.point, held, kr.held)
		}
		if !held {
			if settled || n != 0 {
				t.Fatalf("request at point %d had no hold, yet %d Settle calls", kr.point, n)
			}
			continue
		}
		if want := kr.point >= killAfterFirstByte && !mfbFail; fb != want {
			t.Fatalf("request at point %d: first byte %v, want %v", kr.point, fb, want)
		}
		if !settled || n != 1 {
			t.Fatalf("request at point %d: settled %v after %d Settle calls, want exactly once", kr.point, settled, n)
		}
		switch {
		case fb && (st.Reason != store.ReasonRestart || st.Charge != st.Hold):
			t.Fatalf("request at point %d: settled %s charge %d hold %d, want restart at the hold", kr.point, st.Reason, st.Charge, st.Hold)
		case !fb && (st.Reason != store.ReasonRestartRelease || st.Charge != 0):
			t.Fatalf("request at point %d: settled %s charge %d, want restart_release 0", kr.point, st.Reason, st.Charge)
		case kr.sawByte && st.Reason == store.ReasonRestartRelease:
			t.Fatalf("request at point %d: its client received a vendor byte, yet restart_release", kr.point)
		}
		charged += st.Charge
	}
	if got := nrs.available("acme"); got != startBalance-charged {
		t.Fatalf("available %d, want %d less %d", got, startBalance, charged)
	}
}
