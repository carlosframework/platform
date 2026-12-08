package authority

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// simCoverage counts the cases the simulation must reach, across all
// seeds, so a passing run is not a vacuous one.
type simCoverage struct {
	lapseInCallThenInstall int // a lapse first seen inside a GET or a store call, then an install in the same tick (R2 P1)
	renew304AfterLapse     int // a 304 renewal in a tick whose commit cut a lapse or expiry
	accept200AfterLapse    int // an accepted 200 in a tick whose commit cut a lapse or expiry
	expiredInTick          int // an object expiring inside a tick (held, or a candidate refused as expired)
	doomedCut              int // a flight registered before a lapse, then cut
	refused200             int // a 200 that installed nothing

	// Watchdog mode only.
	watchCuts       int // the watchdog cut at a lapse instant
	watchCutsInTick int // ... while a tick was in a hung or slow call
}

// rows are the cases each mode must reach.
func (c simCoverage) rows(watchdog bool) map[string]int {
	if watchdog {
		return map[string]int{
			"watchdog cut":                c.watchCuts,
			"watchdog cut inside a tick":  c.watchCutsInTick,
			"doomed flight cut (watched)": c.doomedCut,
		}
	}
	return map[string]int{
		"lapse in a call, then install": c.lapseInCallThenInstall,
		"304 renewal after a lapse":     c.renew304AfterLapse,
		"accepted 200 after a lapse":    c.accept200AfterLapse,
		"object expiring in a tick":     c.expiredInTick,
		"doomed flight cut":             c.doomedCut,
		"refused 200":                   c.refused200,
	}
}

// TestLeaseInvariantSimulation checks plan stopping rule 2: if the lease
// condition is false at any instant t, every flight registered before t
// is cut before the Reader exposes any renewed lease. One goroutine and
// a seeded source, so a run is a function of its seed:
// INFERENCE_SIM_SEED=n replays seed n.
//
// Each seed runs in two modes. "tick" has no watchdog, so commit alone
// must keep the invariant. "watchdog" runs the lapse watchdog as Run
// does, lets reads and store calls hang for up to 40 minutes, and checks
// the stronger property: the cut happens at the lapse instant, so no
// flight is live while Serving refuses, outside a region that holds the
// Reader's heldMu.
func TestLeaseInvariantSimulation(t *testing.T) {
	const steps = 400
	var seeds []uint64
	full := false
	if s := os.Getenv("INFERENCE_SIM_SEED"); s != "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatalf("INFERENCE_SIM_SEED: %v", err)
		}
		seeds = []uint64{n}
	} else {
		n := uint64(200)
		if testing.Short() {
			n = 20
		}
		full = n == 200
		for i := uint64(1); i <= n; i++ {
			seeds = append(seeds, i)
		}
	}
	floor := 0
	switch {
	case full:
		floor = 50
	case len(seeds) > 1:
		floor = 5 // -short: 20 seeds
	}
	for _, watchdog := range []bool{false, true} {
		mode := map[bool]string{false: "tick", true: "watchdog"}[watchdog]
		var cov simCoverage
		for _, seed := range seeds {
			newSimWorld(t, seed, &cov, watchdog).run(steps)
		}
		rows := cov.rows(watchdog)
		for _, k := range slices.Sorted(maps.Keys(rows)) {
			t.Logf("coverage (%s): %-32s %d", mode, k, rows[k])
		}
		for _, k := range slices.Sorted(maps.Keys(rows)) {
			if rows[k] < floor {
				t.Errorf("coverage (%s): %s reached %d times over %d seeds, want at least %d", mode, k, rows[k], len(seeds), floor)
			}
		}
	}
}

// simWorld is one seeded run: a fake clock that moves only in advance,
// a simBucket, a fakeState, the fake cutter as the flight registry, a
// publisher, and a Reader for box-1.
type simWorld struct {
	t      *testing.T
	seed   uint64
	rng    *rand.Rand
	clock  *fakeClock
	bucket *simBucket
	state  *fakeState
	cut    *fakeCutter
	pub    *testPublisher
	r      *Reader
	cov    *simCoverage
	base   Object // the full content; a change publishes a subset of it
	// watchdog runs the lapse watchdog, allows hangs and applies the
	// at-the-instant oracle.
	watchdog bool

	step    int
	actions []string
	doomed  map[int]bool

	// The oracle's memory and this tick's observations.
	lastServing  error
	lastCheck    time.Time
	inTick       bool
	inCall       bool
	lapsedInCall bool
	// lapseCut: the held state was cut for a lapse or expiry; cleared
	// when a tick installs another.
	lapseCut    bool
	expiredTick bool

	// Scripted latencies for the next state call of a method, and for
	// the next cut.
	stateLatency map[string]time.Duration
	cutLatency   time.Duration
}

