//go:build linux

package instancectl

// The revoke-by-restart ruling's tests (run 20261025T164418-7a14fe): what
// runs in a slice comes from a fixture cgroup tree laid out as cgroupfs is
// (the linux sliceRunningServices reads it), never from systemd's
// dependency lists, which on a real box do not list a slice's services
// (run 20261025T165624-7042d3).

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// cgroupService writes a child cgroup of a host slice, as systemd names a
// unit's: <root>/carlos.slice/carlos-instances.slice/<slice>/<name>.
func cgroupService(t *testing.T, root, slice, name string, populated bool) {
	t.Helper()
	dir := filepath.Join(root, "carlos.slice", "carlos-instances.slice", slice, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ev := "populated 0\nfrozen 0\n"
	if populated {
		ev = "populated 1\nfrozen 0\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(ev), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestEgressRevokeToEmptyRestartsWithoutAParentAllow pins the ruling: a
// revoke that empties a slice while carlos-instances.slice holds no allow
// restarts the services running in the slice; every other revoke is live;
// and a revoke is never reported done while something may still run
// under the old filter.
func TestEgressRevokeToEmptyRestartsWithoutAParentAllow(t *testing.T) {
	slice := SliceName(egressHost)
	run, seed := UnitName(RoleRun, egressHost), UnitName(RoleSeed, egressHost)
	restarts := func(ctl *egressCtl) []string {
		var out []string
		for _, c := range ctl.takeCalls() {
			if strings.HasPrefix(c, "try-restart ") || c == "show -p IPAddressAllow --value "+InstancesSlice {
				out = append(out, c)
			}
		}
		return out
	}
	// box: the slice holds held, the parent holds parent, and in the
	// cgroup tree the slice runs the run unit (populated), the seed unit's
	// cgroup is left empty, and a scope runs beside them.
	box := func(t *testing.T, held, parent string) (*egressCtl, string) {
		root := t.TempDir()
		cgroupSlice(t, root, slice, true)
		cgroupService(t, root, slice, run, true)
		cgroupService(t, root, slice, seed, false)
		cgroupService(t, root, slice, "init.scope", true) // not a .service: skipped
		ctl := newEgressCtl()
		ctl.setHeld(slice, held)
		ctl.setHeld(InstancesSlice, parent)
		ctl.active[run] = "active"
		return ctl, root
	}
	asserter := func(ctl *egressCtl, root string, p EgressPolicy) *EgressAsserter {
		e := newEgressAsserter(ctl, staticSource(p, nil))
		e.CgroupRoot = root
		return e
	}

	t.Run("parent empty and target empty: running services restart", func(t *testing.T) {
		ctl, root := box(t, "10.0.5.20/32", "")
		rep := mustAssert(t, asserter(ctl, root, EgressPolicy{}), egressHost)
		wantCalls(t, restarts(ctl), "show -p IPAddressAllow --value "+InstancesSlice, "try-restart "+run)
		if rep.State != "" || rep.Detail != egressRestarted || len(rep.Allowed) != 0 {
			t.Fatalf("report = %+v, want no state and detail %q", rep, egressRestarted)
		}
	})
	t.Run("a unit cgroup systemd prefixed with _ is restarted by its unit name", func(t *testing.T) {
		ctl, root := box(t, "10.0.5.20/32", "")
		cgroupService(t, root, slice, run, false)
		cgroupService(t, root, slice, "_"+seed, true)
		mustAssert(t, asserter(ctl, root, EgressPolicy{}), egressHost)
		wantCalls(t, restarts(ctl), "show -p IPAddressAllow --value "+InstancesSlice, "try-restart "+seed)
	})
	t.Run("parent holds an allow: the revoke is applied by a nudge, nothing restarts", func(t *testing.T) {
		ctl, root := box(t, "10.0.5.20/32", "10.0.5.53/32")
		rep := mustAssert(t, asserter(ctl, root, EgressPolicy{}), egressHost)
		wantCalls(t, restarts(ctl), "show -p IPAddressAllow --value "+InstancesSlice)
		if rep.Detail != "" {
			t.Fatalf("report = %+v, want no detail", rep)
		}
	})
	t.Run("target not empty: the narrowing is live, nothing restarts", func(t *testing.T) {
		ctl, root := box(t, "10.0.5.20/32 10.0.5.21/32", "")
		rep := mustAssert(t, asserter(ctl, root, EgressPolicy{Allow: []string{"10.0.5.21"}}), egressHost)
		wantCalls(t, restarts(ctl))
		if rep.Detail != "" || !slices.Equal(rep.Allowed, []string{"10.0.5.21"}) {
			t.Fatalf("report = %+v", rep)
		}
	})
	t.Run("nothing held, nothing wanted: no write, nothing restarts", func(t *testing.T) {
		ctl, root := box(t, "", "")
		mustAssert(t, asserter(ctl, root, EgressPolicy{}), egressHost)
		wantCalls(t, ctl.takeCalls(), showCall(egressHost))
	})
	t.Run("nothing runs in the slice (a start path's reset): nothing to restart", func(t *testing.T) {
		ctl := newEgressCtl()
		ctl.setHeld(slice, "10.0.5.20/32")
		rep := mustAssert(t, asserter(ctl, t.TempDir(), EgressPolicy{}), egressHost)
		wantCalls(t, restarts(ctl), "show -p IPAddressAllow --value "+InstancesSlice)
		if rep.State != "" || rep.Detail != "" {
			t.Fatalf("report = %+v, want no state and no detail", rep)
		}
	})
	t.Run("under claims the reset of a stale allow restarts too, the detail kept", func(t *testing.T) {
		ctl, root := box(t, "10.0.5.20/32", "")
		rep := mustAssert(t, asserter(ctl, root, EgressPolicy{Closed: EgressUnderClaims, Detail: "host claims are on, so this box did not apply the allow"}), egressHost)
		wantCalls(t, restarts(ctl), "try-restart "+run) // under claims no parent read: every revoke restarts
		if rep.State != EgressUnderClaims || rep.Detail != "host claims are on, so this box did not apply the allow; "+egressRestarted {
			t.Fatalf("report = %+v", rep)
		}
	})
	t.Run("a restart whose start fails still ended the old invocation", func(t *testing.T) {
		ctl, root := box(t, "10.0.5.20/32", "")
		ctl.restartFail[run] = true
		ctl.active[run] = "failed" // the unit after its failed start
		rep := mustAssert(t, asserter(ctl, root, EgressPolicy{}), egressHost)
		if rep.Detail != egressRestarted {
			t.Fatalf("report = %+v, want detail %q", rep, egressRestarted)
		}
	})
	t.Run("a restart that does not happen stays due and is retried", func(t *testing.T) {
		ctl, root := box(t, "10.0.5.20/32", "")
		ctl.restartFail[run] = true
		e := asserter(ctl, root, EgressPolicy{})
		if err := e.Assert(context.Background(), egressHost); err == nil {
			t.Fatal("Assert succeeded though the running unit kept its invocation")
		}
		if rep := e.Reports()[egressHost]; rep.State != EgressFailing || !strings.Contains(rep.Detail, "try-restart") {
			t.Fatalf("report = %+v, want failing naming the try-restart", rep)
		}
		ctl.takeCalls()
		ctl.restartFail[run] = false
		rep := mustAssert(t, e, egressHost) // the slice already reads back empty
		if rep.State != "" || rep.Detail != egressRestarted {
			t.Fatalf("retry: report = %+v, want detail %q", rep, egressRestarted)
		}
		if !slices.Contains(ctl.takeCalls(), "try-restart "+run) {
			t.Fatal("retry did not restart the unit")
		}
		mustAssert(t, e, egressHost)
		wantCalls(t, ctl.takeCalls(), showCall(egressHost))
	})
	t.Run("a populated slice with no service in it is not reported done", func(t *testing.T) {
		root := t.TempDir()
		cgroupSlice(t, root, slice, true)
		cgroupService(t, root, slice, "init.scope", true)
		ctl := newEgressCtl()
		ctl.setHeld(slice, "10.0.5.20/32")
		e := asserter(ctl, root, EgressPolicy{})
		if err := e.Assert(context.Background(), egressHost); err == nil {
			t.Fatal("Assert reported a revoke done with something running under the old filter")
		}
		if rep := e.Reports()[egressHost]; rep.State != EgressFailing || !strings.Contains(rep.Detail, "not a service") {
			t.Fatalf("report = %+v, want failing", rep)
		}
		if !e.isRestartDue(slice) {
			t.Fatal("the restart is not kept due")
		}
	})
	t.Run("an unreadable cgroup root is not reported done", func(t *testing.T) {
		ctl := newEgressCtl()
		ctl.setHeld(slice, "10.0.5.20/32")
		e := asserter(ctl, filepath.Join(t.TempDir(), "absent"), EgressPolicy{})
		if err := e.Assert(context.Background(), egressHost); err == nil {
			t.Fatal("Assert reported a revoke done without reading what runs in the slice")
		}
		if rep := e.Reports()[egressHost]; rep.State != EgressFailing {
			t.Fatalf("report = %+v, want failing", rep)
		}
	})
}

// restartBox is a slice holding 10.0.5.20/32 with its run unit running,
// no parent allow, and an asserter whose systemctl the test can wrap.
func restartBox(t *testing.T, host string) (*egressCtl, *EgressAsserter, string) {
	t.Helper()
	slice := SliceName(host)
	root := t.TempDir()
	cgroupSlice(t, root, slice, true)
	run := UnitName(RoleRun, host)
	cgroupService(t, root, slice, run, true)
	ctl := newEgressCtl()
	ctl.setHeld(slice, "10.0.5.20/32")
	ctl.active[run] = "active"
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
	e.CgroupRoot = root
	return ctl, e, run
}

// Review finding 1: the restart a revoke to empty owes is recorded before
// the reset is written, so an uncertain write (a read after it that
// fails, or a write that applied but answered an error) still leaves it
// due, and the next Assert, finding the slice empty, restarts.
func TestEgressRevokeRestartSurvivesAnUncertainWrite(t *testing.T) {
	slice := SliceName(egressHost)
	for _, tc := range []struct {
		name string
		wrap func(next func(context.Context, ...string) (string, error)) func(context.Context, ...string) (string, error)
	}{
		{"the read after the reset fails", func(next func(context.Context, ...string) (string, error)) func(context.Context, ...string) (string, error) {
			wrote, failed := false, false
			return func(ctx context.Context, args ...string) (string, error) {
				if len(args) > 0 && args[0] == "set-property" {
					wrote = true
				} else if wrote && !failed && len(args) == 5 && args[2] == "IPAddressAllow" && args[4] == slice {
					failed = true
					return "Failed to connect to bus", errors.New("exit status 1")
				}
				return next(ctx, args...)
			}
		}},
		{"the reset applies but answers an error", func(next func(context.Context, ...string) (string, error)) func(context.Context, ...string) (string, error) {
			done := false
			return func(ctx context.Context, args ...string) (string, error) {
				out, err := next(ctx, args...)
				if len(args) > 0 && args[0] == "set-property" && !done {
					done = true
					return "Connection timed out", errors.New("exit status 1")
				}
				return out, err
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctl, e, run := restartBox(t, egressHost)
			e.Systemctl = tc.wrap(e.Systemctl)
			if err := e.Assert(context.Background(), egressHost); err == nil {
				t.Fatal("first Assert succeeded through an uncertain write")
			}
			if got := ctl.held[slice]; got != "" {
				t.Fatalf("the reset did not apply in the fixture: %q", got)
			}
			ctl.takeCalls()
			rep := mustAssert(t, e, egressHost) // the slice now reads back empty
			if !slices.Contains(ctl.takeCalls(), "try-restart "+run) || rep.Detail != egressRestarted {
				t.Fatalf("the next Assert did not restart the slice's running unit: %+v", rep)
			}
		})
	}
	t.Run("a grant landing again discharges the restart", func(t *testing.T) {
		ctl, e, run := restartBox(t, egressHost)
		ctl.restartFail[run] = true
		if err := e.Assert(context.Background(), egressHost); err == nil {
			t.Fatal("Assert succeeded though the restart did not happen")
		}
		ctl.restartFail[run] = false
		e.Source = staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil)
		mustAssert(t, e, egressHost)
		e.Source = staticSource(EgressPolicy{}, nil)
		ctl.setHeld(slice, "")
		ctl.takeCalls()
		mustAssert(t, e, egressHost)
		wantCalls(t, ctl.takeCalls(), showCall(egressHost))
	})
}

// Review finding 2: the sweep's reset of a slice it cannot name keeps a
// failed restart due, and a later sweep that finds the slice empty
// discharges it.
func TestEgressSweepRetriesAnUnnamedSlicesRestart(t *testing.T) {
	slice := SliceName(longEgressHost) // a hashed id: no name for it here
	root := t.TempDir()
	cgroupSlice(t, root, slice, true)
	unit := UnitName(RoleRun, longEgressHost)
	cgroupService(t, root, slice, unit, true)
	ctl := newEgressCtl()
	ctl.setHeld(slice, "10.0.5.20/32")
	ctl.active[unit] = "active"
	ctl.restartFail[unit] = true
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
	e.CgroupRoot = root
	e.Sweep(context.Background())
	if got := ctl.held[slice]; got != "" {
		t.Fatalf("the first sweep did not reset the unnamed slice: %q", got)
	}
	ctl.restartFail[unit] = false
	ctl.takeCalls()
	e.Sweep(context.Background())
	if !slices.Contains(ctl.takeCalls(), "try-restart "+unit) {
		t.Fatal("the second sweep did not retry the unnamed slice's restart")
	}
	e.Sweep(context.Background())
	if slices.Contains(ctl.takeCalls(), "try-restart "+unit) {
		t.Fatal("a discharged restart ran again")
	}
}

// Review finding 3: a restart counts as done only on readings that prove
// it: both InvocationIDs read and different, or the unit read inactive or
// failed. A failed read proves nothing.
func TestEgressRestartNotProvenByAFailedRead(t *testing.T) {
	ctl, e, run := restartBox(t, egressHost)
	ctl.restartFail[run] = true // try-restart fails; the unit stays active on its invocation
	next := e.Systemctl
	reads := 0
	e.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		if len(args) == 5 && args[2] == "InvocationID" && args[4] == run {
			reads++
			if reads > 1 { // the read after the try-restart
				return "", errors.New("exit status 1")
			}
		}
		return next(ctx, args...)
	}
	if err := e.Assert(context.Background(), egressHost); err == nil {
		t.Fatal("a failed InvocationID read counted as proof the old invocation is gone")
	}
	if rep := e.Reports()[egressHost]; rep.State != EgressFailing || !e.isRestartDue(SliceName(egressHost)) {
		t.Fatalf("report = %+v, due %v: want failing and the restart kept due", rep, e.isRestartDue(SliceName(egressHost)))
	}
}

// nudgeBox is a slice holding held, the parent holding parent, the run
// unit running (and the seed unit's cgroup empty beside it), and an
// asserter over p whose systemctl fails set-property on the unit names in
// failNudge.
func nudgeBox(t *testing.T, held, parent string, p EgressPolicy, failNudge map[string]bool) (*egressCtl, *EgressAsserter, string) {
	t.Helper()
	slice := SliceName(egressHost)
	root := t.TempDir()
	cgroupSlice(t, root, slice, true)
	run := UnitName(RoleRun, egressHost)
	cgroupService(t, root, slice, run, true)
	cgroupService(t, root, slice, UnitName(RoleSeed, egressHost), false)
	ctl := newEgressCtl()
	ctl.setHeld(slice, held)
	ctl.setHeld(InstancesSlice, parent)
	ctl.active[run] = "active"
	e := newEgressAsserter(ctl, staticSource(p, nil))
	e.CgroupRoot = root
	e.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		if len(args) >= 3 && args[0] == "set-property" && failNudge[args[2]] {
			ctl.mu.Lock()
			ctl.calls = append(ctl.calls, strings.Join(args, " "))
			ctl.mu.Unlock()
			return "Failed to set unit properties", errors.New("exit status 1")
		}
		return ctl.run(ctx, args...)
	}
	return ctl, e, run
}

// unitCalls keeps the calls that touch the run unit: its own allow read,
// the nudge, and the restart's.
func unitCalls(ctl *egressCtl, unit string) []string {
	var out []string
	for _, c := range ctl.takeCalls() {
		if strings.HasSuffix(c, " "+unit) || strings.Contains(c, " "+unit+" ") {
			out = append(out, c)
		}
	}
	return out
}

// TestEgressChangeNudgesRunningServices pins the ruling on run
// 20261025T173953-8a3366: after every change to a host slice's allow,
// each service running in the slice gets the unit-level write, so systemd
// recompiles its filter; a revoke whose nudge fails is closed by restart;
// a grant whose nudge fails reports failing and is retried; under claims
// every revoke restarts.
func TestEgressChangeNudgesRunningServices(t *testing.T) {
	slice := SliceName(egressHost)
	grant := EgressPolicy{Allow: []string{"10.0.5.20"}}
	nudged := func(run string) []string { return nudgeCalls(run) }
	t.Run("a grant nudges each running service, nothing restarts", func(t *testing.T) {
		ctl, e, run := nudgeBox(t, "", "10.0.5.53/32", grant, nil)
		rep := mustAssert(t, e, egressHost)
		wantCalls(t, unitCalls(ctl, run), nudged(run)...)
		if rep.State != "" || rep.Detail != "" || e.dueOf(slice) != dueNone {
			t.Fatalf("report = %+v, due %v", rep, e.dueOf(slice))
		}
	})
	t.Run("a grant with no parent allow nudges too", func(t *testing.T) {
		ctl, e, run := nudgeBox(t, "", "", grant, nil)
		mustAssert(t, e, egressHost)
		wantCalls(t, unitCalls(ctl, run), nudged(run)...)
	})
	t.Run("a narrowing nudges, nothing restarts", func(t *testing.T) {
		ctl, e, run := nudgeBox(t, "10.0.5.20/32 10.0.5.21/32", "", EgressPolicy{Allow: []string{"10.0.5.21"}}, nil)
		rep := mustAssert(t, e, egressHost)
		wantCalls(t, unitCalls(ctl, run), nudged(run)...)
		if rep.Detail != "" {
			t.Fatalf("report = %+v", rep)
		}
	})
	t.Run("a revoke to empty with a parent allow nudges, nothing restarts", func(t *testing.T) {
		ctl, e, run := nudgeBox(t, "10.0.5.20/32", "10.0.5.53/32", EgressPolicy{}, nil)
		rep := mustAssert(t, e, egressHost)
		wantCalls(t, unitCalls(ctl, run), nudged(run)...)
		if rep.Detail != "" {
			t.Fatalf("report = %+v", rep)
		}
	})
	t.Run("a revoke to empty with no parent allow restarts, no nudge (the backstop)", func(t *testing.T) {
		ctl, e, run := nudgeBox(t, "10.0.5.20/32", "", EgressPolicy{}, nil)
		rep := mustAssert(t, e, egressHost)
		calls := unitCalls(ctl, run)
		if !slices.Contains(calls, "try-restart "+run) || slices.Contains(calls, nudgeCalls(run)[1]) {
			t.Fatalf("calls = %q, want a restart and no nudge", calls)
		}
		if rep.Detail != egressRestarted {
			t.Fatalf("report = %+v", rep)
		}
	})
	t.Run("under claims a revoke restarts, with a parent allow, no nudge", func(t *testing.T) {
		ctl, e, run := nudgeBox(t, "10.0.5.20/32", "10.0.5.53/32", EgressPolicy{Closed: EgressUnderClaims, Detail: "host claims are on, so this box did not apply the allow"}, nil)
		rep := mustAssert(t, e, egressHost)
		calls := unitCalls(ctl, run)
		if !slices.Contains(calls, "try-restart "+run) || slices.Contains(calls, nudgeCalls(run)[1]) {
			t.Fatalf("calls = %q, want a restart and no nudge", calls)
		}
		if rep.State != EgressUnderClaims || rep.Detail != "host claims are on, so this box did not apply the allow; "+egressRestarted {
			t.Fatalf("report = %+v", rep)
		}
	})
	t.Run("a revoke whose nudge fails is closed by restart", func(t *testing.T) {
		for _, tc := range []struct{ name, held, parent, want string }{
			{"narrowed", "10.0.5.20/32 10.0.5.21/32", "", "10.0.5.21"},
			{"to empty, parent allow", "10.0.5.20/32", "10.0.5.53/32", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				p := EgressPolicy{}
				if tc.want != "" {
					p.Allow = []string{tc.want}
				}
				run := UnitName(RoleRun, egressHost)
				ctl, e, _ := nudgeBox(t, tc.held, tc.parent, p, map[string]bool{run: true})
				rep := mustAssert(t, e, egressHost)
				calls := unitCalls(ctl, run)
				if !slices.Contains(calls, nudgeCalls(run)[1]) || !slices.Contains(calls, "try-restart "+run) {
					t.Fatalf("calls = %q, want the failed nudge, then a restart", calls)
				}
				if rep.State != "" || rep.Detail != egressRestarted || e.dueOf(SliceName(egressHost)) != dueNone {
					t.Fatalf("report = %+v, due %v", rep, e.dueOf(SliceName(egressHost)))
				}
			})
		}
	})
	t.Run("a revoke whose nudge and restart both fail stays owed and is retried", func(t *testing.T) {
		run := UnitName(RoleRun, egressHost)
		ctl, e, _ := nudgeBox(t, "10.0.5.20/32", "10.0.5.53/32", EgressPolicy{}, map[string]bool{run: true})
		ctl.restartFail[run] = true
		if err := e.Assert(context.Background(), egressHost); err == nil {
			t.Fatal("Assert reported a revoke done with neither the nudge nor the restart taken")
		}
		if rep := e.Reports()[egressHost]; rep.State != EgressFailing || e.dueOf(slice) != dueRevoke {
			t.Fatalf("report = %+v, due %v: want failing and the revoke owed", rep, e.dueOf(slice))
		}
		ctl.takeCalls()
		ctl.restartFail[run] = false
		rep := mustAssert(t, e, egressHost) // the slice already reads back empty
		if calls := unitCalls(ctl, run); !slices.Contains(calls, "try-restart "+run) || rep.Detail != egressRestarted {
			t.Fatalf("retry: calls %q, report %+v", calls, rep)
		}
		mustAssert(t, e, egressHost)
		wantCalls(t, ctl.takeCalls(), showCall(egressHost))
	})
	t.Run("a grant whose nudge fails reports failing, restarts nothing, and is retried", func(t *testing.T) {
		run := UnitName(RoleRun, egressHost)
		fail := map[string]bool{run: true}
		ctl, e, _ := nudgeBox(t, "", "10.0.5.53/32", grant, fail)
		err := e.Assert(context.Background(), egressHost)
		if err == nil {
			t.Fatal("Assert reported a grant done that did not reach the running unit")
		}
		rep := e.Reports()[egressHost]
		if rep.State != EgressFailing || !strings.Contains(rep.Detail, "granted, but") || !slices.Equal(rep.Allowed, []string{"10.0.5.20"}) || e.dueOf(slice) != dueGrant {
			t.Fatalf("report = %+v, due %v: want failing, the slice's allow shown, the grant owed", rep, e.dueOf(slice))
		}
		if calls := unitCalls(ctl, run); slices.Contains(calls, "try-restart "+run) {
			t.Fatalf("a failed grant nudge restarted the unit: %q", calls)
		}
		delete(fail, run)
		rep = mustAssert(t, e, egressHost) // held == wanted: the nudge is retried
		wantCalls(t, unitCalls(ctl, run), nudged(run)...)
		if rep.State != "" || e.dueOf(slice) != dueNone {
			t.Fatalf("retry: report = %+v, due %v", rep, e.dueOf(slice))
		}
		mustAssert(t, e, egressHost)
		wantCalls(t, ctl.takeCalls(), showCall(egressHost))
	})
	t.Run("a unit holding an allow of its own is not nudged: the grant stays owed", func(t *testing.T) {
		ctl, e, run := nudgeBox(t, "", "", grant, nil)
		ctl.setHeld(run, "192.0.2.1/32")
		if err := e.Assert(context.Background(), egressHost); err == nil || !strings.Contains(err.Error(), "allow of its own") {
			t.Fatalf("Assert = %v, want the unit's own allow named", err)
		}
		if calls := unitCalls(ctl, run); slices.Contains(calls, nudgeCalls(run)[1]) {
			t.Fatalf("the unit's own allow was overwritten: %q", calls)
		}
		if e.dueOf(slice) != dueGrant {
			t.Fatalf("due %v, want the grant owed", e.dueOf(slice))
		}
	})
	t.Run("nothing runs in the slice: nothing to nudge, nothing owed", func(t *testing.T) {
		ctl := newEgressCtl()
		e := newEgressAsserter(ctl, staticSource(grant, nil))
		e.CgroupRoot = t.TempDir()
		mustAssert(t, e, egressHost)
		wantCalls(t, ctl.takeCalls(), showCall(egressHost), setCall(egressHost, "10.0.5.20/32"), showCall(egressHost))
		if e.dueOf(slice) != dueNone {
			t.Fatalf("due %v", e.dueOf(slice))
		}
	})
}

