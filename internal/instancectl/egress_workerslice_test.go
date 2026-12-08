//go:build linux

package instancectl

// Egress over every slice of a copy (process sizes, #1743, spec §6.4,
// §6.5 and anti-goal 3): Assert covers the copy's slice and each worker
// slice present, the sweep names a worker slice by its host and never
// resets it while the host is named, and every egress operation on any
// slice of a copy holds the copy's one lock. They read a fixture cgroup
// tree, as the sweep's own tests do.

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// allowOnly is a call that resets a slice's allow and writes nothing
// back: the revoke the sweep must never make on a named worker slice.
func allowOnly(slice string) string { return "set-property --runtime " + slice + " IPAddressAllow=" }

// allowSet is the write of one allow on a slice.
func allowSet(slice string, list ...string) string {
	return allowOnly(slice) + " IPAddressAllow=" + strings.Join(list, " ")
}

// failingSet wraps a fake systemctl so every set-property on slice fails
// and changes nothing.
func failingSet(ctl *egressCtl, slice string) func(context.Context, ...string) (string, error) {
	return func(ctx context.Context, args ...string) (string, error) {
		if len(args) >= 3 && args[0] == "set-property" && args[2] == slice {
			ctl.mu.Lock()
			ctl.calls = append(ctl.calls, strings.Join(args, " "))
			ctl.mu.Unlock()
			return "Failed to set unit properties", errors.New("exit status 1")
		}
		return ctl.run(ctx, args...)
	}
}

// countingSource answers every host with p and records who was asked.
type countingSource struct {
	mu    sync.Mutex
	asked []string
	p     EgressPolicy
}

func (s *countingSource) read(_ context.Context, host string) (EgressPolicy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, host)
	return s.p, nil
}

func (s *countingSource) hosts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

func (f *egressCtl) heldBy(slice string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held[slice]
}

func TestAssertCoversEveryHostSlice(t *testing.T) {
	root := t.TempDir()
	copySlice, worker := SliceName(egressHost), WorkerSliceName(egressHost, "sidekiq")
	run, unit := UnitName(RoleRun, egressHost), WorkerUnitName(egressHost, "sidekiq")
	cgroupSlice(t, root, copySlice, true)
	cgroupService(t, root, copySlice, run, true)
	cgroupSlice(t, root, worker, true)
	cgroupService(t, root, worker, unit, true)
	// Another copy's worker slice is not this host's.
	other := WorkerSliceName("shop-b.example.com", "sidekiq")
	cgroupSlice(t, root, other, true)

	ctl := newEgressCtl()
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
	e.CgroupRoot = root
	rep := mustAssert(t, e, egressHost)

	for _, s := range []string{copySlice, worker} {
		if got := ctl.heldBy(s); got != "10.0.5.20/32" {
			t.Errorf("%s holds %q after Assert, want 10.0.5.20/32", s, got)
		}
	}
	if got := ctl.heldBy(other); got != "" {
		t.Errorf("another copy's worker slice holds %q", got)
	}
	want := append([]string{allowShow(copySlice), allowSet(copySlice, "10.0.5.20/32"), allowShow(copySlice)}, nudgeCalls(run)...)
	want = append(want, allowShow(worker), allowSet(worker, "10.0.5.20/32"), allowShow(worker))
	want = append(want, nudgeCalls(unit)...)
	wantCalls(t, ctl.takeCalls(), want...)
	// One report, the host's, for every slice.
	if !reflect.DeepEqual(rep, EgressReport{Allowed: []string{"10.0.5.20"}}) {
		t.Errorf("report = %+v, want the one allow and no state", rep)
	}
	if reps := e.Reports(); len(reps) != 1 {
		t.Errorf("reports = %+v, want the host's alone", reps)
	}

	// AssertStart covers them too: a revoke reaches the worker slice.
	e.Source = staticSource(EgressPolicy{}, nil)
	ctl.setHeld(InstancesSlice, "10.0.0.2/32") // a parent allow: the revoke is live
	if err := e.AssertStart(context.Background(), egressHost); err != nil {
		t.Fatalf("AssertStart: %v", err)
	}
	for _, s := range []string{copySlice, worker} {
		if got := ctl.heldBy(s); got != "" {
			t.Errorf("%s holds %q after the revoke, want nothing", s, got)
		}
	}
}

// With no cgroup root nothing can be listed: the copy's slice alone.
func TestAssertWithNoCgroupRootIsTheCopysSliceAlone(t *testing.T) {
	ctl := newEgressCtl()
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
	e.CgroupRoot = ""
	mustAssert(t, e, egressHost)
	wantCalls(t, ctl.takeCalls(), showCall(egressHost))
}

// Review Focus 2: one slice's failure never stops the others being
// asserted, and the host's one report says failing and names the slice.
func TestAssertContinuesPastOneFailingSlice(t *testing.T) {
	copySlice := SliceName(egressHost)
	sidekiq, mail := WorkerSliceName(egressHost, "sidekiq"), WorkerSliceName(egressHost, "mail-jobs")
	for name, failing := range map[string]string{"sidekiq": sidekiq, "mail-jobs": mail, "the copy's": copySlice} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for _, s := range []string{copySlice, sidekiq, mail} {
				cgroupSlice(t, root, s, false)
			}
			ctl := newEgressCtl()
			e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
			e.CgroupRoot = root
			e.Systemctl = failingSet(ctl, failing)

			err := e.Assert(context.Background(), egressHost)
			if err == nil || !strings.Contains(err.Error(), failing+":") {
				t.Fatalf("Assert = %v, want an error naming %s", err, failing)
			}
			for _, s := range []string{copySlice, sidekiq, mail} {
				want := "10.0.5.20/32"
				// A worker slice is granted nothing its web's slice was
				// not confirmed to hold (the test below).
				if s == failing || failing == copySlice {
					want = ""
				}
				if got := ctl.heldBy(s); got != want {
					t.Errorf("%s holds %q, want %q", s, got, want)
				}
			}
			rep := e.Reports()[egressHost]
			if rep.State != EgressFailing {
				t.Errorf("report state = %q, want %s", rep.State, EgressFailing)
			}
			if failing != copySlice && !strings.Contains(rep.Detail, failing+": set-property") {
				t.Errorf("report detail = %q, want it to name %s", rep.Detail, failing)
			}
			var allowed []string
			if failing != copySlice {
				allowed = []string{"10.0.5.20"}
			}
			if !reflect.DeepEqual(rep.Allowed, allowed) {
				t.Errorf("report allowed = %q, want what the other slices hold, %q", rep.Allowed, allowed)
			}
		})
	}
}

