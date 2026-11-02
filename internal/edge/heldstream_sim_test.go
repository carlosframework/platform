package edge

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// The held-stream lifecycle simulation (plan Task 5 step 2, spec §7). A model
// activator moves one host through asleep, waking, awake, stopping,
// probe-held and fenced at random, with overlap swaps while awake. It is
// admissible only when awake (spec §3.5). On every transition to admissible
// it calls the wake hook, dropped half the time and delayed at random
// otherwise; on every transition away from admissible, and on a swap, it
// cancels every leg it admitted, as the real activator does under a.mu.
// N held streams run against it through serveHeld, with a fake proxy that
// serves SSE with ids and sometimes ends a leg on its own.
//
// Invariants, checked every 5 ms:
//   H1: the model's ServeHTTP is never called, and no leg is admitted while
//       the model is not admissible;
//   H2: a stream not closed has an open leg once the host has been
//       admissible, the stream has been running, and its last leg has been
//       done for longer than Tick + ReopenSpacing + BackoffCap (spec G4:
//       outside a bounded reopen delay, no silent stream past one tick).
//       An observation is conclusive only when the checker overslept by no
//       more than starveLimit anywhere in its window; others are skipped,
//       never excused by widening the bound. Each seed runs until it has at
//       least one conclusive H2 observation past the bound (up to maxRun)
//       and fails as inconclusive without one;
//   H3: a stream never has two legs open at once.
// At the end of each seed every admitted leg must have been Done.

type simState int

const (
	simAsleep simState = iota
	simWaking
	simAwake
	simStopping
	simProbeHeld
	simFenced
)

var simStateNames = [...]string{"asleep", "waking", "awake", "stopping", "probeHeld", "fenced"}

type simStreamKey struct{}

type simLeg struct {
	m      *simModel
	sid    int
	ctx    context.Context
	cancel context.CancelFunc
	done   bool
}

func (l *simLeg) Context() context.Context { return l.ctx }
func (l *simLeg) Done() {
	m := l.m
	m.mu.Lock()
	if !l.done {
		l.done = true
		m.note("done stream %d", l.sid)
		m.open[l.sid]--
		m.lastLegEnd[l.sid] = time.Now()
		delete(m.legs, l)
	}
	m.mu.Unlock()
	l.cancel()
}

type simModel struct {
	mu         sync.Mutex
	rng        *rand.Rand
	state      simState
	since      time.Time     // admissible since (or last swap), valid while awake
	changed    chan struct{} // closed on every transition
	legs       map[*simLeg]struct{}
	open       map[int]int
	lastLegEnd map[int]time.Time
	admitted   int
	hook       func(string)
	served     atomic.Int64
	violations []string
	// history, for a violation's report: transitions and admission attempts.
	t0      time.Time
	history []string
}

func (m *simModel) note(format string, args ...any) {
	if len(m.history) < 400 {
		m.history = append(m.history, fmt.Sprintf("%6.1fms ", float64(time.Since(m.t0).Microseconds())/1000)+fmt.Sprintf(format, args...))
	}
}

func newSimModel(seed int64) *simModel {
	return &simModel{t0: time.Now(), rng: rand.New(rand.NewSource(seed)), changed: make(chan struct{}), legs: map[*simLeg]struct{}{},
		open: map[int]int{}, lastLegEnd: map[int]time.Time{}}
}

func (m *simModel) violate(format string, args ...any) {
	m.violations = append(m.violations, fmt.Sprintf(format, args...))
}

func (m *simModel) ServeHTTP(http.ResponseWriter, *http.Request, registry.Route, http.Handler) bool {
	m.served.Add(1)
	return false
}
func (m *simModel) RetireExcept(map[string]bool) {}
func (m *simModel) HeldAdmissible(string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state == simAwake
}
func (m *simModel) SetHeldWakeHook(f func(string)) {
	m.mu.Lock()
	m.hook = f
	m.mu.Unlock()
}

var errSimRefused = errors.New("sim: not admissible")

