package edge

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/certwarm"
	"github.com/carlosframework/platform/internal/release"
)

// #443. The CA validates a name from several places at once, and DNS for a
// platform name answers with whichever edge is nearest each of them, so some
// validations arrive at an edge that is not the issuer. That edge can answer
// only for names it knows, and it learns another box's names from its home map
// poll. A name the issuer has just minted is not in that map yet, so an order
// placed straight away fails before the other edges have had a chance to
// learn the name. The fix holds a NEW order until one poll interval (and a
// margin) has passed since the issuer first saw the name.

// clockAt is a settable test clock.
type clockAt struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clockAt) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clockAt) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// settleEdge is the issuer of a two-box deployment: it serves own from its
// registry and holds the issuer lease, and box "betty" publishes homed.
func settleEdge(t *testing.T, own []string, homed ...string) (*Edge, *homeMap) {
	t.Helper()
	e := testIssuerEdge(own...)
	e.issuer = func() (context.Context, bool) { return context.Background(), true }
	m := newHomeMap(release.NewDirStore(t.TempDir()), "annie")
	homedOn(t, m, "betty", "2.2.2.2", homed...)
	e.homes.Store(m)
	return e, m
}

// mint adds host to the edge's registry the way a reload does: a new map
// behind a new pointer.
func mint(e *Edge, host string) {
	next := map[string]upstream{}
	for h, u := range e.current() {
		next[h] = u
	}
	next[host] = upstream{}
	e.upstreams.Store(&next)
}

func TestHostPolicyHoldsANameItHasJustMinted(t *testing.T) {
	clk := &clockAt{t: time.Unix(1_800_000_000, 0)}
	e, _ := settleEdge(t, []string{"old.test"}, "remote-old.test")
	pol := e.issuerHostPolicyAt(clk.now)

	for _, h := range []string{"old.test", "remote-old.test"} {
		if err := pol(context.Background(), h); err != nil {
			t.Fatalf("%s was there when the policy was built: want no hold, got %v", h, err)
		}
	}

	mint(e, "new.test")
	err := pol(context.Background(), "new.test")
	if !errors.Is(err, errNameSettling) {
		t.Fatalf("a name minted a moment ago = %v, want errNameSettling", err)
	}
	var se *settlingError
	if !errors.As(err, &se) || se.left != nameSettleWindow() {
		t.Fatalf("settling error = %#v, want the whole window (%s) left", err, nameSettleWindow())
	}

	clk.advance(nameSettleWindow() - time.Second)
	if err := pol(context.Background(), "new.test"); !errors.Is(err, errNameSettling) {
		t.Fatalf("one second before the window ends = %v, want still settling", err)
	}
	clk.advance(time.Second)
	if err := pol(context.Background(), "new.test"); err != nil {
		t.Fatalf("after the window: want the order allowed, got %v", err)
	}
}

// The window covers the box that is slowest to learn the name, and that box
// polls on its own phase, so it must be at least one home map poll.
func TestNameSettleWindowCoversAHomeMapPoll(t *testing.T) {
	if nameSettleWindow() <= homeMapInterval {
		t.Fatalf("window %s must be longer than the home map poll %s", nameSettleWindow(), homeMapInterval)
	}
}

// A name homed on ANOTHER box reaches the issuer through its own home map
// poll, and a third box may still be a poll behind it, so it is held too.
func TestHostPolicyHoldsANameAnotherBoxHasJustPublished(t *testing.T) {
	clk := &clockAt{t: time.Unix(1_800_000_000, 0)}
	e, m := settleEdge(t, []string{"old.test"}, "remote-old.test")
	pol := e.issuerHostPolicyAt(clk.now)

	homedOn(t, m, "betty", "2.2.2.2", "remote-old.test", "remote-new.test")
	if err := pol(context.Background(), "remote-new.test"); !errors.Is(err, errNameSettling) {
		t.Fatalf("a name another box just published = %v, want errNameSettling", err)
	}
	if err := pol(context.Background(), "remote-old.test"); err != nil {
		t.Fatalf("an old remote name must not be held by a new map: %v", err)
	}
	clk.advance(nameSettleWindow())
	if err := pol(context.Background(), "remote-new.test"); err != nil {
		t.Fatalf("after the window: want the order allowed, got %v", err)
	}
}

