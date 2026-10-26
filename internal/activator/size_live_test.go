package activator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	half = int64(1 << 29) // standard
	gib  = int64(1 << 30) // large
	two  = int64(2 << 30) // xlarge
)

// liveRoutes is the local registry as the live size pass reads it
// (RouteLookup). gate, when armed, holds the next Get until it closes, and
// entered is sent to (non-blocking) as that Get reaches it.
type liveRoutes struct {
	mu      sync.Mutex
	rows    map[string]registry.Route
	gets    int
	gate    chan struct{}
	entered chan struct{}
	// fails is how many more Gets answer an error.
	fails int
}

func (r *liveRoutes) Get(host string) (*registry.Route, error) {
	r.mu.Lock()
	r.gets++
	gate, entered := r.gate, r.entered
	r.gate = nil
	if r.fails > 0 {
		r.fails--
		r.mu.Unlock()
		return nil, errors.New("registry: database is locked")
	}
	r.mu.Unlock()
	if gate != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rt, ok := r.rows[host]
	if !ok {
		return nil, nil
	}
	return &rt, nil
}

func (r *liveRoutes) put(rt registry.Route) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows[rt.Host] = rt
}

func (r *liveRoutes) setSize(host, size string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rt := r.rows[host]
	rt.Size = size
	r.rows[host] = rt
}

func (r *liveRoutes) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gets
}

// arm holds the next Get until the returned gate closes; entered receives
// once that Get is waiting.
func (r *liveRoutes) arm() (gate, entered chan struct{}) {
	gate, entered = make(chan struct{}), make(chan struct{}, 1)
	r.mu.Lock()
	r.gate, r.entered = gate, entered
	r.mu.Unlock()
	return gate, entered
}

// sizeFixture is the swap fixture with a size column: the entry's route
// carries size, the incumbent runs at tier (captured), and the fake slice
// holds tier. The local registry (a.Routes) holds the same row.
type sizeFixture struct {
	*swapFixture
	routes *liveRoutes
}

func newSizeFixture(t *testing.T, size string, tier int64) *sizeFixture {
	t.Helper()
	f := newSwapFixture(t)
	f.a.mu.Lock()
	e := f.a.entries[f.host]
	e.route.Size = size
	e.gen.Tier = cgroup.Limit{MemoryMax: tier}
	rt := e.route
	f.a.mu.Unlock()
	routes := &liveRoutes{rows: map[string]registry.Route{f.host: rt}}
	f.a.Routes = routes
	f.b.gmu.Lock()
	f.b.sliceMem = tier
	f.b.gmu.Unlock()
	return &sizeFixture{swapFixture: f, routes: routes}
}

// operatorSets is the agent's converge of a new size column: the local
// registry row changes, then PolicyChanged (NoteSize).
func (f *sizeFixture) operatorSets(size string) {
	f.routes.setSize(f.host, size)
	f.a.NoteSize(f.host)
}

// sweep runs one sweep and waits for a size pass it launched to finish.
func (f *sizeFixture) sweep(t *testing.T) {
	t.Helper()
	f.a.sweepOnce()
	waitFor(t, "the size pass to finish", func() bool { return f.a.sizeIdleForTest(f.host) })
}

func (f *sizeFixture) sizeEvents() []string { return sizeEvents(f.b.events()) }

func (f *sizeFixture) tier() int64 {
	g, _ := f.a.genStateForTest(f.host)
	return g.Tier.MemoryMax
}

func (f *sizeFixture) state(t *testing.T) SizeState {
	t.Helper()
	st, ok := f.a.SizeState(f.host)
	if !ok {
		t.Fatalf("SizeState(%s) reported no awake instance", f.host)
	}
	return st
}

// sizeEvents keeps the live size calls of an order log.
func sizeEvents(ev []string) []string {
	var out []string
	for _, e := range ev {
		if strings.HasPrefix(e, "size:") {
			out = append(out, e)
		}
	}
	return out
}

func (a *Service) sizeIdleForTest(host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entries[host]
	return e == nil || (!e.sizeChecking && !e.ops.resizing)
}

func (a *Service) resizingForTest(host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entries[host]
	return e != nil && e.ops.resizing
}

func sizeEv(name string) string { return "size:" + name }

func refusedByRoot(code int) error {
	return fmt.Errorf("%w: instance control /size: %d: refused", instancectl.ErrSizeRefused, code)
}

