//go:build linux

package instancectl

// Final review F1 (#328): what a slice owes its running services outlives
// the control service that wrote the slice. The first asserter is stopped
// dead between the slice write and the per-unit step (runtime.Goexit in
// its systemctl, the in-process stand-in for the process exiting there;
// TestRootEgressInterruptedRevoke in internal/host is the real one), and a
// fresh asserter over the same DueDir must finish the change.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// egressInterrupt passes calls to next until one names unit, the first
// per-unit step after a slice write; there the goroutine ends, as if the
// process had exited, and nothing of the call runs.
type egressInterrupt struct {
	next func(context.Context, ...string) (string, error)
	unit string
	hit  atomic.Bool
}

func (c *egressInterrupt) run(ctx context.Context, args ...string) (string, error) {
	if slices.Contains(args, c.unit) && c.hit.CompareAndSwap(false, true) {
		runtime.Goexit()
	}
	return c.next(ctx, args...)
}

// interruptedAssert runs e.Assert(host) in its own goroutine and waits for
// it to end, at the interruption or otherwise; it reports whether the
// interruption was hit.
func interruptedAssert(e *EgressAsserter, in *egressInterrupt, host string) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Assert(context.Background(), host)
	}()
	<-done
	return in.hit.Load()
}

func readDueFile(t *testing.T, dir, slice string) (string, bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, slice))
	if os.IsNotExist(err) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw)), true
}

func TestEgressOwedChangeOutlivesTheControlService(t *testing.T) {
	slice := SliceName(egressHost)
	run := UnitName(RoleRun, egressHost)
	nudge := "set-property --runtime " + run + " IPAddressAllow="
	restart := "try-restart " + run

	// box: the slice holds held, the parent holds parent, and the run unit
	// runs in the slice. The first asserter applies p and is stopped at its
	// first call naming the run unit; it returns the fake systemctl, the
	// cgroup root and DueDir for the second.
	box := func(t *testing.T, held, parent string, p EgressPolicy) (*egressCtl, string, string) {
		t.Helper()
		root := t.TempDir()
		cgroupSlice(t, root, slice, true)
		cgroupService(t, root, slice, run, true)
		ctl := newEgressCtl()
		ctl.setHeld(slice, held)
		ctl.setHeld(InstancesSlice, parent)
		ctl.active[run] = "active"
		due := filepath.Join(t.TempDir(), "egress-due")

		first := newEgressAsserter(ctl, staticSource(p, nil))
		first.CgroupRoot, first.DueDir = root, due
		in := &egressInterrupt{next: ctl.run, unit: run}
		first.Systemctl = in.run
		if !interruptedAssert(first, in, egressHost) {
			t.Fatalf("the first asserter never reached the run unit; calls %q", ctl.takeCalls())
		}
		calls := ctl.takeCalls()
		if !slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "set-property --runtime "+slice+" ") }) {
			t.Fatalf("fixture: the slice was not written before the interruption; calls %q", calls)
		}
		if slices.Contains(calls, nudge) || slices.Contains(calls, restart) {
			t.Fatalf("fixture: the run unit was reached before the interruption; calls %q", calls)
		}
		return ctl, root, due
	}
	fresh := func(ctl *egressCtl, root, due string, p EgressPolicy) *EgressAsserter {
		e := newEgressAsserter(ctl, staticSource(p, nil))
		e.CgroupRoot, e.DueDir = root, due
		e.Hosts = func() ([]string, error) { return []string{egressHost}, nil }
		return e
	}

	t.Run("a revoke applied by the nudge: the next control service's first sweep nudges", func(t *testing.T) {
		ctl, root, due := box(t, "10.0.5.20/32", "10.0.5.53/32", EgressPolicy{})
		if got, ok := readDueFile(t, due, slice); !ok || got != "revoke" {
			t.Fatalf("after the interruption the due file is %q (present %v), want revoke", got, ok)
		}
		e := fresh(ctl, root, due, EgressPolicy{})
		e.Loop(context.Background(), 0) // as the control service starts: name, then sweep once
		if calls := ctl.takeCalls(); !slices.Contains(calls, nudge) {
			t.Fatalf("the fresh control service did not apply the revoke to the run unit; calls %q", calls)
		}
		if got, ok := readDueFile(t, due, slice); ok {
			t.Fatalf("the due file is still there (%q) after the revoke reached the run unit", got)
		}
		// Done: the next sweep reads the slice back and touches no unit.
		e.Sweep(context.Background())
		wantCalls(t, ctl.takeCalls(), showCall(egressHost))
	})
	t.Run("a revoke to empty with no parent allow: the next control service restarts", func(t *testing.T) {
		ctl, root, due := box(t, "10.0.5.20/32", "", EgressPolicy{})
		e := fresh(ctl, root, due, EgressPolicy{})
		e.Loop(context.Background(), 0)
		if calls := ctl.takeCalls(); !slices.Contains(calls, restart) {
			t.Fatalf("the fresh control service did not restart the run unit; calls %q", calls)
		}
		if rep := e.Reports()[egressHost]; rep.Detail != egressRestarted {
			t.Fatalf("report = %+v, want detail %q", rep, egressRestarted)
		}
		if _, ok := readDueFile(t, due, slice); ok {
			t.Fatal("the due file is still there after the restart")
		}
	})
	t.Run("a narrowing: POST /egress on the next control service nudges", func(t *testing.T) {
		p := EgressPolicy{Allow: []string{"10.0.5.21"}}
		ctl, root, due := box(t, "10.0.5.20/32 10.0.5.21/32", "", p)
		mustAssert(t, fresh(ctl, root, due, p), egressHost)
		if calls := ctl.takeCalls(); !slices.Contains(calls, nudge) {
			t.Fatalf("the fresh control service did not apply the narrowing to the run unit; calls %q", calls)
		}
	})
	t.Run("a grant: recorded as a grant and nudged by the next control service", func(t *testing.T) {
		p := EgressPolicy{Allow: []string{"10.0.5.20"}}
		ctl, root, due := box(t, "", "", p)
		if got, _ := readDueFile(t, due, slice); got != "grant" {
			t.Fatalf("due file = %q, want grant", got)
		}
		fresh(ctl, root, due, p).Loop(context.Background(), 0)
		if calls := ctl.takeCalls(); !slices.Contains(calls, nudge) || slices.Contains(calls, restart) {
			t.Fatalf("calls %q, want the nudge and no restart", calls)
		}
	})
	t.Run("a start path on the next control service whose read fails refuses", func(t *testing.T) {
		ctl, root, due := box(t, "10.0.5.20/32", "10.0.5.53/32", EgressPolicy{})
		e := fresh(ctl, root, due, EgressPolicy{})
		e.Systemctl = func(ctx context.Context, args ...string) (string, error) {
			if len(args) == 5 && args[0] == "show" && args[4] == slice {
				return "Failed to connect to bus", os.ErrDeadlineExceeded
			}
			return ctl.run(ctx, args...)
		}
		if err := e.AssertStart(context.Background(), egressHost); err == nil {
			t.Fatal("AssertStart went ahead though the last control service left a revoke owed")
		}
	})
}

