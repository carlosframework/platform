package inference

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// Review Focus 4: a settlement that fails to commit is queued and retried
// at 1 s, 2 s, 4 s; meanwhile its hold stays counted in available, its
// account slot stays taken, its id stays live and its grant counts it as
// settling (F5, F6). The fourth try commits usage on the vendor's figures
// and frees the slot.
func TestSettlementQueueRetries(t *testing.T) {
	h := &hooks{}
	committed := make(chan string, 4)
	h.afterSettle = func() { committed <- "settled" }
	rs := newRelayServer(t, relayHooks(h))
	g := rs.mint(rs.key, `{"cap":"1"}`)

	body := chatBody("fast", "")
	hold := holdOf(len(body), 1000)
	// Leave the account just 10 micro more than the first hold.
	rs.credit("acme", "eur", -(startBalance - hold - 10))

	rs.ledger.failTimes("Settle", 3, errBoom)
	r := rs.post(g.Token, body)
	wantOK(t, r) // the settlement never waits for the client
	rs.handlers.Wait()

	hs := rs.openHolds()
	if len(hs) != 1 {
		t.Fatalf("holds %+v, want the queued one", hs)
	}
	id := hs[0].RequestID
	still := func(when string) {
		t.Helper()
		if !rs.s.liveIDs()[id] {
			t.Fatalf("%s: the queued id is not live", when)
		}
		if n := rs.s.slots.count("acme"); n != 1 {
			t.Fatalf("%s: %d account slots, want 1", when, n)
		}
		if v := rs.grantView(rs.key, g.Grant); v["settling"] != 1.0 {
			t.Fatalf("%s: grant settling %v, want 1", when, v["settling"])
		}
		if got := rs.available("acme"); got != 10 {
			t.Fatalf("%s: available %d, want 10 with the hold counted", when, got)
		}
	}
	still("queued")

	// A second request sees the first hold counted.
	e := wire.MsgInsufficientBalance.Err("")
	e.Extra = map[string]string{"available": FormatMicro(10), "currency": "eur"}
	wantRefusal(t, rs.post(rs.key, body), e)

	rs.clock.advanceTo(t, time.Second)
	rs.clock.advanceTo(t, 2*time.Second)
	still("after two retries")
	rs.clock.advanceTo(t, 4*time.Second)
	recv(t, committed, "the fourth try's commit")
	rs.quiesce()

	if n := rs.ledger.count("Settle"); n != 4 {
		t.Fatalf("%d Settle calls, want 4", n)
	}
	st := rs.settledOnly()
	if st.Reason != store.ReasonUsage || st.Charge != 75 || st.Grant != g.Grant {
		t.Fatalf("settlement %s charge %d grant %q, want usage 75 on %s", st.Reason, st.Charge, st.Grant, g.Grant)
	}
	if rs.s.liveIDs()[id] {
		t.Fatal("the settled id is still live")
	}
	if v := rs.grantView(rs.key, g.Grant); v["settling"] != 0.0 {
		t.Fatalf("grant settling %v after the commit, want 0", v["settling"])
	}
}