const simBox = "box-1"

func newSimWorld(t *testing.T, seed uint64, cov *simCoverage, watchdog bool) *simWorld {
	pub, priv := testKey(1)
	w := &simWorld{
		t:            t,
		seed:         seed,
		rng:          rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		clock:        newFakeClock(at(0)),
		state:        newFakeState(),
		cut:          newFakeCutter(),
		cov:          cov,
		doomed:       map[int]bool{},
		stateLatency: map[string]time.Duration{},
		watchdog:     watchdog,
	}
	w.bucket = newSimBucket(w.clock, w.spendInCall)
	w.pub = newTestPublisher(t, priv, w.bucket)
	w.base = viewFixture(t)
	w.base.GatewayBox = simBox
	r, err := NewReader(ReaderConfig{Store: w.bucket, Pub: pub, BoxLabel: simBox, State: w.state, Now: w.clock.Now, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	r.afterFunc = w.clock.AfterFunc
	w.r = r
	if watchdog {
		r.startWatch(w.cut)
	}
	w.state.setHook(func(method string) {
		if d, ok := w.stateLatency[method]; ok && w.inTick {
			delete(w.stateLatency, method)
			if d >= hangFrom {
				// A hung call that ignored its deadline, then failed.
				w.state.fail(method, context.DeadlineExceeded)
			}
			w.spendInCall(d)
		}
	})
	// A cut always runs with heldMu held (commit or the watchdog), so the
	// clock is held while it spends time: a timer that falls due then
	// runs once the lock would be free.
	w.cut.setHook(func(reason string) {
		if reason == "lease" || reason == "expired" {
			w.lapseCut = true
		}
		if d := w.cutLatency; d > 0 {
			w.cutLatency = 0
			w.clock.holdTimers()
			w.spend(d)
			w.clock.releaseTimers()
		}
	})
	w.lastCheck = w.clock.Now()
	w.lastServing = w.r.Serving()
	return w
}

func (w *simWorld) note(format string, args ...any) {
	w.actions = append(w.actions, fmt.Sprintf("step %d at +%v: %s", w.step, w.clock.Now().Sub(at(0)), fmt.Sprintf(format, args...)))
	if len(w.actions) > 40 {
		w.actions = w.actions[len(w.actions)-40:]
	}
}

func (w *simWorld) fail(format string, args ...any) {
	w.t.Helper()
	w.t.Fatalf("seed %d, step %d (replay with INFERENCE_SIM_SEED=%d): %s\nlast actions:\n  %s",
		w.seed, w.step, w.seed, fmt.Sprintf(format, args...), strings.Join(w.actions, "\n  "))
}

func (w *simWorld) run(steps int) {
	w.publish(0) // a first object and a first read, so every run gets going
	w.tick()
	for w.step = 1; w.step < steps; w.step++ {
		w.act()
		w.check()
	}
	if w.watchdog {
		w.cov.watchCuts += w.watchCuts()
		w.r.stopWatch()
	}
}

// act draws one action.
func (w *simWorld) act() {
	switch n := w.rng.IntN(100); {
	case n < 14:
		w.publish(w.rng.IntN(7))
	case n < 22:
		w.scriptBucket()
	case n < 36:
		w.scriptStore()
	case n < 39:
		w.state.setPending()
		w.note("setPending")
	case n < 43:
		w.state.confirm()
		w.note("confirm")
	case n < 53:
		w.admit()
	case n < 73:
		d := time.Minute
		if w.rng.IntN(5) == 0 {
			d = time.Duration(w.rng.IntN(20*60+1)) * time.Second
		}
		w.note("advance %v", d)
		w.advance(d)
	default:
		w.tick()
	}
}

// publish writes one kind of object: 0 a re-sign, 1 a change that drops
// an app or a generation, 2 a short-lived object, 3 another gateway box,
// 4 a replay of an older wire, 5 garbage, 6 a delete.
func (w *simWorld) publish(kind int) {
	now := w.clock.Now()
	switch kind {
	case 0:
		w.pub.publish(w.base, now)
		w.note("publish re-sign rev %d", w.pub.rev)
	case 1:
		o := w.change()
		w.pub.publish(o, now)
		w.note("publish change rev %d (%d apps)", w.pub.rev, len(o.Apps))
	case 2:
		life := time.Duration(1+w.rng.IntN(120)) * time.Second
		w.pub.publishFor(w.base, now, life)
		w.note("publish short-lived rev %d for %v", w.pub.rev, life)
	case 3:
		o := w.base
		o.GatewayBox = []string{"box-2", ""}[w.rng.IntN(2)]
		w.pub.publish(o, now)
		w.note("publish rev %d for box %q", w.pub.rev, o.GatewayBox)
	case 4:
		revs := slices.Sorted(maps.Keys(w.pub.wires))
		rev := revs[w.rng.IntN(len(revs))]
		w.pub.replay(w.pub.wires[rev])
		w.note("replay rev %d", rev)
	case 5:
		junk := make([]byte, 1+w.rng.IntN(64))
		for i := range junk {
			junk[i] = byte(w.rng.IntN(256))
		}
		w.pub.replay(junk)
		w.note("publish garbage")
	case 6:
		w.pub.remove()
		w.note("delete")
	}
}

// change is the base content with an app or a generation dropped, or
// the base itself a third of the time.
func (w *simWorld) change() Object {
	o := w.base
	if w.rng.IntN(3) == 0 {
		return o
	}
	o.Apps = slices.Clone(o.Apps)
	i := w.rng.IntN(len(o.Apps))
	a := o.Apps[i]
	if len(a.Credentials) > 1 && w.rng.IntN(2) == 0 {
		a.Credentials = slices.Clone(a.Credentials)
		j := w.rng.IntN(len(a.Credentials))
		a.Credentials = slices.Delete(a.Credentials, j, j+1)
		o.Apps[i] = a
		return o
	}
	if len(o.Apps) > 1 {
		o.Apps = slices.Delete(o.Apps, i, i+1)
	}
	return o
}

// hangFrom is where a drawn latency becomes a hang: a call that ignored
// its deadline and then failed.
const hangFrom = 16*time.Minute + time.Second

// latency draws a GET or store latency: 0, 1 to 10 s, or 1 to 16 min,
// so lapses and expiries land inside calls and on the 15-minute edge. A
// GET is 0 half the time, 1 to 10 s 30%, long 20%; a scripted store call
// is never 0, and long half the time. In watchdog mode a fifth of the
// long draws are hangs of 16 to 40 min instead.
func (w *simWorld) latency(get bool) time.Duration {
	n := w.rng.IntN(10)
	switch {
	case get && n < 5:
		return 0
	case get && n < 8, !get && n < 5:
		return time.Duration(1+w.rng.IntN(10)) * time.Second
	}
	if w.watchdog && w.rng.IntN(5) == 0 {
		return hangFrom + time.Duration(w.rng.IntN(24*60))*time.Second
	}
	return time.Duration(60+w.rng.IntN(15*60+1)) * time.Second
}

// scriptBucket scripts the bucket's next answers.
func (w *simWorld) scriptBucket() {
	k := 1 + w.rng.IntN(16)
	p := w.rng.Float64()
	for range k {
		d := w.latency(true)
		w.bucket.script = append(w.bucket.script, getAnswer{fail: d >= hangFrom || w.rng.Float64() < p, latency: d})
	}
	w.note("script %d GETs, fail p=%.2f", k, p)
}

// scriptStore scripts a latency or an error for the next call of one
// state method, and now and then a latency for the next cut.
func (w *simWorld) scriptStore() {
	m := []string{"RestorePending", "SeenRevision", "RecordRevision"}[w.rng.IntN(3)]
	if w.rng.IntN(10) < 7 {
		d := w.latency(false)
		w.stateLatency[m] = d
		w.note("script %s latency %v", m, d)
	} else {
		w.state.fail(m, errors.New("sim: store error"))
		w.note("script %s error", m)
	}
	if w.rng.IntN(10) == 0 {
		w.cutLatency = w.latency(false)
		w.note("script cut latency %v", w.cutLatency)
	}
}

// admit tries to register a flight on a parent of the held view, under
// plan 1's rule: only while Serving is nil and the parent is live, at
// that instant.
func (w *simWorld) admit() {
	s := w.r.snap.Load()
	if s == nil || len(s.v.parents) == 0 {
		return
	}
	ps := slices.Collect(maps.Keys(s.v.parents))
	sortParents(ps)
	p := ps[w.rng.IntN(len(ps))]
	if w.r.Serving() == nil && w.r.ParentLive(p) {
		id := w.cut.admit(p)
		w.note("admit flight %d on %s/%s", id, p.Account, p.App)
	}
}

// advance is the only place the clock moves; the oracle runs after it.
func (w *simWorld) advance(d time.Duration) {
	w.clock.Add(d)
	w.check()
}

// spend is time passing inside a call or a cut: the oracle runs, and a
// flight may be admitted mid-tick.
func (w *simWorld) spend(d time.Duration) {
	w.advance(d)
	if w.rng.IntN(3) == 0 {
		w.admit()
		w.check()
	}
}

// spendInCall is spend inside a GET or a store call.
func (w *simWorld) spendInCall(d time.Duration) {
	w.inCall = true
	defer func() { w.inCall = false }()
	w.spend(d)
}

func (w *simWorld) tick() {
	before := w.r.snap.Load()
	watched := w.watchCuts()
	w.inTick, w.lapsedInCall, w.expiredTick = true, false, false
	err := w.r.tick(context.Background(), w.cut)
	w.inTick = false
	if n := w.watchCuts() - watched; n > 0 {
		w.cov.watchCutsInTick += n
	}
	// Timers that fell due while heldMu was held run now, as a real
	// timer's goroutine would once commit released it.
	w.clock.runDue()
	w.check()
	w.checkParents()
	after := w.r.snap.Load()
	installed := after != before
	answer := w.bucket.lastAnswer()
	w.note("tick: %s, installed %v, held rev %d, err %v", answer, installed, after.revision(), err)
	if errors.Is(err, ErrExpired) && answer == "200" {
		w.expiredTick = true // a candidate that expired inside the tick
	}
	if installed && w.lapsedInCall {
		w.cov.lapseInCallThenInstall++
	}
	if installed && w.lapseCut {
		switch answer {
		case "304":
			w.cov.renew304AfterLapse++
		case "200":
			w.cov.accept200AfterLapse++
		}
	}
	if installed {
		w.lapseCut = false
	}
	if w.expiredTick {
		w.cov.expiredInTick++
	}
	if answer == "200" && !installed {
		w.cov.refused200++
	}
}

func (w *simWorld) watchCuts() int {
	w.r.heldMu.Lock()
	defer w.r.heldMu.Unlock()
	return w.r.watchCuts
}

// checkParents is the oracle for the authority cut (Fable M3): after a
// tick, every live flight's parent is live in the held view.
func (w *simWorld) checkParents() {
	for _, p := range w.cut.live() {
		if !w.r.ParentLive(p) {
			w.fail("after a tick, a flight on %s/%s/%s is live but its parent is not in the held view", p.Account, p.App, p.Incarnation)
		}
	}
}

// check is the oracle. It runs after every advance and every step. The
// clock moves only in advance and the held state only in commit, which
// makes no store call, so by monotonicity it sees every lapse.
func (w *simWorld) check() {
	now := w.clock.Now()
	err := w.r.Serving()
	s := w.r.snap.Load()
	if w.inTick && s != nil {
		if exp := s.v.obj.ExpiresAt; exp.After(w.lastCheck) && !exp.After(now) {
			w.expiredTick = true
		}
	}
	if err != nil {
		// The lease condition is false now: every live flight is doomed.
		// With the watchdog, outside a heldMu region, they must already be
		// gone: the cut is made at the lapse instant, not at a tick.
		live := w.cut.liveIDs()
		if w.watchdog && len(live) > 0 && !w.clock.held() {
			w.fail("Serving is %v at +%v and flights %v are live: the cut waited for a tick", err, now.Sub(at(0)), live)
		}
		for _, id := range live {
			w.doomed[id] = true
		}
		if w.lastServing == nil && w.inTick && w.inCall && !errors.Is(err, ErrWrongBox) {
			w.lapsedInCall = true
		}
	} else {
		// The invariant: a renewed lease is exposed only after every
		// doomed flight is cut.
		for _, id := range slices.Sorted(maps.Keys(w.doomed)) {
			if w.cut.isLive(id) {
				w.fail("Serving is nil at +%v but flight %d, registered before a lapse, is still live", now.Sub(at(0)), id)
			}
		}
		// leaseLive from outside: the held object is unexpired by the
		// publisher's log, and a GET that answered 200 or 304 started at
		// most LeaseMaxAge ago.
		exp, ok := w.pub.expires[s.revision()]
		if !ok || !now.Before(exp) {
			w.fail("Serving is nil at +%v holding revision %d, which expires at +%v", now.Sub(at(0)), s.revision(), exp.Sub(at(0)))
		}
		if !w.recentGoodGet(now, simETag(w.pub.wires[s.revision()])) {
			w.fail("Serving is nil at +%v with no 200 or 304 of the held object started in the last %v", now.Sub(at(0)), LeaseMaxAge)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(w.doomed)) {
		if !w.cut.isLive(id) {
			w.cov.doomedCut++
			delete(w.doomed, id)
		}
	}
	w.lastServing, w.lastCheck = err, now
}

// recentGoodGet reports whether a GET that served etag (the held
// object's) as a 200 or a 304 started at most LeaseMaxAge before now. A
// refused 200 serves another object's ETag, so it does not count (Fable
// M2).
func (w *simWorld) recentGoodGet(now time.Time, etag string) bool {
	for i := len(w.bucket.log) - 1; i >= 0; i-- {
		g := w.bucket.log[i]
		if now.Sub(g.start) > LeaseMaxAge {
			return false
		}
		if (g.answer == "200" || g.answer == "304") && g.etag == etag {
			return true
		}
	}
	return false
}