// Review A rounds 2 and 3 (Paul's rulings), on the sweep's path: a worker
// slice holds only what the copy's own slice is read back holding. When
// the copy's slice fails, each worker slice still loses what the policy
// no longer allows, and keeps only what web's slice is known to hold:
// nothing at all when that slice cannot be read, or when web's running
// units were not shown to take its change.
func TestAssertGrantsAWorkerSliceNothingNewWhenTheCopysSliceFails(t *testing.T) {
	copySlice, worker, unit := SliceName(egressHost), WorkerSliceName(egressHost, "sidekiq"), WorkerUnitName(egressHost, "sidekiq")
	const before = "10.0.5.19/32 10.0.5.20/32"
	box := func(t *testing.T) (*egressCtl, *EgressAsserter) {
		root := t.TempDir()
		cgroupSlice(t, root, copySlice, true)
		cgroupService(t, root, copySlice, UnitName(RoleRun, egressHost), true)
		cgroupSlice(t, root, worker, true)
		cgroupService(t, root, worker, unit, true)
		ctl := newEgressCtl()
		ctl.setHeld(copySlice, before)
		ctl.setHeld(worker, before)
		ctl.setHeld(InstancesSlice, "10.0.0.2/32") // a parent allow: revokes are live
		e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20", "10.0.5.21"}}, nil))
		e.CgroupRoot = root
		return ctl, e
	}
	for name, c := range map[string]struct {
		keeps     string // what the worker slice is left holding
		breakCopy func(*egressCtl, *EgressAsserter)
	}{
		// Web's slice kept .19 and .20: the worker keeps .20.
		"its write fails": {"10.0.5.20/32", func(ctl *egressCtl, e *EgressAsserter) { e.Systemctl = failingSet(ctl, copySlice) }},
		// Web's slice lists the new allow, its running unit took nothing.
		"its running unit cannot be told": {"", func(ctl *egressCtl, e *EgressAsserter) {
			e.Systemctl = failingSet(ctl, UnitName(RoleRun, egressHost))
			ctl.restartFail[UnitName(RoleRun, egressHost)] = true
			ctl.active[UnitName(RoleRun, egressHost)] = "active"
		}},
		"its read fails": {"", func(ctl *egressCtl, e *EgressAsserter) {
			e.Systemctl = func(ctx context.Context, args ...string) (string, error) {
				if len(args) == 5 && args[0] == "show" && args[4] == copySlice {
					return "Failed to get properties", errors.New("exit status 1")
				}
				return ctl.run(ctx, args...)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			ctl, e := box(t)
			c.breakCopy(ctl, e)
			for _, assert := range []func() error{
				func() error { return e.Assert(context.Background(), egressHost) }, // the sweep's
				func() error { return e.AssertStart(context.Background(), egressHost) },
			} {
				if err := assert(); err == nil || !strings.Contains(err.Error(), copySlice+":") {
					t.Fatalf("assert = %v, want the copy's slice's error", err)
				}
				if got := ctl.heldBy(worker); got != c.keeps {
					t.Fatalf("the worker slice holds %q, want %q (10.0.5.19 revoked, 10.0.5.21 not granted)", got, c.keeps)
				}
			}
			calls := ctl.takeCalls()
			write := allowOnly(worker)
			if c.keeps != "" {
				write = allowSet(worker, c.keeps)
			}
			if !slices.Contains(calls, write) || !slices.Contains(calls, allowOnly(unit)) {
				t.Errorf("the revoke was not written and applied to the running worker: %q", calls)
			}
			for _, c := range calls {
				if strings.Contains(c, worker) && strings.Contains(c, "10.0.5.21") {
					t.Errorf("the new address was written to the worker slice: %s", c)
				}
			}
			// Once the copy's slice takes the change, the worker gets it.
			e.Systemctl = ctl.run
			delete(ctl.restartFail, UnitName(RoleRun, egressHost))
			mustAssert(t, e, egressHost)
			for _, s := range []string{copySlice, worker} {
				if got := ctl.heldBy(s); got != "10.0.5.20/32 10.0.5.21/32" {
					t.Errorf("%s holds %q once the copy's slice is repaired", s, got)
				}
			}
		})
	}
}

// serviceCtl is egressCtl with what each running service runs under: a
// service's filter is compiled from its slice's allow when systemd is
// made to recompile it, by the nudge (a write on the unit's own allow) or
// a restart, and not when the slice is written (the kernel findings at
// the top of egress.go). fail answers an error for a call, which then
// changes nothing.
type serviceCtl struct {
	*egressCtl
	sliceOf   map[string]string // unit -> its slice
	effective map[string]string // unit -> the allow its filter was compiled from
	fail      func(args []string) bool
}

func (c *serviceCtl) run(ctx context.Context, args ...string) (string, error) {
	if c.fail != nil && c.fail(args) {
		c.mu.Lock()
		c.calls = append(c.calls, strings.Join(args, " "))
		c.mu.Unlock()
		return "Failed", errors.New("exit status 1")
	}
	out, err := c.egressCtl.run(ctx, args...)
	if err != nil {
		return out, err
	}
	var unit string
	switch {
	case len(args) == 4 && args[0] == "set-property" && args[3] == "IPAddressAllow=":
		unit = args[2]
	case len(args) == 2 && args[0] == "try-restart":
		unit = args[1]
	}
	if slice, ok := c.sliceOf[unit]; ok {
		c.effective[unit] = c.heldBy(slice)
	}
	return out, err
}

// Review A round 3 (Paul's ruling "#1743 round 4"): Astra's three passes.
// A grant reaches a sibling's slice but not its running service; then a
// revoke's write on that slice fails after the revoke was recorded as
// owed; then the address is granted again while web's slice cannot take
// it. The sibling's slice lists the address all along, so judging it by
// its own listing would retry the owed revoke with a nudge and compile
// the address into the running service, which web lacks. Bounded by
// web's slice as read back, the sibling loses it instead. After every
// pass the sibling's SERVICE never runs under an address web's slice does
// not hold.
func TestAnOwedRevokeNeverDeliversAGrantWebLacks(t *testing.T) {
	copySlice, web := SliceName(egressHost), UnitName(RoleRun, egressHost)
	sibling, siblingUnit := WorkerSliceName(egressHost, "mail-jobs"), WorkerUnitName(egressHost, "mail-jobs")
	const with21 = "10.0.5.20/32 10.0.5.21/32"
	for name, third := range map[string]func(*EgressAsserter) error{
		"the sweep": func(e *EgressAsserter) error {
			e.Sweep(context.Background())
			return errors.New(e.Reports()[egressHost].Detail)
		},
		"a copy's start": func(e *EgressAsserter) error { return e.AssertStart(context.Background(), egressHost) },
		"a capped start": func(e *EgressAsserter) error {
			defer e.LockCopy(egressHost)()
			return e.AssertWorkerStart(context.Background(), egressHost, "sidekiq")
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			cgroupSlice(t, root, copySlice, true)
			cgroupService(t, root, copySlice, web, true)
			cgroupSlice(t, root, sibling, true)
			cgroupService(t, root, sibling, siblingUnit, true)
			ctl := &serviceCtl{egressCtl: newEgressCtl(), sliceOf: map[string]string{web: copySlice, siblingUnit: sibling}, effective: map[string]string{}}
			ctl.setHeld(InstancesSlice, "10.0.0.2/32") // a parent allow: revokes are live
			var mu sync.Mutex
			allow := []string{"10.0.5.20"}
			e := newEgressAsserter(ctl.egressCtl, func(context.Context, string) (EgressPolicy, error) {
				mu.Lock()
				defer mu.Unlock()
				return EgressPolicy{Allow: slices.Clone(allow)}, nil
			})
			e.Systemctl, e.CgroupRoot = ctl.run, root
			policy := func(a ...string) {
				mu.Lock()
				allow = a
				mu.Unlock()
			}
			check := func(pass, webSlice, webRuns, sibSlice, sibRuns string) {
				t.Helper()
				for _, c := range []struct{ what, got, want string }{
					{"web's slice", ctl.heldBy(copySlice), webSlice},
					{"web's service", ctl.effective[web], webRuns},
					{"the sibling's slice", ctl.heldBy(sibling), sibSlice},
					{"the sibling's service", ctl.effective[siblingUnit], sibRuns},
				} {
					if c.got != c.want {
						t.Fatalf("%s: %s holds %q, want %q", pass, c.what, c.got, c.want)
					}
				}
				// The invariant, on what runs: nothing in the sibling's
				// service that web's slice does not hold.
				for _, a := range strings.Fields(ctl.effective[siblingUnit]) {
					if !slices.Contains(strings.Fields(ctl.heldBy(copySlice)), a) {
						t.Fatalf("%s: the sibling's service runs under %s, which web's slice does not hold", pass, a)
					}
				}
			}
			mustAssert(t, e, egressHost)
			check("at rest", "10.0.5.20/32", "10.0.5.20/32", "10.0.5.20/32", "10.0.5.20/32")

			// Pass 1: .21 is granted; the nudge of the sibling's service fails.
			policy("10.0.5.20", "10.0.5.21")
			ctl.fail = func(args []string) bool { return args[0] == "set-property" && args[2] == siblingUnit }
			if err := e.Assert(context.Background(), egressHost); err == nil {
				t.Fatal("pass 1: Assert answered nil with a nudge that failed")
			}
			check("pass 1", with21, with21, with21, "10.0.5.20/32")
			if e.dueOf(sibling) != dueGrant {
				t.Fatalf("pass 1: the sibling's slice owes %v, want a grant", e.dueOf(sibling))
			}

			// Pass 2: .21 is revoked; the write on the sibling's slice fails.
			policy("10.0.5.20")
			ctl.fail = func(args []string) bool { return args[0] == "set-property" && args[2] == sibling }
			if err := e.Assert(context.Background(), egressHost); err == nil {
				t.Fatal("pass 2: Assert answered nil with a write that failed")
			}
			check("pass 2", "10.0.5.20/32", "10.0.5.20/32", with21, "10.0.5.20/32")
			if e.dueOf(sibling) != dueRevoke {
				t.Fatalf("pass 2: the sibling's slice owes %v, want a revoke", e.dueOf(sibling))
			}

			// Pass 3: .21 is granted again; web's slice cannot be written.
			policy("10.0.5.20", "10.0.5.21")
			ctl.fail = func(args []string) bool { return args[0] == "set-property" && args[2] == copySlice }
			if err := third(e); err == nil || err.Error() == "" {
				t.Fatal("pass 3: no error with web's slice unwritten")
			}
			check("pass 3", "10.0.5.20/32", "10.0.5.20/32", "10.0.5.20/32", "10.0.5.20/32")
			if strings.Contains(ctl.effective[siblingUnit], "10.0.5.21") {
				t.Fatal("pass 3: the sibling's service holds 10.0.5.21")
			}

			// Repaired: the grant flows to both, slices and services.
			ctl.fail = nil
			mustAssert(t, e, egressHost)
			check("repaired", with21, with21, with21, with21)
		})
	}
}