// One box, nobody else to wait for: a new name is ordered at once, as before.
func TestHostPolicyDoesNotHoldWithoutAnotherEdge(t *testing.T) {
	clk := &clockAt{t: time.Unix(1_800_000_000, 0)}
	e := testIssuerEdge("old.test")
	e.issuer = func() (context.Context, bool) { return context.Background(), true }
	m := newHomeMap(release.NewDirStore(t.TempDir()), "annie")
	homedOn(t, m, "annie", "1.1.1.1", "old.test") // only this box's own file
	e.homes.Store(m)
	pol := e.issuerHostPolicyAt(clk.now)

	mint(e, "new.test")
	if err := pol(context.Background(), "new.test"); err != nil {
		t.Fatalf("single-edge deployment: want no hold, got %v", err)
	}

	// No home map at all (no deployment store): today's behaviour, too.
	e2 := testIssuerEdge("old.test")
	pol2 := e2.issuerHostPolicyAt(clk.now)
	mint(e2, "new.test")
	if err := pol2(context.Background(), "new.test"); err != nil {
		t.Fatalf("no home map: want no hold, got %v", err)
	}
}

// The hold is the issuer's alone and comes after the two existing refusals:
// a non-issuer still says errNotIssuer and a stranger is still unknown.
func TestHostPolicySettleComesAfterTheExistingRefusals(t *testing.T) {
	clk := &clockAt{t: time.Unix(1_800_000_000, 0)}
	e, _ := settleEdge(t, []string{"old.test"}, "remote-old.test")
	pol := e.issuerHostPolicyAt(clk.now)
	mint(e, "new.test")

	if err := pol(context.Background(), "stranger.test"); err == nil || errors.Is(err, errNameSettling) {
		t.Fatalf("unknown host = %v, want the registry refusal", err)
	}
	e.issuer = func() (context.Context, bool) { return nil, false }
	if err := pol(context.Background(), "new.test"); !errors.Is(err, errNotIssuer) {
		t.Fatalf("non-issuer = %v, want errNotIssuer", err)
	}
}

// A name that leaves and comes back (a move away and back) is new again.
func TestHostPolicyHoldsANameThatReturns(t *testing.T) {
	clk := &clockAt{t: time.Unix(1_800_000_000, 0)}
	e, _ := settleEdge(t, []string{"old.test", "mover.test"}, "remote-old.test")
	pol := e.issuerHostPolicyAt(clk.now)
	if err := pol(context.Background(), "mover.test"); err != nil {
		t.Fatalf("baseline name: %v", err)
	}
	gone := map[string]upstream{"old.test": {}}
	e.upstreams.Store(&gone)
	if err := pol(context.Background(), "old.test"); err != nil { // rebuild without mover
		t.Fatalf("old.test: %v", err)
	}
	clk.advance(time.Hour)
	mint(e, "mover.test")
	if err := pol(context.Background(), "mover.test"); !errors.Is(err, errNameSettling) {
		t.Fatalf("a name that came back = %v, want errNameSettling", err)
	}
}

