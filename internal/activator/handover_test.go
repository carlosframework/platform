package activator

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// Held requests during a planned handover (handover.go; region HA §25.5,
// §25.15). The scene is haServiceEntry: a real Service whose exec backend
// woke the born-HA host for real, so this box holds its lease.

var (
	askClient     = edge.MoveAsk{Forwardable: true}
	askReplayable = edge.MoveAsk{Hop: true, Replayable: true}
	askHop        = edge.MoveAsk{Hop: true}
	askDoor       = edge.MoveAsk{}
)

func shortMoveBounds(t *testing.T, client, hop time.Duration) {
	t.Helper()
	oc, oh := moveHoldClient, moveHoldHop
	moveHoldClient, moveHoldHop = client, hop
	t.Cleanup(func() { moveHoldClient, moveHoldHop = oc, oh })
}

// waitAsync runs d.Wait in the background.
func waitAsync(ctx context.Context, d edge.MoveDecision) <-chan edge.MoveDecision {
	ch := make(chan edge.MoveDecision, 1)
	go func() { ch <- d.Wait(ctx) }()
	return ch
}

func wantStill(t *testing.T, step string, ch <-chan edge.MoveDecision) {
	t.Helper()
	select {
	case d := <-ch:
		t.Fatalf("%s: the hold ended early: %+v", step, d)
	case <-time.After(50 * time.Millisecond):
	}
}

func wantDecision(t *testing.T, step string, ch <-chan edge.MoveDecision, phase edge.MovePhase) edge.MoveDecision {
	t.Helper()
	select {
	case d := <-ch:
		if d.Phase != phase {
			t.Fatalf("%s: %+v, want phase %d", step, d, phase)
		}
		return d
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: the hold never ended", step)
	}
	return edge.MoveDecision{}
}

func TestMoveStateNoneWithoutAMove(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	other := s.rt
	other.Host = "elsewhere.example.com"
	if d := s.a.MoveState(other, askClient); d.Phase != edge.MoveNone || d.Done != nil {
		t.Fatalf("a host not held here: %+v, want none and no ticket", d)
	}
	d := s.a.MoveState(s.rt, askClient)
	if d.Phase != edge.MoveNone || d.Done == nil {
		t.Fatalf("a host held here: %+v, want none with a ticket", d)
	}
	if n := s.a.MoveTickets(s.rt.Host); n != 1 {
		t.Fatalf("tickets = %d, want 1", n)
	}
	d.Done()
	if n := s.a.MoveTickets(s.rt.Host); n != 0 {
		t.Fatalf("tickets after Done = %d, want 0", n)
	}
}

