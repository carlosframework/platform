package activator

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

// fleetKillBackend is the swap fake plus plan 2's KillGen, so a generation
// child's emptiness can be refused (err) and later proven.
type fleetKillBackend struct {
	*fakeSwapBackend
	kmu sync.Mutex
	err error
}

func (k *fleetKillBackend) KillGen(context.Context, registry.Route, uint64) error {
	k.kmu.Lock()
	defer k.kmu.Unlock()
	return k.err
}

func (k *fleetKillBackend) setErr(err error) {
	k.kmu.Lock()
	k.err = err
	k.kmu.Unlock()
}

// fleetFixture is a swap fixture whose build v2 runs at the fleet size 4g
// on box-1, with avail as the box's available memory. reads counts avail
// calls.
type fleetFixture struct {
	*swapFixture
	kb    *fleetKillBackend
	reads atomic.Int32
}

func newFleetFixture(t *testing.T, avail func() (int64, error)) *fleetFixture {
	t.Helper()
	var kb *fleetKillBackend
	f := newSwapFixtureOn(t, func(b *fakeSwapBackend) Backend {
		b.tiers = map[string]cgroup.Limit{"v2": fleetLimit(t, "4g")}
		kb = &fleetKillBackend{fakeSwapBackend: b}
		return kb
	})
	ff := &fleetFixture{swapFixture: f, kb: kb}
	f.a.BoxLabel = "box-1"
	f.a.fleetReserve.avail = func() (int64, error) {
		ff.reads.Add(1)
		return avail()
	}
	return ff
}

func fleetLimit(t *testing.T, name string) cgroup.Limit {
	t.Helper()
	s, ok := cgroup.SizeByName(name)
	if !ok {
		t.Fatalf("no size %q", name)
	}
	return s.Limit
}

func fixedAvail(n int64) func() (int64, error) {
	return func() (int64, error) { return n, nil }
}

// awakeHost wakes a second app's host on the fixture's Service, at its own
// incumbent generation, and returns its incumbent process.
func (f *fleetFixture) awakeHost(t *testing.T, host string, n uint64) (*fakeProc, Gen) {
	t.Helper()
	rt := testRoute(host)
	rdir := t.TempDir()
	rt.Socket, rt.DBPath = filepath.Join(rdir, "app.sock"), filepath.Join(rdir, "app.db")
	arrangeAwake(t, f.a, rt)
	g := Gen{N: n, Socket: fmt.Sprintf("/run/carlos/g/inc%d.sock", n), Control: fmt.Sprintf("/run/carlos/g/inc%d.sock.control", n),
		Build: "v1", StagedPath: "/opt/carlos/versions/v1/app"}
	setCurrentGen(t, f.a, host, g)
	return f.b.lastProc(), g
}

func setStuck(p *fakeProc, stuck bool) {
	p.mu.Lock()
	p.stuck = stuck
	p.mu.Unlock()
}

// memberDones is the done channel of every member of host's set, captured
// before a reap: leaveSet releases the reservation before it closes done,
// so a closed done means the release has happened (an empty set alone
// does not).
func (f *fleetFixture) memberDones(t *testing.T, host string) []chan struct{} {
	t.Helper()
	f.a.mu.Lock()
	defer f.a.mu.Unlock()
	var out []chan struct{}
	for _, m := range f.a.entries[host].ops.members {
		out = append(out, m.done)
	}
	if len(out) == 0 {
		t.Fatalf("%s has no member to wait on", host)
	}
	return out
}