// The warm meets the hold as "not yet", not as a failed order: no hourly
// backoff, no failure record, no order budget spent, and a pass soon after
// the window ends.
func TestWarmWaitsOutASettlingNameWithoutFailing(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	settled := false
	calls := 0
	w := newCertWarm(
		func() []string { return []string{"new.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			calls++
			if !settled {
				return nil, &settlingError{left: 20 * time.Second}
			}
			return &tls.Certificate{}, nil
		},
		func(string) bool { return true },
		nil,
		store,
	)
	delay := w.pass()
	if delay > 20*time.Second+warmSettleSlack || delay < 20*time.Second {
		t.Fatalf("pass returned %s, want the time left in the window (20s, plus at most %s)", delay, warmSettleSlack)
	}
	w.mu.Lock()
	until, backing := w.nextAttempt["new.test"]
	orders := len(w.recentOrders)
	w.mu.Unlock()
	if backing && time.Until(until) > time.Minute {
		t.Fatalf("a settling name was put on a %s backoff", time.Until(until).Round(time.Second))
	}
	if orders != 0 {
		t.Fatalf("a held order spent %d of the order budget", orders)
	}
	if keys, _ := store.List(context.Background(), certwarm.Prefix); len(keys) != 0 {
		t.Fatalf("a held order wrote a failure record: %v", keys)
	}

	settled = true
	w.mu.Lock()
	delete(w.nextAttempt, "new.test") // the window has passed
	w.mu.Unlock()
	w.pass()
	w.mu.Lock()
	warmed := w.warmed["new.test"]
	w.mu.Unlock()
	if !warmed || calls != 2 {
		t.Fatalf("after the window: warmed=%v calls=%d, want the order placed", warmed, calls)
	}
}

// Round 1 (Astra, P1): a pass that runs for some other reason while a name is
// held skips that name on its backoff floor, and must still come back when
// the hold ends rather than in an hour.
func TestWarmKeepsAHoldsDeadlineThroughAnUnrelatedPass(t *testing.T) {
	clk := &clockAt{t: time.Unix(1_800_000_000, 0)}
	holdUntil := clk.now().Add(45 * time.Second)
	w := newCertWarm(
		func() []string { return []string{"held.test", "other.test"} },
		func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if h.ServerName == "held.test" && clk.now().Before(holdUntil) {
				return nil, &settlingError{left: holdUntil.Sub(clk.now())}
			}
			return &tls.Certificate{}, nil
		},
		func(string) bool { return true },
		nil,
		nil,
	)
	w.now = clk.now
	if d := w.pass(); d != 45*time.Second+warmSettleSlack {
		t.Fatalf("first pass = %s, want the hold (45s) plus slack", d)
	}
	clk.advance(20 * time.Second)
	if d := w.pass(); d != 25*time.Second+warmSettleSlack {
		t.Fatalf("a pass during the hold = %s, want the 25s left plus slack, not %s", d, warmInterval)
	}
	clk.advance(25*time.Second + warmSettleSlack)
	w.pass()
	w.mu.Lock()
	warmed := w.warmed["held.test"]
	w.mu.Unlock()
	if !warmed {
		t.Fatal("the held name was not ordered once its hold ended")
	}
	if d := w.pass(); d != warmInterval {
		t.Fatalf("after the hold = %s, want the hourly pass", d)
	}
}

// Two holds with different deadlines: the pass comes back for the earlier,
// then for the later.
func TestWarmComesBackForEachHold(t *testing.T) {
	clk := &clockAt{t: time.Unix(1_800_000_000, 0)}
	start := clk.now()
	until := map[string]time.Time{
		"a.test": start.Add(10 * time.Second),
		"b.test": start.Add(40 * time.Second),
	}
	w := newCertWarm(
		func() []string { return []string{"a.test", "b.test"} },
		func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if u := until[h.ServerName]; clk.now().Before(u) {
				return nil, &settlingError{left: u.Sub(clk.now())}
			}
			return &tls.Certificate{}, nil
		},
		func(string) bool { return true },
		nil,
		nil,
	)
	w.now = clk.now
	if d := w.pass(); d != 10*time.Second+warmSettleSlack {
		t.Fatalf("first pass = %s, want the earlier hold (10s) plus slack", d)
	}
	clk.advance(10*time.Second + warmSettleSlack)
	if d := w.pass(); d != 28*time.Second+warmSettleSlack {
		t.Fatalf("second pass = %s, want the later hold's 28s left plus slack", d)
	}
}