// Review A round 4 P2: a failed write clears its debt only when the slice
// reads exactly as before, by its parsed sets with no unknown token. Here
// the slice held a token that does not parse (the literal "nothing", which
// is also how an empty set is rendered), the reset answers an error but
// applied, and the slice reads empty after. The before was not known, so
// the revoke stays owed and the next assert applies it to what runs.
func TestAFailedWriteKeepsItsDebtWhenTheBeforeReadWasUnknown(t *testing.T) {
	root := t.TempDir()
	slice, run := SliceName(egressHost), UnitName(RoleRun, egressHost)
	cgroupSlice(t, root, slice, true)
	cgroupService(t, root, slice, run, true)
	ctl := newEgressCtl()
	ctl.setHeld(slice, "nothing")
	ctl.setHeld(InstancesSlice, "10.0.0.2/32") // a parent allow: revokes are live
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
	e.CgroupRoot = root
	e.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		if len(args) >= 3 && args[0] == "set-property" && args[2] == slice {
			ctl.setHeld(slice, "") // it applied, and answered an error
			return "Failed to set unit properties", errors.New("exit status 1")
		}
		return ctl.run(ctx, args...)
	}
	if err := e.Assert(context.Background(), egressHost); err == nil {
		t.Fatal("Assert answered nil with a write that failed")
	}
	if e.dueOf(slice) != dueRevoke {
		t.Fatalf("the slice owes %v after a failed reset of an unknown allow, want a revoke", e.dueOf(slice))
	}
	// The next assert finds the slice as wanted and applies the revoke.
	e.Systemctl = ctl.run
	ctl.takeCalls()
	mustAssert(t, e, egressHost)
	if calls := ctl.takeCalls(); !slices.Contains(calls, allowOnly(run)) {
		t.Errorf("the owed revoke was not applied to the running service: %q", calls)
	}
	if e.dueOf(slice) != dueNone {
		t.Error("the revoke is still owed after it was applied")
	}
}

