package activator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// fakeGenControl adds the generation verbs to fakeControl (unitproc_test.go).
type fakeGenControl struct{ *fakeControl }

func (f fakeGenControl) StartGen(_ context.Context, host string, n uint64, max int64) (string, error) {
	f.rec(fmt.Sprintf("startgen %s %d %d", host, n, max))
	if f.onStart != nil {
		f.onStart()
	}
	return f.inv, f.startErr
}
func (f fakeGenControl) StartGenExe(ctx context.Context, host string, n uint64, max int64, _ instancectl.StagedExe) (string, error) {
	return f.StartGen(ctx, host, n, max)
}
func (f fakeGenControl) StartSidecarExe(_ context.Context, host string, max int64, _ instancectl.StagedExe) (string, error) {
	f.rec(fmt.Sprintf("startsidecarexe %s %d", host, max))
	return f.inv, f.startErr
}
func (f fakeGenControl) StopGen(_ context.Context, host string, n uint64, kill bool) error {
	f.rec(fmt.Sprintf("stopgen %s %d kill=%v", host, n, kill))
	if f.stopHook != nil {
		f.stopHook(host, instancectl.RoleRun)
	}
	return f.stopGenErr
}
func (f fakeGenControl) ResetGen(_ context.Context, host string, n uint64) error {
	f.rec(fmt.Sprintf("resetgen %s %d", host, n))
	return nil
}
func (f fakeGenControl) Parent(_ context.Context, host string, max int64) error {
	f.rec(fmt.Sprintf("parent %s %d", host, max))
	return nil
}

func TestPlaceForIsSingleLevelWithContainmentOff(t *testing.T) {
	b := testExecBackend(t)
	for _, kind := range []spawnKind{spawnInstance, spawnSidecar, spawnSeed, spawnWorker} {
		child, own, err := b.placeFor(kind, 7)
		if child != "" || own || err != nil {
			t.Errorf("kind %d with containment off: %q %v %v", kind, child, own, err)
		}
	}
}

func TestPlaceForUnderContainment(t *testing.T) {
	b := testExecBackend(t)
	b.GenContainment = true
	for _, tc := range []struct {
		kind  spawnKind
		child string
		own   bool
	}{
		{spawnInstance, "g7", true},
		{spawnSidecar, "role-sidecar", false},
		{spawnSeed, "role-seed", false},
		{spawnWorker, "", false},
	} {
		child, own, err := b.placeFor(tc.kind, 7)
		if child != tc.child || own != tc.own || err != nil {
			t.Errorf("kind %d: %q %v %v, want %q %v", tc.kind, child, own, err, tc.child, tc.own)
		}
	}
	if _, _, err := b.placeFor(spawnInstance, 0); err == nil {
		t.Error("an instance spawn with generation 0 was placed")
	}
}

func delegatedBackend(t *testing.T, host string) (*ExecBackend, string) {
	t.Helper()
	root := t.TempDir()
	for _, f := range []string{"cgroup.procs", "cgroup.subtree_control"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := cgroup.SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, cgroup.ExecName(host))
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "cgroup.controllers"), []byte("cpu io memory pids\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := testExecBackend(t)
	b.Cgroups = m
	return b, parent
}

func TestSpawnInCgroupAtPutsAGenerationUnderItsParent(t *testing.T) {
	const host = "h.example.com"
	b, parent := delegatedBackend(t, host)
	b.GenContainment = true
	cmd, _, err := b.spawnInCgroupAt(registry.Route{Host: host}, "g7", true, func() *exec.Cmd { return exec.Command("/bin/true") })
	if err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	for file, want := range map[string]string{
		filepath.Join(parent, "g7", "memory.max"):       "536870912",
		filepath.Join(parent, "g7", "memory.oom.group"): "1",
		filepath.Join(parent, "memory.oom.group"):       "0",
	} {
		if got, err := os.ReadFile(file); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", file, got, err, want)
		}
	}
}

// Flag off: the spawn lands in the host cgroup itself, as today.
func TestSpawnInCgroupAtWithNoChildKeepsTheHostCgroup(t *testing.T) {
	const host = "h.example.com"
	b, parent := delegatedBackend(t, host)
	cmd, _, err := b.spawnInCgroupAt(registry.Route{Host: host}, "", false, func() *exec.Cmd { return exec.Command("/bin/true") })
	if err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if got, err := os.ReadFile(filepath.Join(parent, "memory.oom.group")); err != nil || string(got) != "1" {
		t.Errorf("host cgroup memory.oom.group = %q, %v; want 1", got, err)
	}
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		if e.IsDir() {
			t.Errorf("a flag-off spawn made child cgroup %s", e.Name())
		}
	}
}