var errSize502 = errors.New("instance control /size: 502: set-property carlos-instances-swap.example.com.slice: failed")

func swapBusy(t *testing.T, f *sizeFixture) {
	t.Helper()
	res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
	if res.Outcome != SwapAbandoned || !strings.Contains(res.Reason, errSwapBusy.Error()) {
		t.Fatalf("Swap = %+v, want abandoned as busy", res)
	}
}

// Ruling 12 (spec §5.4 rev 10): an operator change sends the size once,
// which root applies as CPU and IO only. The captured tier (the memory the
// serving generation started at) never moves; the memory lands at the
// next swap, whose successor starts at the larger of the new size and the
// incumbent's (Task 4), or at a cold start for a shrink.
func TestLiveSizeChangeSendsCPUAndIOOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		from, to   string
		tier       int64
		raise      string
		successor  int64
		wantSwapAt int64
	}{
		{"growth", "", "xlarge", half, fmt.Sprintf("raise:%d+%d", half, two), two, two},
		{"shrink", "large", "small", gib, fmt.Sprintf("raise:%d+%d", gib, gib), gib, gib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSizeFixture(t, tc.from, tc.tier)
			n := f.incumbent.N
			f.operatorSets(tc.to)
			f.sweep(t)
			if got, want := f.sizeEvents(), []string{sizeEv(tc.to)}; !slices.Equal(got, want) {
				t.Fatalf("size calls %v, want %v", got, want)
			}
			if got := f.tier(); got != tc.tier {
				t.Fatalf("captured tier %d, want %d: memory never changes live", got, tc.tier)
			}
			if st := f.state(t); st.Raised || st.Gen != n || st.Want.Name != tc.to {
				t.Fatalf("SizeState = %+v, want %s pending on gen %d", st, tc.to, n)
			}
			// Applied: further sweeps and the backstop send nothing more.
			f.sweep(t)
			f.clk.advance(sizeBackstop)
			f.sweep(t)
			if got := f.sizeEvents(); len(got) != 1 {
				t.Fatalf("size calls %v after the change was applied, want one", got)
			}
			res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
			if res.Outcome != SwapDone || res.Gen.Tier.MemoryMax != tc.wantSwapAt {
				t.Fatalf("Swap = %+v, want done at %d", res, tc.wantSwapAt)
			}
			if ev := f.b.events(); indexPrefix(ev, tc.raise) < 0 {
				t.Fatalf("events %v: want %s", ev, tc.raise)
			}
		})
	}
}

// A change that lands mid-swap waits for the set to empty and the parent
// to be restored, then goes out once.
func TestLiveChangeWaitsForTheSwapToRestore(t *testing.T) {
	t.Parallel()
	f := newSizeFixture(t, "", half)
	f.b.gmu.Lock()
	f.b.genGate = make(chan struct{})
	f.b.gmu.Unlock()
	swapped := make(chan SwapResult, 1)
	go func() { swapped <- f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest) }()
	waitFor(t, "the successor in the operation set", func() bool {
		_, members := f.a.genStateForTest(f.host)
		return len(members) == 1
	})
	f.operatorSets("large")
	f.sweep(t)
	if ev := f.sizeEvents(); len(ev) != 0 {
		t.Fatalf("size calls %v while a swap held the parent", ev)
	}
	f.b.gmu.Lock()
	close(f.b.genGate)
	f.b.gmu.Unlock()
	if res := <-swapped; res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	f.sweep(t)
	ev := f.b.events()
	var sizes []int
	for i, e := range ev {
		if strings.HasPrefix(e, "size:") {
			sizes = append(sizes, i)
		}
	}
	restore := -1
	for i, e := range ev {
		if strings.HasPrefix(e, "restore:") {
			restore = i
		}
	}
	if len(sizes) != 1 || restore < 0 || sizes[0] < restore {
		t.Fatalf("events %v: want exactly one size call, after the parent restore", ev)
	}
	if want := sizeEv("large"); ev[sizes[0]] != want {
		t.Fatalf("size call %q, want %q", ev[sizes[0]], want)
	}
}