// A worker slice that cannot be read while the copy's slice fails still
// has its bound written, owed as a revoke (branch review R1, Astra P1;
// Paul's ruling: revocations always proceed on every slice). The copy's
// slice read back holding nothing of the policy, so the bound is empty:
// nothing is opened, and whatever the worker slice held is revoked.
func TestAssertRevokesAnUnreadableWorkerSliceWhenTheCopysSliceFails(t *testing.T) {
	root := t.TempDir()
	copySlice, worker := SliceName(egressHost), WorkerSliceName(egressHost, "sidekiq")
	cgroupSlice(t, root, copySlice, false)
	cgroupSlice(t, root, worker, false)
	ctl := newEgressCtl()
	ctl.setHeld(worker, "10.0.5.19/32")
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
	e.CgroupRoot = root
	failCopy := failingSet(ctl, copySlice)
	e.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		if len(args) == 5 && args[0] == "show" && args[4] == worker {
			return "Failed to get properties", errors.New("exit status 1")
		}
		return failCopy(ctx, args...)
	}
	if err := e.Assert(context.Background(), egressHost); err == nil {
		t.Fatal("Assert answered nil")
	}
	var wrote []string
	for _, c := range ctl.takeCalls() {
		if strings.HasPrefix(c, "set-property --runtime "+worker) {
			wrote = append(wrote, c)
		}
	}
	if !slices.Equal(wrote, []string{allowOnly(worker)}) {
		t.Errorf("the worker slice's writes = %q; want its empty bound, once", wrote)
	}
	if got := ctl.heldBy(worker); got != "" {
		t.Errorf("the worker slice holds %q; want nothing", got)
	}
	if e.dueOf(worker) != dueRevoke {
		t.Errorf("the worker slice owes %v; want a revoke", e.dueOf(worker))
	}
}