// Round 2, P2: settle passes the caller's context to the ledger. A
// cancelled caller gets settle back within 2 s, the outcome queued and the
// hold kept; the retry's context ends at most 5 s out.
func TestSettleHonoursCallerContext(t *testing.T) {
	h := &hooks{}
	committed := make(chan struct{}, 1)
	h.afterSettle = func() { committed <- struct{}{} }
	entered := make(chan struct{}, 2)
	h.beforeSettle = func() { entered <- struct{}{} }
	rs := newRelayServer(t, relayHooks(h))
	ctx := t.Context()
	now := rs.clock.Now()
	const id = "0123456789abcdef"
	rs.openTestHold(id)

	rs.ledger.mu.Lock()
	rs.ledger.blockSettle = true
	rs.ledger.mu.Unlock()
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	o := store.Outcome{RequestID: id, Reason: store.ReasonUsage, Usage: &store.Usage{Input: 10, Output: 10}, At: now}
	go func() {
		rs.s.settle(cctx, o)
		close(done)
	}()
	recv(t, entered, "settle")
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("settle did not return within 2 s of its context's cancel")
	}
	rs.ledger.mu.Lock()
	seen := rs.ledger.settleErrs[0]
	rs.ledger.blockSettle = false
	rs.ledger.mu.Unlock()
	if !errors.Is(seen, context.Canceled) {
		t.Fatalf("the ledger saw %v, want context.Canceled", seen)
	}
	if hs := rs.openHolds(); len(hs) != 1 || !rs.s.liveIDs()[id] || rs.s.slots.count("acme") != 1 {
		t.Fatalf("after the cancel: holds %+v, live %v, slots %d", hs, rs.s.liveIDs()[id], rs.s.slots.count("acme"))
	}

	before := time.Now()
	rs.clock.advanceTo(t, time.Second)
	recv(t, committed, "the retry's commit")
	after := time.Now()
	rs.ledger.mu.Lock()
	retryCtx := rs.ledger.settleCtxs[1]
	rs.ledger.mu.Unlock()
	dl, ok := retryCtx.Deadline()
	// The retry began between before and after: its deadline is at most
	// 5 s past its start.
	if !ok || dl.After(after.Add(retryTimeout)) || !dl.After(before) {
		t.Fatalf("retry deadline %v (set %v), want within 5 s of a start in [%v, %v]", dl, ok, before, after)
	}
	rs.quiesce()
	if st := rs.settledOnly(); st.Reason != store.ReasonUsage {
		t.Fatalf("settled %s, want usage", st.Reason)
	}
}

// openTestHold opens a hold for id on acme directly in the store and takes
// its account slot, as admission would have.
func (rs *relayServer) openTestHold(id string) {
	rs.t.Helper()
	now := rs.clock.Now()
	err := rs.st.OpenHold(rs.t.Context(), store.Hold{
		RequestID: id, Account: "acme", App: "shop", Alias: "fast", Vendor: "v", VendorModel: "vendor-model-1",
		Currency: "eur", Amount: 1000, EstInputTokens: 10, MaxOutputTokens: 10, Price: fastSnapshot(),
		OpenedAt: now, ExpiresAt: now.Add(DefaultHoldTTL),
	})
	if err != nil {
		rs.t.Fatalf("OpenHold: %v", err)
	}
	if !rs.s.slots.take(id, "acme", DefaultAccountInflight) {
		rs.t.Fatal("slot refused")
	}
}

// queued reports whether id has a queued settlement.
func (rs *relayServer) queued(id string) bool {
	rs.s.queue.mu.Lock()
	defer rs.s.queue.mu.Unlock()
	return rs.s.queue.pending[id] != nil
}

// The one discard: Settle returns the store's ErrNoHold and a read
// confirms the request has neither a hold nor a settlement. Nothing is
// held, so the account slot is given back and nothing is queued.
func TestSettleNoHoldReleases(t *testing.T) {
	rs := newRelayServer(t)
	const id = "00000000000000aa"
	if !rs.s.slots.take(id, "acme", DefaultAccountInflight) {
		t.Fatal("slot refused")
	}
	rs.s.settle(t.Context(), store.Outcome{RequestID: id, Reason: store.ReasonNoUsage, At: rs.clock.Now()})
	if n := rs.ledger.count("Settle"); n != 1 {
		t.Fatalf("%d Settle calls, want 1", n)
	}
	if rs.s.slots.count("acme") != 0 || rs.queued(id) || rs.s.liveIDs()[id] {
		t.Fatalf("slots %d, queued %v, live %v: want all released", rs.s.slots.count("acme"), rs.queued(id), rs.s.liveIDs()[id])
	}
	if !rs.logs.has(id, "no open hold") {
		t.Fatalf("no log line for the discard: %q", rs.logs.Lines())
	}
	rs.quiesce()
}