// Astra plan R6-1: a refused live change is not retried, and still records
// the size on the entry's route, so the next start, an overlap successor
// included, sizes from it.
func TestARefusedLiveResizeStillReachesTheNextSwap(t *testing.T) {
	t.Parallel()
	f := newSizeFixture(t, "standard", half)
	f.b.setSizeHook(func(cgroup.Size) (instancectl.SizeReadBack, error) {
		return instancectl.SizeReadBack{}, fmt.Errorf("flat row: %w", errSizeNotLive)
	})
	f.operatorSets("xlarge")
	f.sweep(t)
	f.sweep(t)
	if got, want := f.sizeEvents(), []string{sizeEv("xlarge")}; !slices.Equal(got, want) {
		t.Fatalf("size calls %v, want %v", got, want)
	}
	if st := f.state(t); st.Want.Name != "xlarge" {
		t.Fatalf("SizeState = %+v", st)
	}
	res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
	if res.Outcome != SwapDone || res.Gen.Tier.MemoryMax != two {
		t.Fatalf("Swap = %+v, want done at %d", res, two)
	}
	if ev := f.b.events(); indexPrefix(ev, fmt.Sprintf("raise:%d+%d", half, two)) < 0 {
		t.Fatalf("events %v: want the raise to 512 MiB + 2 GiB", ev)
	}
}

// Swap admission refuses only while a /size call is in flight: the call
// and the swap both write the host's slice.
func TestSwapRefusedOnlyWhileResizing(t *testing.T) {
	t.Parallel()
	f := newSizeFixture(t, "", half)
	entered, gate := make(chan struct{}, 1), make(chan struct{})
	f.b.setSizeHook(func(size cgroup.Size) (instancectl.SizeReadBack, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
		return sizeApplied(size, half), nil
	})
	f.operatorSets("large")
	f.a.sweepOnce()
	<-entered
	swapBusy(t, f)
	close(gate)
	waitFor(t, "the size pass to finish", func() bool { return f.a.sizeIdleForTest(f.host) })
	if res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest); res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v once the call returned", res)
	}
}

// A failed call, or one whose read-back does not show the size's shares,
// is owed: the next sweep sends it again with no operator change, and no
// swap is held back meanwhile. The route records the new size anyway, so
// a swap admitted in between starts its successor at the new memory. Once
// applied, nothing more is sent.
func TestAFailedLiveSizeRetriesNextSweep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fail func(cgroup.Size) (instancectl.SizeReadBack, error)
	}{
		{"502", func(cgroup.Size) (instancectl.SizeReadBack, error) { return instancectl.SizeReadBack{}, errSize502 }},
		{"read-back disagrees", func(cgroup.Size) (instancectl.SizeReadBack, error) {
			return instancectl.SizeReadBack{SliceMemoryMax: half, CPUQuotaPercent: 100, CPUWeight: 100, IOWeight: 100}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSizeFixture(t, "", half)
			var failing atomic.Bool
			failing.Store(true)
			f.b.setSizeHook(func(size cgroup.Size) (instancectl.SizeReadBack, error) {
				if failing.Load() {
					return tc.fail(size)
				}
				return sizeApplied(size, half), nil
			})
			f.operatorSets("xlarge")
			f.sweep(t)
			// The column was read, so the route carries it whatever the CPU
			// and IO write did: the swap admitted now starts its successor
			// at xlarge's memory.
			res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
			if res.Outcome != SwapDone || res.Gen.Tier.MemoryMax != two {
				t.Fatalf("Swap = %+v after a failed call, want done at %d: only a call in flight holds a swap", res, two)
			}
			if ev := f.b.events(); indexPrefix(ev, fmt.Sprintf("raise:%d+%d", half, two)) < 0 {
				t.Fatalf("events %v: want the raise to 512 MiB + 2 GiB", ev)
			}
			f.sweep(t) // still failing: owed again
			failing.Store(false)
			f.sweep(t) // applied
			f.sweep(t)
			want := []string{sizeEv("xlarge"), sizeEv("xlarge"), sizeEv("xlarge")}
			if got := f.sizeEvents(); !slices.Equal(got, want) {
				t.Fatalf("size calls %v, want %v", got, want)
			}
		})
	}
}

