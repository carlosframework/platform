package edge

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// The road to the public bind (v0.47.0 flagship rollback, #421; #1734). A
// release gate rolls an update back when the edge has not bound :80/:443
// within 20 s of the process starting, so everything RunWithActivatorReady
// does before PublicListeners is release-critical. Three rules hold here:
//
//   - before the bind the edge does local work and ONE store read: the
//     registry, the edge rules gate, certificates already on disk, the
//     static cache's lock, and the home map refresh (hosts and mesh keys,
//     bounded by homeMapBootTimeout as on main), which stays before the
//     bind so ownership, hops and wildcard parents are main's from the
//     first request (#1734 ruling R14). No other store or network read
//     runs on the road to the bind;
//   - work that reads the store or waits for serving (the cert mirror, the
//     door's address lookup and key refresh, the static sweep, the cert
//     warm and the other ordering loops, the agent's disk caches) registers
//     with OnServing and starts after the listeners are taken and served,
//     each loop with its first pass at once; no ACME order starts before
//     the cert mirror's first pass (ordergate.go);
//   - the line that says the listeners are ready also says how long after
//     the process started they were, and names every step of preBindSlowStep
//     or more, the agent's own before the edge started included
//     (WithPreBindSteps), so the next step that holds the bind is in the
//     journal.

// processStart is when this package was initialised, the process start
// for a caller that does not pass WithProcessStart (carlos edge).
var processStart = time.Now()

// preBindSlowStep is how long a pre-bind step runs before the listeners
// line names it. A variable for tests.
var preBindSlowStep = time.Second

// WithProcessStart says when the process started, the instant the
// listeners line is measured from. The agent
// passes its own entry time; without it, the package's initialisation.
func WithProcessStart(t time.Time) RunOption {
	return func(e *Edge) { e.preBind.start = t }
}

// PreBindStep is one of the caller's own steps before it started the edge,
// and how long it took (WithPreBindSteps).
type PreBindStep struct {
	Name string
	Took time.Duration
}

// WithPreBindSteps hands the edge the caller's own steps before it started
// the edge (the agent's admission query, staging, placement check, #1734
// D7): the listeners line names each of preBindSlowStep or more beside the
// edge's own, so every slow step between the process start and the bind is
// in the journal.
func WithPreBindSteps(steps []PreBindStep) RunOption {
	return func(e *Edge) {
		for _, s := range steps {
			e.preBind.record(s.Name, s.Took)
		}
	}
}

// preBindClock times the steps before the public bind.
type preBindClock struct {
	mu    sync.Mutex
	start time.Time // zero: processStart
	now   func() time.Time
	slow  []string      // "name 1.2s", in the order they finished
	timed time.Duration // every recorded step's time, slow or not
	bound bool          // the listeners are taken: steps are no longer timed
}

func (c *preBindClock) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *preBindClock) started() time.Time {
	if c.start.IsZero() {
		return processStart
	}
	return c.start
}

// step starts timing the pre-bind step name and returns the func that ends
// it. After the bind it times nothing.
func (c *preBindClock) step(name string) func() {
	c.mu.Lock()
	bound := c.bound
	c.mu.Unlock()
	if bound {
		return func() {}
	}
	began := c.clock()
	return func() { c.record(name, c.clock().Sub(began)) }
}

// record notes a pre-bind step that took d, when it is slow.
func (c *preBindClock) record(name string, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bound {
		return
	}
	c.timed += d
	if d >= preBindSlowStep {
		c.slow = append(c.slow, fmt.Sprintf("%s %s", name, d.Round(10*time.Millisecond)))
	}
}

// boundLine ends the timing and returns what the listeners line adds: how
// long after the process started the listeners were taken, and each slow
// step.
func (c *preBindClock) boundLine() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bound = true
	total := c.clock().Sub(c.started())
	s := fmt.Sprintf("; bound %s after the process started", total.Round(10*time.Millisecond))
	slow := c.slow
	// The time no step accounts for (the edge's own untimed setup) is named
	// too when it is slow, so every slow second has a name (#1734 M6).
	if rest := total - c.timed; rest >= preBindSlowStep {
		slow = append(slow[:len(slow):len(slow)], fmt.Sprintf("edge other setup %s", rest.Round(10*time.Millisecond)))
	}
	if len(slow) == 0 {
		return s
	}
	return s + "; pre-bind steps of " + preBindSlowStep.String() + " or more: " + strings.Join(slow, ", ")
}

// OnServing registers fn to run once the public listeners are taken and
// served, on a goroutine of its own; at once if they already are. Work
// that must not start before the edge serves (the agent's disk caches)
// waits here rather than in the ready hook, which runs before the bind.
// An edge served by the caller's own HTTP server runs it on MarkServing.
func (e *Edge) OnServing(fn func()) {
	e.servingMu.Lock()
	if !e.serving {
		e.onServing = append(e.onServing, fn)
		e.servingMu.Unlock()
		return
	}
	e.servingMu.Unlock()
	go fn()
}

// Serving reports whether the public listeners are taken and served.
func (e *Edge) Serving() bool {
	e.servingMu.Lock()
	defer e.servingMu.Unlock()
	return e.serving
}

// MarkServing says this edge is being served. A caller that serves the edge
// (an http.Handler) from its own HTTP server calls it once that server's
// listener is bound: every background pass registered with OnServing waits
// for it, EnableStatic's among them (the static cache's sweep and release
// follow, and the sign-in revocation mirror, without which a sign-in target
// admits nobody). The carlos commands mark their own edge, after taking the
// public listeners. Calling it again does nothing.
func (e *Edge) MarkServing() { e.servingStarted() }

// servingStarted runs every OnServing func, once the listeners serve. A
// second call finds none.
func (e *Edge) servingStarted() {
	e.servingMu.Lock()
	fns := e.onServing
	e.onServing, e.serving = nil, true
	e.servingMu.Unlock()
	for _, fn := range fns {
		go fn()
	}
}

// ArmUnlessStopping runs f, an in-memory handoff to the edge (a cache
// switched on, a publication permitted), unless the edge's graceful
// shutdown has begun, and reports whether it ran. It is serialised with
// the start of shutdown (beginShutdown): f either finishes before the
// shutdown begins or does not run. f must not block or do I/O, beyond one
// local rename (the door's publication, door.go).
func (e *Edge) ArmUnlessStopping(f func()) bool {
	e.handoffMu.Lock()
	defer e.handoffMu.Unlock()
	if e.stopping {
		return false
	}
	f()
	return true
}

// SetPageCacheOpening says whether the page cache is configured but its
// index is not open yet. While it is, every instance route is kept off the
// LRU, lookups and stores both (pagesOptedIn): the opt-in marks are on disk
// but not read, and an opted-in instance must never use the LRU (page
// cache design §5.3). The agent sets it before the edge serves and clears
// it when the page cache will not arm; PublishPageIndex clears it.
func (e *Edge) SetPageCacheOpening(on bool) { e.pageOpening.Store(on) }
