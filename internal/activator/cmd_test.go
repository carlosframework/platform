package activator

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

func (a *Service) stopWhyOf(host string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.entries[host]; e != nil {
		return e.stopWhy
	}
	return ""
}

func TestStopsRecordTheirReason(t *testing.T) {
	a, b, _, _ := testActivator(t, time.Second)
	rt := testRoute("why.example.com")
	arrangeAwake(t, a, rt)
	gate := make(chan struct{})
	b.lastProc().setStopGate(gate) // hold the entry in stopping
	defer close(gate)
	a.Bounce(rt.Host)
	if got := a.stopWhyOf(rt.Host); got != StopRestart {
		t.Fatalf("Bounce: stopWhy %q, want %q", got, StopRestart)
	}
}

// fakeCmdUnit records the stop and whether replication was already closed
// when it came.
type fakeCmdUnit struct {
	mu           sync.Mutex
	stops        int
	repWasClosed bool
	settleErr    error
	rep          func() *fakeRep
	status       instancectl.CmdStatus
	term         Terminal // a session's unit's terminal; nil for a run's
}

func (u *fakeCmdUnit) Invocation() string { return "inv1" }
func (u *fakeCmdUnit) Poll(context.Context) (instancectl.CmdStatus, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.status, nil
}
func (u *fakeCmdUnit) Terminal() Terminal { return u.term }
func (u *fakeCmdUnit) StopAndSettle(context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stops++
	if u.rep != nil {
		u.repWasClosed = u.rep().isClosed()
	}
	return u.settleErr
}
func (u *fakeCmdUnit) setSettleErr(err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.settleErr = err
}

func (u *fakeCmdUnit) stopped() (int, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.stops, u.repWasClosed
}

// fakeTerminal is a session unit's terminal for the fakes: it is only
// ever compared, never read.
type fakeTerminal struct{}

func (*fakeTerminal) Read([]byte) (int, error)    { return 0, errors.New("fake terminal") }
func (*fakeTerminal) Write(p []byte) (int, error) { return len(p), nil }
func (*fakeTerminal) Resize(uint16, uint16) error { return nil }
func (*fakeTerminal) Hangup() error               { return nil }

// sessionSpec is a session's launch (spec.TTY set, rootfs apps Plan 6).
func sessionSpec(id string) CmdSpec {
	// Incarnation is testRoute's lifetime: the session was authorized for it.
	return CmdSpec{RunID: id, Args: []string{"sh"}, TTY: &TTYSpec{Term: "xterm-256color", Cols: 80, Rows: 24}, Incarnation: 1}
}

// cmdFakeBackend is fakeBackend with the run capability and a nested layout.
// A session's start (spec.TTY set) returns ttyUnit, a run's unit.
type cmdFakeBackend struct {
	*fakeBackend
	cmdMu     sync.Mutex
	unit      *fakeCmdUnit
	ttyUnit   *fakeCmdUnit
	ttyStarts int
	startErr  error
	cmdStarts int
	gate      chan struct{} // when set, StartCmd blocks until it closes
	entered   chan struct{} // when set, closed as StartCmd is entered
	// errWithUnit makes a failing start return the unit too: the start
	// reached the control service and the unit may be running.
	errWithUnit bool
	// startCmd, when set, replaces the fake start (a real ExecBackend's).
	startCmd func(context.Context, registry.Route, CmdSpec) (CmdUnit, error)
}

func (b *cmdFakeBackend) StartCmd(ctx context.Context, rt registry.Route, spec CmdSpec) (CmdUnit, error) {
	if b.entered != nil {
		close(b.entered)
	}
	if b.gate != nil {
		<-b.gate
	}
	b.cmdMu.Lock()
	defer b.cmdMu.Unlock()
	b.cmdStarts++
	if b.startCmd != nil {
		return b.startCmd(ctx, rt, spec)
	}
	unit := b.unit
	if spec.TTY != nil {
		b.ttyStarts++
		unit = b.ttyUnit
	}
	if b.startErr != nil {
		if b.errWithUnit {
			return unit, b.startErr
		}
		return nil, b.startErr
	}
	return unit, nil
}

func testCmdActivator(t *testing.T, cfg Config) (*Service, *cmdFakeBackend, *fakeClock) {
	t.Helper()
	fb := &fakeBackend{layoutFn: func(registry.Route) (Layout, string) { return LayoutNested, "" }}
	cb := &cmdFakeBackend{fakeBackend: fb}
	cb.unit = &fakeCmdUnit{rep: fb.lastRep}
	cb.ttyUnit = &fakeCmdUnit{rep: fb.lastRep, term: &fakeTerminal{}}
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bucket == "" {
		cfg.Bucket = "test-bucket"
	}
	if cfg.Idle == 0 {
		cfg.Idle = time.Second
	}
	a := newTrackedService(t, cfg, cb, reg)
	a.now = clk.now
	return a, cb, clk
}

func TestRunCmdRefusesWithClaimControlArmed(t *testing.T) {
	a, cb, _ := testCmdActivator(t, Config{HostWrites: hostwrite.Config{Enabled: true}})
	if _, err := a.RunCmd(context.Background(), testRoute("c.example.com"), CmdSpec{RunID: "run_a"}); !errors.Is(err, ErrCmdClaim) {
		t.Fatalf("err = %v, want ErrCmdClaim", err)
	}
	if acquires, _, _ := cb.counts(); acquires != 0 {
		t.Fatal("a claim-armed refusal woke the instance")
	}
}

func TestRunCmdRefusesAFlatInstance(t *testing.T) {
	a, cb, _ := testCmdActivator(t, Config{})
	cb.layoutFn = func(registry.Route) (Layout, string) { return LayoutFlat, "" }
	if _, err := a.RunCmd(context.Background(), testRoute("c.example.com"), CmdSpec{RunID: "run_a"}); !errors.Is(err, ErrCmdNotNested) {
		t.Fatalf("err = %v, want ErrCmdNotNested", err)
	}
}

func TestRunCmdWakesAHibernatedInstanceFirst(t *testing.T) {
	a, cb, _ := testCmdActivator(t, Config{})
	h, err := a.RunCmd(context.Background(), testRoute("c.example.com"), CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, wakes := cb.counts(); h.Invocation() != "inv1" || wakes != 1 || cb.cmdStarts != 1 {
		t.Fatalf("wake starts %d, cmd starts %d", wakes, cb.cmdStarts)
	}
	h.Release()
}

func TestRunCmdWakeFailureIsAWakeRefusal(t *testing.T) {
	a, cb, _ := testCmdActivator(t, Config{})
	cb.acquireErr = errors.New("restore failed")
	_, err := a.RunCmd(context.Background(), testRoute("c.example.com"), CmdSpec{RunID: "run_a"})
	var we *CmdWakeError
	if !errors.As(err, &we) || we.Reason == "" {
		t.Fatalf("err = %v, want a CmdWakeError with a member-safe reason", err)
	}
	if cb.cmdStarts != 0 {
		t.Fatal("a failed wake started the command")
	}
}

func TestRunCmdRefusesASecondRun(t *testing.T) {
	a, _, _ := testCmdActivator(t, Config{})
	rt := testRoute("c.example.com")
	h, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	if _, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_b"}); !errors.Is(err, ErrCmdBusy) {
		t.Fatalf("err = %v, want ErrCmdBusy", err)
	}
}

func TestRunCmdHoldsTheIdleTimer(t *testing.T) {
	t.Parallel()
	a, _, clk := testCmdActivator(t, Config{})
	rt := testRoute("c.example.com")
	h, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatal(err)
	}
	clk.advance(time.Hour)
	a.sweepOnce()
	if a.entryCount() != 1 || a.stopWhyOf(rt.Host) != "" {
		t.Fatal("the idle timer stopped an instance with a run open")
	}
	h.Release()
	clk.advance(time.Hour)
	a.sweepOnce()
	waitFor(t, "hibernation after the run", func() bool { return a.entryCount() == 0 })
}

