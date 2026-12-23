package activator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// cmdSwapBackend is the swap fixture's backend with the run capability, on
// the nested layout (merge ruling M2).
type cmdSwapBackend struct {
	*fakeSwapBackend
	cmu     sync.Mutex
	unit    *fakeCmdUnit
	ttyUnit *fakeCmdUnit // a session's (spec.TTY set) unit
	specs   []CmdSpec
	gate    chan struct{} // when set, StartCmd blocks until it closes
	entered chan struct{} // when set, closed as StartCmd is entered
	onStart func()        // when set, runs inside StartCmd, before the unit is handed back
}

func (b *cmdSwapBackend) StartCmd(_ context.Context, _ registry.Route, spec CmdSpec) (CmdUnit, error) {
	b.cmu.Lock()
	gate, entered, onStart := b.gate, b.entered, b.onStart
	b.entered = nil
	b.cmu.Unlock()
	if entered != nil {
		close(entered)
	}
	if onStart != nil {
		onStart()
	}
	if gate != nil {
		<-gate
	}
	b.cmu.Lock()
	defer b.cmu.Unlock()
	b.specs = append(b.specs, spec)
	if spec.TTY != nil {
		return b.ttyUnit, nil
	}
	return b.unit, nil
}

func (b *cmdSwapBackend) started() []CmdSpec {
	b.cmu.Lock()
	defer b.cmu.Unlock()
	return slices.Clone(b.specs)
}

func newCmdSwapFixture(t *testing.T) (*swapFixture, *cmdSwapBackend) {
	t.Helper()
	var cb *cmdSwapBackend
	f := newSwapFixtureOn(t, func(b *fakeSwapBackend) Backend {
		cb = &cmdSwapBackend{fakeSwapBackend: b, unit: &fakeCmdUnit{}, ttyUnit: &fakeCmdUnit{term: &fakeTerminal{}}}
		return cb
	})
	f.b.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
	return f, cb
}

func (a *Service) runGenOf(h CmdHandle) Gen {
	a.mu.Lock()
	defer a.mu.Unlock()
	return h.(*cmdRun).h.gen
}

// A run whose unit is starting refuses an overlap swap's admission: the
// attempt is abandoned with nothing spawned, never admitted to retire the
// generation that run is starting against. Once the start has returned,
// the same attempt is admitted (merge ruling M2).
func TestARunStartInFlightRefusesAnOverlapSwap(t *testing.T) {
	f, cb := newCmdSwapFixture(t)
	cb.gate, cb.entered = make(chan struct{}), make(chan struct{})
	entered := cb.entered
	type ran struct {
		h   CmdHandle
		err error
	}
	done := make(chan ran, 1)
	go func() {
		h, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_a"})
		done <- ran{h, err}
	}()
	<-entered
	res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
	if res.Outcome != SwapAbandoned || !strings.Contains(res.Reason, errSwapBusy.Error()) || res.Executed {
		t.Fatalf("Swap during the run's start = %+v, want abandoned as busy with nothing run", res)
	}
	if gens, raises, _ := f.b.calls(); gens != 0 || raises != 0 {
		t.Fatalf("the refused attempt spawned %d generations and raised %d times", gens, raises)
	}
	close(cb.gate)
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if g := f.a.runGenOf(r.h); g.N != f.incumbent.N {
		t.Fatalf("the run was admitted against generation %d, want the incumbent %d", g.N, f.incumbent.N)
	}
	f.rev.Add(1)
	if res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest); res.Outcome != SwapDone {
		t.Fatalf("Swap after the start = %+v", res)
	}
}