// A name already warmed (a renewal re-arm) that is held is not charged to
// the order budget and is not marked failed.
func TestWarmHeldReArmSpendsNoBudget(t *testing.T) {
	held := false
	w := newCertWarm(
		func() []string { return []string{"warm.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			if held {
				return nil, &settlingError{left: 30 * time.Second}
			}
			return &tls.Certificate{}, nil
		},
		func(string) bool { return true },
		nil,
		nil,
	)
	w.pass()
	w.mu.Lock()
	before := len(w.recentOrders)
	w.mu.Unlock()
	held = true
	w.pass()
	w.mu.Lock()
	after := len(w.recentOrders)
	w.mu.Unlock()
	if after != before {
		t.Fatalf("a held re-arm changed the order stamps %d -> %d", before, after)
	}
}

// When the boot refresh failed, the map starts empty; the first snapshot
// that is read is a baseline, not news about every name in it.
func TestHostPolicyTakesTheFirstReadSnapshotAsABaseline(t *testing.T) {
	clk := &clockAt{t: time.Unix(1_800_000_000, 0)}
	e := testIssuerEdge("old.test")
	e.issuer = func() (context.Context, bool) { return context.Background(), true }
	m := newHomeMap(release.NewDirStore(t.TempDir()), "annie") // never refreshed
	e.homes.Store(m)
	pol := e.issuerHostPolicyAt(clk.now)

	homedOn(t, m, "betty", "2.2.2.2", "remote.test")
	if err := pol(context.Background(), "remote.test"); err != nil {
		t.Fatalf("a name in the first snapshot read = %v, want no hold", err)
	}
	homedOn(t, m, "betty", "2.2.2.2", "remote.test", "remote-new.test")
	if err := pol(context.Background(), "remote-new.test"); !errors.Is(err, errNameSettling) {
		t.Fatalf("a name in a later snapshot = %v, want errNameSettling", err)
	}
}

// A wake arriving while the name settles must not trigger a pass that would
// only meet the hold again; the warm already has its own pass coming.
func TestWarmDoesNotTreatASettlingNameAsNew(t *testing.T) {
	w := newCertWarm(
		func() []string { return []string{"new.test"} },
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return nil, &settlingError{left: 30 * time.Second}
		},
		func(string) bool { return true },
		nil,
		nil,
	)
	w.pass()
	if w.hasNewHost() {
		t.Fatal("a settling name read as new: every reload in the fleet would rerun the pass")
	}
}

// Round 2 (Astra, P1): a hold that ends WHILE a pass is still running (here,
// another host's order takes 30 s) must still bring the pass back for the
// held name, not leave it for the hourly pass.
func TestWarmRetriesAHoldThatEndsDuringAPass(t *testing.T) {
	clk := &clockAt{t: time.Unix(1_800_000_000, 0)}
	holdUntil := clk.now().Add(45 * time.Second)
	slowFirst := true
	w := newCertWarm(
		func() []string { return []string{"held.test", "slow.test"} },
		func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			switch h.ServerName {
			case "held.test":
				if clk.now().Before(holdUntil) {
					return nil, &settlingError{left: holdUntil.Sub(clk.now())}
				}
			case "slow.test":
				if slowFirst {
					return nil, &settlingError{left: 20 * time.Second}
				}
				clk.advance(30 * time.Second) // the order itself takes 30 s
			}
			return &tls.Certificate{}, nil
		},
		func(string) bool { return true },
		nil,
		nil,
	)
	w.now = clk.now
	w.pass() // t=0: both held
	clk.advance(20 * time.Second)
	slowFirst = false
	d := w.pass() // t=20: skips held.test, orders slow.test until t=50
	if d > warmSettleSlack {
		t.Fatalf("the hold ended during the pass; next pass in %s, want at most %s", d, warmSettleSlack)
	}
	clk.advance(d)
	w.pass()
	w.mu.Lock()
	warmed := w.warmed["held.test"]
	w.mu.Unlock()
	if !warmed {
		t.Fatal("held.test was not ordered on the pass after its hold ended")
	}
}