func TestMovePhasesAndRelease(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	if err := s.a.BeginMove(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	if err := s.a.BeginMove(s.rt.Host); !errors.Is(err, ErrMoveInProgress) {
		t.Fatalf("a second BeginMove = %v", err)
	}
	// Refused at once, never queued (R3.3).
	for name, ask := range map[string]edge.MoveAsk{"a hop that is not replayable": askHop, "a request that cannot be forwarded": askDoor} {
		if d := s.a.MoveState(s.rt, ask); d.Phase != edge.MoveRefused {
			t.Fatalf("%s: %+v, want refused at once", name, d)
		}
	}
	client := s.a.MoveState(s.rt, askClient)
	hop := s.a.MoveState(s.rt, askReplayable)
	if client.Phase != edge.MoveHolding || hop.Phase != edge.MoveHolding || client.Done != nil {
		t.Fatalf("holding: client %+v hop %+v", client, hop)
	}
	if n := s.a.MoveTickets(s.rt.Host); n != 0 {
		t.Fatalf("a held request took a ticket: %d", n)
	}
	cw, hw := waitAsync(t.Context(), client), waitAsync(t.Context(), hop)
	wantStill(t, "holding", cw)
	if err := s.a.SetMoveReleasing(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	wantStill(t, "releasing", cw)
	wantStill(t, "releasing", hw)
	late := s.a.MoveState(s.rt, askClient)
	if late.Phase != edge.MoveHolding {
		t.Fatalf("releasing: %+v, want held", late)
	}
	lw := waitAsync(t.Context(), late)
	if err := s.a.SetMoveTaken(s.rt.Host, "b", 9); err != nil {
		t.Fatal(err)
	}
	for name, ch := range map[string]<-chan edge.MoveDecision{"client": cw, "hop": hw, "late": lw} {
		d := wantDecision(t, name, ch, edge.MoveTaken)
		if d.Holder != "b" || d.Gen != 9 {
			t.Fatalf("%s: released to %+v, want b at 9", name, d)
		}
	}
	// taken: at once, for the whole drain (R3.4), long after 30 s.
	clk := &fakeClock{t: time.Now()}
	s.a.now = clk.now
	clk.advance(31 * time.Second)
	if d := s.a.MoveState(s.rt, askClient); d.Phase != edge.MoveTaken || d.Holder != "b" {
		t.Fatalf("taken 31 s later: %+v", d)
	}
	if d := s.a.MoveState(s.rt, askHop); d.Phase != edge.MoveRefused {
		t.Fatalf("taken, a hop that is not replayable: %+v", d)
	}
	s.a.mu.Lock()
	held := s.a.moves.held
	s.a.mu.Unlock()
	if held != 0 {
		t.Fatalf("hold slots left taken: %d", held)
	}
	s.a.EndDrainMoves()
	if d := s.a.MoveState(s.rt, askClient); d.Phase != edge.MoveNone {
		t.Fatalf("after the drain: %+v, want none", d)
	}
}

func TestMoveSetAPIRefusals(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	if err := s.a.BeginMove("unknown.example.com"); !errors.Is(err, ErrMoveNotHeld) {
		t.Fatalf("BeginMove of a host not here = %v", err)
	}
	if err := s.a.SetMoveReleasing(s.rt.Host); !errors.Is(err, ErrMoveUnknown) {
		t.Fatalf("SetMoveReleasing without a move = %v", err)
	}
	if err := s.a.SetMoveTaken(s.rt.Host, "b", 1); !errors.Is(err, ErrMoveUnknown) {
		t.Fatalf("SetMoveTaken without a move = %v", err)
	}
	if err := s.a.BeginMove(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	if err := s.a.SetMoveTaken(s.rt.Host, "a", 1); err == nil {
		t.Fatal("this box was accepted as its own successor")
	}
	if err := s.a.SetMoveTaken(s.rt.Host, "", 1); err == nil {
		t.Fatal("an empty holder was accepted")
	}
}

func TestMoveLeftAnswersTodaysAnswer(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	if err := s.a.BeginMove(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	ch := waitAsync(t.Context(), s.a.MoveState(s.rt, askClient))
	s.a.SetMoveLeft(s.rt.Host, "take failed")
	wantDecision(t, "left", ch, edge.MoveRefused)
	d := s.a.MoveState(s.rt, askClient)
	if d.Phase != edge.MoveNone {
		t.Fatalf("after a failed move: %+v, want none (today's path)", d)
	}
	if d.Done != nil {
		d.Done()
	}
	// EndDrainMoves answers a hold still waiting too.
	if err := s.a.BeginMove(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	ch = waitAsync(t.Context(), s.a.MoveState(s.rt, askReplayable))
	s.a.EndDrainMoves()
	wantDecision(t, "drain ended", ch, edge.MoveRefused)
}

// F-A at each phase: the loss latch wins, and a held request gets it at once.
func TestMoveLossFirstInEveryPhase(t *testing.T) {
	for _, phase := range []string{"holding", "releasing", "taken"} {
		t.Run(phase, func(t *testing.T) {
			s, e := haServiceEntry(t, "shop.example.com")
			if err := s.a.BeginMove(s.rt.Host); err != nil {
				t.Fatal(err)
			}
			var held <-chan edge.MoveDecision
			switch phase {
			case "releasing":
				s.a.SetMoveReleasing(s.rt.Host)
			case "taken":
				s.a.SetMoveTaken(s.rt.Host, "b", 3)
			}
			if phase != "taken" {
				held = waitAsync(t.Context(), s.a.MoveState(s.rt, askClient))
				wantStill(t, phase, held)
			}
			s.a.mu.Lock()
			if phase == "taken" {
				s.a.haLoss.hosts = map[string]*haLeaseLoss{s.rt.Host: {route: s.rt, refused: make(chan struct{})}}
			} else {
				s.a.latchHALossLocked(e)
			}
			s.a.mu.Unlock()
			if held != nil {
				wantDecision(t, "the held request", held, edge.MoveLost)
			}
			for name, ask := range map[string]edge.MoveAsk{"client": askClient, "replayable hop": askReplayable, "hop": askHop, "door": askDoor} {
				if d := s.a.MoveState(s.rt, ask); d.Phase != edge.MoveLost {
					t.Fatalf("%s: %+v, want F-A", name, d)
				}
			}
			if err := s.a.BeginMove("shop.example.com"); err == nil {
				t.Fatal("BeginMove over a move")
			}
		})
	}
	t.Run("BeginMove refuses a lost host", func(t *testing.T) {
		s, e := haServiceEntry(t, "shop.example.com")
		s.a.mu.Lock()
		s.a.latchHALossLocked(e)
		s.a.mu.Unlock()
		if err := s.a.BeginMove(s.rt.Host); err == nil {
			t.Fatal("BeginMove of a lost host")
		}
	})
}

func TestMoveBoundsTable(t *testing.T) {
	if moveHoldPerHost != 64 || moveHoldPerBox != 1024 || moveHoldClient != 30*time.Second || moveHoldHop != 25*time.Second || moveCheckEvery != 5*time.Second {
		t.Fatalf("bounds %d %d %v %v %v differ from §25.5's table", moveHoldPerHost, moveHoldPerBox, moveHoldClient, moveHoldHop, moveCheckEvery)
	}
	if moveHoldClient != wakeWaitBound {
		t.Fatalf("a client's hold %v is not wakeWaitBound %v", moveHoldClient, wakeWaitBound)
	}
}

func TestMoveHoldTimeBounds(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	shortMoveBounds(t, 300*time.Millisecond, 100*time.Millisecond)
	if err := s.a.BeginMove(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	hop := waitAsync(t.Context(), s.a.MoveState(s.rt, askReplayable))
	client := waitAsync(t.Context(), s.a.MoveState(s.rt, askClient))
	wantDecision(t, "the hop", hop, edge.MoveRefused)
	if el := time.Since(start); el < 100*time.Millisecond || el > 250*time.Millisecond {
		t.Fatalf("the hop was held %v, want its bound", el)
	}
	wantDecision(t, "the client", client, edge.MoveRefused)
	if el := time.Since(start); el < 300*time.Millisecond {
		t.Fatalf("the client was held %v, want its bound", el)
	}
	// A client that leaves ends its hold and its slot.
	ctx, cancel := context.WithCancel(t.Context())
	gone := waitAsync(ctx, s.a.MoveState(s.rt, askClient))
	cancel()
	wantDecision(t, "a client that left", gone, edge.MoveRefused)
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	if s.a.moves.held != 0 || s.a.moves.hosts[s.rt.Host].held != 0 {
		t.Fatalf("slots left: box %d host %d", s.a.moves.held, s.a.moves.hosts[s.rt.Host].held)
	}
}

func TestMoveHoldCaps(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	if err := s.a.BeginMove(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var waits []<-chan edge.MoveDecision
	for range moveHoldPerHost {
		d := s.a.MoveState(s.rt, askClient)
		if d.Phase != edge.MoveHolding {
			t.Fatalf("hold %d: %+v", len(waits), d)
		}
		waits = append(waits, waitAsync(ctx, d))
	}
	if d := s.a.MoveState(s.rt, askReplayable); d.Phase != edge.MoveRefused {
		t.Fatalf("the 65th: %+v, want today's answer", d)
	}
	// The box cap: other moving hosts' holds fill it (entries made here,
	// as BeginMove's; the cap is the table's alone).
	s.a.mu.Lock()
	for i := 0; s.a.moves.held < moveHoldPerBox; i++ {
		h := &hostMove{phase: moveHolding, changed: make(chan struct{})}
		n := min(moveHoldPerHost, moveHoldPerBox-s.a.moves.held)
		h.held = n
		s.a.moves.held += n
		s.a.moves.hosts["other"+string(rune('a'+i))+".example.com"] = h
	}
	third := registry.Route{Host: "third.example.com", HA: true}
	s.a.moves.hosts[third.Host] = &hostMove{route: third, phase: moveHolding, changed: make(chan struct{})}
	s.a.mu.Unlock()
	if d := s.a.MoveState(third, askClient); d.Phase != edge.MoveRefused {
		t.Fatalf("over the box cap: %+v, want today's answer", d)
	}
	// One slot back: the next request is held again.
	cancel()
	for _, ch := range waits {
		<-ch
	}
	if d := s.a.MoveState(third, askClient); d.Phase != edge.MoveHolding {
		t.Fatalf("under the box cap again: %+v", d)
	}
}

// R3.2 pause points. The ticket is taken under the lock that sets holding,
// so every request crossing BeginMove is either counted or held.
func TestMoveTicketsPausePoints(t *testing.T) {
	t.Run("right after MoveState returns none", func(t *testing.T) {
		s, _ := haServiceEntry(t, "shop.example.com")
		d := s.a.MoveState(s.rt, askClient)
		if d.Done == nil {
			t.Fatal("no ticket")
		}
		if err := s.a.BeginMove(s.rt.Host); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if err := s.a.WaitMoveTickets(ctx, s.rt.Host); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the move did not wait for the ticket: %v", err)
		}
		done := make(chan error, 1)
		go func() { done <- s.a.WaitMoveTickets(t.Context(), s.rt.Host) }()
		time.Sleep(20 * time.Millisecond)
		d.Done()
		d.Done() // twice is once
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if n := s.a.MoveTickets(s.rt.Host); n != 0 {
			t.Fatalf("tickets = %d", n)
		}
	})
	t.Run("after ForwardTarget returns local, until begin counts it", func(t *testing.T) {
		s, _ := haServiceEntry(t, "shop.example.com")
		d := s.a.MoveState(s.rt, askClient)
		if f := s.a.ForwardTarget(t.Context(), s.rt, nil); f.Ref != "" || f.Refuse || f.Unavailable {
			t.Fatalf("ForwardTarget = %+v, want local", f)
		}
		if err := s.a.BeginMove(s.rt.Host); err != nil {
			t.Fatal(err)
		}
		waited := make(chan error, 1)
		wctx, wcancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer wcancel()
		go func() { waited <- s.a.WaitMoveTickets(wctx, s.rt.Host) }()
		select {
		case err := <-waited:
			t.Fatalf("the move went on past a request ForwardTarget sent here: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		inProxy, leave := make(chan struct{}), make(chan struct{})
		var inflight int
		proxy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.a.mu.Lock()
			inflight = s.a.entries[s.rt.Host].inflight
			s.a.mu.Unlock()
			close(inProxy)
			<-leave
		})
		r := edge.WithMoveTicket(httptest.NewRequest(http.MethodGet, "https://shop.example.com/", nil), d.Done)
		served := make(chan bool, 1)
		go func() { served <- s.a.ServeHTTP(httptest.NewRecorder(), r, s.rt, proxy) }()
		<-inProxy
		if err := <-waited; err != nil {
			t.Fatal(err)
		}
		if inflight != 1 {
			t.Fatalf("in flight = %d when the ticket ended, want 1: the request must be counted first", inflight)
		}
		close(leave)
		<-served
	})
	t.Run("while begin waits on a stop", func(t *testing.T) {
		s, e := haServiceEntry(t, "shop.example.com")
		stopping, finish := make(chan struct{}), make(chan struct{})
		var once sync.Once
		prev := s.ctl.stopHook
		s.ctl.stopHook = func(id string, role instancectl.Role) {
			once.Do(func() { close(stopping); <-finish })
			if prev != nil {
				prev(id, role)
			}
		}
		d := s.a.MoveState(s.rt, askClient)
		stopDone := make(chan struct{})
		go func() {
			defer close(stopDone)
			s.stopForTest(e)
		}()
		<-stopping
		ctx, cancel := context.WithCancel(t.Context())
		r := edge.WithMoveTicket(httptest.NewRequestWithContext(ctx, http.MethodGet, "https://shop.example.com/", nil), d.Done)
		served := make(chan struct{})
		go func() {
			s.a.ServeHTTP(httptest.NewRecorder(), r, s.rt, http.NotFoundHandler())
			d.Done() // the edge's own end of the request
			close(served)
		}()
		waitUntil(t, "the request waiting in begin on the stop", func() bool {
			s.a.mu.Lock()
			defer s.a.mu.Unlock()
			return e.state == actStopping && e.haRefused != nil
		})
		short, scancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer scancel()
		if err := s.a.WaitMoveTickets(short, s.rt.Host); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a request waiting in begin was not counted: %v", err)
		}
		cancel()
		<-served
		if err := s.a.WaitMoveTickets(t.Context(), s.rt.Host); err != nil {
			t.Fatal(err)
		}
		close(finish)
		// The stop runs on past finish: its release writes the lock's
		// marker. It must have finished, marker written, before this test
		// returns and its fixture closes; otherwise the marker's PUT fails,
		// is owed into lease's process-wide obligation store, and the next
		// test's acquire settles it against that test's fixture (the stray
		// PUT TestLargeManifestReleaseThenKeep saw on CI, #898).
		<-stopDone
		if !s.stoppedFor(e) {
			t.Fatal("the subtest ended with its stop still running")
		}
		for _, o := range lease.PendingObligations() {
			if strings.HasSuffix(o.Key, s.lockKey()) {
				t.Fatalf("the subtest left a release marker owed for %s", o.Key)
			}
		}
	})
}

// R3.4: one coalesced lock read per host per 5 s; the current owner, or
// this box's placement choice on a marker; refusal otherwise.
func TestConfirmMoveHolderCoalesced(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	clk := &fakeClock{t: time.Now()}
	s.a.now = clk.now
	if err := s.a.BeginMove(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	if err := s.a.SetMoveTaken(s.rt.Host, "b", 4); err != nil {
		t.Fatal(err)
	}
	lockGets := func() int {
		n := 0
		for _, r := range s.fx.Requests() {
			if strings.HasPrefix(r, "GET ") && strings.HasSuffix(r, s.b.Cfg.hibernatePrefix(s.rt.Host)+"/lock.json") {
				n++
			}
		}
		return n
	}
	snap := func() func() boxchoice.WakeSnapshot {
		return func() boxchoice.WakeSnapshot { return placementSnapshot(time.Now()) }
	}
	// The successor still holds: 31 s after the move, a peer caching this
	// box sends a hop. It is named, and twenty such hops cost one read.
	putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(time.Hour)))
	clk.advance(31 * time.Second)
	before, beforeAll := lockGets(), len(s.fx.Requests())
	var wg sync.WaitGroup
	results := make(chan edge.MoveDecision, 20)
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); results <- s.a.ConfirmMoveHolder(t.Context(), s.rt, snap()) }()
	}
	wg.Wait()
	close(results)
	for d := range results {
		if d.Phase != edge.MoveTaken || d.Holder != "b" || d.Gen != 9 {
			t.Fatalf("31 s after: %+v, want b at the lock's generation", d)
		}
	}
	if got := lockGets() - before; got != 1 {
		t.Fatalf("20 hops read the lock %d times, want 1", got)
	}
	// The successor slept: a marker. Within 5 s the old answer stands and
	// nothing is read; after, one read names this box's placement choice
	// (never this box: it is draining).
	putLockFor(t, s.b, s.rt, markerBody(t, "b", "i-b", "", 0, true))
	clk.advance(4 * time.Second)
	if d := s.a.ConfirmMoveHolder(t.Context(), s.rt, snap()); d.Holder != "b" || lockGets()-before != 1 {
		t.Fatalf("within 5 s: %+v, reads %d", d, lockGets()-before)
	}
	clk.advance(time.Second)
	if d := s.a.ConfirmMoveHolder(t.Context(), s.rt, snap()); d.Phase != edge.MoveTaken || d.Holder != "b" || d.Gen != 6 {
		t.Fatalf("on b's marker: %+v, want the placement choice b", d)
	}
	// A third box acquired from the marker: named after the next 5 s.
	putLockFor(t, s.b, s.rt, leaseBody(t, "box/v1;ref=c;iid=i-c;pid=8;ha=1", time.Now().Add(time.Hour)))
	clk.advance(5 * time.Second)
	if d := s.a.ConfirmMoveHolder(t.Context(), s.rt, snap()); d.Phase != edge.MoveTaken || d.Holder != "c" {
		t.Fatalf("after a third box acquired: %+v, want c", d)
	}
	// This box's own lease, or a read that fails: the bounded refusal,
	// also coalesced.
	putLockFor(t, s.b, s.rt, leaseBody(t, "box/v1;ref=a;iid=i-a;pid=99;ha=1", time.Now().Add(time.Hour)))
	clk.advance(5 * time.Second)
	if d := s.a.ConfirmMoveHolder(t.Context(), s.rt, snap()); d.Phase != edge.MoveRefused {
		t.Fatalf("a lock naming this box: %+v, want refused", d)
	}
	reads := lockGets() - before
	if reads != 4 {
		t.Fatalf("lock reads = %d, want 4 (one per 5 s window)", reads)
	}
	for _, r := range s.fx.Requests()[beforeAll:] {
		if strings.Contains(r, "lock.json") && !strings.HasPrefix(r, "GET ") {
			t.Fatalf("the check wrote the lock: %s", r)
		}
	}
	// Not taken: no read at all.
	s.a.EndDrainMoves()
	if d := s.a.ConfirmMoveHolder(t.Context(), s.rt, snap()); d.Phase != edge.MoveRefused || lockGets()-before != reads {
		t.Fatalf("after the drain: %+v", d)
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Fix round 1 (P2): two tickets; a repeated Done of one ends only it.
func TestMoveTicketDoneEndsOnlyItsOwn(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	first, second := s.a.MoveState(s.rt, askClient), s.a.MoveState(s.rt, askClient)
	if first.Done == nil || second.Done == nil || s.a.MoveTickets(s.rt.Host) != 2 {
		t.Fatalf("two tickets: %d", s.a.MoveTickets(s.rt.Host))
	}
	if err := s.a.BeginMove(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	first.Done()
	first.Done()
	first.Done()
	if n := s.a.MoveTickets(s.rt.Host); n != 1 {
		t.Fatalf("after the first ticket ended three times: %d outstanding, want 1", n)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := s.a.WaitMoveTickets(ctx, s.rt.Host); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the move went on with the second request uncounted: %v", err)
	}
	second.Done()
	if err := s.a.WaitMoveTickets(t.Context(), s.rt.Host); err != nil {
		t.Fatal(err)
	}
}

// Fix round 1 (P2): a move belongs to the accepted host lifetime it was
// begun for. Another incarnation, or the hostname reassigned to another
// app, never inherits its holds, refusals, holder or cached check.
func TestMoveBelongsToItsLifetime(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	if err := s.a.BeginMove(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	reincarnated := s.rt
	reincarnated.Incarnation++
	reassigned := s.rt
	reassigned.App = "other"
	others := map[string]registry.Route{"another incarnation": reincarnated, "another app": reassigned}
	held := waitAsync(t.Context(), s.a.MoveState(s.rt, askClient))
	for name, rt := range others {
		for ask, a := range map[string]edge.MoveAsk{"client": askClient, "hop": askHop, "replayable hop": askReplayable} {
			if d := s.a.MoveState(rt, a); d.Phase != edge.MoveNone || d.Done != nil {
				t.Fatalf("holding, %s, %s: %+v, want none (and no ticket: this box holds the other lifetime)", name, ask, d)
			}
		}
	}
	if err := s.a.SetMoveTaken(s.rt.Host, "b", 9); err != nil {
		t.Fatal(err)
	}
	if d := wantDecision(t, "the moved lifetime's hold", held, edge.MoveTaken); d.Holder != "b" {
		t.Fatalf("%+v", d)
	}
	putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(time.Hour)))
	reads := len(s.fx.Requests())
	for name, rt := range others {
		if d := s.a.MoveState(rt, askClient); d.Phase != edge.MoveNone {
			t.Fatalf("taken, %s: %+v, want none", name, d)
		}
		if d := s.a.ConfirmMoveHolder(t.Context(), rt, nil); d.Phase != edge.MoveRefused {
			t.Fatalf("taken, %s: the check answered %+v, want refused", name, d)
		}
	}
	if got := len(s.fx.Requests()) - reads; got != 0 {
		t.Fatalf("another lifetime's check read the store %d times", got)
	}
	if d := s.a.MoveState(s.rt, askClient); d.Phase != edge.MoveTaken || d.Holder != "b" {
		t.Fatalf("the moved lifetime: %+v", d)
	}
	if d := s.a.ConfirmMoveHolder(t.Context(), s.rt, nil); d.Phase != edge.MoveTaken || d.Holder != "b" {
		t.Fatalf("the moved lifetime's check: %+v", d)
	}
	// The cached check is the moved lifetime's only.
	for name, rt := range others {
		if d := s.a.ConfirmMoveHolder(t.Context(), rt, nil); d.Phase != edge.MoveRefused {
			t.Fatalf("%s reused the cached check: %+v", name, d)
		}
	}
}