// An owed write is sent even when the column has gone back to the size
// last applied: the failed call may have left the slice elsewhere, so the
// size in force now is sent once more.
func TestAnOwedLiveSizeIsSentAfterTheColumnReturns(t *testing.T) {
	t.Parallel()
	f := newSizeFixture(t, "", half)
	var failing atomic.Bool
	failing.Store(true)
	f.b.setSizeHook(func(size cgroup.Size) (instancectl.SizeReadBack, error) {
		if failing.Load() {
			return instancectl.SizeReadBack{}, errSize502
		}
		return sizeApplied(size, half), nil
	})
	f.operatorSets("xlarge")
	f.sweep(t)
	failing.Store(false)
	f.operatorSets("") // back to the build's tier, the column the entry started on
	f.sweep(t)
	f.sweep(t)
	if got, want := f.sizeEvents(), []string{sizeEv("xlarge"), sizeEv("standard")}; !slices.Equal(got, want) {
		t.Fatalf("size calls %v, want %v", got, want)
	}
}

// Back to the size in force: nothing is pending any more.
func TestSizeBackToTheOneInForceClearsPending(t *testing.T) {
	t.Parallel()
	f := newSizeFixture(t, "large", gib)
	f.operatorSets("small")
	f.sweep(t)
	f.operatorSets("large")
	f.sweep(t)
	if got, want := f.sizeEvents(), []string{sizeEv("small"), sizeEv("large")}; !slices.Equal(got, want) {
		t.Fatalf("size calls %v, want %v", got, want)
	}
	st := f.state(t)
	if s, _ := cgroup.SizeOf(cgroup.Limit{MemoryMax: f.tier()}); st.Want.Name != "large" || s.Name != st.Want.Name {
		t.Fatalf("SizeState = %+v at tier %d, want large with nothing pending", st, f.tier())
	}
}

// A release that changes the build's tier, sweeps, the backstop and a
// NoteSize with no size change: no live call, ever.
func TestNoLiveCallWithoutAnOperatorChange(t *testing.T) {
	t.Parallel()
	f := newSizeFixture(t, "", gib)
	f.b.tiers = map[string]cgroup.Limit{"v1": cgroup.TierChildren, "v2": cgroup.TierDefault}
	f.sweep(t)
	if res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest); res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	f.sweep(t)
	f.clk.advance(sizeBackstop)
	f.sweep(t)
	f.a.NoteSize(f.host) // an egress-only policy change
	f.sweep(t)
	if ev := f.sizeEvents(); len(ev) != 0 {
		t.Fatalf("size calls %v with no operator change", ev)
	}
}

// Preflight C6: a check that finds no change holds nothing. While it reads
// the registry the entry is not resizing, so a swap is admitted, and no
// root call follows.
func TestASizeCheckWithNoChangeHoldsNothing(t *testing.T) {
	t.Parallel()
	f := newSizeFixture(t, "", half)
	f.sweep(t)
	gate, entered := f.routes.arm()
	f.a.NoteSize(f.host)
	f.a.sweepOnce()
	<-entered
	if f.a.resizingForTest(f.host) {
		t.Fatal("a registry compare marked the entry resizing")
	}
	if res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest); res.Outcome != SwapDone {
		t.Fatalf("Swap during the check = %+v, want done", res)
	}
	close(gate)
	waitFor(t, "the size check to finish", func() bool { return f.a.sizeIdleForTest(f.host) })
	if ev := f.sizeEvents(); len(ev) != 0 {
		t.Fatalf("size calls %v with no operator change", ev)
	}
}

// A size change whose NoteSize was missed is found by the slow backstop
// compare, and nothing reads the registry before it is due.
func TestTheBackstopCatchesAMissedNoteSize(t *testing.T) {
	t.Parallel()
	f := newSizeFixture(t, "", half)
	f.sweep(t)
	f.routes.setSize(f.host, "large") // no NoteSize
	before := f.routes.count()
	f.sweep(t)
	if ev := f.sizeEvents(); len(ev) != 0 {
		t.Fatalf("size calls %v before the backstop", ev)
	}
	if got := f.routes.count(); got != before {
		t.Fatalf("%d registry reads before the backstop was due", got-before)
	}
	f.clk.advance(sizeBackstop)
	f.sweep(t)
	if got, want := f.sizeEvents(), []string{sizeEv("large")}; !slices.Equal(got, want) {
		t.Fatalf("size calls %v, want %v", got, want)
	}
}