// An owed name the order cap defers is handed to the cap's own schedule:
// the pass comes back after warmCappedDelay, not in a tight loop.
func TestWarmHandsADueHoldToTheCap(t *testing.T) {
	clk := &clockAt{t: time.Unix(1_800_000_000, 0)}
	var hosts []string
	for i := range warmOrdersPerPass {
		hosts = append(hosts, "fill"+string(rune('a'+i))+".test")
	}
	hosts = append(hosts, "zheld.test") // sorted last: the cap reaches it
	held := true
	w := newCertWarm(
		func() []string { return hosts },
		func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if h.ServerName == "zheld.test" && held {
				return nil, &settlingError{left: 10 * time.Second}
			}
			return &tls.Certificate{}, nil
		},
		func(string) bool { return true },
		nil,
		nil,
	)
	w.now = clk.now
	// First pass: zheld.test alone, so it is held (owed) with the budget
	// untouched.
	all := hosts
	hosts = []string{"zheld.test"}
	w.pass()
	hosts = all
	held = false
	clk.advance(10 * time.Second)
	// Now the fills spend the whole budget before zheld.test is reached.
	if d := w.pass(); d != warmCappedDelay {
		t.Fatalf("capped pass with a due hold = %s, want the cap's %s", d, warmCappedDelay)
	}
	w.mu.Lock()
	_, owed := w.settleUntil["zheld.test"]
	w.mu.Unlock()
	if owed {
		t.Fatal("a due hold the cap deferred is still owed: it would shorten every later pass")
	}
}

// The guard: across random hold deadlines, order durations and pass
// timings, after every pass each name that is still held or due is owed a
// pass no later than its deadline (plus slack), and every name is
// eventually warmed.
func TestWarmOwedRetryInvariantSimulation(t *testing.T) {
	for seed := range int64(300) {
		rng := rand.New(rand.NewPCG(uint64(seed), 7))
		clk := &clockAt{t: time.Unix(1_800_000_000, 0)}
		n := 2 + rng.IntN(5)
		names := make([]string, n)
		until := map[string]time.Time{}
		cost := map[string]time.Duration{}
		for i := range names {
			names[i] = fmt.Sprintf("h%d.test", i)
			until[names[i]] = clk.now().Add(time.Duration(rng.IntN(90)) * time.Second)
			cost[names[i]] = time.Duration(rng.IntN(40)) * time.Second
		}
		w := newCertWarm(
			func() []string { return names },
			func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
				if u := until[h.ServerName]; clk.now().Before(u) {
					return nil, &settlingError{left: u.Sub(clk.now())}
				}
				clk.advance(cost[h.ServerName])
				return &tls.Certificate{}, nil
			},
			func(string) bool { return true },
			nil,
			nil,
		)
		w.now = clk.now
		for step := 0; step < 50; step++ {
			d := w.pass()
			now := clk.now()
			w.mu.Lock()
			for _, h := range names {
				if w.warmed[h] {
					continue
				}
				due := max(until[h].Sub(now), 0) + warmSettleSlack
				if d > due {
					w.mu.Unlock()
					t.Fatalf("seed %d step %d: next pass in %s, but %s is owed one within %s", seed, step, d, h, due)
				}
			}
			done := len(w.warmed) == n
			w.mu.Unlock()
			if done {
				break
			}
			// Sometimes an unrelated wake runs a pass early.
			if rng.IntN(3) == 0 {
				d = time.Duration(rng.Int64N(int64(d) + 1))
			}
			clk.advance(d)
		}
		w.mu.Lock()
		got := len(w.warmed)
		w.mu.Unlock()
		if got != n {
			t.Fatalf("seed %d: %d of %d names warmed after 50 passes", seed, got, n)
		}
	}
}