// Task 14 review finding 2: the sweep's reset of a slice it cannot name
// keeps the claims rule. Under claims (UnderClaims) it restarts the
// slice's running services though the parent holds an allow, and nudges
// nothing (a claim unit's start refuses drop-ins it did not write);
// pre-claim the same reset is applied by the nudge.
func TestEgressSweepUnnamedSliceKeepsTheClaimsRule(t *testing.T) {
	for _, tc := range []struct {
		name        string
		underClaims bool
	}{{"under claims: restart, no nudge", true}, {"pre-claim: nudge, no restart", false}} {
		t.Run(tc.name, func(t *testing.T) {
			slice := SliceName(longEgressHost) // a hashed id: no name for it here
			root := t.TempDir()
			cgroupSlice(t, root, slice, true)
			unit := UnitName(RoleRun, longEgressHost)
			cgroupService(t, root, slice, unit, true)
			ctl := newEgressCtl()
			ctl.setHeld(slice, "10.0.5.20/32")
			ctl.setHeld(InstancesSlice, "10.0.5.53/32") // the resolver allow
			ctl.active[unit] = "active"
			e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
			e.CgroupRoot = root
			e.UnderClaims = tc.underClaims
			e.Sweep(context.Background())
			if got := ctl.held[slice]; got != "" {
				t.Fatalf("the sweep did not reset the unnamed slice: %q", got)
			}
			calls := ctl.takeCalls()
			restarted := slices.Contains(calls, "try-restart "+unit)
			nudged := slices.Contains(calls, nudgeCalls(unit)[1])
			if restarted != tc.underClaims || nudged == tc.underClaims {
				t.Fatalf("restarted %v, nudged %v, under claims %v: calls %q", restarted, nudged, tc.underClaims, calls)
			}
		})
	}
}