// Branch review R1, Astra P1 (Paul's ruling: revocations always proceed
// on every slice, whatever fails): a running sibling worker slice whose
// allow cannot be read is written its bound all the same, owed as a
// revoke, by the sweep, a copy's start and a capped start alike. Web's
// slice reads back, so the bound is what the policy still allows. Nothing
// it cannot read back is reported as asserted: a capped start is refused
// while the sibling cannot be read back after the write.
func TestARevokeReachesAnUnreadableRunningSibling(t *testing.T) {
	copySlice, web := SliceName(egressHost), UnitName(RoleRun, egressHost)
	sibling, siblingUnit := WorkerSliceName(egressHost, "mail-jobs"), WorkerUnitName(egressHost, "mail-jobs")
	const before = "10.0.5.20/32 10.0.5.21/32"
	modes := []struct {
		name   string
		assert func(*EgressAsserter) error
	}{
		{"the sweep", func(e *EgressAsserter) error { return e.Assert(context.Background(), egressHost) }},
		{"a copy's start", func(e *EgressAsserter) error { return e.AssertStart(context.Background(), egressHost) }},
		{"a capped start", func(e *EgressAsserter) error {
			defer e.LockCopy(egressHost)()
			return e.AssertWorkerStart(context.Background(), egressHost, "sidekiq")
		}},
	}
	policies := []struct {
		name  string
		allow []string
		bound string
	}{
		{"to nothing", nil, ""},
		{"to one address", []string{"10.0.5.20"}, "10.0.5.20/32"},
	}
	// box is the copy with web and the sibling running, both holding
	// before; the sibling's allow cannot be read the first unreadable
	// times it is asked (every time, for -1).
	box := func(t *testing.T, allow []string, unreadable int) (*egressCtl, *EgressAsserter) {
		root := t.TempDir()
		cgroupSlice(t, root, copySlice, true)
		cgroupService(t, root, copySlice, web, true)
		cgroupSlice(t, root, sibling, true)
		cgroupService(t, root, sibling, siblingUnit, true)
		ctl := newEgressCtl()
		ctl.setHeld(copySlice, before)
		ctl.setHeld(sibling, before)
		ctl.setHeld(InstancesSlice, "10.0.0.2/32") // a parent allow: revokes are live
		e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: allow}, nil))
		e.CgroupRoot = root
		var mu sync.Mutex
		e.Systemctl = func(ctx context.Context, args ...string) (string, error) {
			if len(args) == 5 && args[0] == "show" && args[2] == "IPAddressAllow" && args[4] == sibling {
				mu.Lock()
				fail := unreadable != 0
				if unreadable > 0 {
					unreadable--
				}
				mu.Unlock()
				if fail {
					ctl.mu.Lock()
					ctl.calls = append(ctl.calls, strings.Join(args, " "))
					ctl.mu.Unlock()
					return "Failed to get properties", errors.New("exit status 1")
				}
			}
			return ctl.run(ctx, args...)
		}
		return ctl, e
	}
	revokeWrite := func(bound string) string {
		if bound == "" {
			return allowOnly(sibling)
		}
		return allowSet(sibling, bound)
	}
	for _, mode := range modes {
		for _, pol := range policies {
			t.Run(mode.name+", "+pol.name, func(t *testing.T) {
				ctl, e := box(t, pol.allow, -1)
				err := mode.assert(e)
				if err == nil || !strings.Contains(err.Error(), sibling+":") {
					t.Fatalf("assert = %v; want the sibling's error", err)
				}
				if got := ctl.heldBy(copySlice); got != pol.bound {
					t.Fatalf("web's slice holds %q; want %q", got, pol.bound)
				}
				if calls := ctl.takeCalls(); !slices.Contains(calls, revokeWrite(pol.bound)) {
					t.Fatalf("the revoke was not written to the sibling: %q", calls)
				}
				if got := ctl.heldBy(sibling); got != pol.bound {
					t.Errorf("the sibling's slice holds %q; want %q", got, pol.bound)
				}
				if e.dueOf(sibling) != dueRevoke {
					t.Errorf("the sibling owes %v; want a revoke, so the next assert applies it to what runs", e.dueOf(sibling))
				}
			})
		}
	}
	// The sibling reads back after the write: it holds its bound and the
	// revoke reached its running unit, so a capped start has what it
	// needs (every slice read back holding the list) and goes ahead.
	t.Run("a capped start, the sibling reads back after the write", func(t *testing.T) {
		ctl, e := box(t, []string{"10.0.5.20"}, 1)
		if err := modes[2].assert(e); err != nil {
			t.Fatalf("AssertWorkerStart = %v", err)
		}
		calls := ctl.takeCalls()
		if !slices.Contains(calls, allowSet(sibling, "10.0.5.20/32")) || !slices.Contains(calls, allowOnly(siblingUnit)) {
			t.Fatalf("the revoke was not written and applied to the sibling's unit: %q", calls)
		}
		if got := ctl.heldBy(sibling); got != "10.0.5.20/32" || e.dueOf(sibling) != dueNone {
			t.Fatalf("the sibling holds %q, owing %v; want 10.0.5.20/32 and nothing owed", got, e.dueOf(sibling))
		}
	})
}

// The report's Allowed is everything any slice of the copy holds: an
// address a worker slice failed to give up stays in it.
func TestAssertReportsWhatAWorkerSliceStillHolds(t *testing.T) {
	root := t.TempDir()
	copySlice, worker := SliceName(egressHost), WorkerSliceName(egressHost, "sidekiq")
	cgroupSlice(t, root, copySlice, false)
	cgroupSlice(t, root, worker, false)
	ctl := newEgressCtl()
	ctl.setHeld(copySlice, "10.0.5.20/32")
	ctl.setHeld(worker, "10.0.5.20/32 10.0.5.19/32")
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
	e.CgroupRoot = root
	e.Systemctl = failingSet(ctl, worker)
	if err := e.Assert(context.Background(), egressHost); err == nil {
		t.Fatal("Assert answered nil with a worker slice it could not write")
	}
	rep := e.Reports()[egressHost]
	if rep.State != EgressFailing || !reflect.DeepEqual(rep.Allowed, []string{"10.0.5.19", "10.0.5.20"}) {
		t.Fatalf("report = %+v, want failing and both addresses, sorted", rep)
	}
}

