package edge

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// The road to the public bind (v0.47.0 flagship rollback, #421). A release
// gate rolls an update back when the edge has not bound :80/:443 within
// 20 s of the process starting, so everything RunWithActivatorReady does
// before PublicListeners is release-critical. Two rules hold here:
//
//   - the line that says the listeners are ready also says how long after
//     the process started they were, and names every step of preBindSlowStep
//     or more, so the next step that holds the bind is in the journal. The
//     steps keep their own bounds; one shared budget is a follow-up;
//   - work that waits for serving (the agent's disk caches) registers with
//     OnServing and starts after the listeners are taken and served.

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

// preBindClock times the steps before the public bind.
type preBindClock struct {
	mu    sync.Mutex
	start time.Time // zero: processStart
	now   func() time.Time
	slow  []string // "name 1.2s", in the order they finished
	bound bool     // the listeners are taken: steps are no longer timed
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
	if d < preBindSlowStep {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.bound {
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
	s := fmt.Sprintf("; bound %s after the process started", c.clock().Sub(c.started()).Round(10*time.Millisecond))
	if len(c.slow) == 0 {
		return s
	}
	return s + "; pre-bind steps of " + preBindSlowStep.String() + " or more: " + strings.Join(c.slow, ", ")
}

// OnServing registers fn to run once the public listeners are taken and
// served, on a goroutine of its own; at once if they already are. Work
// that must not start before the edge serves (the agent's disk caches)
// waits here rather than in the ready hook, which runs before the bind.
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

// servingStarted runs every OnServing func, once the listeners serve.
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
// shutdown begins or does not run. f must not block or do I/O.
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