// Anything short of that proof stays queued with its slot: a wrapped
// ErrNoHold, and a bare ErrNoHold the store contradicts (the hold is
// there). Each retry then commits the outcome it kept.
func TestSettleNoHoldUnprovenStaysQueued(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"wrapped", fmt.Errorf("settle: %w", store.ErrNoHold)},
		{"joined", errors.Join(store.ErrNoHold, context.DeadlineExceeded)},
		{"bare, but the hold is there", store.ErrNoHold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &hooks{}
			committed := make(chan struct{}, 1)
			h.afterSettle = func() { committed <- struct{}{} }
			rs := newRelayServer(t, relayHooks(h))
			const id = "00000000000000bb"
			rs.openTestHold(id)
			rs.ledger.failTimes("Settle", 1, tc.err)
			o := store.Outcome{RequestID: id, Reason: store.ReasonUsage, Usage: &store.Usage{Input: 10, Output: 10}, At: rs.clock.Now()}
			rs.s.settle(t.Context(), o)
			if !rs.queued(id) || rs.s.slots.count("acme") != 1 || !rs.s.liveIDs()[id] || len(rs.openHolds()) != 1 {
				t.Fatalf("queued %v, slots %d, live %v, holds %d: want the outcome kept",
					rs.queued(id), rs.s.slots.count("acme"), rs.s.liveIDs()[id], len(rs.openHolds()))
			}
			rs.clock.advanceTo(t, time.Second)
			recv(t, committed, "the retry's commit")
			rs.quiesce()
			if st := rs.settledOnly(); st.Reason != store.ReasonUsage || st.Usage.Input != 10 {
				t.Fatalf("settled %s %+v, want the kept usage outcome", st.Reason, st.Usage)
			}
		})
	}
}

// queuedUsage posts a request whose first settle fails, so its usage is
// queued with a retry due in retryFirst, and returns its request id.
func (rs *relayServer) queuedUsage() string {
	rs.t.Helper()
	rs.ledger.failTimes("Settle", 1, errBoom)
	wantOK(rs.t, rs.post(rs.key, chatBody("fast", "")))
	calls := rs.ledger.settleCalls()
	if len(calls) != 1 || calls[0].Reason != store.ReasonUsage || !rs.queued(calls[0].RequestID) {
		rs.t.Fatalf("Settle calls %+v, want one usage, queued", calls)
	}
	return calls[0].RequestID
}

// A settled request is never re-queued (the CI flake in
// TestDrainCtxKeepsFlushBudget). The queue's retry reads its entry and
// stops before its Settle; Drain's flush commits the same usage and
// returns, ending the server's life; the retry's Settle then fails. That
// settle lost (first wins): it must drop the outcome, never queue it again.
func TestSettledNeverRequeuedAfterDrain(t *testing.T) {
	rs := newRelayServer(t)
	a := rs.queuedUsage()
	p := newPause(t)
	rs.ledger.pauseAt("Settle", p)
	rs.clock.advanceTo(t, retryFirst) // the retry fires
	p.reached(t)                      // and waits before its Settle
	ended, cancel := context.WithCancel(t.Context())
	cancel() // no wait: Drain decides and flushes at once
	recv(t, rs.startDrain(ended), "Drain")
	if rs.queued(a) {
		t.Fatal("Drain's flush left the usage queued")
	}
	rs.ledger.failTimes("Settle", 1, errBoom) // the loser's Settle fails
	p.let()
	rs.quiesce()
	wantUsage75(t, rs.settledFor(&flight{id: a}))
	if n := rs.ledger.count("Settle"); n != 3 {
		t.Fatalf("%d Settle calls, want 3: the first, the flush's and the retry's", n)
	}
}