func TestAssertListingErrorFails(t *testing.T) {
	root := t.TempDir()
	// The parent is a file: listing it is an error, not "no slices".
	if err := os.MkdirAll(filepath.Join(root, "carlos.slice"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "carlos.slice", "carlos-instances.slice"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := HostSlices(root, egressHost); err == nil {
		t.Fatal("fixture: HostSlices listed a file")
	}
	for name, assert := range map[string]func(*EgressAsserter) error{
		"Assert":      func(e *EgressAsserter) error { return e.Assert(context.Background(), egressHost) },
		"AssertStart": func(e *EgressAsserter) error { return e.AssertStart(context.Background(), egressHost) },
	} {
		t.Run(name, func(t *testing.T) {
			ctl := newEgressCtl()
			// Nothing wanted and nothing held: without the listing this
			// is the plain case, which answers nil.
			e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
			e.CgroupRoot = root
			err := assert(e)
			if err == nil || !strings.Contains(err.Error(), "could not list") {
				t.Fatalf("%s = %v, want the listing's error", name, err)
			}
			rep := e.Reports()[egressHost]
			if rep.State != EgressFailing || !strings.Contains(rep.Detail, "could not list") {
				t.Errorf("report = %+v, want failing on the listing", rep)
			}
			// The copy's slice is still asserted: a revoke is never held
			// back by an unreadable tree.
			wantCalls(t, ctl.takeCalls(), showCall(egressHost))
		})
	}
}

// Anti-goal 3: the sweep names a worker slice by its host, so it asserts
// the host's allow on it and never resets it or restarts its workers.
func TestSweepLeavesNamedWorkerSliceAlone(t *testing.T) {
	root := t.TempDir()
	worker, unit := WorkerSliceName(egressHost, "sidekiq"), WorkerUnitName(egressHost, "sidekiq")
	cgroupSlice(t, root, worker, true)
	cgroupService(t, root, worker, unit, true)
	ctl := newEgressCtl()
	ctl.setHeld(worker, "10.0.5.20/32")
	src := &countingSource{p: EgressPolicy{Allow: []string{"10.0.5.20"}}}
	e := newEgressAsserter(ctl, src.read)
	e.CgroupRoot = root
	e.Sweep(context.Background())

	calls := ctl.takeCalls()
	for _, c := range calls {
		if strings.HasSuffix(c, " IPAddressAllow=") && strings.Count(c, "IPAddressAllow=") == 1 {
			t.Errorf("the sweep reset an allow: %s", c)
		}
		if strings.Contains(c, "restart") {
			t.Errorf("the sweep restarted a unit: %s", c)
		}
	}
	if !slices.Contains(calls, allowShow(worker)) {
		t.Errorf("the worker slice was not read back: %q", calls)
	}
	if got := ctl.heldBy(worker); got != "10.0.5.20/32" {
		t.Errorf("the worker slice holds %q after the sweep", got)
	}
	if got := src.hosts(); !reflect.DeepEqual(got, []string{egressHost}) {
		t.Errorf("the source was asked for %q, want the host once", got)
	}

	// Both slices populated: still one Assert of the host per sweep.
	cgroupSlice(t, root, SliceName(egressHost), true)
	cgroupService(t, root, SliceName(egressHost), UnitName(RoleRun, egressHost), true)
	src.mu.Lock()
	src.asked = nil
	src.mu.Unlock()
	e.Sweep(context.Background())
	if got := src.hosts(); !reflect.DeepEqual(got, []string{egressHost}) {
		t.Errorf("with both slices populated the source was asked for %q, want the host once", got)
	}
}

// A worker slice whose host cannot be named is closed exactly as an
// unnamed copy's slice is: fail closed.
func TestSweepClosesUnnamedWorkerSlice(t *testing.T) {
	root := t.TempDir()
	worker, unit := WorkerSliceName(longEgressHost, "sidekiq"), WorkerUnitName(longEgressHost, "sidekiq")
	if !strings.HasPrefix(worker, "carlos-instances-_shop") {
		t.Fatalf("fixture: %s is not a hashed worker slice name", worker)
	}
	cgroupSlice(t, root, worker, true)
	cgroupService(t, root, worker, unit, true)
	ctl := newEgressCtl()
	ctl.setHeld(worker, "10.0.5.20/32")
	e := newEgressAsserter(ctl, func(context.Context, string) (EgressPolicy, error) {
		t.Error("the source was asked for a slice with no host")
		return EgressPolicy{Allow: []string{"10.0.5.20"}}, nil
	})
	e.CgroupRoot = root
	e.Sweep(context.Background())
	calls := ctl.takeCalls()
	for _, want := range []string{allowOnly(worker), "try-restart " + unit} {
		if !slices.Contains(calls, want) {
			t.Errorf("calls %q lack %q", calls, want)
		}
	}
	if got := ctl.heldBy(worker); got != "" {
		t.Errorf("the unnamed worker slice still holds %q", got)
	}
}

// Review Focus 4: the same hashed slice, its host known, is asserted and
// not closed.
func TestSweepNamesHashedWorkerSliceThroughNames(t *testing.T) {
	root := t.TempDir()
	worker, unit := WorkerSliceName(longEgressHost, "sidekiq"), WorkerUnitName(longEgressHost, "sidekiq")
	cgroupSlice(t, root, worker, true)
	cgroupService(t, root, worker, unit, true)
	ctl := newEgressCtl()
	ctl.setHeld(worker, "10.0.5.20/32")
	src := &countingSource{p: EgressPolicy{Allow: []string{"10.0.5.20"}}}
	e := newEgressAsserter(ctl, src.read)
	e.CgroupRoot = root
	e.Hosts = func() ([]string, error) { return []string{longEgressHost}, nil }
	e.seedNames()
	if host, ok := e.hostOf(worker); !ok || host != longEgressHost {
		t.Fatalf("hostOf(%s) = %q, %v; want %s", worker, host, ok, longEgressHost)
	}
	e.Sweep(context.Background())
	calls := ctl.takeCalls()
	if slices.Contains(calls, allowOnly(worker)) || slices.Contains(calls, "try-restart "+unit) {
		t.Errorf("the sweep closed a named worker slice: %q", calls)
	}
	if got := ctl.heldBy(worker); got != "10.0.5.20/32" {
		t.Errorf("the worker slice holds %q after the sweep", got)
	}
	if got := src.hosts(); !reflect.DeepEqual(got, []string{longEgressHost}) {
		t.Errorf("the source was asked for %q, want the host once", got)
	}
}

// Review A P1-2: a long host created after the names were seeded is first
// seen by root at its capped worker's start. That start must leave the
// host named for its hashed id, or the next sweep would take the worker's
// slice for an orphan's, reset its allow and restart the worker.
func TestSweepNamesAHashedHostFirstSeenAtItsWorkerStart(t *testing.T) {
	root := t.TempDir()
	worker, unit := WorkerSliceName(longEgressHost, "sidekiq"), WorkerUnitName(longEgressHost, "sidekiq")
	ctl := newEgressCtl()
	src := &countingSource{p: EgressPolicy{Allow: []string{"10.0.5.20"}}}
	e := newEgressAsserter(ctl, src.read)
	e.CgroupRoot = root
	if _, ok := e.hostOf(worker); ok {
		t.Fatal("fixture: the hashed worker slice is named before any assert")
	}
	unlock := e.LockCopy(longEgressHost)
	err := e.AssertWorkerStart(context.Background(), longEgressHost, "sidekiq")
	unlock()
	if err != nil {
		t.Fatalf("AssertWorkerStart: %v", err)
	}
	if got := ctl.heldBy(worker); got != "10.0.5.20/32" {
		t.Fatalf("the worker slice holds %q after its start's assert", got)
	}
	// The worker runs; the copy's own slice holds nothing running.
	cgroupSlice(t, root, worker, true)
	cgroupService(t, root, worker, unit, true)
	ctl.takeCalls()
	e.Sweep(context.Background())
	calls := ctl.takeCalls()
	if slices.Contains(calls, allowOnly(worker)) || slices.Contains(calls, "try-restart "+unit) {
		t.Errorf("the sweep closed a worker slice root had just accepted: %q", calls)
	}
	if got := ctl.heldBy(worker); got != "10.0.5.20/32" {
		t.Errorf("the worker slice holds %q after the sweep", got)
	}
	if got := src.hosts(); !reflect.DeepEqual(got, []string{longEgressHost, longEgressHost}) {
		t.Errorf("the source was asked for %q, want the host at the start and once in the sweep", got)
	}
}

// Review A P1-3: what a policy allows is derived once for one assert of
// a copy, so its slices never differ because the box's addresses read
// differently for each. The provider here answers once and then fails,
// which would close every entry on the second slice.
func TestAssertDerivesTheAllowOnceForEverySlice(t *testing.T) {
	copySlice, sidekiq := SliceName(egressHost), WorkerSliceName(egressHost, "sidekiq")
	for name, assert := range map[string]func(*EgressAsserter) error{
		"Assert": func(e *EgressAsserter) error { return e.Assert(context.Background(), egressHost) },
		"AssertWorkerStart": func(e *EgressAsserter) error {
			defer e.LockCopy(egressHost)()
			return e.AssertWorkerStart(context.Background(), egressHost, "mail-jobs")
		},
	} {
		for _, failFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, addresses fail first %v", name, failFirst), func(t *testing.T) {
				root := t.TempDir()
				cgroupSlice(t, root, copySlice, false)
				cgroupSlice(t, root, sidekiq, false)
				ctl := newEgressCtl()
				e := newEgressAsserter(ctl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
				e.CgroupRoot = root
				var mu sync.Mutex
				n := 0
				e.LocalAddrs = func() ([]netip.Prefix, error) {
					mu.Lock()
					defer mu.Unlock()
					n++
					if (n == 1) == failFirst {
						return nil, errors.New("netlink: interrupted")
					}
					return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, nil
				}
				if err := assert(e); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if n != 1 {
					t.Errorf("the box's addresses were read %d times, want once", n)
				}
				want := "10.0.5.20/32"
				if failFirst {
					want = "" // every entry closed, on every slice alike
				}
				all := []string{copySlice, sidekiq}
				if name == "AssertWorkerStart" {
					all = append(all, WorkerSliceName(egressHost, "mail-jobs"))
				}
				for _, s := range all {
					if got := ctl.heldBy(s); got != want {
						t.Errorf("%s holds %q, want %q", s, got, want)
					}
				}
			})
		}
	}
}