func (m *simModel) AdmitHeldLeg(ctx context.Context, _ registry.Route) (HeldLeg, error) {
	sid, _ := ctx.Value(simStreamKey{}).(int)
	for {
		m.mu.Lock()
		m.note("admit stream %d in %s", sid, simStateNames[m.state])
		switch m.state {
		case simAwake:
			if err := ctx.Err(); err != nil {
				m.mu.Unlock()
				return nil, err
			}
			if m.open[sid] > 0 {
				m.violate("H3: stream %d admitted a leg with %d open", sid, m.open[sid])
			}
			c, cancel := context.WithCancel(ctx)
			l := &simLeg{m: m, sid: sid, ctx: c, cancel: cancel}
			m.legs[l] = struct{}{}
			m.open[sid]++
			m.admitted++
			m.mu.Unlock()
			return l, nil
		case simWaking:
			// Join the wake, then decide again.
			ch := m.changed
			m.mu.Unlock()
			select {
			case <-ch:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		default:
			m.mu.Unlock()
			return nil, errSimRefused
		}
	}
}

// transition moves the model to s (s == simAwake from simAwake is a swap).
func (m *simModel) transition(s simState) {
	m.mu.Lock()
	m.note("-> %s", simStateNames[s])
	was := m.state == simAwake
	m.state = s
	close(m.changed)
	m.changed = make(chan struct{})
	now := s == simAwake
	if was {
		// Away from admissible, or a swap retiring the generation: cancel
		// every admitted leg, under the lock, before anything else.
		for l := range m.legs {
			l.cancel()
		}
	}
	var hook func(string)
	var delay time.Duration
	if now {
		m.since = time.Now()
		if !was && m.hook != nil && m.rng.Intn(2) == 0 {
			hook, delay = m.hook, time.Duration(m.rng.Intn(30))*time.Millisecond
		}
	}
	m.mu.Unlock()
	if hook != nil {
		time.AfterFunc(delay, func() { hook(heldTestHost) })
	}
}

// next picks the lifecycle's next state and how long to stay in it.
func (m *simModel) next() (simState, time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.rng
	dwell := func(lo, hi int) time.Duration { return time.Duration(lo+r.Intn(hi-lo)) * time.Millisecond }
	switch m.state {
	case simAsleep:
		return simWaking, dwell(5, 40)
	case simWaking:
		if r.Intn(5) == 0 {
			return simAsleep, dwell(10, 120) // a failed wake
		}
		return simAwake, dwell(60, 400)
	case simAwake:
		switch r.Intn(5) {
		case 0:
			return simAwake, dwell(60, 300) // overlap swap
		case 1:
			return simProbeHeld, dwell(5, 80)
		case 2:
			return simFenced, dwell(5, 80)
		default:
			return simStopping, dwell(5, 30)
		}
	case simStopping:
		return simAsleep, dwell(10, 150)
	case simProbeHeld:
		return simAwake, dwell(60, 400) // probe released
	default: // fenced
		if r.Intn(2) == 0 {
			return simAwake, dwell(60, 400) // fence lifted
		}
		return simAsleep, dwell(10, 150)
	}
}

// simWriter is a concurrency-safe discarding ResponseWriter with Flush.
type simWriter struct {
	hdr http.Header
	n   atomic.Int64
}

func (w *simWriter) Header() http.Header         { return w.hdr }
func (w *simWriter) WriteHeader(int)             {}
func (w *simWriter) Write(b []byte) (int, error) { w.n.Add(int64(len(b))); return len(b), nil }
func (w *simWriter) Flush()                      {}

func TestHeldStreamLifecycleSim(t *testing.T) {
	if testing.Short() {
		t.Skip("simulation")
	}
	const (
		seeds       = 300
		runFor      = 600 * time.Millisecond
		maxRun      = 10 * time.Second
		slack       = 25 * time.Millisecond // fixed scheduler jitter allowance
		checkEv     = 5 * time.Millisecond
		starveLimit = 20 * time.Millisecond
	)
	cfg := heldTestConfig()
	cfg.MaxHold = time.Minute
	cfg.LegHeader = time.Second
	cfg.Commit = 20 * time.Millisecond // the timing the simulation was calibrated with
	bound := cfg.Tick + cfg.ReopenSpacing + cfg.BackoffCap + slack
	var totalAdmitted, totalClosedShort, conclusiveTotal, skipped int
	var maxLag time.Duration
	for seed := int64(1); seed <= seeds; seed++ {
		m := newSimModel(seed)
		rng := rand.New(rand.NewSource(seed * 7919))
		var rngMu sync.Mutex
		intn := func(n int) int { rngMu.Lock(); defer rngMu.Unlock(); return rng.Intn(n) }
		e := &Edge{act: m, held: newHeldSet(cfg)}
		m.SetHeldWakeHook(e.held.wake)
		var closedShort atomic.Int64
		e.held.onFinish = func(_ string, r heldCloseReason) {
			if r == heldCloseShortLegs {
				closedShort.Add(1)
			}
		}
		proxy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sseHead(w)
			// Most legs run until cancelled; some end on their own, short or long.
			var end <-chan time.Time
			if intn(4) == 0 {
				end = time.After(time.Duration(intn(300)) * time.Millisecond)
			}
			id := 0
			tick := time.NewTicker(time.Duration(5+intn(30)) * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-r.Context().Done():
					return
				case <-end:
					return
				case <-tick.C:
					id++
					sseSend(w, fmt.Sprintf("id: %d\ndata: x\n\n", id))
				}
			}
		})

		n := 1 + int(seed%8)
		start := time.Now()
		streamStart := make([]atomic.Int64, n)
		closed := make([]atomic.Bool, n)
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		rt := registry.Route{Host: heldTestHost}
		for i := 0; i < n; i++ {
			delay := time.Duration(intn(100)) * time.Millisecond
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				time.Sleep(delay)
				sctx := context.WithValue(ctx, simStreamKey{}, i)
				req := httptest.NewRequest(http.MethodGet, "http://"+heldTestHost+"/live?carlos_hold=1", nil).WithContext(sctx)
				req.Header.Set("Accept", "text/event-stream")
				streamStart[i].Store(time.Now().UnixNano())
				e.serveHeld(&simWriter{hdr: http.Header{}}, req, rt, proxy)
				closed[i].Store(true)
			}(i)
		}

		// Drive the lifecycle.
		stopDrive := make(chan struct{})
		driveDone := make(chan struct{})
		go func() {
			defer close(driveDone)
			for {
				s, d := m.next()
				m.transition(s)
				select {
				case <-stopDrive:
					return
				case <-time.After(d):
				}
			}
		}()

		// Check the invariants. The checker measures its own oversleep; an H2
		// window it was starved in for more than starveLimit says nothing
		// about the stream task, so that observation is skipped. A fresh
		// window starts when the oversleep ends: the bound is never widened,
		// it is only measured over a window with no oversleep in it.
		var lastStarve time.Time
		starves := 0
		conclusive := 0
		for time.Since(start) < runFor || (conclusive == 0 && time.Since(start) < maxRun) {
			before := time.Now()
			time.Sleep(checkEv)
			now := time.Now()
			if lag := now.Sub(before) - checkEv; lag > starveLimit {
				lastStarve = now
				starves++
				maxLag = max(maxLag, lag)
			}
			if m.served.Load() != 0 {
				t.Fatalf("seed %d: H1: activator ServeHTTP called", seed)
			}
			m.mu.Lock()
			if m.state == simAwake {
				for i := 0; i < n; i++ {
					ss := streamStart[i].Load()
					if ss == 0 || closed[i].Load() {
						continue
					}
					quiet := m.since
					if s := time.Unix(0, ss); s.After(quiet) {
						quiet = s
					}
					if le := m.lastLegEnd[i]; le.After(quiet) {
						quiet = le
					}
					if q := now.Sub(quiet); q > bound {
						if now.Sub(lastStarve) <= bound {
							skipped++ // no unstarved window past the bound yet
							continue
						}
						conclusive++
						if m.open[i] == 0 {
							m.violate("H2: stream %d has no leg %v into an admissible window (bound %v)", i, q, bound)
						}
					}
				}
			}
			for i := 0; i < n; i++ {
				if m.open[i] > 1 {
					m.violate("H3: stream %d has %d legs open", i, m.open[i])
				}
			}
			v := append([]string(nil), m.violations...)
			m.mu.Unlock()
			if len(v) > 0 {
				close(stopDrive)
				cancel()
				t.Fatalf("seed %d (n=%d): %v\nhistory:\n%s", seed, n, v, strings.Join(m.history, "\n"))
			}
		}

		if conclusive == 0 {
			close(stopDrive)
			cancel()
			t.Fatalf("seed %d: inconclusive: no H2 observation past the bound in an unstarved window within %v (%d checker oversleeps over %v)", seed, maxRun, starves, starveLimit)
		}
		conclusiveTotal += conclusive

		close(stopDrive)
		<-driveDone
		cancel()
		waited := make(chan struct{})
		go func() { wg.Wait(); close(waited) }()
		select {
		case <-waited:
		case <-time.After(5 * time.Second):
			t.Fatalf("seed %d: stream tasks did not end", seed)
		}
		m.mu.Lock()
		if len(m.legs) != 0 {
			t.Fatalf("seed %d: %d admitted legs never Done", seed, len(m.legs))
		}
		totalAdmitted += m.admitted
		m.mu.Unlock()
		if hs := e.held.hosts(); len(hs) != 0 {
			t.Fatalf("seed %d: held set not empty: %v", seed, hs)
		}
		totalClosedShort += int(closedShort.Load())
	}
	t.Logf("%d seeds: %d legs admitted, %d streams closed by short legs; H2 observations past the bound: %d conclusive, %d skipped as starved (worst checker oversleep over %v: %v)",
		seeds, totalAdmitted, totalClosedShort, conclusiveTotal, skipped, starveLimit, maxLag)
	if totalAdmitted == 0 {
		t.Fatal("no leg was ever admitted")
	}
}