// A run that arrives while an overlap successor is spawning starts no unit
// against the incumbent, which is about to retire: it waits for the switch
// and then runs the successor's build, admitted against the successor's
// generation (merge ruling M2).
func TestARunWaitsForAPendingSwitch(t *testing.T) {
	t.Parallel()
	f, cb := newCmdSwapFixture(t)
	f.b.gmu.Lock()
	f.b.genGate = make(chan struct{})
	f.b.gmu.Unlock()
	swapped := make(chan SwapResult, 1)
	go func() { swapped <- f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest) }()
	waitFor(t, "the successor in the operation set", func() bool {
		_, members := f.a.genStateForTest(f.host)
		return len(members) == 1
	})
	type ran struct {
		h   CmdHandle
		err error
	}
	done := make(chan ran, 1)
	go func() {
		h, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_a"})
		done <- ran{h, err}
	}()
	time.Sleep(3 * cmdSwitchPoll)
	if n := len(cb.started()); n != 0 {
		t.Fatalf("%d units started while a successor was pending", n)
	}
	f.b.gmu.Lock()
	close(f.b.genGate)
	f.b.gmu.Unlock()
	res := <-swapped
	if res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	defer r.h.Release()
	if g := f.a.runGenOf(r.h); g.N != res.Gen.N {
		t.Fatalf("the run was admitted against generation %d, want the successor %d", g.N, res.Gen.N)
	}
	specs := cb.started()
	if len(specs) != 1 || specs[0].serving == nil || specs[0].serving.Path != f.staged {
		t.Fatalf("the run started %+v, want one unit on the successor's build %s", specs, f.staged)
	}
	if n, _ := cb.unit.stopped(); n != 0 {
		t.Fatal("a run on the current generation was interrupted")
	}
}

// supersededLog records a hold's OnSuperseded calls (#2090).
type supersededLog struct {
	mu    sync.Mutex
	calls [][2]string
}

func (l *supersededLog) note(kept, live string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, [2]string{kept, live})
}

func (l *supersededLog) got() [][2]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

// A running command on a generation a swap retires keeps running that
// generation's build until it ends on its own (#2090): the swap neither
// stops it nor waits for it, whatever the swap's cause, and the command is
// told once which build it keeps and which is live now. The instance
// serves the new build throughout.
func TestARunOnARetiredGenerationKeepsRunningItsBuild(t *testing.T) {
	t.Parallel()
	for _, cause := range []Cause{CauseRelease, CauseRestart, CauseConfig} {
		t.Run(string(cause), func(t *testing.T) {
			f, cb := newCmdSwapFixture(t)
			var log supersededLog
			h, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_a", OnSuperseded: log.note})
			if err != nil {
				t.Fatal(err)
			}
			if g := f.a.runGenOf(h); g.N != f.incumbent.N || g.StagedPath != f.incumbent.StagedPath {
				t.Fatalf("the run was admitted against %+v, want the incumbent", g)
			}
			at := f.attempt(ModeOverlap)
			at.Cause = cause
			if res := f.a.Swap(context.Background(), at, f.newest); res.Outcome != SwapDone {
				t.Fatalf("Swap = %+v", res)
			}
			waitFor(t, "the run told it was superseded", func() bool { return len(log.got()) == 1 })
			if got, want := log.got()[0], [2]string{f.incumbent.Build, at.Build}; got != want {
				t.Fatalf("OnSuperseded(%q, %q), want (%q, %q)", got[0], got[1], want[0], want[1])
			}
			// The switch asks for no stop: nothing can be in flight.
			if askedStop(h) {
				t.Fatal("the swap asked the run's unit to stop")
			}
			if n, _ := cb.unit.stopped(); n != 0 {
				t.Fatalf("the swap stopped the run's unit %d times", n)
			}
			if why, at := h.Interrupted(); why != "" || !at.IsZero() {
				t.Fatalf("Interrupted() = %q at %v, want none", why, at)
			}
			if f.a.runGenOf(h).N != f.incumbent.N {
				t.Fatal("the run's generation changed under it")
			}
			if err := h.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			h.Release()
			if f.a.entryCount() != 1 {
				t.Fatal("the run's end stopped the instance")
			}
			if n := len(log.got()); n != 1 {
				t.Fatalf("OnSuperseded called %d times, want once", n)
			}
		})
	}
}

