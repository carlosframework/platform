package console

// The renewal scheduler's simulation (#852, spec §6.1 "Renewal"): the
// invariants at the top of signin_renew.go, checked over seeded random
// histories.

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// signinSimAcct is the model's view of one account.
type signinSimAcct struct {
	id    int64
	sqid  string
	gated bool // in the database

	// What its next attempts do, set by the driver.
	kind       string        // what the publish does at its GET
	delay      time.Duration // how long a slow one takes
	startDelay time.Duration // between an attempt's making and its start

	cur   *signinSimAttempt
	stray bool // a publish that outlived its attempt is still out

	// While it waits for its next attempt: since when (process time), how
	// long that may take, and whether the wall clock was stepped meanwhile.
	owed             bool
	since            time.Time
	limit            time.Duration
	stepped, forward bool
	fails            int
}

// signinSimAttempt is the model's view of one attempt.
type signinSimAttempt struct {
	a        *signinAttempt
	acct     *signinSimAcct
	kind     string
	deadline time.Time // wall, as begin made it
	until    time.Time // process time by which it must have ended; zero until it starts
	landed   int       // lists landed before it
	hurt     bool      // something else may make it fail
	missed   bool
	removed  bool // its account was found unprotected while it was in flight
	ended    int
}

type signinSim struct {
	t     *testing.T
	w     *signinRenewWorld
	r     *signinRenewer
	clock *atomic.Int64 // how far the wall clock is behind the process's
	quit  chan struct{} // closed at shutdown: no start waits any more

	mu       sync.Mutex
	accts    map[int64]*signinSimAcct
	attempts map[*signinAttempt]*signinSimAttempt
	free     chan struct{} // closed to let the strays go
	wrong    bool          // the console is in another mode
	held     bool          // its SQL connection is held
	armed    bool          // the next pass panics
	stopping bool
	failures int
	bad      []string
	seen     map[string]int
}

func (m *signinSim) violation(format string, args ...any) {
	m.bad = append(m.bad, fmt.Sprintf("%s ", time.Now().Format(time.TimeOnly))+fmt.Sprintf(format, args...))
}

func (m *signinSim) inFlight() (out []*signinSimAttempt) {
	for _, c := range m.accts {
		if c.cur != nil {
			out = append(out, c.cur)
		}
	}
	return out
}

func (m *signinSim) hurtAll() {
	for _, at := range m.inFlight() {
		at.hurt = true
	}
}

func (m *signinSim) bySqid(sqid string) *signinSimAcct {
	for _, c := range m.accts {
		if c.sqid == sqid {
			return c
		}
	}
	return nil
}

// observe is the scheduler's hook; "begin" and "end" come with r.mu held.
func (m *signinSim) observe(event string, a *signinAttempt) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch event {
	case "pass":
		if m.armed {
			m.armed = false
			m.seen["pass panicked"]++
			panic("a pass of the scheduler panicked")
		}
	case "begin":
		m.began(a)
	case "end":
		m.endedOne(a)
	case "start":
		at := m.attempts[a]
		if d := at.acct.startDelay; d > 0 {
			m.mu.Unlock()
			select {
			case <-time.After(d):
			case <-m.quit:
			}
			m.mu.Lock()
		}
		// Invariant a: whatever the clock did since, its context ends at
		// the wall time begin fixed, and a clock set back gives it no more
		// than a whole deadline.
		at.until = time.Now().Add(min(max(at.deadline.Sub(signinWallNow()), 0), signinRenewDeadline))
	}
}

func (m *signinSim) began(a *signinAttempt) {
	now, wall := time.Now(), signinWallNow()
	c := m.accts[a.st.id]
	m.seen["begun"]++
	if c.cur != nil {
		m.violation("b: %s has two attempts in flight", c.sqid)
	}
	if m.r.state[c.id] != a.st || !a.st.protected || a.st.attempt != a {
		m.violation("a: %s's attempt was made for an account not protected, or not marked in flight", c.sqid)
	}
	if m.wrong {
		m.violation("e: %s's attempt was made in another mode", c.sqid)
	}
	if !a.deadline.Equal(a.st.due.Add(signinRenewDeadline)) || a.st.due.After(wall) {
		m.violation("a: %s due %v has the deadline %v at %v", c.sqid, a.st.due, a.deadline, wall)
	}
	if !c.owed {
		c.owed, c.since, c.limit, c.stepped, c.forward = true, now, signinRenewEvery, false, false
	}
	// A second over: the model looks once a second.
	if late := wall.Sub(a.st.due); !c.stepped && late > now.Sub(c.since)+time.Second {
		m.violation("e: %s's attempt was due %v ago, but it has been owed one for %v", c.sqid, late, now.Sub(c.since))
	}
	left := a.deadline.Sub(wall)
	at := &signinSimAttempt{a: a, acct: c, kind: c.kind, deadline: a.deadline, landed: len(m.w.store.lists(c.sqid)), missed: left <= 0}
	if at.missed {
		m.seen["missed"]++
		if !c.forward {
			m.violation("e: %s's attempt was missed, but the clock was not set forward", c.sqid)
		}
	}
	at.hurt = m.held || c.stray || c.startDelay+c.delay >= left
	m.attempts[a], c.cur = at, at
	if len(m.inFlight()) > signinRenewParallel {
		m.hurtAll() // it may wait for a slot
	}
}