// stopPath is one way an instance stops, and the reason a run or session
// it interrupts reads.
type stopPath struct {
	name string
	why  string
	stop func(a *Service, cb *cmdFakeBackend, host string)
}

// everyStopPath is every stop path a run or a session must be settled on
// before replication closes (run spec §5.3, codex 1; rootfs apps Plan 6
// Task 9).
func everyStopPath() []stopPath {
	return []stopPath{
		{"bounce", StopRestart, func(a *Service, _ *cmdFakeBackend, h string) { a.Bounce(h) }},
		{"process exit", StopExited, func(a *Service, cb *cmdFakeBackend, _ string) { cb.lastProc().exit(); a.sweepOnce() }},
		{"lease lost", StopLeaseLost, func(a *Service, cb *cmdFakeBackend, _ string) { cb.lastRep().setErr(errors.New("lost")); a.sweepOnce() }},
		{"convergence", StopRelease, func(a *Service, _ *cmdFakeBackend, h string) {
			a.liveVer = func(string) (string, error) { return "v2", nil }
			a.ConvergeAdopted(h, "v2")
		}},
		{"move fence", StopFenced, func(a *Service, _ *cmdFakeBackend, h string) {
			// FenceAndStop refuses a context without a deadline.
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			go func() {
				defer cancel()
				a.FenceAndStop(ctx, h, 1) //nolint:errcheck
			}()
		}},
		{"retire", StopRetired, func(a *Service, _ *cmdFakeBackend, _ string) { a.RetireExcept(map[string]bool{}) }},
		{"agent shutdown", StopShutdown, func(a *Service, _ *cmdFakeBackend, _ string) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			a.Shutdown(ctx)
		}},
	}
}

// Every stop path stops and settles the run before replication closes, and
// the run learns why (run spec §5.3, codex 1).
func TestEveryStopPathSettlesTheRunBeforeReplicationCloses(t *testing.T) {
	t.Parallel()
	for _, c := range everyStopPath() {
		t.Run(c.name, func(t *testing.T) {
			a, cb, _ := testCmdActivator(t, Config{})
			cb.execVerFn = func() string { return "v1" }
			rt := testRoute("c.example.com")
			h, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
			if err != nil {
				t.Fatal(err)
			}
			c.stop(a, cb, rt.Host)
			waitFor(t, "the instance stopped", func() bool { return a.entryCount() == 0 })
			stops, repWasClosed := cb.unit.stopped()
			if stops != 1 {
				t.Fatalf("the cmd unit was stopped %d times, want 1", stops)
			}
			if repWasClosed {
				t.Fatal("replication closed before the run settled")
			}
			if !cb.lastRep().isClosed() {
				t.Fatal("replication never closed")
			}
			if got, at := h.Interrupted(); got != c.why || at.IsZero() {
				t.Fatalf("Interrupted() = %q at %v, want %q and when", got, at, c.why)
			}
		})
	}
}

// The hold stamps the first stop asked for with the activator's clock, so
// the run can tell an instance stop that came after its command finished.
func TestRunCmdInterruptedSaysWhenTheStopWasAsked(t *testing.T) {
	t.Parallel()
	a, _, clk := testCmdActivator(t, Config{})
	rt := testRoute("c.example.com")
	h, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatal(err)
	}
	clk.advance(5 * time.Minute)
	asked := clk.now()
	a.Bounce(rt.Host)
	waitFor(t, "the instance stopped", func() bool { return a.entryCount() == 0 })
	clk.advance(time.Minute)
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if why, at := h.Interrupted(); why != StopRestart || !at.Equal(asked) {
		t.Fatalf("Interrupted() = %q at %v, want %q at %v (the first stop's)", why, at, StopRestart, asked)
	}
}

func TestRunCmdNeverStartsUnderAStoppingEntry(t *testing.T) {
	a, cb, _ := testCmdActivator(t, Config{})
	rt := testRoute("c.example.com")
	_, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a", Prepare: func(context.Context) error {
		a.Bounce(rt.Host) // the instance starts stopping while the files download
		return nil
	}})
	var se *CmdStoppedError
	if !errors.As(err, &se) || se.Reason != StopRestart {
		t.Fatalf("err = %v, want CmdStoppedError{%q}", err, StopRestart)
	}
	if cb.cmdStarts != 0 {
		t.Fatal("the cmd unit started under a stopping entry")
	}
}

func TestAStopDuringTheStartWaitsForIt(t *testing.T) {
	t.Parallel()
	a, cb, _ := testCmdActivator(t, Config{})
	cb.gate = make(chan struct{})
	cb.entered = make(chan struct{})
	rt := testRoute("c.example.com")
	done := make(chan error, 1)
	go func() {
		_, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
		done <- err
	}()
	waitFor(t, "the run attached", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		e := a.entries[rt.Host]
		return e != nil && e.cmd != nil
	})
	// The attach comes before RunCmd's last awake check; the stop must land
	// after that check, with StartCmd in flight.
	<-cb.entered
	a.Bounce(rt.Host)
	time.Sleep(50 * time.Millisecond)
	if cb.lastRep().isClosed() {
		t.Fatal("replication closed while the cmd unit's start was still in flight")
	}
	close(cb.gate)
	if err := <-done; err != nil {
		t.Fatalf("RunCmd: %v", err)
	}
	waitFor(t, "the instance stopped", func() bool { return a.entryCount() == 0 })
	if stops, repWasClosed := cb.unit.stopped(); stops != 1 || repWasClosed {
		t.Fatalf("stops %d, replication closed first %v", stops, repWasClosed)
	}
}

// A run whose stop cannot be proven keeps the instance's stop pending:
// the entry, replication and the lease stay, and the run's handle with
// them. The sweep tries the settle again, and the retry that proves it
// closes replication and releases the lease (merge ruling M1). That holds
// with generations off and on.
func TestAnUnprovenRunStopKeepsReplicationAndTheLease(t *testing.T) {
	t.Parallel()
	for _, gens := range []bool{false, true} {
		t.Run(map[bool]string{false: "generations off", true: "generations on"}[gens], func(t *testing.T) {
			a, cb, _ := testCmdActivator(t, Config{})
			a.gens = gens
			cb.unit.setSettleErr(errors.New("processes remained"))
			rt := testRoute("c.example.com")
			if _, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"}); err != nil {
				t.Fatal(err)
			}
			a.Bounce(rt.Host)
			waitFor(t, "the first settle", func() bool { n, _ := cb.unit.stopped(); return n >= 1 })
			// Sweeps retry, and every retry fails: nothing is given up. A
			// sweep while the last attempt is still settling, or before its
			// stop is pending, skips it, so each wait sweeps as it polls.
			for i := 0; i < 3; i++ {
				before, _ := cb.unit.stopped()
				waitFor(t, "a retried settle", func() bool {
					a.sweepOnce()
					n, _ := cb.unit.stopped()
					return n > before
				})
				if a.entryCount() != 1 {
					t.Fatal("the entry went while its run was not proven stopped")
				}
				if cb.lastRep().isClosed() {
					t.Fatal("replication closed, and the lease went, while the run was not proven stopped")
				}
			}
			a.mu.Lock()
			held := a.entries[rt.Host] != nil && len(holdsLocked(a.entries[rt.Host])) == 1
			a.mu.Unlock()
			if !held {
				t.Fatal("the entry let go of the run's handle")
			}
			if !a.StopUncertain(rt.Host) {
				t.Fatal("StopUncertain = false with the run unproven")
			}
			cb.unit.setSettleErr(nil)
			waitFor(t, "the retry that proves the run stopped", func() bool {
				a.sweepOnce()
				return a.entryCount() == 0
			})
			if _, repWasClosed := cb.unit.stopped(); repWasClosed {
				t.Fatal("replication closed before the run was proven stopped")
			}
			if !cb.lastRep().isClosed() {
				t.Fatal("replication never closed, so the lease was never released")
			}
			if a.StopUncertain(rt.Host) {
				t.Fatal("StopUncertain = true after the run was proven stopped")
			}
		})
	}
}