// A run on a retired generation keeps that generation's build in the
// generations file while it runs and until it is proven settled, so root
// neither restages nor sweeps the bytes the command runs; the settle that
// proves it releases the pin (merge ruling M2, #2090).
func TestARetiredRunKeepsItsBuildPinnedUntilItSettles(t *testing.T) {
	t.Parallel()
	f, cb := newCmdSwapFixture(t)
	path := release.GenerationsPath(t.TempDir())
	f.a.GenerationsFile = path
	h, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatal(err)
	}
	res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
	if res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	// The file as production last wrote it: never rewritten here, so the
	// pin's release below is the settle's own republication (onProven).
	pinned := func() bool { return slices.Contains(readPinPaths(t, path, f.host), f.incumbent.StagedPath) }
	_, members := f.a.genStateForTest(f.host)
	if len(members) != 0 {
		t.Fatalf("the retiring generation is still a member: %v", members)
	}
	if !pinned() {
		t.Fatal("the retired build went from the generations file while its run still ran")
	}
	// The run's own stop fails once: the build stays pinned.
	cb.unit.setSettleErr(errors.New("processes remained"))
	if err := h.Stop(context.Background()); err == nil {
		t.Fatal("Stop succeeded with a failing settle")
	}
	if !pinned() {
		t.Fatal("the retired build went from the generations file while its run was unsettled")
	}
	cb.unit.setSettleErr(nil)
	if err := h.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitFor(t, "the pin released", func() bool { return !pinned() })
	h.Release()
}

// A run waiting for a switch carries its own deadline and cancellation:
// cancelled or expired while the successor is held, it starts nothing,
// before or after the switch, and returns its context's error. A Recheck
// that refuses after the wait starts nothing either (re-review 5).
func TestARunEndedDuringASwitchWaitNeverStarts(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		ctx     func() (context.Context, context.CancelFunc)
		cancel  bool
		recheck error
		want    error
	}{
		{name: "cancelled", ctx: func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, cancel: true, want: context.Canceled},
		{name: "expired", ctx: func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 3*cmdSwitchPoll)
		}, want: context.DeadlineExceeded},
		{name: "recheck refuses", ctx: func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) },
			recheck: errors.New("the record no longer names the run"), want: nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, cb := newCmdSwapFixture(t)
			f.b.gmu.Lock()
			f.b.genGate = make(chan struct{})
			f.b.gmu.Unlock()
			swapped := make(chan SwapResult, 1)
			go func() { swapped <- f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest) }()
			waitFor(t, "the successor in the operation set", func() bool {
				_, members := f.a.genStateForTest(f.host)
				return len(members) == 1
			})
			ctx, cancel := c.ctx()
			defer cancel()
			var rechecks int
			spec := CmdSpec{RunID: "run_a"}
			if c.recheck != nil {
				spec.Recheck = func(context.Context) error { rechecks++; return c.recheck }
			}
			done := make(chan error, 1)
			go func() {
				_, err := f.a.RunCmd(ctx, testRoute(f.host), spec)
				done <- err
			}()
			waitFor(t, "the run waiting", func() bool {
				f.a.mu.Lock()
				defer f.a.mu.Unlock()
				e := f.a.entries[f.host]
				return e != nil && e.cmd != nil
			})
			time.Sleep(cmdSwitchPoll)
			if c.cancel {
				cancel()
			}
			if c.want != nil {
				if err := <-done; !errors.Is(err, c.want) {
					t.Fatalf("RunCmd = %v, want %v", err, c.want)
				}
			}
			f.b.gmu.Lock()
			close(f.b.genGate)
			f.b.gmu.Unlock()
			if res := <-swapped; res.Outcome != SwapDone {
				t.Fatalf("Swap = %+v", res)
			}
			if c.want == nil {
				if err := <-done; !errors.Is(err, c.recheck) || rechecks != 1 {
					t.Fatalf("RunCmd = %v after %d rechecks, want the recheck's refusal after one", err, rechecks)
				}
			}
			time.Sleep(2 * cmdSwitchPoll)
			if n := len(cb.started()); n != 0 {
				t.Fatalf("%d units started for a run that ended before its launch", n)
			}
			f.a.mu.Lock()
			attached := f.a.entries[f.host].cmd != nil
			f.a.mu.Unlock()
			if attached {
				t.Fatal("the ended run is still attached to the instance")
			}
		})
	}
}