// hostOf never names a slice whose name it cannot rebuild from the host.
func TestHostOfWorkerSlice(t *testing.T) {
	e := newEgressAsserter(newEgressCtl(), staticSource(EgressPolicy{}, nil))
	if host, ok := e.hostOf(WorkerSliceName(egressHost, "mail-jobs")); !ok || host != egressHost {
		t.Errorf("an unhashed worker slice named %q, %v", host, ok)
	}
	if host, ok := e.hostOf(WorkerSliceName(longEgressHost, "mail-jobs")); ok {
		t.Errorf("a hashed worker slice with no name answered %q", host)
	}
	// Two hosts with one id: unnamed, as a copy's slice is.
	e.mu.Lock()
	e.names = map[string]string{egressHost: ""}
	e.mu.Unlock()
	if host, ok := e.hostOf(WorkerSliceName(egressHost, "mail-jobs")); ok {
		t.Errorf("a conflicted id answered %q", host)
	}
	for _, slice := range []string{
		"carlos-instances-" + Escape(egressHost+":9") + ".slice", // a generation's shape, not a worker
		"carlos-instances-" + Escape("not a host:sidekiq") + ".slice",
	} {
		if host, ok := e.hostOf(slice); ok {
			t.Errorf("hostOf(%s) = %q, want no host", slice, host)
		}
	}
}

// parkedLock checks, while an operation is parked holding host's copy
// lock, that the lock is held and a LockCopy waits; release lets the
// operation go, and the waiter must then get the lock.
func parkedLock(t *testing.T, e *EgressAsserter, host string, release chan struct{}) {
	t.Helper()
	if e.copyLockFree(host) {
		t.Error("the copy's lock is free while the operation is mid-flight")
	}
	acquired := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		unlock := e.LockCopy(host)
		close(acquired)
		unlock()
	}()
	select {
	case <-acquired:
		t.Error("LockCopy was granted while the operation is mid-flight")
	default:
	}
	close(release)
	<-acquired
	wg.Wait()
}