func TestParentLimitRefusesWithContainmentOff(t *testing.T) {
	b, _ := delegatedBackend(t, "h.example.com")
	if err := b.ParentLimit(context.Background(), registry.Route{Host: "h.example.com"}, cgroup.TierDefault); !errors.Is(err, errNoGenContainment) {
		t.Fatalf("ParentLimit with containment off: %v", err)
	}
	if err := b.KillGen(context.Background(), registry.Route{Host: "h.example.com"}, 7); !errors.Is(err, errNoGenContainment) {
		t.Fatalf("KillGen with containment off: %v", err)
	}
}

func TestParentLimitFlatWritesTheParent(t *testing.T) {
	const host = "h.example.com"
	b, parent := delegatedBackend(t, host)
	b.GenContainment = true
	if err := b.ParentLimit(context.Background(), registry.Route{Host: host}, cgroup.OverlapLimit(cgroup.TierDefault, cgroup.TierDefault)); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(parent, "memory.max")); err != nil || string(got) != "1073741824" {
		t.Errorf("parent memory.max = %q, %v", got, err)
	}
}

// No cgroup manager (no delegation): there is no parent to raise, so a
// flat ParentLimit refuses rather than let a swap admit an overlap with
// nothing raised.
func TestParentLimitFlatRefusesWithoutACgroupManager(t *testing.T) {
	b := testExecBackend(t)
	b.GenContainment = true
	b.Cgroups = nil
	if err := b.ParentLimit(context.Background(), registry.Route{Host: "h.example.com"}, cgroup.OverlapLimit(cgroup.TierDefault, cgroup.TierDefault)); !errors.Is(err, cgroup.ErrNoDelegation) {
		t.Fatalf("ParentLimit with no cgroup manager: %v, want cgroup.ErrNoDelegation", err)
	}
}