// A run released without a proven settle (its Stop failed, or was never
// called) still belongs to the instance's next stop: that stop settles it
// before replication closes, and holds replication and the lease until
// it has.
func TestAReleasedRunThatNeverSettledStillHoldsTheStop(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		stopFirst bool
		settleErr error
	}{
		{"stopped and settled", true, nil},
		{"never stopped", false, nil},
		{"stop failed", true, errors.New("processes remained")},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, cb, clk := testCmdActivator(t, Config{})
			cb.unit.setSettleErr(c.settleErr)
			rt := testRoute("c.example.com")
			h, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
			if err != nil {
				t.Fatal(err)
			}
			if c.stopFirst {
				if err := h.Stop(context.Background()); (err != nil) != (c.settleErr != nil) {
					t.Fatalf("Stop: %v", err)
				}
			}
			h.Release()
			clk.advance(time.Hour)
			a.sweepOnce() // the release ended the idle hold
			if c.settleErr != nil {
				waitFor(t, "the stop's own settle", func() bool { n, _ := cb.unit.stopped(); return n >= 2 })
				a.sweepOnce()
				if a.entryCount() != 1 || cb.lastRep().isClosed() {
					t.Fatal("the stop finished over a run that is not proven stopped")
				}
				cb.unit.setSettleErr(nil)
			}
			waitFor(t, "the instance stopped", func() bool { a.sweepOnce(); return a.entryCount() == 0 })
			stops, repWasClosed := cb.unit.stopped()
			// The failing case: the run's own Stop, the instance stop's
			// settle, and at least one retry, the last of which proved it.
			if c.settleErr == nil && stops != 1 || c.settleErr != nil && stops < 3 {
				t.Fatalf("stops %d", stops)
			}
			if repWasClosed {
				t.Fatal("replication closed before the run settled")
			}
			if a.StopUncertain(rt.Host) {
				t.Fatal("StopUncertain = true after every run was proven stopped")
			}
			if got, _ := h.Interrupted(); got != "" && c.stopFirst {
				t.Fatalf("Interrupted() = %q after the run's own stop", got)
			}
		})
	}
}

func TestRunCmdRefusesAnythingButAnInstance(t *testing.T) {
	a, cb, _ := testCmdActivator(t, Config{})
	rt := testRoute("c.example.com")
	rt.Kind = "sidecar"
	if _, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"}); !errors.Is(err, ErrCmdNotInstance) {
		t.Fatalf("err = %v, want ErrCmdNotInstance", err)
	}
	if acquires, _, _ := cb.counts(); acquires != 0 {
		t.Fatal("a refused route was woken")
	}
}

// A stop during a slow Prepare (the file downloads) does not wait for it:
// no unit has started, so the stop is prompt and complete, Prepare's
// context is cancelled, and the run ends interrupted with no unit started.
func TestAStopDuringASlowPrepareDoesNotWaitForIt(t *testing.T) {
	t.Parallel()
	a, cb, _ := testCmdActivator(t, Config{})
	rt := testRoute("c.example.com")
	inPrepare, unblock := make(chan struct{}), make(chan struct{})
	var cancelled atomic.Bool
	done := make(chan error, 1)
	go func() {
		_, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a", Prepare: func(ctx context.Context) error {
			close(inPrepare)
			<-unblock // a download that does not watch its context
			cancelled.Store(ctx.Err() != nil)
			return nil
		}})
		done <- err
	}()
	<-inPrepare
	a.Bounce(rt.Host)
	waitFor(t, "the instance stopped while Prepare was still running", func() bool { return a.entryCount() == 0 })
	if a.StopUncertain(rt.Host) {
		t.Fatal("a stop that no unit outlived was recorded uncertain")
	}
	close(unblock)
	var se *CmdStoppedError
	if err := <-done; !errors.As(err, &se) || se.Reason != StopRestart {
		t.Fatalf("err = %v, want CmdStoppedError{%q}", err, StopRestart)
	}
	if !cancelled.Load() {
		t.Error("the stop did not cancel Prepare's context")
	}
	if cb.cmdStarts != 0 {
		t.Fatal("a unit started after the stop")
	}
}

// A start that failed after it reached the control service may have left
// the unit running: RunCmd settles it, and a unit that will not settle
// keeps the instance from another run and makes its next stop uncertain.
func TestAFailedStartThatMayHaveRunIsSettled(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		settleErr error
	}{{"settles", nil}, {"will not settle", errors.New("processes remained")}} {
		t.Run(c.name, func(t *testing.T) {
			a, cb, _ := testCmdActivator(t, Config{})
			cb.startErr, cb.errWithUnit = errors.New("502 mid-roll"), true
			cb.unit.setSettleErr(c.settleErr)
			rt := testRoute("c.example.com")
			if _, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"}); !errors.Is(err, cb.startErr) {
				t.Fatalf("err = %v, want the start's error", err)
			}
			if stops, _ := cb.unit.stopped(); stops != 1 {
				t.Fatalf("the unit was stopped %d times, want 1", stops)
			}
			_, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_b"})
			if busy := errors.Is(err, ErrCmdBusy); busy != (c.settleErr != nil) {
				t.Fatalf("second run: err = %v, busy = %v", err, busy)
			}
			a.Bounce(rt.Host)
			if c.settleErr != nil {
				waitFor(t, "the stop's settle", func() bool { n, _ := cb.unit.stopped(); return n >= 2 })
				a.sweepOnce()
				if a.entryCount() != 1 || cb.lastRep().isClosed() {
					t.Fatal("the stop finished over a unit that is not proven stopped")
				}
				cb.unit.setSettleErr(nil)
			}
			waitFor(t, "the instance stopped", func() bool { a.sweepOnce(); return a.entryCount() == 0 })
			if _, repWasClosed := cb.unit.stopped(); repWasClosed {
				t.Fatal("replication closed before the unit settled")
			}
			if a.StopUncertain(rt.Host) {
				t.Fatal("StopUncertain = true after the unit was proven stopped")
			}
		})
	}
}