func (m *signinSim) endedOne(a *signinAttempt) {
	now, wall := time.Now(), signinWallNow()
	at := m.attempts[a]
	if at.ended++; at.ended > 1 {
		m.violation("c: an attempt of %s ended %d times", at.acct.sqid, at.ended)
		return
	}
	c := at.acct
	c.cur = nil
	c.since, c.stepped, c.forward = now, false, false
	if !a.deadline.Equal(at.deadline) {
		m.violation("a: the deadline of %s's attempt moved from %v to %v", c.sqid, at.deadline, a.deadline)
	}
	if at.kind == "stuck" {
		c.stray = true
	}
	switch {
	case m.stopping && a.st.fails == c.fails && a.st.fails > 0, m.stopping && len(m.w.store.lists(c.sqid)) == at.landed && a.st.fails == 0:
		m.seen["stopped"]++
	case a.st.fails == 0:
		m.seen["succeeded"]++
		c.fails, c.limit = 0, signinRenewEvery
		if at.kind != "ok" && at.kind != "slow" || at.missed || wall.After(at.deadline) || len(m.w.store.lists(c.sqid)) == at.landed {
			m.violation("a: %s's attempt (%s, missed %v) succeeded at %v, its deadline %v", c.sqid, at.kind, at.missed, wall, at.deadline)
		}
	case a.st.fails == c.fails+1 && !m.stopping:
		m.seen["failed "+at.kind]++
		m.failures++
		c.fails, c.limit = a.st.fails, signinRenewRetry
		if !at.hurt && (at.kind == "ok" || at.kind == "slow") {
			m.violation("d: %s's attempt failed with nothing in its way", c.sqid)
		}
	default:
		m.violation("c: %s's attempt left %d failures after %d (stopping %v)", c.sqid, a.st.fails, c.fails, m.stopping)
	}
	if at.removed {
		m.seen["removed in flight"]++
	}
}

// stage is what the publish does: the seam every attempt passes.
func (m *signinSim) stage(ctx context.Context, sqid, stage string) error {
	m.mu.Lock()
	c := m.bySqid(sqid)
	at, free := c.cur, m.free
	if at == nil || stage != "slot" && stage != "get" {
		m.mu.Unlock()
		return ctx.Err()
	}
	if stage == "slot" {
		if d, ok := ctx.Deadline(); !ok || !d.Equal(at.until) {
			m.violation("a: %s's attempt runs until %v, want %v", sqid, d, at.until)
		}
		m.mu.Unlock()
		return nil
	}
	kind, delay := at.kind, c.delay
	m.mu.Unlock()
	switch kind {
	case "slow":
		return signinSleep(ctx, delay)
	case "failing":
		return errors.New("the store is down")
	case "hanging":
		<-ctx.Done()
		return ctx.Err()
	case "stuck": // a call that ignores its context
		<-free
	case "panicking":
		panic("a publish panicked")
	}
	return nil
}

// check holds the scheduler to the model, with everything at rest.
func (m *signinSim) check() {
	m.r.mu.Lock()
	defer m.r.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for _, c := range m.accts {
		st := m.r.state[c.id]
		if at := c.cur; at != nil {
			if st != at.a.st || st == nil || st.attempt != at.a {
				m.violation("b: %s has an attempt in flight, and its state was dropped", c.sqid)
				continue
			}
			at.removed = at.removed || !st.protected
			if !at.until.IsZero() && now.After(at.until.Add(signinRenewUnwind)) {
				m.violation("c: %s's attempt (%s) has not ended %v after its deadline", c.sqid, at.kind, now.Sub(at.until))
			}
			continue
		}
		if st == nil {
			c.owed, c.fails = false, 0
			continue
		}
		if st.attempt != nil || !st.protected {
			m.violation("b: %s has the state %+v with no attempt in flight", c.sqid, *st)
		}
		if !c.owed {
			c.owed, c.since, c.limit, c.stepped, c.forward = true, now, signinRenewEvery, false, false
		}
		// Two polls over: a pass that panicked costs one.
		if waited := now.Sub(c.since); !m.wrong && waited > c.limit+2*signinRenewPoll {
			m.violation("d: %s has waited %v for an attempt, want at most %v", c.sqid, waited, c.limit)
		}
	}
}