// A backstop compare whose registry read fails is retried on the very next
// sweep, not five minutes later: the failed read moved the backstop clock,
// so the entry is marked.
func TestAFailedBackstopLookupRetriesNextSweep(t *testing.T) {
	t.Parallel()
	f := newSizeFixture(t, "", half)
	f.sweep(t)
	f.routes.setSize(f.host, "large") // no NoteSize
	f.clk.advance(sizeBackstop)
	f.routes.mu.Lock()
	f.routes.fails = 1
	f.routes.mu.Unlock()
	before := f.routes.count()
	f.sweep(t)
	if got := f.routes.count(); got != before+1 {
		t.Fatalf("%d registry reads, want the one failed backstop read", got-before)
	}
	if ev := f.sizeEvents(); len(ev) != 0 {
		t.Fatalf("size calls %v after a failed lookup", ev)
	}
	f.sweep(t) // the clock has not moved
	if got, want := f.sizeEvents(), []string{sizeEv("large")}; !slices.Equal(got, want) {
		t.Fatalf("size calls %v, want %v on the next sweep", got, want)
	}
}

// Nothing is sized live for a host that is asleep or a worker, and a host
// with no live size (flat) is asked once per change, with no retries.
func TestNoLiveCallForAsleepWorkerOrFlat(t *testing.T) {
	t.Parallel()
	t.Run("asleep", func(t *testing.T) {
		t.Parallel()
		f := newSizeFixture(t, "", half)
		asleep := testRoute("asleep.example.com")
		asleep.Size = "large"
		f.routes.put(asleep)
		f.a.NoteSize(asleep.Host)
		f.sweep(t)
		f.clk.advance(sizeBackstop)
		f.sweep(t)
		if ev := f.sizeEvents(); len(ev) != 0 {
			t.Fatalf("size calls %v for an asleep host", ev)
		}
		if _, ok := f.a.SizeState(asleep.Host); ok {
			t.Fatal("SizeState answered for an asleep host")
		}
	})
	t.Run("worker", func(t *testing.T) {
		t.Parallel()
		f := newSizeFixture(t, "", half)
		w := testWorkerRoute("bot.example.com")
		w.Hibernate = false
		f.routes.put(w)
		if err := f.a.WakeWorker(w); err != nil {
			t.Fatalf("WakeWorker: %v", err)
		}
		f.routes.setSize(w.Host, "large")
		f.a.NoteSize(w.Host)
		f.sweep(t)
		f.clk.advance(sizeBackstop)
		f.sweep(t)
		if ev := f.sizeEvents(); len(ev) != 0 {
			t.Fatalf("size calls %v for a worker", ev)
		}
		if _, ok := f.a.SizeState(w.Host); ok {
			t.Fatal("SizeState answered for a worker")
		}
	})
	t.Run("flat", func(t *testing.T) {
		t.Parallel()
		f := newSizeFixture(t, "", half)
		f.b.setSizeHook(func(cgroup.Size) (instancectl.SizeReadBack, error) {
			return instancectl.SizeReadBack{}, fmt.Errorf("flat row: %w", errSizeNotLive)
		})
		f.operatorSets("large")
		f.sweep(t)
		f.sweep(t)
		f.clk.advance(sizeBackstop)
		f.sweep(t)
		if got, want := f.sizeEvents(), []string{sizeEv("large")}; !slices.Equal(got, want) {
			t.Fatalf("size calls %v, want only %v", got, want)
		}
	})
}

// Under host claims root answers 503: nothing is written live, the call is
// not retried, the size is recorded, and the next start carries it (spec
// §5.4 rev 8).
func TestNoLiveChangeUnderClaims(t *testing.T) {
	t.Parallel()
	f := newSizeFixture(t, "", half)
	f.b.setSizeHook(func(cgroup.Size) (instancectl.SizeReadBack, error) {
		return instancectl.SizeReadBack{}, refusedByRoot(503)
	})
	f.operatorSets("xlarge")
	f.sweep(t)
	f.sweep(t)
	f.clk.advance(sizeBackstop)
	f.sweep(t)
	if got, want := f.sizeEvents(), []string{sizeEv("xlarge")}; !slices.Equal(got, want) {
		t.Fatalf("size calls %v, want only %v", got, want)
	}
	if st := f.state(t); st.Want.Name != "xlarge" {
		t.Fatalf("SizeState = %+v, want xlarge pending", st)
	}
	if got := f.tier(); got != half {
		t.Fatalf("captured tier %d, want %d unchanged", got, half)
	}
	// The next spawn: the host sleeps, then wakes on the size column.
	f.clk.advance(2 * time.Hour)
	f.a.sweepOnce()
	waitFor(t, "the host asleep", func() bool { return f.a.entryCount() == 0 })
	f.routes.mu.Lock()
	rt := f.routes.rows[f.host]
	f.routes.mu.Unlock()
	rt.Size = ""
	arrangeAwake(t, f.a, rt)
	if got := f.b.lastStartedRoute(); got.Size != "xlarge" || SizedLimit(got, cgroup.TierDefault).MemoryMax != two {
		t.Fatalf("the next spawn's route size %q, want xlarge at %d", got.Size, two)
	}
}