// The real ExecBackend: POST /cmd starts the unit and then fails (a lost
// response). The cmd role is stopped and its cgroup waited for before
// replication closes. A cgroup that cannot be read empty keeps the stop
// pending with replication open, and the retry once it reads empty
// finishes it (merge ruling M1).
func TestALostCmdResponseStopsTheCmdRoleBeforeReplicationCloses(t *testing.T) {
	for _, c := range []struct {
		name      string
		cgroupErr error
	}{{"cgroup empties", nil}, {"cgroup unreadable", errors.New("cgroup.events: permission denied")}} {
		t.Run(c.name, func(t *testing.T) {
			shrinkCmdAcceptGrace(t, 50*time.Millisecond) // the stop drains two streams the fake unit never connected
			a, cb, _ := testCmdActivator(t, Config{})
			ctl := &fakeControl{cmdErr: errors.New("502 mid-roll")}
			unit := &fakeUnit{}
			unit.set("active", "inv1", true, true) // the POST reached systemd
			b, rt := nestedBackend(t, ctl, unit)
			b.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
			var repClosedAtEmpty, unreadable atomic.Bool
			unreadable.Store(c.cgroupErr != nil)
			b.CgroupEvents = func(slice, u string) (bool, bool, error) {
				if unreadable.Load() {
					return true, true, c.cgroupErr
				}
				exists, populated, err := unit.events(slice, u)
				if !populated {
					repClosedAtEmpty.Store(cb.lastRep().isClosed())
				}
				return exists, populated, err
			}
			ctl.stopHook = func(_ string, role instancectl.Role) {
				if role == instancectl.RoleCmd {
					goTracked(func() {
						time.Sleep(50 * time.Millisecond)
						unit.set("inactive", "inv1", false, false)
					})
				}
			}
			cb.startCmd = b.StartCmd
			dir := filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), CmdRunDirName, "run_a")
			if _, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a", RunDir: dir}); err == nil || !strings.Contains(err.Error(), "502 mid-roll") {
				t.Fatalf("err = %v, want the lost response", err)
			}
			a.Bounce(rt.Host)
			if c.cgroupErr != nil {
				waitFor(t, "the stop kept pending", func() bool {
					a.mu.Lock()
					defer a.mu.Unlock()
					e := a.entries[rt.Host]
					return e != nil && e.pendingStop
				})
				if cb.lastRep().isClosed() {
					t.Fatal("replication closed while the cmd cgroup could not be read empty")
				}
				unreadable.Store(false)
			}
			waitFor(t, "the instance stopped", func() bool { a.sweepOnce(); return a.entryCount() == 0 })
			if !strings.Contains(ctl.joined(), "stop "+rt.Host+" cmd") {
				t.Fatalf("the cmd role was never stopped:\n%s", ctl.joined())
			}
			if repClosedAtEmpty.Load() {
				t.Fatal("replication closed before the cmd cgroup emptied")
			}
			if a.StopUncertain(rt.Host) {
				t.Fatal("StopUncertain = true after the cmd role was proven stopped")
			}
		})
	}
}

// A run runs what the instance serves (zero-downtime spec §7.5, as for the
// legacy sidecar): the current generation's recorded file by path, captured
// at the last awake check, with generations on or off (settings ruling
// R-EXEC-SIDECAR: a flag-off wake runs its recorded file by path too, so
// the live link may name another build). Only a generation that names no
// file leaves the run the live link. A caller's own setting never
// survives: RunCmd decides.
func TestRunCmdRunsTheServingGenerationsBuild(t *testing.T) {
	t.Parallel()
	rt := testRoute("c.example.com")
	staged := &instancectl.StagedExe{Path: "/opt/carlos/versions/x", Version: "v9", Digest: strings.Repeat("0", 64)}
	want := instancectl.StagedExe{Path: "/opt/carlos/versions/v2/blog", Version: "v2", Digest: strings.Repeat("a", 64)}
	for _, gens := range []bool{false, true} {
		t.Run(map[bool]string{false: "generations off", true: "generations on"}[gens], func(t *testing.T) {
			// The switch is set before any wake, as CARLOS_SWAP=overlap
			// sets it, before anything spawns.
			a, cb, _ := testCmdActivator(t, Config{})
			a.gens = gens
			var got []*instancectl.StagedExe
			cb.startCmd = func(_ context.Context, _ registry.Route, spec CmdSpec) (CmdUnit, error) {
				got = append(got, spec.serving)
				return cb.unit, nil
			}
			run := func(id string, spec CmdSpec) {
				t.Helper()
				spec.RunID = id
				h, err := a.RunCmd(context.Background(), rt, spec)
				if err != nil {
					t.Fatalf("%s: %v", id, err)
				}
				if err := h.Stop(context.Background()); err != nil {
					t.Fatal(err)
				}
				h.Release()
			}
			// A generation that names no file: the live link, whatever the
			// caller put in the spec.
			arrangeAwake(t, a, rt)
			a.mu.Lock()
			e := a.entries[rt.Host]
			e.gen.StagedPath, e.gen.Digest = "", ""
			a.mu.Unlock()
			run("run_livelink", CmdSpec{serving: staged})
			a.mu.Lock()
			e.gen.Build, e.gen.StagedPath, e.gen.Digest = want.Version, want.Path, want.Digest
			a.mu.Unlock()
			run("run_staged", CmdSpec{})
			if len(got) != 2 || got[0] != nil {
				t.Fatalf("serving builds %v, want the live link for a generation that names no file", got)
			}
			if got[1] == nil || *got[1] != want {
				t.Fatalf("serving build %v, want the current generation's %v", got[1], want)
			}
		})
	}
}

// StartCmd names a run's serving build to root through CmdExe, and needs no
// live link for it. A control channel that cannot carry the build refuses
// the run rather than run the live link, which after a fallback names a
// build the instance is not serving.
func TestStartCmdNamesTheServingBuild(t *testing.T) {
	b, rt := nestedBackend(t, &fakeControl{cmdInv: "inv1"}, &fakeUnit{})
	b.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
	dir := filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), CmdRunDirName, "run_a")
	x := instancectl.StagedExe{Path: "/opt/carlos/versions/v2/blog", Version: "v2", Digest: strings.Repeat("a", 64)}
	spec := CmdSpec{RunID: "run_a", RunDir: dir, Stdout: &syncBuffer{}, Stderr: &syncBuffer{}, serving: &x, genEnv: map[string]string{}}
	if u, err := b.StartCmd(context.Background(), rt, spec); !errors.Is(err, errNoCmdExe) || u != nil {
		t.Fatalf("StartCmd without CmdExe = %v, %v; want errNoCmdExe and no unit", u, err)
	}
	ctl := &exeControl{}
	b.Control = ctl
	u, err := b.StartCmd(context.Background(), rt, spec)
	if err != nil {
		t.Fatal(err)
	}
	u.(*cmdUnit).io.out.Close()
	u.(*cmdUnit).io.errs.Close()
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	if len(ctl.cmdExes) != 1 || ctl.cmdExes[0] != x {
		t.Fatalf("cmd starts %v, want one naming %v", ctl.cmdExes, x)
	}
}