func waitDone(t *testing.T, what string, dones []chan struct{}) {
	t.Helper()
	for _, d := range dones {
		select {
		case <-d:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (f *fleetFixture) members(host string) int {
	_, m := f.a.genStateForTest(host)
	return len(m)
}

// Two apps on one box start overlaps to fleet-size successors at once, with
// room for one. Exactly one is admitted. The refused one never raises its
// parent or spawns, its incumbent is not stopped and keeps serving, and its
// refusal is PS-2-C05. The admitted one completes as any swap, and its
// bytes return only when its retiring generation is proven empty.
func TestFleetLargeSwapReservesHeadroom(t *testing.T) {
	f := newFleetFixture(t, fixedAvail(6*gib))
	need := fleetLimit(t, "4g").MemoryMax
	inc1 := f.b.lastProc()
	inc2, gen2 := f.awakeHost(t, "shop.example.com", 1<<41)
	setStuck(inc1, true)
	setStuck(inc2, true)
	incs := map[string]*fakeProc{f.host: inc1, "shop.example.com": inc2}
	sockets := map[string]string{f.host: f.incumbent.Socket, "shop.example.com": gen2.Socket}

	gate := make(chan struct{})
	f.b.onRaise = func() { <-gate } // the admitted one waits at its raise
	type outcome struct {
		host string
		res  SwapResult
	}
	results := make(chan outcome, 2)
	for _, host := range []string{f.host, "shop.example.com"} {
		at := f.attempt(ModeOverlap)
		at.Host = host
		goTracked(func() { results <- outcome{host, f.a.Swap(context.Background(), at, f.newest)} })
	}
	var refused outcome
	select {
	case refused = <-results:
	case <-time.After(10 * time.Second):
		close(gate)
		t.Fatal("neither overlap was refused: both reached the raise")
	}
	want := "not enough free memory on box-1 to start the new build beside the old one. the old build is still serving"
	if refused.res.Outcome != SwapAbandoned || refused.res.Reason != want || refused.res.Executed {
		t.Fatalf("the refused overlap = %+v, want abandoned with %q", refused.res, want)
	}
	if !errors.Is(refused.res.Err, errFleetNoRoom) || !errors.Is(refused.res.Err, ErrFleetOverlapRefused) {
		t.Fatalf("the refusal's error %v does not wrap errFleetNoRoom", refused.res.Err)
	}
	if got := f.a.fleetReserve.held(); got != need {
		t.Fatalf("reserved %d while one overlap is admitted, want %d", got, need)
	}
	close(gate)
	admitted := <-results
	if admitted.host == refused.host {
		t.Fatal("both results are the same host's")
	}

	gens, raises, _ := f.b.calls()
	admittedOverlaps := raises
	refusedIncumbentStops := incs[refused.host].stopCalls()
	if admittedOverlaps != 1 || gens != 1 || refusedIncumbentStops != 0 {
		t.Fatalf("admittedOverlaps=%d spawns=%d refusedIncumbentStops=%d, want 1, 1, 0", admittedOverlaps, gens, refusedIncumbentStops)
	}
	if sock, ok := f.a.AppSocket(refused.host); !ok || sock != sockets[refused.host] {
		t.Fatalf("the refused app serves from %q (%v), want its incumbent %q", sock, ok, sockets[refused.host])
	}
	if n := f.members(refused.host); n != 0 {
		t.Fatalf("the refused overlap left %d member(s)", n)
	}

	// The admitted overlap switched; its incumbent is stopped as any swap's,
	// but its exit is not yet proven, so its bytes stay reserved.
	if admitted.res.Outcome != SwapDone {
		t.Fatalf("the admitted overlap = %+v, want done", admitted.res)
	}
	if !incs[admitted.host].isStopped() && incs[admitted.host].stopCalls() == 0 {
		t.Fatal("the admitted overlap never stopped its incumbent")
	}
	if got := f.a.fleetReserve.held(); got != need {
		t.Fatalf("reserved %d before the retiring generation is proven gone, want %d", got, need)
	}
	incs[admitted.host].exit()
	f.a.sweepOnce()
	waitFor(t, "the retiring generation's bytes returned", func() bool { return f.a.fleetReserve.held() == 0 })
	if n := f.members(admitted.host); n != 0 {
		t.Fatalf("%d member(s) left after the proof", n)
	}
}

// A failed successor whose termination is not proven keeps its reservation;
// the sweep's reapExited proof releases it, once.
func TestFleetReserveUnprovenCandidate(t *testing.T) {
	f := newFleetFixture(t, fixedAvail(16*gib))
	need := fleetLimit(t, "4g").MemoryMax
	f.b.genStuck = true
	f.a.genHealth = func(context.Context, Gen) error { return errors.New("unhealthy: HTTP 503") }
	res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
	if res.Outcome != SwapFailed {
		t.Fatalf("Swap = %+v, want failed", res)
	}
	if got := f.a.fleetReserve.held(); got != need {
		t.Fatalf("reserved %d with the candidate unproven, want %d", got, need)
	}
	f.a.sweepOnce() // the leader still runs: a re-stop, no proof
	if got := f.a.fleetReserve.held(); got != need {
		t.Fatalf("reserved %d after a sweep that proved nothing, want %d", got, need)
	}
	_, p := f.b.lastGen()
	p.exit()
	dones := f.memberDones(t, f.host)
	f.a.sweepOnce()
	waitDone(t, "the candidate reaped", dones)
	if got := f.a.fleetReserve.held(); got != 0 {
		t.Fatalf("reserved %d after the proof, want 0", got)
	}
	f.a.sweepOnce()
	if got := f.a.fleetReserve.held(); got != 0 {
		t.Fatalf("reserved %d after a second sweep, want 0 (released once)", got)
	}
}

// After promotion, an unproven retiring generation keeps the reservation
// until the sweep proves it gone.
func TestFleetReserveUnprovenRetiring(t *testing.T) {
	f := newFleetFixture(t, fixedAvail(16*gib))
	need := fleetLimit(t, "4g").MemoryMax
	inc := f.b.lastProc()
	setStuck(inc, true)
	res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
	if res.Outcome != SwapDone || res.Reason == "" {
		t.Fatalf("Swap = %+v, want done with the retiring generation unproven", res)
	}
	if got := f.a.fleetReserve.held(); got != need {
		t.Fatalf("reserved %d with the retiring generation unproven, want %d", got, need)
	}
	f.a.sweepOnce()
	if got := f.a.fleetReserve.held(); got != need {
		t.Fatalf("reserved %d after a sweep that proved nothing, want %d", got, need)
	}
	inc.exit()
	dones := f.memberDones(t, f.host)
	f.a.sweepOnce()
	waitDone(t, "the retiring generation reaped", dones)
	if got := f.a.fleetReserve.held(); got != 0 {
		t.Fatalf("reserved %d after the proof, want 0", got)
	}
}

// A refused raise, and a context cancelled before the spawn, ran nothing:
// the reservation is released at once, even while the member's own child
// cannot be proven empty. A second release is a no-op.
func TestFleetReserveFailBeforeSpawn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(f *fleetFixture, cancel context.CancelFunc)
	}{
		{"raise refused", func(f *fleetFixture, _ context.CancelFunc) {
			f.b.raiseErr = fmt.Errorf("parent: %w", errNoGenContainment)
		}},
		{"raise failed after a write", func(f *fleetFixture, _ context.CancelFunc) {
			f.b.raiseErr = errors.New("cgroup: parent memory.high: device or resource busy")
		}},
		{"cancelled before spawn", func(f *fleetFixture, cancel context.CancelFunc) {
			f.b.onRaise = cancel
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFleetFixture(t, fixedAvail(16*gib))
			f.kb.setErr(errors.New("the child cannot be proven empty"))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tc.arrange(f, cancel)
			res := f.a.Swap(ctx, f.attempt(ModeOverlap), f.newest)
			if res.Outcome == SwapDone || res.Executed {
				t.Fatalf("Swap = %+v, want a refusal that ran nothing", res)
			}
			if gens, _, _ := f.b.calls(); gens != 0 {
				t.Fatalf("%d spawn(s), want none", gens)
			}
			if got := f.a.fleetReserve.held(); got != 0 {
				t.Fatalf("reserved %d after a failure that ran nothing, want 0", got)
			}
		})
	}
	t.Run("release twice", func(t *testing.T) {
		r := newFleetReservations(fixedAvail(8 * gib))
		tok, err := r.reserve(4 * gib)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.reserve(5 * gib); !errors.Is(err, errFleetNoRoom) {
			t.Fatalf("a reserve past the room = %v, want errFleetNoRoom", err)
		}
		tok.release()
		tok.release()
		if got := r.held(); got != 0 {
			t.Fatalf("reserved %d after two releases of one token, want 0", got)
		}
		var none *fleetToken
		none.release()
	})
}

// A spawn error with no process handle is not proof that nothing ran. With
// its termination proof failing the reservation stays; a later sweep that
// proves the generation empty releases it, once.
func TestFleetReserveSpawnErrorKeeps(t *testing.T) {
	f := newFleetFixture(t, fixedAvail(16*gib))
	need := fleetLimit(t, "4g").MemoryMax
	f.b.genErr = errors.New("exec: control channel closed mid-start")
	f.kb.setErr(errors.New("the child still holds a process"))
	res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
	if res.Outcome == SwapDone {
		t.Fatalf("Swap = %+v, want a failure", res)
	}
	if got := f.a.fleetReserve.held(); got != need {
		t.Fatalf("reserved %d after a spawn error with an unproven child, want %d", got, need)
	}
	f.a.sweepOnce()
	waitFor(t, "the reaper's failed proof", func() bool {
		f.a.mu.Lock()
		defer f.a.mu.Unlock()
		for _, m := range f.a.entries[f.host].ops.members {
			if m.reaping {
				return false
			}
		}
		return true
	})
	if got := f.a.fleetReserve.held(); got != need {
		t.Fatalf("reserved %d after a failed proof, want %d", got, need)
	}
	f.kb.setErr(nil)
	dones := f.memberDones(t, f.host)
	f.a.sweepOnce()
	waitDone(t, "the generation proven empty", dones)
	if got := f.a.fleetReserve.held(); got != 0 {
		t.Fatalf("reserved %d after the proof, want 0", got)
	}
	f.a.sweepOnce()
	if got := f.a.fleetReserve.held(); got != 0 {
		t.Fatalf("reserved %d after another sweep, want 0", got)
	}
}

// An xlarge-to-xlarge overlap takes no reservation and is admitted whatever
// avail says: the existing sizes behave as before.
func TestFleetReserveSkipsExistingSizes(t *testing.T) {
	f := newFleetFixture(t, func() (int64, error) { return 0, errors.New("meminfo unreadable") })
	xl := fleetLimit(t, "xlarge")
	f.b.gmu.Lock()
	f.b.tiers = map[string]cgroup.Limit{"v1": xl, "v2": xl}
	f.b.gmu.Unlock()
	res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
	if res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v, want done", res)
	}
	if n := f.reads.Load(); n != 0 {
		t.Fatalf("available memory read %d time(s) for an xlarge overlap, want 0", n)
	}
	if got := f.a.fleetReserve.held(); got != 0 {
		t.Fatalf("reserved %d, want 0", got)
	}
}