// Astra P2: dischargeIdle and closeUnnamed hold the copy's lock, not the
// worker slice's own, from their observation to their write.
func TestDischargeHoldsTheCopyLockAcrossObservationAndClear(t *testing.T) {
	t.Run("dischargeIdle", func(t *testing.T) {
		root, due := t.TempDir(), t.TempDir()
		worker := WorkerSliceName(egressHost, "sidekiq")
		cgroupSlice(t, root, worker, false)
		e := newEgressAsserter(newEgressCtl(), staticSource(EgressPolicy{}, nil))
		e.CgroupRoot, e.DueDir = root, due
		e.keepDueRevoke(worker)
		parked, release := make(chan struct{}), make(chan struct{})
		e.afterIdleObserved = func() { close(parked); <-release }
		done := make(chan struct{})
		go func() {
			defer close(done)
			e.dischargeIdle(worker)
		}()
		<-parked
		if e.dueOf(worker) != dueRevoke {
			t.Error("the due was cleared before the seam")
		}
		parkedLock(t, e, egressHost, release)
		<-done
		if e.dueOf(worker) != dueNone {
			t.Error("an idle worker slice's due was not cleared")
		}
		if _, ok := readDueFile(t, due, worker); ok {
			t.Error("an idle worker slice's due file was left")
		}
		if !e.copyLockFree(egressHost) {
			t.Error("the copy's lock is still held after dischargeIdle")
		}
	})
	t.Run("closeUnnamed", func(t *testing.T) {
		root := t.TempDir()
		worker := WorkerSliceName(longEgressHost, "sidekiq")
		cgroupSlice(t, root, worker, true)
		cgroupService(t, root, worker, WorkerUnitName(longEgressHost, "sidekiq"), true)
		ctl := newEgressCtl()
		ctl.setHeld(worker, "10.0.5.20/32")
		e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
		e.CgroupRoot = root
		parked, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		e.Systemctl = func(ctx context.Context, args ...string) (string, error) {
			if len(args) >= 3 && args[0] == "set-property" && args[2] == worker {
				once.Do(func() { close(parked); <-release })
			}
			return ctl.run(ctx, args...)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			e.closeUnnamed(context.Background(), worker)
		}()
		<-parked
		parkedLock(t, e, longEgressHost, release)
		<-done
		if got := ctl.heldBy(worker); got != "" {
			t.Errorf("the unnamed worker slice still holds %q", got)
		}
		if !e.copyLockFree(longEgressHost) {
			t.Error("the copy's lock is still held after closeUnnamed")
		}
	})
}

// A worker slice in which something runs keeps what it owes, in its own
// file: due files stay one per physical slice.
func TestDischargeIdleKeepsDebtOfARunningWorkerSlice(t *testing.T) {
	root, due := t.TempDir(), t.TempDir()
	worker := WorkerSliceName(egressHost, "sidekiq")
	cgroupSlice(t, root, worker, true)
	e := newEgressAsserter(newEgressCtl(), staticSource(EgressPolicy{}, nil))
	e.CgroupRoot, e.DueDir = root, due
	e.keepDueRevoke(worker)
	seen := false
	e.afterIdleObserved = func() { seen = true }
	e.dischargeIdle(worker)
	if seen {
		t.Error("a running slice reached the clear")
	}
	if e.dueOf(worker) != dueRevoke {
		t.Error("a running worker slice's revoke was discharged")
	}
	if text, ok := readDueFile(t, due, worker); !ok || text != "revoke" {
		t.Errorf("due file = %q, %v; want revoke", text, ok)
	}
	entries, err := os.ReadDir(due)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != worker {
		t.Errorf("due dir holds %v, want the worker slice's one file", entries)
	}
}

func TestForgetSlice(t *testing.T) {
	due := t.TempDir()
	worker, copySlice := WorkerSliceName(egressHost, "sidekiq"), SliceName(egressHost)
	ctl := newEgressCtl()
	ctl.setHeld(worker, "10.0.5.20/32")
	e := newEgressAsserter(ctl, staticSource(EgressPolicy{}, nil))
	e.DueDir = due
	e.keepDueRevoke(worker)
	e.keepDueRevoke(copySlice)
	if _, err := e.readBack(context.Background(), worker); err != nil {
		t.Fatal(err)
	}
	if !e.mayHold(worker) {
		t.Fatal("fixture: the worker slice is not known to hold an allow")
	}
	unlock := e.LockCopy(egressHost) // the caller holds the copy's lock
	e.ForgetSlice(worker)
	unlock()
	if e.mayHold(worker) || e.dueOf(worker) != dueNone {
		t.Error("the worker slice's held state or due outlived ForgetSlice")
	}
	if _, ok := readDueFile(t, due, worker); ok {
		t.Error("the worker slice's due file outlived ForgetSlice")
	}
	if e.dueOf(copySlice) != dueRevoke {
		t.Error("ForgetSlice dropped the copy's slice's due")
	}
	var none *EgressAsserter
	none.ForgetSlice(worker) // a no-op, not a panic
}

// One identity per copy (spec §6.5): every lockSlice call in the package
// keys the lock by CopySliceOf.
func TestEveryLockSliceCallIsTheCopys(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	call := regexp.MustCompile(`\blockSlice\(`)
	n := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if !call.MatchString(line) || strings.HasPrefix(strings.TrimSpace(line), "//") || strings.Contains(line, "func (e *EgressAsserter) lockSlice(") {
				continue
			}
			n++
			if !strings.Contains(line, "e.lockSlice(CopySliceOf(") {
				t.Errorf("%s:%d: %s: not e.lockSlice(CopySliceOf(...))", name, i+1, strings.TrimSpace(line))
			}
		}
	}
	if n < 3 {
		t.Errorf("found %d lockSlice calls, want LockCopy, dischargeIdle and closeUnnamed at least", n)
	}
}