// TestEgressStartRefusedWhileARevokeIsOwed (coordinator ruling on Task
// 15's concern 1): a revoke to empty whose restart failed leaves the slice
// owing it, though the slice reads back empty. A start whose read then
// fails is refused, as Assert refuses; a start on a slice the asserter
// knows nothing of goes ahead, reporting failing, and writes nothing.
func TestEgressStartRefusedWhileARevokeIsOwed(t *testing.T) {
	slice := SliceName(egressHost)
	failReads := func(e *EgressAsserter) {
		next := e.Systemctl
		e.Systemctl = func(ctx context.Context, args ...string) (string, error) {
			if len(args) == 5 && args[2] == "IPAddressAllow" && args[4] == slice {
				return "Failed to get properties", errors.New("exit status 1")
			}
			return next(ctx, args...)
		}
	}
	t.Run("a revoke owed", func(t *testing.T) {
		ctl, e, run := restartBox(t, egressHost)
		ctl.restartFail[run] = true
		if err := e.Assert(context.Background(), egressHost); err == nil {
			t.Fatal("the revoke reported done though its restart failed")
		}
		if ctl.held[slice] != "" || !e.isRestartDue(slice) {
			t.Fatalf("fixture: slice holds %q, restart due %v; want empty and due", ctl.held[slice], e.isRestartDue(slice))
		}
		failReads(e)
		ctl.takeCalls()
		if err := e.AssertStart(context.Background(), egressHost); err == nil {
			t.Fatal("AssertStart let a start go ahead while a revoke is owed and the slice cannot be read")
		}
		if sets := ctl.sets(); len(sets) != 0 {
			t.Fatalf("wrote %q", sets)
		}
	})
	// A control service that restarted knows nothing of the slice; the
	// slice's runtime drop-in, which outlives it, decides (Task 15 review
	// ruling on finding 1).
	for _, tc := range []struct {
		name     string
		dropin   string // "" is none
		writable bool   // the drop-in group-writable: not a file root can trust
		start    bool
		refusal  string
	}{
		{name: "a restarted service, an allow on disk", dropin: "[Slice]\nIPAddressAllow=\nIPAddressAllow=10.0.5.20/32\n",
			refusal: "refusing the start: its runtime allow drop-in sets an allow"},
		{name: "a restarted service, an untrusted drop-in", dropin: "[Slice]\nIPAddressAllow=\n", writable: true,
			refusal: "refusing the start: its runtime allow drop-in could not be read"},
		{name: "a restarted service, the reset on disk", dropin: "[Slice]\nIPAddressAllow=\n", start: true},
		{name: "a restarted service, no drop-in", start: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctl, e, _ := restartBox(t, egressHost) // the slice holds 10.0.5.20/32, unread
			dir := dropinBox(t, e, slice, tc.dropin)
			if tc.writable {
				if err := os.Chmod(filepath.Join(dir, slice+".d", allowDropinName), 0o664); err != nil {
					t.Fatal(err)
				}
			}
			failReads(e)
			err := e.AssertStart(context.Background(), egressHost)
			if tc.start && err != nil {
				t.Fatalf("AssertStart = %v; a slice with no allow known or on disk starts as on main", err)
			}
			if !tc.start && (err == nil || !strings.Contains(err.Error(), tc.refusal)) {
				t.Fatalf("AssertStart = %v; want the start refused: %s", err, tc.refusal)
			}
			if rep := e.Reports()[egressHost]; rep.State != EgressFailing {
				t.Fatalf("report = %+v, want failing", rep)
			}
			if err := e.Assert(context.Background(), egressHost); err == nil {
				t.Fatal("Assert (the sweep, POST /egress) no longer fails on a failed read")
			}
			if sets := ctl.sets(); len(sets) != 0 {
				t.Fatalf("wrote %q", sets)
			}
		})
	}
}