// CmdSpec.AfterSettled (rootfs apps Plan 6 Task 7a, INV-2) is called
// exactly once on every path, and only when no unit of the run can be
// running: before RunCmd returns on each path that starts none, and
// otherwise from the settle that first proves the unit gone, however late.
func TestRunCmdAfterSettledRunsOnceOnEveryPath(t *testing.T) {
	t.Parallel()
	type rig struct {
		a   *Service
		cb  *cmdFakeBackend
		clk *fakeClock
		rt  registry.Route
		n   *atomic.Int32
	}
	spec := func(r rig, id string) CmdSpec {
		return CmdSpec{RunID: id, AfterSettled: func() { r.n.Add(1) }}
	}
	settledOnce := func(t *testing.T, r rig, what string) {
		t.Helper()
		waitFor(t, what, func() bool { return r.n.Load() >= 1 })
		time.Sleep(20 * time.Millisecond)
		if n := r.n.Load(); n != 1 {
			t.Fatalf("%s: AfterSettled ran %d times, want once", what, n)
		}
	}
	for _, c := range []struct {
		name string
		cfg  Config
		run  func(t *testing.T, r rig)
	}{
		{"claim control armed (ErrCmdClaim)", Config{HostWrites: hostwrite.Config{Enabled: true}}, func(t *testing.T, r rig) {
			if _, err := r.a.RunCmd(context.Background(), r.rt, spec(r, "run_a")); !errors.Is(err, ErrCmdClaim) {
				t.Fatalf("err = %v", err)
			}
			if r.n.Load() != 1 {
				t.Fatalf("AfterSettled ran %d times before RunCmd returned, want once", r.n.Load())
			}
		}},
		{"a run already attached (ErrCmdBusy)", Config{}, func(t *testing.T, r rig) {
			first, err := r.a.RunCmd(context.Background(), r.rt, CmdSpec{RunID: "run_a"})
			if err != nil {
				t.Fatal(err)
			}
			defer first.Release()
			if _, err := r.a.RunCmd(context.Background(), r.rt, spec(r, "run_b")); !errors.Is(err, ErrCmdBusy) {
				t.Fatalf("err = %v", err)
			}
			if r.n.Load() != 1 {
				t.Fatalf("AfterSettled ran %d times before RunCmd returned, want once", r.n.Load())
			}
		}},
		{"a Prepare error", Config{}, func(t *testing.T, r rig) {
			s := spec(r, "run_a")
			s.Prepare = func(context.Context) error { return errors.New("download failed") }
			if _, err := r.a.RunCmd(context.Background(), r.rt, s); err == nil {
				t.Fatal("RunCmd started past a Prepare error")
			}
			if r.n.Load() != 1 || r.cb.cmdStarts != 0 {
				t.Fatalf("AfterSettled %d, starts %d; want once and none", r.n.Load(), r.cb.cmdStarts)
			}
		}},
		{"ctx cancelled before the start", Config{}, func(t *testing.T, r rig) {
			ctx, cancel := context.WithCancel(context.Background())
			s := spec(r, "run_a")
			s.Prepare = func(context.Context) error { cancel(); return nil }
			if _, err := r.a.RunCmd(ctx, r.rt, s); !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v", err)
			}
			if r.n.Load() != 1 || r.cb.cmdStarts != 0 {
				t.Fatalf("AfterSettled %d, starts %d; want once and none", r.n.Load(), r.cb.cmdStarts)
			}
		}},
		{"StartCmd returned no unit", Config{}, func(t *testing.T, r rig) {
			r.cb.startErr = errors.New("refused before anything ran")
			if _, err := r.a.RunCmd(context.Background(), r.rt, spec(r, "run_a")); err == nil {
				t.Fatal("RunCmd did not fail")
			}
			if r.n.Load() != 1 {
				t.Fatalf("AfterSettled ran %d times before RunCmd returned, want once", r.n.Load())
			}
		}},
		{"StartCmd returned a unit whose first settle failed", Config{}, func(t *testing.T, r rig) {
			r.cb.startErr, r.cb.errWithUnit = errors.New("502 mid-roll"), true
			r.cb.unit.setSettleErr(errors.New("processes remained"))
			if _, err := r.a.RunCmd(context.Background(), r.rt, spec(r, "run_a")); err == nil {
				t.Fatal("RunCmd did not fail")
			}
			if r.n.Load() != 0 {
				t.Fatal("AfterSettled ran while the unit that may have started is unproven")
			}
			r.cb.unit.setSettleErr(nil)
			r.clk.advance(actStopTimeout)
			r.a.mu.Lock()
			r.a.retryCmdSettlesLocked(r.a.entries[r.rt.Host])
			r.a.mu.Unlock()
			settledOnce(t, r, "the sweep's retry proving the unit gone")
		}},
		{"a started run whose Stop fails", Config{}, func(t *testing.T, r rig) {
			r.cb.unit.setSettleErr(errors.New("processes remained"))
			h, err := r.a.RunCmd(context.Background(), r.rt, spec(r, "run_a"))
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Stop(context.Background()); err == nil {
				t.Fatal("Stop succeeded")
			}
			h.Release()
			if r.n.Load() != 0 {
				t.Fatal("AfterSettled ran after a failed Stop")
			}
			r.cb.unit.setSettleErr(nil)
			r.a.Bounce(r.rt.Host)
			waitFor(t, "the instance's stop", func() bool { r.a.sweepOnce(); return r.a.entryCount() == 0 })
			settledOnce(t, r, "the instance's stop proving the run gone")
		}},
		{"a started run whose Stop succeeds", Config{}, func(t *testing.T, r rig) {
			h, err := r.a.RunCmd(context.Background(), r.rt, spec(r, "run_a"))
			if err != nil {
				t.Fatal(err)
			}
			if r.n.Load() != 0 {
				t.Fatal("AfterSettled ran while the run's unit runs")
			}
			if err := h.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			// AfterSettled runs after the proof, in the settle's goroutine,
			// and Stop does not wait for it (fix round 2): wait for it.
			settledOnce(t, r, "AfterSettled after a proven Stop")
			if err := h.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			h.Release()
			settledOnce(t, r, "a second Stop")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, cb, clk := testCmdActivator(t, c.cfg)
			c.run(t, rig{a: a, cb: cb, clk: clk, rt: testRoute("c.example.com"), n: &atomic.Int32{}})
		})
	}
}