func TestEgressDueDirSweepDischargesAnIdleSlice(t *testing.T) {
	slice := SliceName(egressHost)
	root := t.TempDir()
	cgroupSlice(t, root, slice, false) // nothing runs in it
	due := t.TempDir()
	if err := os.WriteFile(filepath.Join(due, slice), []byte("revoke\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Not a host slice's name: never read, never removed.
	if err := os.WriteFile(filepath.Join(due, "notes"), []byte("revoke\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctl := newEgressCtl()
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
	e.CgroupRoot, e.DueDir = root, due
	e.Sweep(context.Background())
	wantCalls(t, ctl.takeCalls()) // nothing runs: no unit is touched
	if _, ok := readDueFile(t, due, slice); ok {
		t.Fatal("an idle slice's owed change was not discharged")
	}
	if _, ok := readDueFile(t, due, "notes"); !ok {
		t.Fatal("a file that is not a slice's was removed")
	}
}

func TestEgressDueDirTornRecordIsARevoke(t *testing.T) {
	slice := SliceName(egressHost)
	run := UnitName(RoleRun, egressHost)
	root := t.TempDir()
	cgroupSlice(t, root, slice, true)
	cgroupService(t, root, slice, run, true)
	due := t.TempDir()
	if err := os.WriteFile(filepath.Join(due, slice), []byte("gr"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctl := newEgressCtl()
	ctl.active[run] = "active"
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
	e.CgroupRoot, e.DueDir = root, due
	mustAssert(t, e, egressHost)
	// A revoke to an empty slice with no parent allow restarts; a grant
	// would only have nudged.
	if calls := ctl.takeCalls(); !slices.Contains(calls, "try-restart "+run) {
		t.Fatalf("calls %q, want the run unit restarted", calls)
	}
}

// TestEgressDueRecordFailureNeverHoldsARevoke: a DueDir that cannot be
// written (here its parent is missing, as /run/carlos-control was in the
// claims witness's namespace, run 20261025T200733-fcb343) is logged, and
// the revoke goes ahead, owed in memory: before claims (nudged), under
// claims (restarted, ruling 9), and the sweep's reset of a slice it cannot
// name. Refusing the write would leave the address open.
func TestEgressDueRecordFailureNeverHoldsARevoke(t *testing.T) {
	slice := SliceName(egressHost)
	run := UnitName(RoleRun, egressHost)
	box := func(t *testing.T, s string, p EgressPolicy, claims bool) (*egressCtl, *EgressAsserter, *[]string) {
		t.Helper()
		root := t.TempDir()
		cgroupSlice(t, root, s, true)
		cgroupService(t, root, s, run, true)
		ctl := newEgressCtl()
		ctl.setHeld(s, "10.0.5.20/32")
		ctl.setHeld(InstancesSlice, "10.0.5.53/32")
		ctl.active[run] = "active"
		e := newEgressAsserter(ctl, staticSource(p, nil))
		e.CgroupRoot, e.UnderClaims = root, claims
		e.DueDir = filepath.Join(t.TempDir(), "carlos-control", "egress-due") // its parent is missing
		var logs []string
		e.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
		return ctl, e, &logs
	}
	logged := func(t *testing.T, logs []string) {
		t.Helper()
		if !slices.ContainsFunc(logs, func(l string) bool { return strings.Contains(l, "all the same") }) {
			t.Fatalf("the failed record was not logged: %q", logs)
		}
	}

	t.Run("before claims: the revoke is written and nudged", func(t *testing.T) {
		ctl, e, logs := box(t, slice, EgressPolicy{}, false)
		rep := mustAssert(t, e, egressHost)
		calls := ctl.takeCalls()
		if !slices.Contains(calls, setCall(egressHost)) || !slices.Contains(calls, "set-property --runtime "+run+" IPAddressAllow=") {
			t.Fatalf("calls %q, want the slice reset and the run unit nudged", calls)
		}
		if rep.State != "" || len(rep.Allowed) != 0 {
			t.Fatalf("report = %+v", rep)
		}
		logged(t, *logs)
	})
	t.Run("under claims: the reset is written and the units restart", func(t *testing.T) {
		claims := EgressPolicy{Closed: EgressUnderClaims, Detail: "host claims are on, so this box did not apply the allow"}
		ctl, e, logs := box(t, slice, claims, true)
		rep := mustAssert(t, e, egressHost)
		calls := ctl.takeCalls()
		if !slices.Contains(calls, setCall(egressHost)) || !slices.Contains(calls, "try-restart "+run) {
			t.Fatalf("calls %q, want the slice reset and the run unit restarted", calls)
		}
		if rep.State != EgressUnderClaims || rep.Detail != "host claims are on, so this box did not apply the allow; "+egressRestarted || len(rep.Allowed) != 0 {
			t.Fatalf("report = %+v", rep)
		}
		logged(t, *logs)
	})
	t.Run("a slice the sweep cannot name is reset", func(t *testing.T) {
		unnamed := SliceName(longEgressHost)
		ctl, e, logs := box(t, unnamed, EgressPolicy{}, true)
		e.Sweep(context.Background())
		calls := ctl.takeCalls()
		if !slices.Contains(calls, "set-property --runtime "+unnamed+" IPAddressAllow=") || !slices.Contains(calls, "try-restart "+run) {
			t.Fatalf("calls %q, want the unnamed slice reset and its unit restarted", calls)
		}
		logged(t, *logs)
	})
}

func TestEgressDueFileIsPrivateAndGoesWhenDone(t *testing.T) {
	slice := SliceName(egressHost)
	run := UnitName(RoleRun, egressHost)
	root := t.TempDir()
	cgroupSlice(t, root, slice, true)
	cgroupService(t, root, slice, run, true)
	due := filepath.Join(t.TempDir(), "egress-due")
	ctl := newEgressCtl()
	p := EgressPolicy{Allow: []string{"10.0.5.20"}}
	e := newEgressAsserter(ctl, staticSource(p, nil))
	e.CgroupRoot, e.DueDir = root, due
	in := &egressInterrupt{next: ctl.run, unit: run}
	e.Systemctl = in.run
	if !interruptedAssert(e, in, egressHost) {
		t.Fatal("the asserter never reached the run unit")
	}
	for path, want := range map[string]os.FileMode{due: 0o700, filepath.Join(due, slice): 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Fatalf("%s is %v, want %v", path, fi.Mode().Perm(), want)
		}
	}
	// The next control service finishes the grant: the record and the
	// directory are gone.
	e2 := newEgressAsserter(ctl, staticSource(p, nil))
	e2.CgroupRoot, e2.DueDir = root, due
	mustAssert(t, e2, egressHost)
	if _, err := os.Lstat(due); !os.IsNotExist(err) {
		t.Fatalf("%s is still there with nothing owed: %v", due, err)
	}
}