// A run on a generation a swap retired, whose own stop (its command ended,
// or reached its timeout) fails once while the instance stays awake: the
// sweeps alone retry the settle, actStopTimeout apart, prove it, drop the
// retired build's pin, and the next run is admitted. The run's handle and
// the pin stay until then (re-review 6, #2090).
func TestARetiredRunsFailedStopIsSettledBySweeps(t *testing.T) {
	t.Parallel()
	for _, released := range []bool{false, true} {
		t.Run(map[bool]string{false: "attached", true: "released"}[released], func(t *testing.T) {
			f, cb := newCmdSwapFixture(t)
			path := release.GenerationsPath(t.TempDir())
			f.a.GenerationsFile = path
			h, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_a"})
			if err != nil {
				t.Fatal(err)
			}
			if res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest); res.Outcome != SwapDone {
				t.Fatalf("Swap = %+v", res)
			}
			cb.unit.setSettleErr(errors.New("instance control: 502 mid-roll"))
			if err := h.Stop(context.Background()); err == nil {
				t.Fatal("Stop succeeded with a failing settle")
			}
			if n, _ := cb.unit.stopped(); n != 1 {
				t.Fatalf("stops %d, want the run's own", n)
			}
			if why, _ := h.Interrupted(); why != "" {
				t.Fatalf("Interrupted() = %q, want none: the run ended on its own", why)
			}
			if released {
				h.Release() // the worker wrote its result and let go
			}
			if _, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_b"}); !errors.Is(err, ErrCmdBusy) {
				t.Fatalf("a run while the retired one is unproven: %v, want ErrCmdBusy", err)
			}
			pinned := func() bool {
				return slices.Contains(readPinPaths(t, path, f.host), f.incumbent.StagedPath)
			}
			if !pinned() {
				t.Fatal("the retired build lost its pin while its run was unproven")
			}
			cb.unit.setSettleErr(nil)
			f.a.sweepOnce() // within actStopTimeout of the failure: not yet
			time.Sleep(50 * time.Millisecond)
			if n, _ := cb.unit.stopped(); n != 1 {
				t.Fatalf("the sweep retried %d times inside actStopTimeout", n-1)
			}
			f.clk.advance(actStopTimeout)
			f.a.sweepOnce()
			waitFor(t, "the sweep's retry proving the run stopped", func() bool { return h.(*cmdRun).h.provenSettled() })
			if n, _ := cb.unit.stopped(); n != 2 {
				t.Fatalf("stops %d, want the failed one and the sweep's", n)
			}
			waitFor(t, "the pin released", func() bool { return !pinned() })
			if !released {
				h.Release()
			}
			h2, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_b"})
			if err != nil {
				t.Fatalf("the next run: %v", err)
			}
			h2.Release()
			if f.a.entryCount() != 1 {
				t.Fatal("the instance stopped")
			}
		})
	}
}

// askedStop reports whether a stop was ever asked for h's unit.
func askedStop(h CmdHandle) bool {
	hold := h.(*cmdRun).h
	hold.mu.Lock()
	defer hold.mu.Unlock()
	return hold.asked
}

// settlingDone reports whether no settle attempt is in flight.
func (h *cmdHold) settlingDone() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.settling == nil
}

// readPinPaths is host's staged paths in the generations file. A read
// that meets a write in progress (another goroutine republishing) is
// tried again, as root would on its next pass.
func readPinPaths(t *testing.T, path, host string) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		g, err := release.ReadGenerations(path)
		if err == nil && g != nil {
			return g.Paths[host]
		}
		if time.Now().After(deadline) {
			t.Fatalf("ReadGenerations: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// buildRecorder is a Service.BeforeExec that keeps every record in order:
// its last entry for a host is that host's last_executed.
type buildRecorder struct {
	mu     sync.Mutex
	builds []string
	err    error
	hook   func() // runs inside the write, when set
}

func (r *buildRecorder) record(_ context.Context, _, build string) error {
	r.mu.Lock()
	hook, err := r.hook, r.err
	if err == nil {
		r.builds = append(r.builds, build)
	}
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}

func (r *buildRecorder) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.builds) == 0 {
		return ""
	}
	return r.builds[len(r.builds)-1]
}