// dropinBox points e at a runtime control directory of the test's own,
// owned by the test's user, holding slice's IPAddressAllow drop-in with
// body ("" is no drop-in), and returns the directory.
func dropinBox(t *testing.T, e *EgressAsserter, slice, body string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir()) // the reader follows no symlink
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "system.control")
	if err := os.MkdirAll(filepath.Join(dir, slice+".d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if body != "" {
		if err := os.WriteFile(filepath.Join(dir, slice+".d", allowDropinName), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.readDropin = TrustedDropinReader{ControlDir: dir, Owner: uint32(os.Getuid())}.Read
	return dir
}

// TestSliceAllowOnDisk: the slice's runtime drop-in is read as a trusted
// root file and applied as systemd applies it; anything it cannot trust
// or understand is an error, which refuses the start.
func TestSliceAllowOnDisk(t *testing.T) {
	slice := SliceName(egressHost)
	const systemdAllow = "# This is a drop-in unit file extension, created via \"systemctl set-property\"\n# or an equivalent operation. Do not edit.\n[Slice]\nIPAddressAllow=\nIPAddressAllow=10.0.5.20/32\n"
	for _, tc := range []struct {
		name  string
		body  string
		setup func(t *testing.T, e *EgressAsserter, dir string)
		held  bool
		err   bool
	}{
		{name: "no drop-in", body: ""},
		{name: "no slice directory", setup: func(t *testing.T, _ *EgressAsserter, dir string) {
			if err := os.Remove(filepath.Join(dir, slice+".d")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "no control directory", setup: func(t *testing.T, e *EgressAsserter, dir string) {
			e.readDropin = TrustedDropinReader{ControlDir: filepath.Join(dir, "absent"), Owner: uint32(os.Getuid())}.Read
		}},
		{name: "an allow, as systemd writes it", body: systemdAllow, held: true},
		{name: "the empty reset", body: "[Slice]\nIPAddressAllow=\n"},
		{name: "an allow, then the reset", body: "[Slice]\nIPAddressAllow=10.0.5.20/32\nIPAddressAllow=\n"},
		{name: "another property", body: "[Slice]\nMemoryMax=1\n", err: true},
		{name: "another section", body: "[Service]\nIPAddressAllow=10.0.5.20/32\n", err: true},
		{name: "a symlinked drop-in", setup: func(t *testing.T, _ *EgressAsserter, dir string) {
			target := filepath.Join(dir, "elsewhere.conf")
			if err := os.WriteFile(target, []byte("[Slice]\nIPAddressAllow=\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, slice+".d", allowDropinName)); err != nil {
				t.Fatal(err)
			}
		}, err: true},
		{name: "a symlinked slice directory", setup: func(t *testing.T, _ *EgressAsserter, dir string) {
			other := filepath.Join(dir, "other.d")
			if err := os.Mkdir(other, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(other, allowDropinName), []byte("[Slice]\nIPAddressAllow=\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, slice+".d")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, filepath.Join(dir, slice+".d")); err != nil {
				t.Fatal(err)
			}
		}, err: true},
		{name: "a group-writable drop-in", body: "[Slice]\nIPAddressAllow=\n", setup: func(t *testing.T, _ *EgressAsserter, dir string) {
			if err := os.Chmod(filepath.Join(dir, slice+".d", allowDropinName), 0o664); err != nil {
				t.Fatal(err)
			}
		}, err: true},
		{name: "a world-writable slice directory", body: "[Slice]\nIPAddressAllow=\n", setup: func(t *testing.T, _ *EgressAsserter, dir string) {
			if err := os.Chmod(filepath.Join(dir, slice+".d"), 0o777); err != nil {
				t.Fatal(err)
			}
		}, err: true},
		{name: "a drop-in with two links", body: "[Slice]\nIPAddressAllow=\n", setup: func(t *testing.T, _ *EgressAsserter, dir string) {
			if err := os.Link(filepath.Join(dir, slice+".d", allowDropinName), filepath.Join(dir, "linked.conf")); err != nil {
				t.Fatal(err)
			}
		}, err: true},
		{name: "another owner", body: "[Slice]\nIPAddressAllow=\n", setup: func(t *testing.T, e *EgressAsserter, dir string) {
			e.readDropin = TrustedDropinReader{ControlDir: dir, Owner: uint32(os.Getuid()) + 1}.Read // root's files must be root's
		}, err: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEgressAsserter(newEgressCtl(), staticSource(EgressPolicy{}, nil))
			dir := dropinBox(t, e, slice, tc.body)
			if tc.setup != nil {
				tc.setup(t, e, dir)
			}
			held, err := e.sliceAllowOnDisk(slice)
			if held != tc.held || (err != nil) != tc.err {
				t.Fatalf("sliceAllowOnDisk = %v, %v; want %v, error %v", held, err, tc.held, tc.err)
			}
		})
	}
}