// An unreadable available memory refuses a fleet-size overlap, leaving the
// old build serving.
func TestFleetReserveUnreadable(t *testing.T) {
	f := newFleetFixture(t, func() (int64, error) { return 0, errors.New("meminfo: no MemAvailable line") })
	inc := f.b.lastProc()
	res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
	want := "not enough free memory on box-1 to start the new build beside the old one. the old build is still serving"
	if res.Outcome != SwapAbandoned || res.Reason != want || !errors.Is(res.Err, ErrFleetOverlapRefused) {
		t.Fatalf("Swap = %+v, want abandoned with %q, matching ErrFleetOverlapRefused", res, want)
	}
	if gens, raises, _ := f.b.calls(); gens != 0 || raises != 0 {
		t.Fatalf("%d spawn(s), %d raise(s), want none", gens, raises)
	}
	if inc.stopCalls() != 0 {
		t.Fatal("the incumbent was stopped")
	}
	if got := f.appSocket(t); got != f.incumbent.Socket {
		t.Fatalf("serving from %q, want the incumbent", got)
	}
}

func TestParseMemAvailable(t *testing.T) {
	got, err := parseMemAvailable([]byte("MemTotal:       32617072 kB\nMemFree:         1000 kB\nMemAvailable:   20000000 kB\n"))
	if err != nil || got != 20000000<<10 {
		t.Fatalf("parseMemAvailable = %d, %v", got, err)
	}
	for _, bad := range []string{"MemTotal: 1 kB\n", "MemAvailable: x kB\n", "MemAvailable: 12\n", "MemAvailable: -1 kB\n"} {
		if _, err := parseMemAvailable([]byte(bad)); err == nil {
			t.Errorf("parseMemAvailable(%q) accepted", bad)
		}
	}
}

// The read of available memory, the comparison and the add are one
// critical section: two reserves racing over room for one admit exactly
// one, even when the second reaches its read while the first is inside its
// own. Without the lock both would read the same free memory.
func TestFleetReserveOneLock(t *testing.T) {
	firstIn, secondIn := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	r := newFleetReservations(func() (int64, error) {
		if calls.Add(1) == 1 {
			close(firstIn)
			select {
			case <-secondIn: // only possible without the lock
			case <-time.After(300 * time.Millisecond):
			}
		} else {
			close(secondIn)
		}
		return 6 * gib, nil
	})
	errs := make(chan error, 2)
	goTracked(func() { _, err := r.reserve(4 * gib); errs <- err })
	<-firstIn
	goTracked(func() { _, err := r.reserve(4 * gib); errs <- err })
	admitted := 0
	for range 2 {
		if err := <-errs; err == nil {
			admitted++
		} else if !errors.Is(err, errFleetNoRoom) {
			t.Fatalf("reserve: %v", err)
		}
	}
	if admitted != 1 || r.held() != 4*gib {
		t.Fatalf("admitted %d, reserved %d; want 1 and %d", admitted, r.held(), 4*gib)
	}
}
