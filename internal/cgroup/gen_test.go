package cgroup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// quietOOM points the oom_score_adj write at a temp dir, so a fake start
// that reports our own PID never re-scores the test process.
func quietOOM(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	orig := oomScoreAdjPath
	oomScoreAdjPath = func(pid int) string { return filepath.Join(dir, strconv.Itoa(pid)) }
	t.Cleanup(func() { oomScoreAdjPath = orig })
}

func writeFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFixture(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// genManager is a delegated fixture root whose host dir already lists the
// four controllers, as a real child of the delegated root would.
func genManager(t *testing.T, host string) (*Manager, string) {
	t.Helper()
	quietOOM(t)
	m, err := SetupAt(newDelegatedRoot(t), t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	parent := m.hostDir(host)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(parent, "cgroup.controllers"), "cpu io memory pids\n")
	return m, parent
}

func TestGenAndRoleChildNames(t *testing.T) {
	if GenChild(7) != "g7" || RoleChild("sidecar") != "role-sidecar" {
		t.Fatalf("GenChild(7) = %q, RoleChild(sidecar) = %q", GenChild(7), RoleChild("sidecar"))
	}
	for name, want := range map[string]bool{
		"g7": true, "g18446744073709551615": true, "role-seed": true, "role-sidecar": true,
		"g0": false, "g07": false, "g": false, "gx": false, "g-1": false,
		"role-": false, "role-a/b": false, "role-..": false, "child": false,
		"carlos-exec@h.example.com": false, "../g7": false,
	} {
		if got := isChildName(name); got != want {
			t.Errorf("isChildName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestOverlapAndValidParentLimits(t *testing.T) {
	if got := OverlapLimit(TierDefault, TierChildren); got.MemoryMax != 1536<<20 {
		t.Errorf("OverlapLimit(512M, 1G) = %d", got.MemoryMax)
	}
	for max, want := range map[int64]bool{
		512 << 20: true, 1 << 30: true, 1536 << 20: true, 2 << 30: true,
		0: false, 64 << 20: false, 3 << 30: false,
	} {
		if got := ValidParentLimit(Limit{MemoryMax: max}); got != want {
			t.Errorf("ValidParentLimit(%d) = %v, want %v", max, got, want)
		}
	}
}

func TestStartChildPutsTheTierOnTheGenerationAndTheParent(t *testing.T) {
	const host = "h.example.com"
	m, parent := genManager(t, host)
	fakeStart(t, func(*exec.Cmd) error { return nil })
	if _, err := m.StartChild(host, GenChild(1), TierDefault, TierDefault, buildTrue); err != nil {
		t.Fatal(err)
	}
	high := strconv.FormatInt(HighOf(TierDefault.MemoryMax), 10)
	child := filepath.Join(parent, "g1")
	for file, want := range map[string]string{
		filepath.Join(child, "memory.max"):              "536870912",
		filepath.Join(child, "memory.high"):             high,
		filepath.Join(child, "memory.swap.max"):         "536870912",
		filepath.Join(child, "memory.oom.group"):        "1",
		filepath.Join(parent, "memory.max"):             "536870912",
		filepath.Join(parent, "memory.high"):            high,
		filepath.Join(parent, "memory.swap.max"):        "536870912",
		filepath.Join(parent, "memory.oom.group"):       "0",
		filepath.Join(parent, "cgroup.subtree_control"): "+cpu +memory +io +pids",
	} {
		if got := readFixture(t, file); got != want {
			t.Errorf("%s = %q, want %q", file, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(parent, "cgroup.procs")); !os.IsNotExist(err) {
		t.Errorf("the parent must hold no process, but its cgroup.procs was written (%v)", err)
	}
}

func TestStartChildRoleChildCarriesNoLimitOfItsOwn(t *testing.T) {
	const host = "h.example.com"
	m, parent := genManager(t, host)
	fakeStart(t, func(*exec.Cmd) error { return nil })
	if _, err := m.StartChild(host, RoleChild("sidecar"), TierDefault, Limit{}, buildTrue); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(parent, "role-sidecar", "memory.max")); !os.IsNotExist(err) {
		t.Errorf("a role child got a limit of its own: %v", err)
	}
	if got := readFixture(t, filepath.Join(parent, "memory.max")); got != "536870912" {
		t.Errorf("parent memory.max = %q, want the tier", got)
	}
}

// A successor spawns while the incumbent lives: the swap has raised the
// parent on purpose, and the spawn must not lower it.
func TestStartChildLeavesALiveParentAlone(t *testing.T) {
	const host = "h.example.com"
	m, parent := genManager(t, host)
	fakeStart(t, func(*exec.Cmd) error { return nil })
	writeFixture(t, filepath.Join(parent, "cgroup.events"), "populated 1\nfrozen 0\n")
	writeFixture(t, filepath.Join(parent, "memory.max"), "1073741824")
	if _, err := m.StartChild(host, GenChild(2), TierDefault, TierDefault, buildTrue); err != nil {
		t.Fatal(err)
	}
	if got := readFixture(t, filepath.Join(parent, "memory.max")); got != "1073741824" {
		t.Errorf("a successor's spawn changed the raised parent to %q", got)
	}
}

// Review focus 1: an agent killed between the raise and the restore leaves
// the parent at two tiers. The next cold wake puts it back.
func TestStartChildResetsAStaleRaisedParentOnAColdWake(t *testing.T) {
	const host = "h.example.com"
	m, parent := genManager(t, host)
	fakeStart(t, func(*exec.Cmd) error { return nil })
	writeFixture(t, filepath.Join(parent, "cgroup.events"), "populated 0\nfrozen 0\n")
	writeFixture(t, filepath.Join(parent, "memory.max"), "1073741824")
	if _, err := m.StartChild(host, GenChild(3), TierDefault, TierDefault, buildTrue); err != nil {
		t.Fatal(err)
	}
	if got := readFixture(t, filepath.Join(parent, "memory.max")); got != "536870912" {
		t.Errorf("cold wake left the parent at %q, want the tier", got)
	}
}

func TestStartChildRefusesAForeignChildName(t *testing.T) {
	m, _ := genManager(t, "h.example.com")
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })
	if _, err := m.StartChild("h.example.com", "../carlos-exec@other.example.com", TierDefault, TierDefault, buildTrue); err == nil {
		t.Fatal("a child name outside the layout was accepted")
	}
	if len(*calls) != 0 {
		t.Fatalf("spawned %d times for a refused child name", len(*calls))
	}
}

func TestSetParentLimitWritesTheBackstopAndReportsFailure(t *testing.T) {
	const host = "h.example.com"
	m, parent := genManager(t, host)
	if err := m.SetParentLimit(host, OverlapLimit(TierDefault, TierDefault)); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{
		"memory.max":       "1073741824",
		"memory.high":      strconv.FormatInt(HighOf(1<<30), 10),
		"memory.swap.max":  "1073741824",
		"memory.oom.group": "0",
	} {
		if got := readFixture(t, filepath.Join(parent, file)); got != want {
			t.Errorf("%s = %q, want %q", file, got, want)
		}
	}
	// A raise that did not land must say so: the swap stops on it.
	if err := os.Remove(filepath.Join(parent, "memory.max")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(parent, "memory.max"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := m.SetParentLimit(host, TierDefault); err == nil {
		t.Fatal("a limit write that failed reported success")
	}
	var nilM *Manager
	if err := nilM.SetParentLimit(host, TierDefault); err != nil {
		t.Fatalf("nil manager: %v, want nil (no delegation, nothing to set)", err)
	}
}

// Review focus 2: rmdir refuses a cgroup with child cgroups, empty or not.
func TestSweepRemovesEmptyGenerationChildrenThenTheParent(t *testing.T) {
	root := newDelegatedRoot(t)
	stale := filepath.Join(root, ExecName("old.example.com"))
	for _, d := range []string{"g3", "role-seed"} {
		if err := os.MkdirAll(filepath.Join(stale, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	live := filepath.Join(root, ExecName("live.example.com"))
	if err := os.MkdirAll(filepath.Join(live, "g4"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A file stands in for a member: rmdir refuses the directory.
	writeFixture(t, filepath.Join(live, "g4", "cgroup.procs"), "123\n")
	if _, err := SetupAt(root, t.Logf); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale generation parent survived the sweep: %v", err)
	}
	if _, err := os.Stat(filepath.Join(live, "g4")); err != nil {
		t.Errorf("a populated generation child must be left alone: %v", err)
	}
}

func TestRemoveChildRemovesOnlyItsOwnNames(t *testing.T) {
	const host = "h.example.com"
	m, parent := genManager(t, host)
	for _, d := range []string{"g5", "keep"} {
		if err := os.Mkdir(filepath.Join(parent, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m.RemoveChild(host, "g5")
	m.RemoveChild(host, "keep")
	m.RemoveChild(host, "../"+ExecName("other.example.com"))
	if _, err := os.Stat(filepath.Join(parent, "g5")); !os.IsNotExist(err) {
		t.Errorf("empty g5 survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "keep")); err != nil {
		t.Errorf("a foreign child was removed: %v", err)
	}
	var nilM *Manager
	nilM.RemoveChild(host, "g5") // must not panic
}

// Flag off: Start keeps today's single-level layout.
func TestStartKeepsTheSingleLevelLayout(t *testing.T) {
	quietOOM(t)
	m, err := SetupAt(newDelegatedRoot(t), t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	fakeStart(t, func(*exec.Cmd) error { return nil })
	if _, err := m.Start("h.example.com", TierDefault, buildTrue); err != nil {
		t.Fatal(err)
	}
	dir := m.hostDir("h.example.com")
	if got := readFixture(t, filepath.Join(dir, "memory.oom.group")); got != "1" {
		t.Errorf("host cgroup memory.oom.group = %q, want 1", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "cgroup.subtree_control")); !os.IsNotExist(err) {
		t.Errorf("flag-off Start delegated controllers: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			t.Errorf("flag-off Start made a child cgroup %s", e.Name())
		}
	}
}

// Zero-downtime final review wave 2 (F1 completion): StartChildGated's
// before-start hook is asked after the whole preparation, the parent's tier
// and the generation child's limits both written, and a refusal starts
// nothing and comes back as the hook's own error. A hook that agrees
// starts exactly once, as StartChild does.
func TestStartChildGatedAsksAfterThePreparation(t *testing.T) {
	const host = "h.example.com"
	m, parent := genManager(t, host)
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })
	refused := errors.New("the attempt was superseded")
	var prepared bool
	cmd, err := m.StartChildGated(host, GenChild(1), TierDefault, TierDefault, buildTrue, func() error {
		_, perr := os.Stat(filepath.Join(parent, "memory.max"))
		_, cerr := os.Stat(filepath.Join(parent, "g1", "memory.max"))
		prepared = perr == nil && cerr == nil
		return refused
	})
	if err != refused || cmd != nil {
		t.Fatalf("StartChildGated = %v, %v: want the hook's own error and no command", cmd, err)
	}
	if !prepared {
		t.Fatal("the hook was asked before the parent's tier and the child's limits were written")
	}
	if len(*calls) != 0 {
		t.Fatalf("started %d times after the hook refused, want none", len(*calls))
	}
	if _, err := m.StartChildGated(host, GenChild(2), TierDefault, TierDefault, buildTrue, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("started %d times with an agreeing hook, want 1", len(*calls))
	}
}

// With no manager (no delegation) the hook still guards the one plain
// start.
func TestStartGatedWithNoManagerAsksBeforeThePlainStart(t *testing.T) {
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })
	refused := errors.New("lease lost")
	var m *Manager
	if cmd, err := m.StartGated("h.example.com", TierDefault, buildTrue, func() error { return refused }); err != refused || cmd != nil {
		t.Fatalf("StartGated = %v, %v: want the hook's own error and no command", cmd, err)
	}
	if cmd, err := m.StartChildGated("h.example.com", GenChild(1), TierDefault, TierDefault, buildTrue, func() error { return refused }); err != refused || cmd != nil {
		t.Fatalf("StartChildGated = %v, %v: want the hook's own error and no command", cmd, err)
	}
	if len(*calls) != 0 {
		t.Fatalf("started %d times after the hook refused, want none", len(*calls))
	}
}

// legacyParent is genManager over a manager whose log lines are kept, with
// the parent's own cgroup.procs listing pids: the shape the dev box showed
// (amadan #272, check (d)), a carlos-exec@<host> an older agent started a
// process in directly.
func legacyParent(t *testing.T, host, procs string) (*Manager, string, *[]string) {
	t.Helper()
	m, parent := genManager(t, host)
	var lines []string
	m.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	writeFixture(t, filepath.Join(parent, "cgroup.procs"), procs)
	return m, parent, &lines
}

func noGenerationChild(t *testing.T, parent string) {
	t.Helper()
	ents, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.IsDir() {
			t.Errorf("the refused start created %s under the parent", e.Name())
		}
	}
}

// Flag blocker (amadan #272): a generation started under a parent that
// still holds a process directly runs with no memory limit, because a
// cgroup with processes of its own cannot delegate the memory controller.
// The start is refused, names the host and the count, and creates nothing.
func TestAPopulatedLegacyParentIsRefusedBeforeAnyChildExists(t *testing.T) {
	const host = "h.example.com"
	m, parent, lines := legacyParent(t, host, "4242\n4243\n")
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })
	cmd, err := m.StartChild(host, GenChild(1), TierDefault, TierDefault, buildTrue)
	if !errors.Is(err, ErrLegacyParentPopulated) || cmd != nil {
		t.Fatalf("StartChild = %v, %v: want ErrLegacyParentPopulated and no command", cmd, err)
	}
	if len(*calls) != 0 {
		t.Fatalf("started %d times under a populated parent", len(*calls))
	}
	noGenerationChild(t, parent)
	if _, serr := os.Stat(filepath.Join(parent, "cgroup.subtree_control")); !os.IsNotExist(serr) {
		t.Errorf("the refused start delegated controllers anyway (%v)", serr)
	}
	if len(*lines) != 1 || !strings.Contains((*lines)[0], host) || !strings.Contains((*lines)[0], "2 process") {
		t.Errorf("log lines = %q, want one naming %s and 2 processes", *lines, host)
	}
}

// A parent that holds a process directly is refused whatever children it
// has (plan review #12): an empty g1 left from an earlier generation does
// not make the parent a generation parent.
func TestAPopulatedParentWithAStaleEmptyGenerationIsRefused(t *testing.T) {
	const host = "h.example.com"
	m, parent, _ := legacyParent(t, host, "4242\n")
	if err := os.MkdirAll(filepath.Join(parent, "g1"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(parent, "g1", "cgroup.procs"), "")
	writeFixture(t, filepath.Join(parent, "cgroup.events"), "populated 1\nfrozen 0\n")
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })
	if _, err := m.StartChild(host, GenChild(2), TierDefault, TierDefault, buildTrue); !errors.Is(err, ErrLegacyParentPopulated) {
		t.Fatalf("StartChild = %v, want ErrLegacyParentPopulated", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("started %d times", len(*calls))
	}
	if _, serr := os.Stat(filepath.Join(parent, "g2")); !os.IsNotExist(serr) {
		t.Errorf("the refused start created g2 (%v)", serr)
	}
}

// The refusal is about direct members only. A parent whose processes all
// live in generation children is the layout working: cgroup.procs is empty
// and cgroup.events reports the descendants.
func TestAnEmptyParentWithLiveGenerationsStillStartsASuccessor(t *testing.T) {
	const host = "h.example.com"
	m, parent, _ := legacyParent(t, host, "")
	if err := os.MkdirAll(filepath.Join(parent, "g1"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(parent, "g1", "cgroup.procs"), "5151\n")
	writeFixture(t, filepath.Join(parent, "cgroup.events"), "populated 1\nfrozen 0\n")
	writeFixture(t, filepath.Join(parent, "memory.max"), "1073741824")
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })
	if _, err := m.StartChild(host, GenChild(2), TierDefault, TierDefault, buildTrue); err != nil {
		t.Fatalf("StartChild beside a live generation: %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("started %d times, want 1", len(*calls))
	}
	if got := readFixture(t, filepath.Join(parent, "memory.max")); got != "1073741824" {
		t.Errorf("the successor's start lowered the raised parent to %q", got)
	}
}

// A parent cgroup.procs that cannot be read is not known to be empty, so it
// is refused as populated is (parentPopulated's rule: unreadable counts as
// populated). A parent that has no cgroup.procs yet is a fresh directory.
func TestAnUnreadableParentProcsFileIsRefusedAndAnAbsentOneIsNot(t *testing.T) {
	const host = "h.example.com"
	m, parent, _ := legacyParent(t, host, "")
	if err := os.Remove(filepath.Join(parent, "cgroup.procs")); err != nil {
		t.Fatal(err)
	}
	fakeStart(t, func(*exec.Cmd) error { return nil })
	if _, err := m.StartChild(host, GenChild(1), TierDefault, TierDefault, buildTrue); err != nil {
		t.Fatalf("a parent with no cgroup.procs file: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(parent, "cgroup.procs"), 0o755); err != nil { // reading a directory fails
		t.Fatal(err)
	}
	if _, err := m.StartChild(host, GenChild(2), TierDefault, TierDefault, buildTrue); !errors.Is(err, ErrLegacyParentPopulated) {
		t.Fatalf("StartChild over an unreadable cgroup.procs = %v, want ErrLegacyParentPopulated", err)
	}
}