// A successor B records its build and then fails its health check, so the
// incumbent A goes on serving under a build state that names B. A command
// then runs A: its build is recorded before its unit starts, so the build
// state names A again, as it does for the sidecar (settings spec §4.2;
// second merge review, finding 1).
func TestARunRecordsItsServingBuildBeforeItStarts(t *testing.T) {
	f, cb := newCmdSwapFixture(t)
	rec := &buildRecorder{}
	f.a.BeforeExec = rec.record
	f.a.genHealth = func(context.Context, Gen) error { return errors.New("502 from the successor") }
	if res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest); res.Outcome != SwapFailed || !res.Executed {
		t.Fatalf("Swap = %+v, want the successor to have run and failed", res)
	}
	if got := rec.last(); got != "v2" {
		t.Fatalf("after the failed successor the build state names %q, want its v2", got)
	}
	if cur, _ := f.a.genStateForTest(f.host); cur.N != f.incumbent.N {
		t.Fatalf("generation %d is serving, want the incumbent", cur.N)
	}
	// What the build state names at the moment the unit starts.
	var atStart string
	cb.cmu.Lock()
	cb.onStart = func() { atStart = rec.last() }
	cb.cmu.Unlock()
	h, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	if got := rec.last(); got != f.incumbent.Build {
		t.Fatalf("after the command the build state names %q, want the serving %q", got, f.incumbent.Build)
	}
	if specs := cb.started(); len(specs) != 1 || specs[0].serving == nil || specs[0].serving.Path != f.incumbent.StagedPath {
		t.Fatalf("the command started %+v, want one unit on the incumbent's build", specs)
	}
	if atStart != f.incumbent.Build {
		t.Fatalf("the unit started with the build state naming %q: the record must come first", atStart)
	}
}

// A build state that cannot be written launches no command (settings spec
// §4.2): the run is refused, the hold is released, and the instance and its
// next run are unaffected. A stop, or the run's own cancel, that lands
// during the write starts nothing either.
func TestARunWhoseBuildRecordFailsOrIsOvertakenNeverStarts(t *testing.T) {
	t.Parallel()
	t.Run("the write fails", func(t *testing.T) {
		f, cb := newCmdSwapFixture(t)
		rec := &buildRecorder{err: errors.New("bucket: 503")}
		f.a.BeforeExec = rec.record
		if _, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_a"}); !errors.Is(err, errBuildStateUnwritten) {
			t.Fatalf("RunCmd = %v, want errBuildStateUnwritten", err)
		}
		if n := len(cb.started()); n != 0 {
			t.Fatalf("%d units started over an unwritten build state", n)
		}
		rec.mu.Lock()
		rec.err = nil
		rec.mu.Unlock()
		h, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_b"})
		if err != nil {
			t.Fatalf("the next run: %v (the refused one must leave no hold)", err)
		}
		h.Release()
	})
	t.Run("a stop lands during the write", func(t *testing.T) {
		f, cb := newCmdSwapFixture(t)
		rec := &buildRecorder{}
		rec.hook = func() { f.a.Bounce(f.host) }
		f.a.BeforeExec = rec.record
		_, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_a"})
		var se *CmdStoppedError
		if !errors.As(err, &se) || se.Reason != StopRestart {
			t.Fatalf("RunCmd = %v, want CmdStoppedError{%q}", err, StopRestart)
		}
		if n := len(cb.started()); n != 0 {
			t.Fatalf("%d units started under a stopping instance", n)
		}
		rec.mu.Lock()
		rec.hook = nil
		rec.mu.Unlock()
		waitFor(t, "the instance stopped", func() bool { return f.a.entryCount() == 0 })
	})
	t.Run("the run is cancelled during the write", func(t *testing.T) {
		f, cb := newCmdSwapFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rec := &buildRecorder{hook: cancel}
		f.a.BeforeExec = rec.record
		if _, err := f.a.RunCmd(ctx, testRoute(f.host), CmdSpec{RunID: "run_a"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("RunCmd = %v, want context.Canceled", err)
		}
		if n := len(cb.started()); n != 0 {
			t.Fatalf("%d units started for a cancelled run", n)
		}
		f.a.mu.Lock()
		attached := f.a.entries[f.host].cmd != nil
		f.a.mu.Unlock()
		if attached {
			t.Fatal("the cancelled run is still attached")
		}
	})
}