// Fix round 2 (Astra P2s 1 and 2): Stop returns once termination is
// proven and does not wait for AfterSettled, which runs once, after the
// proof. A callback that blocks holds up neither the Stop that proved the
// unit gone nor a second Stop, and still runs exactly once.
func TestABlockingAfterSettledDoesNotBlockStop(t *testing.T) {
	t.Parallel()
	a, _, _ := testCmdActivator(t, Config{})
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	var opened sync.Once
	letGo := func() { opened.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	h, err := a.RunCmd(context.Background(), testRoute("c.example.com"), CmdSpec{RunID: "run_a", AfterSettled: func() {
		calls.Add(1)
		close(entered)
		<-release
	}})
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 2)
	go func() {
		stopped <- h.Stop(context.Background())
		stopped <- h.Stop(context.Background())
	}()
	for i := 0; i < 2; i++ {
		select {
		case err := <-stopped:
			if err != nil {
				t.Fatalf("Stop %d: %v", i+1, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("Stop %d waited for a blocked AfterSettled", i+1)
		}
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("AfterSettled never ran after the proof")
	}
	letGo()
	h.Release()
	time.Sleep(20 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("AfterSettled ran %d times, want once", n)
	}
}

// Rootfs apps Plan 6 Task 9: a session (spec.TTY set) joins the
// instance's writer lifecycle in its own slot, beside a run's.

// holdsOf is e's attached run and session holds, under a.mu.
func (a *Service) holdsOf(host string) (cmd, tty *cmdHold) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.entries[host]; e != nil {
		return e.cmd, e.tty
	}
	return nil, nil
}

// Every stop path stops and settles the session before replication
// closes, as for a run, and the session learns why; a run's unit is never
// touched by it.
func TestEveryStopPathSettlesTheSessionBeforeReplicationCloses(t *testing.T) {
	t.Parallel()
	for _, c := range everyStopPath() {
		t.Run(c.name, func(t *testing.T) {
			a, cb, _ := testCmdActivator(t, Config{})
			cb.execVerFn = func() string { return "v1" }
			rt := testRoute("c.example.com")
			h, err := a.RunCmd(context.Background(), rt, sessionSpec("ses_a"))
			if err != nil {
				t.Fatal(err)
			}
			c.stop(a, cb, rt.Host)
			waitFor(t, "the instance stopped", func() bool { return a.entryCount() == 0 })
			stops, repWasClosed := cb.ttyUnit.stopped()
			if stops != 1 {
				t.Fatalf("the tty unit was stopped %d times, want 1", stops)
			}
			if repWasClosed {
				t.Fatal("replication closed before the session settled")
			}
			if !cb.lastRep().isClosed() {
				t.Fatal("replication never closed")
			}
			if got, at := h.Interrupted(); got != c.why || at.IsZero() {
				t.Fatalf("Interrupted() = %q at %v, want %q and when", got, at, c.why)
			}
			if n, _ := cb.unit.stopped(); n != 0 {
				t.Fatalf("a session's stop stopped the cmd unit %d times", n)
			}
		})
	}
}

func TestRunCmdHoldsTheIdleTimerForASession(t *testing.T) {
	t.Parallel()
	a, _, clk := testCmdActivator(t, Config{})
	rt := testRoute("c.example.com")
	h, err := a.RunCmd(context.Background(), rt, sessionSpec("ses_a"))
	if err != nil {
		t.Fatal(err)
	}
	clk.advance(time.Hour)
	a.sweepOnce()
	if a.entryCount() != 1 || a.stopWhyOf(rt.Host) != "" {
		t.Fatal("the idle timer stopped an instance with a session open")
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.Release()
	clk.advance(time.Hour)
	a.sweepOnce()
	waitFor(t, "hibernation after the session", func() bool { return a.entryCount() == 0 })
}

// A run and a session of one instance coexist, each in its own slot: a
// second of either is refused with its own error, and neither's stop,
// settle, release or files touch the other's.
func TestASessionAndARunCoexist(t *testing.T) {
	t.Parallel()
	a, cb, _ := testCmdActivator(t, Config{})
	rt := testRoute("c.example.com")
	var runFiles, sesFiles, refusedFiles atomic.Int32
	runSpec := CmdSpec{RunID: "run_a", AfterSettled: func() { runFiles.Add(1) }}
	sesSpec := sessionSpec("ses_a")
	sesSpec.AfterSettled = func() { sesFiles.Add(1) }
	run, err := a.RunCmd(context.Background(), rt, runSpec)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	ses, err := a.RunCmd(context.Background(), rt, sesSpec)
	if err != nil {
		t.Fatalf("a session beside a run: %v", err)
	}
	if ses.Terminal() != cb.ttyUnit.term || ses.Terminal() == nil {
		t.Fatalf("the session's Terminal() = %v, want its unit's", ses.Terminal())
	}
	if run.Terminal() != nil {
		t.Fatalf("a run's Terminal() = %v, want nil", run.Terminal())
	}
	second := sessionSpec("ses_b")
	second.AfterSettled = func() { refusedFiles.Add(1) }
	if _, err := a.RunCmd(context.Background(), rt, second); !errors.Is(err, ErrTTYBusy) {
		t.Fatalf("a second session: err = %v, want ErrTTYBusy", err)
	}
	if _, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_b", AfterSettled: func() { refusedFiles.Add(1) }}); !errors.Is(err, ErrCmdBusy) {
		t.Fatalf("a second run: err = %v, want ErrCmdBusy", err)
	}
	if n := refusedFiles.Load(); n != 2 {
		t.Fatalf("the refused commands' AfterSettled ran %d times, want once each", n)
	}
	// The run ends: its stop, its files and its release touch nothing of
	// the session's.
	if err := run.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the run's files after its proof", func() bool { return runFiles.Load() == 1 })
	run.Release()
	if n, _ := cb.ttyUnit.stopped(); n != 0 || sesFiles.Load() != 0 {
		t.Fatalf("the run's end stopped the tty unit %d times and ran the session's AfterSettled %d times", n, sesFiles.Load())
	}
	if why, _ := ses.Interrupted(); why != "" {
		t.Fatalf("the run's end interrupted the session: %q", why)
	}
	if cmd, tty := a.holdsOf(rt.Host); cmd != nil || tty != ses.(*cmdRun).h {
		t.Fatalf("after the run's release: cmd %v, tty %v; want no run and the session attached", cmd, tty)
	}
	// A new run while the session stays, then the session ends: neither
	// touches the other.
	run2, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_c"})
	if err != nil {
		t.Fatalf("a run beside the session after the first run ended: %v", err)
	}
	cmdStops, _ := cb.unit.stopped()
	if err := ses.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the session's files after its proof", func() bool { return sesFiles.Load() == 1 })
	ses.Release()
	if n, _ := cb.unit.stopped(); n != cmdStops {
		t.Fatalf("the session's end stopped the cmd unit (%d stops, was %d)", n, cmdStops)
	}
	if why, _ := run2.Interrupted(); why != "" {
		t.Fatalf("the session's end interrupted the run: %q", why)
	}
	if cmd, tty := a.holdsOf(rt.Host); cmd != run2.(*cmdRun).h || tty != nil {
		t.Fatalf("after the session's release: cmd %v, tty %v; want the run attached and no session", cmd, tty)
	}
	if n := runFiles.Load(); n != 1 {
		t.Fatalf("the first run's AfterSettled ran %d times, want once", n)
	}
	if err := run2.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	run2.Release()
}

// A session left unsettled (its Stop failed, then its release) holds the
// tty slot only: a new session is ErrTTYBusy, a run is admitted, and the
// left hold is settled by the instance's next stop.
func TestAnUnsettledSessionHoldsOnlyTheTTYSlot(t *testing.T) {
	t.Parallel()
	a, cb, _ := testCmdActivator(t, Config{})
	rt := testRoute("c.example.com")
	cb.ttyUnit.setSettleErr(errors.New("processes remained"))
	ses, err := a.RunCmd(context.Background(), rt, sessionSpec("ses_a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := ses.Stop(context.Background()); err == nil {
		t.Fatal("the session's Stop succeeded with its settle failing")
	}
	ses.Release()
	if _, err := a.RunCmd(context.Background(), rt, sessionSpec("ses_b")); !errors.Is(err, ErrTTYBusy) {
		t.Fatalf("a session beside an unsettled one: err = %v, want ErrTTYBusy", err)
	}
	run, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatalf("a run beside an unsettled session: %v", err)
	}
	if err := run.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	run.Release()
	cb.ttyUnit.setSettleErr(nil)
	a.Bounce(rt.Host)
	waitFor(t, "the instance stopped", func() bool { a.sweepOnce(); return a.entryCount() == 0 })
	if _, repWasClosed := cb.ttyUnit.stopped(); repWasClosed {
		t.Fatal("replication closed before the left session settled")
	}
}

func TestRunCmdSessionRefusesWithClaimControlArmed(t *testing.T) {
	a, cb, _ := testCmdActivator(t, Config{HostWrites: hostwrite.Config{Enabled: true}})
	if _, err := a.RunCmd(context.Background(), testRoute("c.example.com"), sessionSpec("ses_a")); !errors.Is(err, ErrCmdClaim) {
		t.Fatalf("err = %v, want ErrCmdClaim", err)
	}
	if acquires, _, _ := cb.counts(); acquires != 0 || cb.ttyStarts != 0 {
		t.Fatal("a claim-armed refusal woke the instance or started a session")
	}
}

func TestRunCmdSessionWakesAHibernatedInstanceFirst(t *testing.T) {
	a, cb, _ := testCmdActivator(t, Config{})
	h, err := a.RunCmd(context.Background(), testRoute("c.example.com"), sessionSpec("ses_a"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, wakes := cb.counts(); wakes != 1 || cb.ttyStarts != 1 || h.Terminal() == nil {
		t.Fatalf("wake starts %d, tty starts %d, terminal %v", wakes, cb.ttyStarts, h.Terminal())
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.Release()
}

// PF-17: a release command holds the cmd unit, not the tty unit. A run is
// refused beside one; a session is admitted; and a session attached is
// not busy for the release's own admission.
func TestASessionIsNotRefusedForARelease(t *testing.T) {
	t.Parallel()
	a, _, _ := testCmdActivator(t, Config{})
	rt := testRoute("c.example.com")
	arrangeAwake(t, a, rt)
	a.mu.Lock()
	if a.releaseOps == nil {
		a.releaseOps = map[string]*releaseOp{}
	}
	a.releaseOps[rt.Host] = &releaseOp{host: rt.Host, owner: a.entries[rt.Host], cancel: func(error) {}, done: make(chan struct{})}
	a.mu.Unlock()
	if _, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"}); !errors.Is(err, ErrCmdBusy) {
		t.Fatalf("a run beside a release: err = %v, want ErrCmdBusy", err)
	}
	ses, err := a.RunCmd(context.Background(), rt, sessionSpec("ses_a"))
	if err != nil {
		t.Fatalf("a session beside a release: %v", err)
	}
	a.mu.Lock()
	delete(a.releaseOps, rt.Host)
	admit := a.releaseAdmitLocked(a.entries[rt.Host])
	a.mu.Unlock()
	if admit != nil {
		t.Fatalf("a release's admission beside a session: %v, want admitted", admit)
	}
	// A run attached is busy for it, as before.
	run, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_b"})
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	admit = a.releaseAdmitLocked(a.entries[rt.Host])
	a.mu.Unlock()
	if !errors.Is(admit, errSwapBusy) {
		t.Fatalf("a release's admission beside a run: %v, want errSwapBusy", admit)
	}
	for _, h := range []CmdHandle{run, ses} {
		if err := h.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		h.Release()
	}
}

// Fix round 2 (ruling on Astra re-review 1): a release command waits for
// the start window of either role's command, which is short and bounded:
// a refusal at release admission is not executed and takes the ordinary
// retry. Once a session has started, it never holds a release; a run that
// has started (attached) still does.
func TestAReleaseWaitsForAStartButNotForAStartedSession(t *testing.T) {
	t.Parallel()
	for _, session := range []bool{true, false} {
		t.Run(map[bool]string{true: "session", false: "run"}[session], func(t *testing.T) {
			a, cb, _ := testCmdActivator(t, Config{})
			rt := testRoute("c.example.com")
			arrangeAwake(t, a, rt)
			cb.gate, cb.entered = make(chan struct{}), make(chan struct{})
			spec := CmdSpec{RunID: "run_a"}
			if session {
				spec = sessionSpec("ses_a")
			}
			type ran struct {
				h   CmdHandle
				err error
			}
			done := make(chan ran, 1)
			go func() {
				h, err := a.RunCmd(context.Background(), rt, spec)
				done <- ran{h, err}
			}()
			<-cb.entered
			a.mu.Lock()
			e := a.entries[rt.Host]
			inFlight := a.releaseAdmitLocked(e)
			a.mu.Unlock()
			close(cb.gate)
			r := <-done
			if r.err != nil {
				t.Fatal(r.err)
			}
			a.mu.Lock()
			started := a.releaseAdmitLocked(e)
			a.mu.Unlock()
			if err := r.h.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			r.h.Release()
			if !errors.Is(inFlight, errSwapBusy) {
				t.Fatalf("a release beside a start in flight: %v, want errSwapBusy", inFlight)
			}
			if session && started != nil {
				t.Fatalf("a release beside a started session: %v, want admitted", started)
			}
			if !session && !errors.Is(started, errSwapBusy) {
				t.Fatalf("a release beside a started run: %v, want errSwapBusy", started)
			}
		})
	}
}

// PF-18: with only a session attached (e.tty), each idle and stop check
// leaves the entry as it is: the idle sleep, the plans awake ceiling, the
// plan-disabled stop of a route, and the no-restart of a worker a lapse
// turned off. And a stop cancels the session's Prepare as it does a run's.
func TestASessionHoldsEveryIdleAndStopCheck(t *testing.T) {
	t.Parallel()
	attach := func(a *Service, host string) {
		a.mu.Lock()
		a.entries[host].tty = &cmdHold{role: instancectl.RoleTTY}
		a.mu.Unlock()
	}
	detach := func(a *Service, host string) {
		a.mu.Lock()
		a.entries[host].tty = nil
		a.mu.Unlock()
	}
	t.Run("idle sleep", func(t *testing.T) {
		a, _, clk, _ := testActivator(t, time.Minute)
		wakeInstance(t, a, "one.example.com")
		attach(a, "one.example.com")
		clk.advance(time.Hour)
		a.sweepOnce()
		if !a.entryAwake("one.example.com") || a.stopWhyOf("one.example.com") != "" {
			t.Fatal("the idle sweep stopped an entry with a session")
		}
		detach(a, "one.example.com")
		a.sweepOnce()
		waitFor(t, "the idle stop once the session went", func() bool { return a.entryCount() == 0 })
	})
	t.Run("plans awake ceiling", func(t *testing.T) {
		a, _, clk, _ := testActivator(t, 15*time.Minute)
		a.SetMaxRunFor(maxRunFor(15 * time.Minute))
		release, err := a.beginRequest(context.Background(), testRoute("one.example.com"))
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		attach(a, "one.example.com")
		clk.advance(time.Hour)
		a.sweepOnce()
		if !a.entryAwake("one.example.com") || a.stopWhyOf("one.example.com") != "" {
			t.Fatal("the plans ceiling stopped an entry with a session")
		}
		detach(a, "one.example.com")
		a.sweepOnce()
		waitFor(t, "the ceiling stop once the session went", func() bool { return a.entryCount() == 0 })
	})
	t.Run("plan-disabled route", func(t *testing.T) {
		a, _, clk, _ := testActivator(t, time.Hour)
		wakeInstance(t, a, "one.example.com")
		attach(a, "one.example.com")
		a.SetDisabledFor(disabledFor("one.example.com"))
		clk.advance(time.Second)
		a.sweepOnce()
		if !a.entryAwake("one.example.com") {
			t.Fatal("a turned-off entry was stopped mid-session")
		}
		detach(a, "one.example.com")
		a.sweepOnce()
		waitFor(t, "the turned-off stop once the session went", func() bool { return !a.Owns("one.example.com") })
	})
	t.Run("turned-off worker", func(t *testing.T) {
		a, b, _, _ := testActivator(t, time.Hour)
		host := "bot.x.internal"
		if err := a.WakeWorker(alwaysOnWorkerRoute(host)); err != nil {
			t.Fatalf("WakeWorker: %v", err)
		}
		attach(a, host)
		a.SetDisabledFor(disabledFor(host))
		b.lastWorker().kill()
		a.sweepOnce()
		if why := a.stopWhyOf(host); why != "" || !a.Owns(host) {
			t.Fatalf("a turned-off worker with a session attached stood down (%q)", why)
		}
		detach(a, host)
	})
	t.Run("a stop cancels the session's prepare", func(t *testing.T) {
		a, cb, _ := testCmdActivator(t, Config{})
		rt := testRoute("c.example.com")
		inPrepare, unblock := make(chan struct{}), make(chan struct{})
		var cancelled atomic.Bool
		done := make(chan error, 1)
		spec := sessionSpec("ses_a")
		spec.Prepare = func(ctx context.Context) error {
			close(inPrepare)
			<-unblock
			cancelled.Store(ctx.Err() != nil)
			return nil
		}
		go func() {
			_, err := a.RunCmd(context.Background(), rt, spec)
			done <- err
		}()
		<-inPrepare
		a.Bounce(rt.Host)
		waitFor(t, "the instance stopped while the session's Prepare ran", func() bool { return a.entryCount() == 0 })
		close(unblock)
		var se *CmdStoppedError
		if err := <-done; !errors.As(err, &se) || se.Reason != StopRestart {
			t.Fatalf("err = %v, want CmdStoppedError{%q}", err, StopRestart)
		}
		if !cancelled.Load() {
			t.Error("the stop did not cancel the session's Prepare")
		}
		if cb.ttyStarts != 0 {
			t.Fatal("a tty unit started after the stop")
		}
	})
}

// The sweep retries an attached session's failed settle once its stop was
// asked for, while the instance stays awake (re-review 6), as it does a
// run's; and a session nobody asked to stop is left alone.
func TestTheSweepRetriesAnAttachedSessionsFailedSettle(t *testing.T) {
	t.Parallel()
	a, cb, clk := testCmdActivator(t, Config{})
	rt := testRoute("c.example.com")
	cb.ttyUnit.setSettleErr(errors.New("processes remained"))
	ses, err := a.RunCmd(context.Background(), rt, sessionSpec("ses_a"))
	if err != nil {
		t.Fatal(err)
	}
	clk.advance(actStopTimeout)
	a.sweepOnce()
	time.Sleep(20 * time.Millisecond)
	if n, _ := cb.ttyUnit.stopped(); n != 0 {
		t.Fatalf("the sweep stopped a session nobody asked to stop (%d stops)", n)
	}
	if err := ses.Stop(context.Background()); err == nil {
		t.Fatal("the session's Stop succeeded with its settle failing")
	}
	cb.ttyUnit.setSettleErr(nil)
	clk.advance(actStopTimeout)
	a.sweepOnce()
	waitFor(t, "the sweep's retry proving the session stopped", func() bool { return ses.(*cmdRun).h.provenSettled() })
	if !a.entryAwake(rt.Host) {
		t.Fatal("the retry stopped the instance")
	}
	ses.Release()
}

// HoldsAwake is the region-HA rule's predicate for the box's session worker
// (rootfs apps Plan 6 Task 12, PF-15): the host's entry is this box's,
// awake, holding its lease, with no fence and no shutdown
// (ownedLocked(e, false) == nil). Anything else, and no entry at all, is
// false.
func TestHoldsAwake(t *testing.T) {
	a, cb, _ := testCmdActivator(t, Config{})
	rt := testRoute("c.example.com")
	if a.HoldsAwake(rt.Host) {
		t.Fatal("no entry: held")
	}
	h, err := a.RunCmd(context.Background(), rt, sessionSpec("tty_a"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	if !a.HoldsAwake(rt.Host) {
		t.Fatal("an awake owned entry is not held")
	}
	if a.HoldsAwake("other.example.com") {
		t.Fatal("another host is held")
	}
	set := func(f func(e *actEntry)) {
		a.mu.Lock()
		f(a.entries[rt.Host])
		a.mu.Unlock()
	}
	for _, c := range []struct {
		name        string
		break_, fix func(e *actEntry)
	}{
		{"waking", func(e *actEntry) { e.state = actWaking }, func(e *actEntry) { e.state = actAwake }},
		{"stopping", func(e *actEntry) { e.state = actStopping }, func(e *actEntry) { e.state = actAwake }},
		{"fenced", func(e *actEntry) {
			if a.fences == nil {
				a.fences = map[string]uint64{}
			}
			a.fences[e.host] = 1
		}, func(e *actEntry) { delete(a.fences, e.host) }},
		{"shutting down", func(*actEntry) { a.shuttingDown = true }, func(*actEntry) { a.shuttingDown = false }},
	} {
		set(c.break_)
		if a.HoldsAwake(rt.Host) {
			t.Errorf("%s: held", c.name)
		}
		set(c.fix)
		if !a.HoldsAwake(rt.Host) {
			t.Fatalf("%s: the control is not held", c.name)
		}
	}
	cb.lastRep().setErr(errors.New("lease lost"))
	if a.HoldsAwake(rt.Host) {
		t.Error("a lost lease: held")
	}
	cb.lastRep().setErr(nil)
	a.mu.Lock()
	e := a.entries[rt.Host]
	delete(a.entries, rt.Host)
	a.mu.Unlock()
	if a.HoldsAwake(rt.Host) {
		t.Error("asleep (no entry): held")
	}
	a.mu.Lock()
	a.entries[rt.Host] = e
	a.mu.Unlock()
}

// A session launches only against the lifetime it was authorized for (Task
// 12 fix round 1, P1): an awake entry of another lifetime of the host, or
// an entry whose row moves before the start, is ErrCmdIncarnation, and no
// unit starts. Lifetime 0 is a value (fix round 2 ruling): 0 matches 0,
// and 0 against 1, either way round, is refused. A run is not checked.
func TestRunCmdBindsASessionToItsIncarnation(t *testing.T) {
	session := func(inc uint64) CmdSpec { s := sessionSpec("tty_a"); s.Incarnation = inc; return s }
	old, successor := testRoute("c.example.com"), testRoute("c.example.com")
	old.Incarnation, successor.Incarnation = 1, 2

	t.Run("a successor is awake", func(t *testing.T) {
		a, cb, _ := testCmdActivator(t, Config{})
		run, err := a.RunCmd(context.Background(), successor, CmdSpec{RunID: "run_a"})
		if err != nil {
			t.Fatal(err)
		}
		defer run.Release()
		prepared := 0
		stale := session(1)
		stale.Prepare = func(context.Context) error { prepared++; return nil }
		if _, err := a.RunCmd(context.Background(), old, stale); !errors.Is(err, ErrCmdIncarnation) {
			t.Fatalf("err = %v, want ErrCmdIncarnation", err)
		}
		if cb.ttyStarts != 0 || prepared != 0 {
			t.Fatalf("a session of the old lifetime: %d tty starts, Prepare ran %d times; want it refused at admission", cb.ttyStarts, prepared)
		}
		if tty := a.entries[successor.Host].tty; tty != nil {
			t.Fatal("a refused session holds the tty slot")
		}
		// The control: the successor's own session starts.
		h, err := a.RunCmd(context.Background(), successor, session(2))
		if err != nil || cb.ttyStarts != 1 {
			t.Fatalf("the successor's session: %v, %d starts", err, cb.ttyStarts)
		}
		h.Release()
	})
	t.Run("no lifetime matches no lifetime", func(t *testing.T) {
		// A record and a row with no lifetime fields (RouteFor keeps
		// (0, 0)): the session starts.
		a, cb, _ := testCmdActivator(t, Config{})
		legacy := testRoute("c.example.com")
		legacy.Incarnation = 0
		h, err := a.RunCmd(context.Background(), legacy, session(0))
		if err != nil || cb.ttyStarts != 1 {
			t.Fatalf("err = %v, %d starts; want the session started", err, cb.ttyStarts)
		}
		h.Release()
	})
	t.Run("no lifetime against lifetime 1", func(t *testing.T) {
		for _, c := range []struct{ row, authorized uint64 }{{0, 1}, {1, 0}} {
			a, cb, _ := testCmdActivator(t, Config{})
			rt := testRoute("c.example.com")
			rt.Incarnation = c.row
			prepared := 0
			spec := session(c.authorized)
			spec.Prepare = func(context.Context) error { prepared++; return nil }
			if _, err := a.RunCmd(context.Background(), rt, spec); !errors.Is(err, ErrCmdIncarnation) || cb.ttyStarts != 0 || prepared != 0 {
				t.Fatalf("row %d, authorized %d: err = %v, %d starts, Prepare ran %d times; want ErrCmdIncarnation at admission",
					c.row, c.authorized, err, cb.ttyStarts, prepared)
			}
		}
	})
	t.Run("the row moves before the start", func(t *testing.T) {
		a, cb, _ := testCmdActivator(t, Config{})
		spec := session(1)
		spec.Prepare = func(context.Context) error {
			a.mu.Lock()
			a.entries[old.Host].route.Incarnation = 2
			a.mu.Unlock()
			return nil
		}
		if _, err := a.RunCmd(context.Background(), old, spec); !errors.Is(err, ErrCmdIncarnation) || cb.ttyStarts != 0 {
			t.Fatalf("err = %v, %d starts; want ErrCmdIncarnation and none", err, cb.ttyStarts)
		}
	})
	t.Run("a run is not checked", func(t *testing.T) {
		a, cb, _ := testCmdActivator(t, Config{})
		h, err := a.RunCmd(context.Background(), old, CmdSpec{RunID: "run_a"})
		if err != nil || cb.cmdStarts != 1 {
			t.Fatalf("a run: %v, %d starts", err, cb.cmdStarts)
		}
		h.Release()
	})
}