// The same race before any Drain: the timer's retry stops before its
// Settle while the sweeper's retry of the same id commits. The timer's
// Settle then fails and must not queue the settled request again, and the
// record of the win goes with the last retry.
func TestSettledNeverRequeuedByLosingRetry(t *testing.T) {
	rs := newRelayServer(t)
	a := rs.queuedUsage()
	p := newPause(t)
	rs.ledger.pauseAt("Settle", p)
	rs.clock.advanceTo(t, retryFirst)
	p.reached(t)
	rs.s.retryUnder(t.Context(), a, false) // the sweeper's retry commits
	if rs.queued(a) {
		t.Fatal("the sweeper's commit left the usage queued")
	}
	rs.ledger.failTimes("Settle", 1, errBoom)
	p.let()
	rs.s.bg.Wait()
	if rs.queued(a) {
		t.Fatal("the losing retry queued a settled request again")
	}
	rs.quiesce()
	wantUsage75(t, rs.settledFor(&flight{id: a}))
	rs.s.queue.mu.Lock()
	n := len(rs.s.queue.won) + len(rs.s.queue.retrying)
	rs.s.queue.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d win or retry records left after the last retry, want 0", n)
	}
}

// The pump's side (plan 1 Task 13's recorded race): a pump that selected
// usage stops before its settle, and Drain's flush commits that usage and
// releases it. The pump's settle then fails. No retry was counted, so only
// Drain's decision marks the win: the pump must still drop the outcome.
func TestSettledNeverRequeuedByLatePump(t *testing.T) {
	h := &hooks{}
	p := newPause(t)
	h.beforeSettle = firstPause(p)
	rs := newRelayServer(t, relayHooks(h))
	ch := rs.postAsync(rs.key, chatBody("fast", ""))
	p.reached(t)
	id := rs.onlyFlight().id
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	drained := rs.startDrain(ended)
	for { // until the flush's commit has released the pump's entry
		rs.s.pumpsMu.Lock()
		_, in := rs.s.pumps[id]
		changed := rs.s.pumpsChanged
		rs.s.pumpsMu.Unlock()
		if !in {
			break
		}
		recv(t, changed, "the flush's commit")
	}
	rs.ledger.failTimes("Settle", 1, errBoom)
	p.let()
	wantOK(t, recv(t, ch, "the response"))
	recv(t, drained, "Drain")
	rs.quiesce()
	wantUsage75(t, rs.settledFor(&flight{id: id}))
	if n := rs.ledger.count("Settle"); n != 2 {
		t.Fatalf("%d Settle calls, want 2: the flush's and the pump's", n)
	}
}

// lateRefusal is a vendor whose non-2xx answer is known only when the call
// ends: its Send waits for ctx, then returns the refusal, as the adapter
// does when a refusal's body stalls until the request is cancelled.
type lateRefusal struct{ entered chan struct{} }

func (v *lateRefusal) Caps() wire.Caps { return wire.Caps{} }

func (v *lateRefusal) Send(ctx context.Context, _ vendor.Request) (*vendor.Response, error) {
	v.entered <- struct{}{}
	<-ctx.Done()
	return nil, &vendor.RefusedError{Status: http.StatusTooManyRequests}
}

// Astra final 7: a vendor refusal is a refusal even when the request's
// maximum duration cancels the call it arrives on. It releases the hold,
// vendor_refused at 0 (§8.5), never max_stream at the hold.
func TestLateRefusalReleases(t *testing.T) {
	lv := &lateRefusal{entered: make(chan struct{}, 1)}
	rs := newRelayServer(t, relayConfig(func(c *Config) { c.Vendors["late"] = lv }))
	late := fastAlias()
	late.Name, late.Vendor = "late", "late"
	rs.auth.SetAlias(late, fastVendor, map[string]Price{"eur": fastSell}, "vp1")
	ch := rs.postAsync(rs.key, chatBody("late", ""))
	recv(t, lv.entered, "the vendor call")
	rs.clock.advanceTo(t, DefaultMaxStream)
	recv(t, ch, "the response") // cut at the deadline, or the 503: either way nothing charged
	rs.quiesce()
	if st := rs.settledOnly(); st.Reason != store.ReasonVendorRefused || st.Charge != 0 {
		t.Fatalf("settled %s charge %d, want vendor_refused 0", st.Reason, st.Charge)
	}
	if got := rs.available("acme"); got != startBalance {
		t.Fatalf("available %d, want %d", got, startBalance)
	}
}