// A session on a generation a swap retires keeps running that build
// (#2090), as a run does, and is told so once. A run is still admitted
// beside it (the session holds the tty unit, not the cmd unit). Its own
// stop fails once: the retired build stays pinned in the generations file,
// and the sweeps alone retry the settle while the instance stays awake,
// prove it and drop the pin. The cmd unit is never touched by any of it.
func TestASessionKeepsRunningWhenItsGenerationRetires(t *testing.T) {
	t.Parallel()
	f, cb := newCmdSwapFixture(t)
	path := release.GenerationsPath(t.TempDir())
	f.a.GenerationsFile = path
	var log supersededLog
	spec := sessionSpec("ses_a")
	spec.OnSuperseded = log.note
	h, err := f.a.RunCmd(context.Background(), testRoute(f.host), spec)
	if err != nil {
		t.Fatal(err)
	}
	if g := f.a.runGenOf(h); g.N != f.incumbent.N {
		t.Fatalf("the session was admitted against %+v, want the incumbent", g)
	}
	at := f.attempt(ModeOverlap)
	at.Cause = CauseRelease
	if res := f.a.Swap(context.Background(), at, f.newest); res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	waitFor(t, "the session told it was superseded", func() bool { return len(log.got()) == 1 })
	if got, want := log.got()[0], [2]string{f.incumbent.Build, at.Build}; got != want {
		t.Fatalf("OnSuperseded(%q, %q), want (%q, %q)", got[0], got[1], want[0], want[1])
	}
	if askedStop(h) {
		t.Fatal("the swap asked the session's unit to stop")
	}
	if n, _ := cb.ttyUnit.stopped(); n != 0 {
		t.Fatalf("the swap stopped the session's unit %d times", n)
	}
	if why, _ := h.Interrupted(); why != "" {
		t.Fatalf("Interrupted() = %q, want none", why)
	}
	cb.ttyUnit.setSettleErr(errors.New("instance control: 502 mid-roll"))
	if err := h.Stop(context.Background()); err == nil {
		t.Fatal("Stop succeeded with a failing settle")
	}
	pinned := func() bool {
		return slices.Contains(readPinPaths(t, path, f.host), f.incumbent.StagedPath)
	}
	if !pinned() {
		t.Fatal("the retired build lost its pin while its session was unproven")
	}
	run, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_b"})
	if err != nil {
		t.Fatalf("a run beside the unproven session: %v", err)
	}
	if err := run.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	run.Release()
	cb.ttyUnit.setSettleErr(nil)
	f.clk.advance(actStopTimeout)
	f.a.sweepOnce()
	waitFor(t, "the sweep's retry proving the session stopped", func() bool { return h.(*cmdRun).h.provenSettled() })
	waitFor(t, "the pin released", func() bool { return !pinned() })
	if f.a.entryCount() != 1 {
		t.Fatal("the session's end stopped the instance")
	}
	if n, _ := cb.unit.stopped(); n != 1 {
		t.Fatalf("the cmd unit was stopped %d times, want once (the run's own Stop)", n)
	}
	h.Release()
}

// What a swap leaves running, a stop of the instance itself still ends
// (#2090): a session and a run that kept their build through a switch are
// interrupted by the next instance stop, with its reason, and settled
// before the instance is released.
func TestAnInstanceStopEndsCommandsAKeptBuildLeftRunning(t *testing.T) {
	t.Parallel()
	f, cb := newCmdSwapFixture(t)
	ses, err := f.a.RunCmd(context.Background(), testRoute(f.host), sessionSpec("ses_a"))
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatal(err)
	}
	if res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest); res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	f.a.Bounce(f.host)
	waitFor(t, "the instance stopped", func() bool { return f.a.entryCount() == 0 })
	for name, h := range map[string]CmdHandle{"session": ses, "run": run} {
		if !h.(*cmdRun).h.provenSettled() {
			t.Fatalf("the %s is not proven settled after the instance stopped", name)
		}
		if why, _ := h.Interrupted(); why != StopRestart {
			t.Fatalf("the %s's Interrupted() = %q, want %q", name, why, StopRestart)
		}
		h.Release()
	}
	if n, _ := cb.ttyUnit.stopped(); n != 1 {
		t.Fatalf("the tty unit was stopped %d times, want once", n)
	}
	if n, _ := cb.unit.stopped(); n != 1 {
		t.Fatalf("the cmd unit was stopped %d times, want once", n)
	}
}

// A session's start in flight refuses an overlap swap's admission, as a
// run's does (merge ruling M2): the session execs its generation's build.
func TestASessionStartInFlightRefusesAnOverlapSwap(t *testing.T) {
	f, cb := newCmdSwapFixture(t)
	cb.gate, cb.entered = make(chan struct{}), make(chan struct{})
	entered := cb.entered
	type ran struct {
		h   CmdHandle
		err error
	}
	done := make(chan ran, 1)
	go func() {
		h, err := f.a.RunCmd(context.Background(), testRoute(f.host), sessionSpec("ses_a"))
		done <- ran{h, err}
	}()
	<-entered
	res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
	if res.Outcome != SwapAbandoned || !strings.Contains(res.Reason, errSwapBusy.Error()) || res.Executed {
		t.Fatalf("Swap during the session's start = %+v, want abandoned as busy with nothing run", res)
	}
	close(cb.gate)
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if err := r.h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.h.Release()
}