// A terminal stop joins a resize in flight before it releases the lease.
func TestJoinOpsWaitsForAResizeInFlight(t *testing.T) {
	t.Parallel()
	f := newSizeFixture(t, "", half)
	entered, gate := make(chan struct{}, 1), make(chan struct{})
	f.b.setSizeHook(func(size cgroup.Size) (instancectl.SizeReadBack, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
		return sizeApplied(size, half), nil
	})
	var joined atomic.Bool
	f.a.mu.Lock()
	f.a.joinWaiting = func(_, what string) {
		if what == "operation set" {
			joined.Store(true)
		}
	}
	f.a.mu.Unlock()
	f.operatorSets("large")
	f.a.sweepOnce()
	<-entered
	rep := f.b.lastRep()
	if !f.a.Bounce(f.host) {
		t.Fatal("Bounce found no awake instance")
	}
	waitFor(t, "the stop at the barrier", joined.Load)
	time.Sleep(150 * time.Millisecond)
	if rep.isClosed() {
		t.Fatal("the lease was released while a resize was in flight")
	}
	close(gate)
	waitFor(t, "the lease released after the resize", rep.isClosed)
}

// sizingBackend is the barrier fixture's backend with the live size seam:
// ResizeLive signals entered and blocks on gate.
type sizingBackend struct {
	*fakeBackend
	entered chan struct{}
	gate    chan struct{}
}

func (s *sizingBackend) ResizeLive(_ context.Context, _ registry.Route, size cgroup.Size) (instancectl.SizeReadBack, error) {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	<-s.gate
	return sizeApplied(size, half), nil
}

// Astra plan R8-1: a stop whose barrier gave up on a resize stays pending
// with the lease, and neither of reapCurrentGen's proofs releases it while
// the resize runs. Not parallel: it sets opJoinBound.
func TestPendingStopKeepsTheLeaseWhileAResizeRuns(t *testing.T) {
	prev := opJoinBound
	opJoinBound = 100 * time.Millisecond
	t.Cleanup(func() { opJoinBound = prev })
	for _, gens := range []bool{true, false} {
		name := "generations off"
		if gens {
			name = "generations on"
		}
		t.Run(name, func(t *testing.T) {
			x := awakeForBarrier(t, gens)
			sb := &sizingBackend{fakeBackend: x.b, entered: make(chan struct{}, 1), gate: make(chan struct{})}
			x.a.mu.Lock()
			x.a.backend = sb
			rt := x.a.entries[x.host].route
			x.a.mu.Unlock()
			rt.Size = "large"
			x.a.Routes = &liveRoutes{rows: map[string]registry.Route{x.host: rt}}
			x.a.NoteSize(x.host)
			x.a.sweepOnce()
			<-sb.entered
			rep := x.b.lastRep()
			if !x.a.Bounce(x.host) {
				t.Fatal("Bounce found no awake instance")
			}
			entry := func() (pending, reaping, resizing bool) {
				x.a.mu.Lock()
				defer x.a.mu.Unlock()
				e := x.a.entries[x.host]
				if e == nil {
					return false, false, false
				}
				return e.pendingStop, e.genReaping, e.ops.resizing
			}
			waitFor(t, "the stop pending past the barrier's bound", func() bool { p, _, _ := entry(); return p })
			for i := 0; i < 2; i++ {
				x.a.sweepOnce()
				waitFor(t, "the reap pass to finish", func() bool { _, r, _ := entry(); return !r })
				pending, _, resizing := entry()
				if rep.isClosed() || !pending || !resizing {
					t.Fatalf("sweep %d: lease closed %v, pending %v, resizing %v; want the lease held while the resize runs", i, rep.isClosed(), pending, resizing)
				}
			}
			close(sb.gate)
			waitFor(t, "the resize to finish", func() bool { _, _, r := entry(); return !r })
			x.a.sweepOnce()
			waitFor(t, "the lease released", rep.isClosed)
		})
	}
}