// A fixture is not cgroup v2: KillGen must refuse rather than claim an
// empty child it never proved.
func TestKillGenFlatRefusesWithoutCgroupV2(t *testing.T) {
	const host = "h.example.com"
	b, parent := delegatedBackend(t, host)
	b.GenContainment = true
	if err := os.Mkdir(filepath.Join(parent, "g7"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := b.KillGen(context.Background(), registry.Route{Host: host}, 7); err == nil {
		t.Fatal("KillGen reported an unproven kill as done")
	}
}

func TestParentLimitAndKillGenNestedAskTheControlService(t *testing.T) {
	ctl := &fakeControl{}
	b, rt := nestedBackend(t, ctl, &fakeUnit{})
	b.GenContainment = true
	b.Control = fakeGenControl{ctl}
	if err := b.ParentLimit(context.Background(), rt, cgroup.OverlapLimit(cgroup.TierDefault, cgroup.TierDefault)); err != nil {
		t.Fatal(err)
	}
	if err := b.KillGen(context.Background(), rt, 7); err != nil {
		t.Fatal(err)
	}
	if want := "parent h.example.com 1073741824\nstopgen h.example.com 7 kill=true"; ctl.joined() != want {
		t.Errorf("calls =\n%s\nwant\n%s", ctl.joined(), want)
	}
	b.Control = ctl // a Control without the generation verbs
	if err := b.ParentLimit(context.Background(), rt, cgroup.TierDefault); !errors.Is(err, errNoGenControl) {
		t.Errorf("ParentLimit through a Control without generations: %v", err)
	}
}

// SplitBackend forwards KillGen to the exec half for an exec row. A
// unit-backed row, and an exec half that cannot kill a generation, refuse:
// a caller must never believe a kill it could not make.
func TestSplitBackendKillGen(t *testing.T) {
	ctl := &fakeControl{}
	b, rt := nestedBackend(t, ctl, &fakeUnit{})
	b.GenContainment = true
	b.Control = fakeGenControl{ctl}
	sb := &SplitBackend{Exec: b, Unit: &UnitBackend{}}
	if err := sb.KillGen(context.Background(), rt, 7); err != nil {
		t.Fatal(err)
	}
	if want := "stopgen h.example.com 7 kill=true"; ctl.joined() != want {
		t.Errorf("calls =\n%s\nwant\n%s", ctl.joined(), want)
	}
	unitRt := rt
	unitRt.Backing = registry.BackingUnit
	if err := sb.KillGen(context.Background(), unitRt, 7); !errors.Is(err, errNoGenContainment) {
		t.Errorf("KillGen of a unit-backed row: %v", err)
	}
	if want := "stopgen h.example.com 7 kill=true"; ctl.joined() != want {
		t.Errorf("a unit-backed KillGen reached the control service:\n%s", ctl.joined())
	}
	plain := &SplitBackend{Exec: &fakeBackend{}, Unit: &UnitBackend{}}
	if err := plain.KillGen(context.Background(), rt, 7); !errors.Is(err, errNoGenContainment) {
		t.Errorf("KillGen through an exec half without KillGen: %v", err)
	}
}

// A placed spawn that fails to start leaves no child cgroup behind.
func TestSpawnInCgroupAtRemovesTheChildOfAFailedSpawn(t *testing.T) {
	const host = "h.example.com"
	b, parent := delegatedBackend(t, host)
	b.GenContainment = true
	// A zero tier writes no limit files, so the fixture's child directory is
	// as empty as a real cgroup's after its control files vanish.
	b.Tier = func(registry.Route) cgroup.Limit { return cgroup.Limit{} }
	_, _, err := b.spawnInCgroupAt(registry.Route{Host: host}, "g7", true, func() *exec.Cmd {
		return exec.Command(filepath.Join(t.TempDir(), "no-such-binary"))
	})
	if err == nil {
		t.Fatal("a spawn of a missing binary succeeded")
	}
	if _, err := os.Stat(filepath.Join(parent, "g7")); !os.IsNotExist(err) {
		t.Errorf("the failed spawn's child cgroup is still there: %v", err)
	}
}

// A placed spawn never starts outside a strict host's group: a host that is
// strict, or one whose group a strict owner holds, is refused.
func TestSpawnInCgroupAtRefusesAStrictHost(t *testing.T) {
	const host = "h.example.com"
	b, parent := delegatedBackend(t, host)
	b.GenContainment = true
	b.Strict = func(string) bool { return true }
	build := func() *exec.Cmd { return exec.Command("/bin/true") }
	if _, _, err := b.spawnInCgroupAt(registry.Route{Host: host}, "g7", true, build); !errors.Is(err, ErrStrictRequired) {
		t.Fatalf("a strict host's placed spawn: %v", err)
	}
	b.Strict = func(string) bool { return false }
	b.gate(host).owner = &strictOwner{}
	if _, _, err := b.spawnInCgroupAt(registry.Route{Host: host}, "role-seed", false, build); !errors.Is(err, ErrStrictGroupInUse) {
		t.Fatalf("a placed spawn beside a strict owner: %v", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "g7")); !os.IsNotExist(err) {
		t.Errorf("a refused spawn made a child cgroup: %v", err)
	}
}

// Amadan #272: a host whose parent cgroup still holds a process directly
// (a legacy flat start) gets no generation, in any child shape. The refusal
// comes back before the exec, leaves no child, and reads as nothing of the
// build having run, so no swap or wake counts it as "may have run" or as a
// failure of the build.
func TestSpawnInCgroupAtRefusesAPopulatedLegacyParent(t *testing.T) {
	const host = "h.example.com"
	b, parent := delegatedBackend(t, host)
	b.GenContainment = true
	if err := os.WriteFile(filepath.Join(parent, "cgroup.procs"), []byte("4242\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ran := false
	build := func() *exec.Cmd { ran = true; return exec.Command("/bin/true") }
	for _, child := range []string{"g7", "role-seed", "role-sidecar"} {
		cmd, _, err := b.spawnInCgroupAt(registry.Route{Host: host}, child, child == "g7", build)
		if !errors.Is(err, cgroup.ErrLegacyParentPopulated) || cmd != nil {
			t.Fatalf("%s under a populated parent: %v, %v", child, cmd, err)
		}
		if startMayHaveRun(nil, err) {
			t.Errorf("%s: the refusal reads as a start that may have run", child)
		}
		if verdictOf(err) != gateNoOwnership {
			t.Errorf("%s: the refusal is not an abandonment", child)
		}
		if _, serr := os.Stat(filepath.Join(parent, child)); !os.IsNotExist(serr) {
			t.Errorf("%s: a refused spawn made a child cgroup: %v", child, serr)
		}
	}
	if ran {
		t.Error("the build was prepared for exec under a populated parent")
	}
}

// zdd-readiness Task 6: errStartedThenExited is found through every wrap
// spawnUnitFrom gives it (the uncertain mark, and beside errGenUnproven when
// the kill is unproven), and the text is the one it always was: a flag-off
// nested wake fails with it, and the member reads it.
func TestStartedThenExitedIsUncertainAndKeepsItsText(t *testing.T) {
	unit := exitedUnobserved{unit: "carlos-instance-gen@h.example.com:7.service"}
	proven := markStartUncertain(fmt.Errorf("%s: start unit: %w", "h.example.com", unit))
	unproven := markStartUncertain(fmt.Errorf("%s: start unit: %w; %w: %v", "h.example.com", unit, errGenUnproven, errors.New("stop timed out")))
	for _, err := range []error{proven, unproven} {
		if !errors.Is(err, errStartedThenExited) || !startMayHaveRun(nil, err) {
			t.Fatalf("%v: errStartedThenExited %v, may have run %v; want both", err, errors.Is(err, errStartedThenExited), startMayHaveRun(nil, err))
		}
	}
	if want := "h.example.com: start unit: carlos-instance-gen@h.example.com:7.service exited before it was observed"; proven.Error() != want {
		t.Fatalf("text %q, want %q", proven.Error(), want)
	}
	if !genStartUnproven(unproven) || genStartUnproven(proven) {
		t.Fatal("only the unproven kill carries errGenUnproven")
	}
	if errors.Is(markStartUncertain(errors.New("the unit failed to start")), errStartedThenExited) {
		t.Fatal("another uncertain start reads as a crash at the start")
	}
}