// A session that keeps its build through a switch keeps the memory its
// generation ran in (#2090): a release that drops from the 1 GiB children
// tier to 512 MiB restores the parent to 1 GiB while the session may run.
// A second overlap with the session still open raises from that 1 GiB,
// not from the incumbent's own 512 MiB, and restores to 1 GiB again.
// Nothing shrinks the parent when the session ends; the next overlap after
// that raises and restores at the successor's own tier.
func TestACommandOnARetiredGenerationKeepsItsMemory(t *testing.T) {
	t.Parallel()
	const gib, half = int64(1 << 30), int64(1 << 29)
	f, _ := newCmdSwapFixture(t)
	f.b.tiers = map[string]cgroup.Limit{"v1": cgroup.TierChildren, "v2": cgroup.TierDefault}
	count := func(ev string) int {
		n := 0
		for _, e := range f.b.events() {
			if e == ev {
				n++
			}
		}
		return n
	}
	restoreGib, restoreHalf := fmt.Sprintf("restore:%d", gib), fmt.Sprintf("restore:%d", half)
	h, err := f.a.RunCmd(context.Background(), testRoute(f.host), sessionSpec("ses_a"))
	if err != nil {
		t.Fatal(err)
	}
	if res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest); res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	if count(restoreGib) != 1 || count(restoreHalf) != 0 {
		t.Fatalf("events %v: want one %s and no %s while the session runs", f.b.events(), restoreGib, restoreHalf)
	}
	f.a.sweepOnce()
	restart := func() {
		t.Helper()
		at := f.attempt(ModeOverlap)
		at.Cause = CauseRestart
		if res := f.a.Swap(context.Background(), at, f.newest); res.Outcome != SwapDone {
			t.Fatalf("restart Swap = %+v", res)
		}
	}
	restart()
	// The first swap's incumbent was v1 itself; the restart's is v2.
	if count(fmt.Sprintf("raise:%d+%d", gib, half)) != 2 || count(fmt.Sprintf("raise:%d+%d", half, half)) != 0 {
		t.Fatalf("events %v: want the restart's raise to keep the session's 1 GiB as the incumbent's share", f.b.events())
	}
	if count(restoreGib) != 2 || count(restoreHalf) != 0 {
		t.Fatalf("events %v: want the second restore at 1 GiB too", f.b.events())
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.Release()
	f.a.sweepOnce()
	if n := count(restoreHalf); n != 0 {
		t.Fatalf("events %v: the parent was shrunk when the session ended", f.b.events())
	}
	restart()
	if n := count(fmt.Sprintf("raise:%d+%d", half, half)); n != 1 {
		t.Fatalf("events %v: want the next overlap to raise from the successor's own tier", f.b.events())
	}
	if n := count(restoreHalf); n != 1 {
		t.Fatalf("events %v: want the next overlap to restore to 512 MiB", f.b.events())
	}
}

// A restore that fails under a session kept on a larger build is retried
// by the sweep at that build's tier (#2090), never at the successor's
// smaller one, and nothing shrinks the parent after the session ends.
func TestAFailedRestoreUnderAKeptCommandIsRetriedAtItsTier(t *testing.T) {
	t.Parallel()
	const gib, half = int64(1 << 30), int64(1 << 29)
	f, _ := newCmdSwapFixture(t)
	f.b.tiers = map[string]cgroup.Limit{"v1": cgroup.TierChildren, "v2": cgroup.TierDefault}
	f.b.restoreFails = 1
	count := func(ev string) int {
		n := 0
		for _, e := range f.b.events() {
			if e == ev {
				n++
			}
		}
		return n
	}
	restoreGib, restoreHalf := fmt.Sprintf("restore:%d", gib), fmt.Sprintf("restore:%d", half)
	h, err := f.a.RunCmd(context.Background(), testRoute(f.host), sessionSpec("ses_a"))
	if err != nil {
		t.Fatal(err)
	}
	if res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest); res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	if count(restoreGib) != 1 {
		t.Fatalf("events %v: want the failed restore at 1 GiB", f.b.events())
	}
	raised := func() bool {
		f.a.mu.Lock()
		defer f.a.mu.Unlock()
		e := f.a.entries[f.host]
		return e.ops.raised || e.ops.restoring
	}
	if !raised() {
		t.Fatal("a failed restore cleared raised")
	}
	f.a.sweepOnce()
	waitFor(t, "the sweep's retry", func() bool { return !raised() })
	if count(restoreGib) != 2 || count(restoreHalf) != 0 {
		t.Fatalf("events %v: want the retry at 1 GiB and nothing at 512 MiB", f.b.events())
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.Release()
	f.a.sweepOnce()
	if raised() || count(restoreHalf) != 0 {
		t.Fatalf("events %v: the sweep touched the parent after the session ended", f.b.events())
	}
}