// step is one random change of the world.
func (m *signinSim) step(rng *rand.Rand, release *func()) {
	ids := slices.Sorted(func(yield func(int64) bool) {
		for id := range m.accts {
			if !yield(id) {
				return
			}
		}
	})
	c := m.accts[ids[rng.IntN(len(ids))]]
	n := rng.IntN(13)
	if n < 3 { // a gate turned on or off, which the next refresh reads
		state := map[bool]string{true: "off", false: "on"}[c.gated]
		if _, err := m.w.st.db.Exec(`UPDATE signin_gates SET state = ?, done_gen = gen WHERE account_id = ?`, state, c.id); err != nil {
			m.t.Fatal(err)
		}
		c.gated = !c.gated
		return
	}
	if n == 3 { // the console's one SQL connection
		if *release != nil {
			(*release)()
			*release = nil
		} else {
			*release = holdSigninConn(m.t, m.r.s.store)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch n {
	case 3:
		m.held = *release != nil
		m.hurtAll()
	case 4: // the wall clock stepped
		by := []time.Duration{2 * time.Second, 11 * time.Second, time.Minute, time.Hour}[rng.IntN(4)]
		back := rng.IntN(2) == 0
		if !back {
			by = -by
		}
		m.clock.Add(int64(by))
		m.hurtAll()
		for _, c := range m.accts {
			c.stepped, c.forward = true, c.forward || !back
			if back {
				c.since = time.Now()
			}
		}
	case 5: // into another record-lifecycle mode, or back
		m.wrong = !m.wrong
		g := m.r.s.cutover
		g.mu.Lock()
		g.state = map[bool]cutoverState{true: cutoverBefore, false: cutoverDraining}[m.wrong]
		g.mu.Unlock()
		m.hurtAll()
		if !m.wrong {
			for _, c := range m.accts {
				c.since, c.stepped, c.forward = time.Now(), false, false
			}
		}
	case 6:
		m.armed = true
	case 7: // the strays come home
		close(m.free)
		m.free = make(chan struct{})
		for _, c := range m.accts {
			c.stray = false
			if c.cur != nil && c.cur.kind == "stuck" { // came home in time
				c.cur.kind, c.cur.hurt = "ok", true
			}
		}
	default: // what an account's attempts do from now on
		kinds := []string{"ok", "ok", "slow", "slow", "failing", "hanging", "stuck", "panicking"}
		c.kind, c.delay, c.startDelay = kinds[rng.IntN(len(kinds))], 0, 0
		if c.kind == "slow" {
			c.delay = time.Duration(1+rng.IntN(11)) * time.Second
		}
		if rng.IntN(3) == 0 {
			c.startDelay = time.Duration(1+rng.IntN(13)) * time.Second
		}
		if c.cur != nil {
			c.cur.hurt = true // its delays just changed
		}
	}
}

// run is one history: steps random changes a few seconds apart, then the
// console stopped with attempts in flight. It answers what it saw.
func (m *signinSim) run(seed uint64, steps int) map[string]int {
	rng := rand.New(rand.NewPCG(seed, 852))
	srv, err := NewServer(Config{Releases: m.w.store, Key: m.w.priv, ReleasePub: m.w.pub}, m.w.open(m.t))
	if err != nil {
		m.t.Fatal(err)
	}
	m.r = newSigninRenewer(srv)
	m.r.observe = m.observe
	useSigninStage(m.t, m.stage)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.r.loop(ctx) }()

	var release func()
	advance := func(seconds int) bool {
		for range seconds {
			signinBubbleWait(time.Second)
			synctest.Wait()
			if m.check(); len(m.bad) > 0 {
				return false
			}
		}
		return true
	}
	wait := func(step int) bool {
		n := 1 + rng.IntN(12)
		if step%20 == 19 {
			n = 190 // long enough for a healthy account's next
		}
		return advance(n)
	}
	for i := 0; i < steps && wait(i); i++ {
		m.step(rng, &release)
		synctest.Wait()
		if m.check(); len(m.bad) > 0 {
			break
		}
	}
	if release != nil {
		release()
	}
	m.mu.Lock()
	stoppedIn := len(m.bad) == 0 && !m.wrong
	for _, c := range m.accts { // in flight at shutdown
		c.kind, c.startDelay, c.stepped, c.forward = "hanging", 0, true, true
	}
	m.hurtAll()
	m.mu.Unlock()
	if stoppedIn {
		m.clock.Add(-int64(signinRenewEvery + time.Second))
		signinBubbleWait(signinRenewPoll + time.Second)
		synctest.Wait()
	}
	m.mu.Lock()
	m.stopping = true
	m.mu.Unlock()
	at := time.Now()
	cancel()
	close(m.quit)
	<-done
	if took := time.Since(at); took > signinRenewUnwind {
		m.violation("c: the scheduler took %v to stop", took)
	}
	m.mu.Lock()
	close(m.free)
	for _, a := range m.attempts {
		if a.ended != 1 {
			m.violation("c: an attempt of %s (%s) ended %d times, want once", a.acct.sqid, a.kind, a.ended)
		}
	}
	if n := m.w.store.serialPuts(); n > 1 {
		m.violation("%d start-up serial bumps, want one at most", n)
	}
	m.mu.Unlock()
	synctest.Wait()
	return m.seen
}

// TestSigninRenewalSimulation runs the real scheduler, over the real
// publisher and database, through seeded random histories on fake time:
// gates turned on and off under the refresh; publishes that are slow, fail,
// hang, outlive their context and panic; attempts held up between their
// making and their start; the SQL connection held; the wall clock set back
// and forward; another lifecycle mode; a panic in the scheduler's own pass;
// and shutdown. It checks invariants a to f after every second and every
// change. The driver draws every choice from the seed, at rest; no check
// depends on the order goroutines run in within one instant.
func TestSigninRenewalSimulation(t *testing.T) {
	seen := map[string]int{}
	for seed := range uint64(12) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				logs := &signinLogBuf{}
				restore := captureLogTo(logs)
				defer restore()
				gated := map[int64]string{}
				accts := map[int64]*signinSimAcct{}
				for i, sqid := range mirrorSqids(7) {
					id := int64(7 + i)
					gated[id] = sqid
					accts[id] = &signinSimAcct{id: id, sqid: sqid, gated: true, kind: "ok"}
				}
				m := &signinSim{t: t, w: newSigninRenewWorld(t, gated), quit: make(chan struct{}), free: make(chan struct{}),
					accts: accts, attempts: map[*signinAttempt]*signinSimAttempt{}, seen: map[string]int{}}
				m.clock = useSigninSteppableClock(t)
				for k, n := range m.run(seed, 100) {
					seen[k] += n
				}
				for _, b := range m.bad {
					t.Error(b)
				}
				if n := strings.Count(logs.String(), "console: sign-in list renewal for "); n != m.failures {
					t.Errorf("%d failure lines, want %d: one for each", n, m.failures)
				}
			})
		})
	}
	t.Logf("saw %v", seen)
	if t.Failed() {
		return
	}
	for _, k := range []string{"succeeded", "missed", "stopped", "pass panicked", "removed in flight",
		"failed failing", "failed hanging", "failed stuck", "failed panicking", "failed slow"} {
		if seen[k] == 0 {
			t.Errorf("no history saw %q", k)
		}
	}
}

// TestSigninRenewFailureLogsTheRealRetry (branch review P3 #9): a failed
// attempt's log says when the next one is due: 15 seconds after an attempt
// that ran, at once after one that missed its deadline before it started.
func TestSigninRenewFailureLogsTheRealRetry(t *testing.T) {
	for _, c := range []struct {
		missed bool
		want   string
	}{{false, "retrying in 15 s"}, {true, "retrying in 0 s"}} {
		r := &signinRenewer{state: map[int64]*signinRenewState{}}
		st := &signinRenewState{id: 1, sqid: "bab", protected: true}
		a := &signinAttempt{st: st, sqid: "bab", deadline: signinWallNow().Add(time.Hour)}
		st.attempt = a
		r.state[1] = st
		var logs strings.Builder
		restore := captureLogTo(&logs)
		r.end(context.Background(), a, signinPublished{}, errors.New("put failed"), c.missed)
		restore()
		if !strings.Contains(logs.String(), c.want) {
			t.Errorf("missed %v: the log %q does not say %q", c.missed, logs.String(), c.want)
		}
	}
}