// Two switches in a row (#2090): a release v1 -> v2, then a restart on v2.
// A session on generation 1 is told once, at the first switch, keeps
// generation 1's build pinned through both, and does not hold up the
// second swap's admission. A session admitted on generation 2 is told at
// the restart, with the same build on both sides. A run whose stop was
// asked before a switch is told nothing.
func TestCommandsThroughTwoSwitches(t *testing.T) {
	t.Parallel()
	f, cb := newCmdSwapFixture(t)
	path := release.GenerationsPath(t.TempDir())
	f.a.GenerationsFile = path
	var first supersededLog
	spec := sessionSpec("ses_a")
	spec.OnSuperseded = first.note
	ses, err := f.a.RunCmd(context.Background(), testRoute(f.host), spec)
	if err != nil {
		t.Fatal(err)
	}
	// A run asked to stop before the switch, its settle still failing.
	var asked supersededLog
	cb.unit.setSettleErr(errors.New("processes remained"))
	run, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_a", OnSuperseded: asked.note})
	if err != nil {
		t.Fatal(err)
	}
	if err := run.Stop(context.Background()); err == nil {
		t.Fatal("Stop succeeded with a failing settle")
	}
	if res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest); res.Outcome != SwapDone {
		t.Fatalf("release Swap = %+v", res)
	}
	waitFor(t, "the first notice", func() bool { return len(first.got()) == 1 })
	if got := first.got()[0]; got != [2]string{f.incumbent.Build, "v2"} {
		t.Fatalf("first notice %q", got)
	}
	// The asked run settles on the sweep's retry, freeing the cmd slot for
	// a run on generation 2 (the session keeps the tty slot).
	cb.unit.setSettleErr(nil)
	run.Release()
	f.clk.advance(actStopTimeout)
	f.a.sweepOnce()
	waitFor(t, "the asked run settled", func() bool { return run.(*cmdRun).h.provenSettled() })
	var second supersededLog
	run2, err := f.a.RunCmd(context.Background(), testRoute(f.host), CmdSpec{RunID: "run_b", OnSuperseded: second.note})
	if err != nil {
		t.Fatalf("a run on generation 2: %v", err)
	}
	at := f.attempt(ModeOverlap)
	at.Cause = CauseRestart
	if res := f.a.Swap(context.Background(), at, f.newest); res.Outcome != SwapDone {
		t.Fatalf("restart Swap with a generation-1 session open = %+v", res)
	}
	waitFor(t, "the restart's notice", func() bool { return len(second.got()) == 1 })
	if got := second.got()[0]; got != [2]string{"v2", "v2"} {
		t.Fatalf("restart notice %q, want the same build on both sides", got)
	}
	if n := len(first.got()); n != 1 {
		t.Fatalf("the generation-1 session was told %d times, want once", n)
	}
	if n := len(asked.got()); n != 0 {
		t.Fatalf("a run already asked to stop was told %d times", n)
	}
	if !slices.Contains(readPinPaths(t, path, f.host), f.incumbent.StagedPath) {
		t.Fatal("generation 1's build lost its pin while its session runs")
	}
	if askedStop(ses) || askedStop(run2) {
		t.Fatal("a switch asked a surviving command to stop")
	}
	for _, h := range []CmdHandle{ses, run2} {
		if err := h.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		h.Release()
	}
	waitFor(t, "generation 1's pin released", func() bool {
		return !slices.Contains(readPinPaths(t, path, f.host), f.incumbent.StagedPath)
	})
}
