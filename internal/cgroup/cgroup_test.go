package cgroup

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/carlosframework/platform/internal/plans"
)

func TestExecNameAndIsExecName(t *testing.T) {
	if got := ExecName("keymail.dev"); got != "carlos-exec@keymail.dev" {
		t.Fatalf("ExecName = %q, want %q", got, "carlos-exec@keymail.dev")
	}
	for name, want := range map[string]bool{
		"carlos-exec@keymail.dev": true,
		"carlos-exec@":            false, // no host — not one of ours
		"supervise":               false, // the agent's own leaf
		"carlos-app@x.service":    false,
		"cgroup.procs":            false,
	} {
		if got := IsExecName(name); got != want {
			t.Errorf("IsExecName(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestParseSelfCgroup pins the /proc/self/cgroup v2 line format: the "0::"
// line carries the unified-hierarchy path. v1-only content (no 0:: line)
// and the root cgroup ("0::/") both report not-ok — neither is a subtree
// systemd could have delegated to us.
func TestParseSelfCgroup(t *testing.T) {
	cases := []struct {
		name, data, want string
		ok               bool
	}{
		{"systemd service", "0::/system.slice/carlos-edge.service\n", "system.slice/carlos-edge.service", true},
		{"hybrid box, v2 line among v1", "12:pids:/system.slice\n0::/system.slice/carlos-edge.service\n", "system.slice/carlos-edge.service", true},
		{"v1 only", "12:pids:/system.slice\n11:cpu:/system.slice\n", "", false},
		{"root cgroup", "0::/\n", "", false},
		{"empty", "", "", false},
	}
	for _, c := range cases {
		got, ok := ParseSelfCgroup(c.data)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: ParseSelfCgroup = (%q, %v), want (%q, %v)", c.name, got, ok, c.want, c.ok)
		}
	}
}

// newDelegatedRoot builds the temp-dir shape of a delegated cgroup: the two
// control files systemd chowns to the unit's user when Delegate= is set.
// Everything the dance does is plain file I/O, so a temp dir is a faithful
// fixture — the same seam listCarlosUnits uses in internal/host.
// forgetKills clears the process-wide kill marks (Linux builds set it). The
// marks are keyed by (device, inode), so a mark an earlier test left would
// name a fresh test directory on a filesystem that reuses inodes (ext4,
// xfs), and the start would remove a cgroup that never took a kill.
// cgroupfs does not reuse cgroup inode ids; a temp dir can.
var forgetKills = func() {}

func newDelegatedRoot(t *testing.T) string {
	t.Helper()
	forgetKills()
	root := t.TempDir()
	for _, f := range []string{"cgroup.procs", "cgroup.subtree_control"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestSetupAtRefusesUndelegatedRoot: without Delegate= the control files are
// root-owned (here: absent) — SetupAt must error so Setup degrades to the
// nil manager instead of half-arming.
func TestSetupAtRefusesUndelegatedRoot(t *testing.T) {
	if _, err := SetupAt(t.TempDir(), t.Logf); err == nil {
		t.Fatal("SetupAt on an undelegated root succeeded, want error")
	}
}

// TestSetupAtDance pins the dance's observable results: the agent's own PID
// moved into the supervise/ leaf (cgroup v2 forbids enabling controllers on
// a cgroup with member processes), then the four controllers enabled in
// subtree_control, and Root reporting the subtree.
func TestSetupAtDance(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if m.Root() != root {
		t.Errorf("Root = %q, want %q", m.Root(), root)
	}
	pid, err := os.ReadFile(filepath.Join(root, "supervise", "cgroup.procs"))
	if err != nil {
		t.Fatalf("supervise leaf not populated: %v", err)
	}
	if string(pid) != strconv.Itoa(os.Getpid()) {
		t.Errorf("supervise/cgroup.procs = %q, want our own pid %d", pid, os.Getpid())
	}
	ctrl, err := os.ReadFile(filepath.Join(root, "cgroup.subtree_control"))
	if err != nil {
		t.Fatal(err)
	}
	if string(ctrl) != "+cpu +memory +io +pids" {
		t.Errorf("subtree_control = %q, want %q", ctrl, "+cpu +memory +io +pids")
	}
}

// TestSetupAtSweepsStaleExecDirs: a previous agent's per-host dirs are empty
// after its children died with the service; the dance removes them. A
// non-empty one (something still alive in it — shouldn't happen, but rmdir
// would fail anyway) and a foreign name are left alone.
func TestSetupAtSweepsStaleExecDirs(t *testing.T) {
	root := newDelegatedRoot(t)
	stale := filepath.Join(root, "carlos-exec@old.example.com")
	if err := os.Mkdir(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	occupied := filepath.Join(root, "carlos-exec@busy.example.com")
	if err := os.MkdirAll(filepath.Join(occupied, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(root, "not-ours")
	if err := os.Mkdir(foreign, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := SetupAt(root, t.Logf); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale exec dir survived the sweep: %v", err)
	}
	if _, err := os.Stat(occupied); err != nil {
		t.Errorf("non-empty exec dir must be tolerated, not force-removed: %v", err)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Errorf("foreign dir must be untouched: %v", err)
	}
}

func TestNilManagerRoot(t *testing.T) {
	var m *Manager
	if got := m.Root(); got != "" {
		t.Fatalf("nil Root = %q, want \"\"", got)
	}
}

// fakeStart swaps the package's spawn seam for a recorder, restoring it on
// cleanup. The fake never spawns anything: "success" fabricates cmd.Process
// from our own PID so the PID-move path has a real number to write.
func fakeStart(t *testing.T, fail func(cmd *exec.Cmd) error) *[]*exec.Cmd {
	t.Helper()
	var calls []*exec.Cmd
	orig := startCmd
	startCmd = func(cmd *exec.Cmd) error {
		calls = append(calls, cmd)
		if err := fail(cmd); err != nil {
			return err
		}
		cmd.Process, _ = os.FindProcess(os.Getpid())
		return nil
	}
	t.Cleanup(func() { startCmd = orig })
	return &calls
}

func buildTrue() *exec.Cmd { return exec.Command("/bin/true") }

// TestHunt_H1_M4_FenceFailsClosedOutsideSupervise pins the fail-closed
// invariant for the flat start's PID-move fallback. When the agent runs in a
// cgroup the flat-tier IMDS fence exempts (fencedSpawn — the `supervise` leaf,
// per fence-flat-imds.sh), a flat start the shim could not place before exec
// must NOT fall back to start-and-move: that fallback starts the tenant in the
// agent's own (exempt) cgroup and only then moves it, so for the window the
// tenant runs where IMDS is reachable and can leave a grandchild behind that
// stays there after the move (hunt H1-M4). The start fails closed: nothing
// runs, the host dir is removed, and the caller gets ErrIMDSFenceFailClosed.
// The child is never the mover — it never runs through the exempt leaf at all.
//
// The control half shows the fallback is unchanged on an un-fenced box
// (fencedSpawn false): the window exposes no exempt leaf there, so Ruling 2's
// PID-move fallback still runs. The full end-to-end proof (a real tenant held
// out of IMDS) needs a box with the fence and a delegated cgroup subtree; this
// asserts the pure start-path decision a unit binary can reach.
func TestHunt_H1_M4_FenceFailsClosedOutsideSupervise(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	quietOOM(t)
	// The shim placed the child and before agreed, then the shim died before
	// exec: the real flat start would reach its PID-move fallback here.
	placementFailed := &placementError{errors.New("the shim exited before exec")}
	stubPlacement(t, func(_ *Manager, _ string, _ *exec.Cmd, before func() error) (bool, error) {
		if before != nil {
			if err := before(); err != nil {
				return true, err
			}
		}
		return false, placementFailed
	})
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })

	// Fenced: the fallback would run the tenant in the exempt leaf, so the
	// start fails closed and nothing runs.
	m.fencedSpawn = true
	cmd, err := m.Start("fenced.example.com", Limit{}, buildTrue)
	if cmd != nil || !errors.Is(err, ErrIMDSFenceFailClosed) {
		t.Fatalf("fenced Start = %v, %v; want no command and ErrIMDSFenceFailClosed", cmd, err)
	}
	if errors.Is(err, placementFailed) || isPlacementError(err) {
		t.Fatalf("the fenced refusal %v leaks the placement failure", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("fenced start ran the command %d times; a fenced fallback must run nothing", len(*calls))
	}
	if _, statErr := os.Stat(m.hostDir("fenced.example.com")); !os.IsNotExist(statErr) {
		t.Fatalf("host dir after a fenced refusal: %v, want it removed (no ghost host)", statErr)
	}

	// Un-fenced control: the same placement failure still falls back to the
	// PID-move start (Ruling 2), so an un-fenced box is not regressed.
	m.fencedSpawn = false
	cmd, err = m.Start("open.example.com", Limit{}, buildTrue)
	if cmd == nil || err != nil {
		t.Fatalf("un-fenced Start = %v, %v; want the PID-move fallback to start the command", cmd, err)
	}
	if got := readFixture(t, filepath.Join(m.hostDir("open.example.com"), "cgroup.procs")); got != strconv.Itoa(os.Getpid()) {
		t.Fatalf("un-fenced cgroup.procs = %q, want the child's PID moved in", got)
	}
}

// TestStartNilManagerSpawnsPlainly: the nil manager is the no-delegation
// state — one plain start, no SysProcAttr, no filesystem writes.
func TestStartNilManagerSpawnsPlainly(t *testing.T) {
	calls := fakeStart(t, func(*exec.Cmd) error { return nil })
	var m *Manager
	cmd, err := m.Start("h.example.com", Limit{}, buildTrue)
	if err != nil || cmd == nil {
		t.Fatalf("Start = (%v, %v), want started cmd", cmd, err)
	}
	if len(*calls) != 1 || (*calls)[0].SysProcAttr != nil {
		t.Fatalf("nil manager must start exactly once with no SysProcAttr: %d calls", len(*calls))
	}
}

// TestStartGenuineSpawnFailureIsReturned: when the start itself fails (here
// the PID-move start a temp dir's placement failure falls back to), the
// error propagates and the host dir this spawn made does not survive it.
func TestStartGenuineSpawnFailureIsReturned(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	fakeStart(t, func(*exec.Cmd) error { return errors.New("no such binary") })
	if _, err := m.Start("h.example.com", Limit{}, buildTrue); err == nil {
		t.Fatal("Start with a failing spawn succeeded, want error")
	}
	if _, err := os.Stat(m.hostDir("h.example.com")); !os.IsNotExist(err) {
		t.Errorf("ghost host dir survived a failed spawn: %v", err)
	}
}

// TestCleanupHost: removes an empty per-host dir, tolerates a non-empty
// one, and is nil-safe.
func TestCleanupHost(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(root, ExecName("gone.example.com"))
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	m.CleanupHost("gone.example.com")
	if _, err := os.Stat(empty); !os.IsNotExist(err) {
		t.Errorf("empty host dir not removed: %v", err)
	}

	busy := filepath.Join(root, ExecName("busy.example.com"))
	if err := os.MkdirAll(filepath.Join(busy, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	m.CleanupHost("busy.example.com") // must not panic or force-remove
	if _, err := os.Stat(busy); err != nil {
		t.Errorf("non-empty host dir must survive: %v", err)
	}

	var nilM *Manager
	nilM.CleanupHost("h.example.com") // must not panic
}

// TestStartAndMoveRemovesGhostDirOnSpawnFailure: when the spawn itself
// never happens, the host cgroup dir must not survive it — a ghost dir
// would make the sampler report permanent zeros for a host with nothing
// running.
func TestStartAndMoveRemovesGhostDirOnSpawnFailure(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	dir := m.hostDir("h.example.com")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeStart(t, func(*exec.Cmd) error { return errors.New("no such binary") })
	if _, err := m.startAndMove("h.example.com", buildTrue); err == nil {
		t.Fatal("startAndMove with a failing spawn succeeded, want error")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("ghost host dir survived a failed spawn: %v", err)
	}
}

// TestStartAndMoveToleratesBrokenSeam: a startCmd seam that reports success
// without ever setting cmd.Process must not panic while writing the PID —
// this package must never panic the agent over a broken seam.
func TestStartAndMoveToleratesBrokenSeam(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(m.hostDir("h.example.com"), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := startCmd
	startCmd = func(cmd *exec.Cmd) error { return nil } // never sets cmd.Process
	t.Cleanup(func() { startCmd = orig })
	if _, err := m.startAndMove("h.example.com", buildTrue); err != nil {
		t.Fatal(err)
	}
}

// TestStartWritesMemoryLimit: a non-zero Limit lands in the host cgroup as
// memory.max and memory.high (high = 90% of max, so a tenant is throttled
// and reclaimed before it is killed). The temp-dir fixture has no kernel
// behind it, so the assertion is on the bytes written.
func TestStartWritesMemoryLimit(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	fakeStart(t, func(*exec.Cmd) error { return nil })
	if _, err := m.Start("h.example.com", Limit{MemoryMax: 1 << 30}, buildTrue); err != nil {
		t.Fatal(err)
	}
	dir := m.hostDir("h.example.com")
	for file, want := range map[string]string{
		"memory.max":       "1073741824",
		"memory.high":      "966367638", // max/10*9, integer arithmetic
		"memory.oom.group": "1",
		"memory.swap.max":  "1073741824", // = max: the cap is total, not RAM-only
	} {
		got, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatalf("%s not written: %v", file, err)
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", file, got, want)
		}
	}
}

// TestStartZeroLimitWritesNothing: the zero Limit is "no cap" — the
// pre-spec behaviour, byte for byte, for any caller that has no tier.
func TestStartZeroLimitWritesNothing(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	fakeStart(t, func(*exec.Cmd) error { return nil })
	if _, err := m.Start("h.example.com", Limit{}, buildTrue); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"memory.max", "memory.high"} {
		if _, err := os.Stat(filepath.Join(m.hostDir("h.example.com"), file)); !os.IsNotExist(err) {
			t.Errorf("%s exists for a zero limit", file)
		}
	}
}

// TestStartLimitWriteFailureStillSpawns: a cgroup that refuses the limit
// (read-only control file, an old kernel) costs one log line and an
// uncapped child — never a failed spawn. Same discipline as every other
// accounting failure in this package.
func TestStartLimitWriteFailureStillSpawns(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	dir := m.hostDir("h.example.com")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A directory where the file should go: WriteFile fails with EISDIR.
	if err := os.Mkdir(filepath.Join(dir, "memory.max"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeStart(t, func(*exec.Cmd) error { return nil })
	cmd, err := m.Start("h.example.com", TierDefault, buildTrue)
	if err != nil || cmd == nil {
		t.Fatalf("Start = (%v, %v), want a started cmd despite the limit failure", cmd, err)
	}
	// max failed, so high must NOT have been written: a high with no max
	// is a throttle with no wall, and the doc comment promises the short
	// circuit.
	if _, err := os.Stat(filepath.Join(dir, "memory.high")); !os.IsNotExist(err) {
		t.Errorf("memory.high written after memory.max failed: %v", err)
	}
}

// TestStartBiasesChildOOMScore: a started child gets ExecOOMScoreAdj
// written to its oom_score_adj (redirected into a temp dir here), on both
// spawn paths. Without it the agent — the largest process in the edge
// tree — is the memcg OOM killer's first pick when the outer wall fires.
func TestStartBiasesChildOOMScore(t *testing.T) {
	root := newDelegatedRoot(t)
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	adj := t.TempDir()
	orig := oomScoreAdjPath
	oomScoreAdjPath = func(pid int) string { return filepath.Join(adj, strconv.Itoa(pid)) }
	t.Cleanup(func() { oomScoreAdjPath = orig })
	// A real start: /bin/true gives the child a pid to write for.
	cmd, err := m.startAndMove("h.example.com", buildTrue)
	if err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	got, err := os.ReadFile(filepath.Join(adj, strconv.Itoa(cmd.Process.Pid)))
	if err != nil {
		t.Fatalf("oom_score_adj not written: %v", err)
	}
	if string(got) != ExecOOMScoreAdj {
		t.Errorf("oom_score_adj = %q, want %q", got, ExecOOMScoreAdj)
	}
}

func TestTiers(t *testing.T) {
	if TierDefault.MemoryMax != 512<<20 {
		t.Errorf("TierDefault = %d, want 512M — the carlos-app@ template's number", TierDefault.MemoryMax)
	}
	if TierChildren.MemoryMax != 1<<30 {
		t.Errorf("TierChildren = %d, want 1G — caps/render.go's children tier", TierChildren.MemoryMax)
	}
}

// TestSizeTableIsTheSpecsBytes pins the size table to spec §5.1's numbers,
// byte for byte: each row's MemoryMax, the memory.high HighOf derives from
// it, the GOMEMLIMIT default GoMemLimitOf derives (#991), its shares, and what SharesOf and SizeOf answer for its limit.
func TestSizeTableIsTheSpecsBytes(t *testing.T) {
	want := map[string]struct {
		max, high, gomem int64
		sh               Shares
	}{
		"small":    {268435456, 241591905, 214748360, Shares{CPUWeight: 50, CPUQuotaPercent: 50, IOWeight: 50}},
		"standard": {536870912, 483183819, 429496728, Shares{CPUWeight: 100, CPUQuotaPercent: 100, IOWeight: 100}},
		"large":    {1073741824, 966367638, 858993456, Shares{CPUWeight: 100, CPUQuotaPercent: 200, IOWeight: 100}},
		"xlarge":   {2147483648, 1932735276, 1717986912, Shares{CPUWeight: 200, CPUQuotaPercent: 400, IOWeight: 200}},
		"4g":       {4294967296, 3865470561, 3435973832, Shares{CPUWeight: 200, CPUQuotaPercent: 800, IOWeight: 200}},
		"6g":       {6442450944, 5798205846, 5153960752, Shares{CPUWeight: 200, CPUQuotaPercent: 1200, IOWeight: 200}},
		"8g":       {8589934592, 7730941131, 6871947672, Shares{CPUWeight: 200, CPUQuotaPercent: 1600, IOWeight: 200}},
		"12g":      {12884901888, 11596411692, 10307921504, Shares{CPUWeight: 200, CPUQuotaPercent: 2400, IOWeight: 200}},
		"16g":      {17179869184, 15461882262, 13743895344, Shares{CPUWeight: 200, CPUQuotaPercent: 3200, IOWeight: 200}},
		"24g":      {25769803776, 23192823393, 20615843016, Shares{CPUWeight: 200, CPUQuotaPercent: 4800, IOWeight: 200}},
		"32g":      {34359738368, 30923764524, 27487790688, Shares{CPUWeight: 200, CPUQuotaPercent: 6400, IOWeight: 200}},
		"48g":      {51539607552, 46385646795, 41231686040, Shares{CPUWeight: 200, CPUQuotaPercent: 9600, IOWeight: 200}},
		"96g":      {103079215104, 92771293590, 82463372080, Shares{CPUWeight: 200, CPUQuotaPercent: 19200, IOWeight: 200}},
		"192g":     {206158430208, 185542587180, 164926744160, Shares{CPUWeight: 200, CPUQuotaPercent: 38400, IOWeight: 200}},
	}
	order := []string{"small", "standard", "large", "xlarge", "4g", "6g", "8g", "12g", "16g", "24g", "32g", "48g", "96g", "192g"}
	if len(Sizes) != len(order) {
		t.Fatalf("Sizes has %d rows, want %d", len(Sizes), len(order))
	}
	for i, row := range Sizes {
		if row.Name != order[i] {
			t.Errorf("Sizes[%d].Name = %q, want %q", i, row.Name, order[i])
			continue
		}
		w := want[row.Name]
		if row.Limit.MemoryMax != w.max {
			t.Errorf("%s: MemoryMax = %d, want %d", row.Name, row.Limit.MemoryMax, w.max)
		}
		if got := HighOf(row.Limit.MemoryMax); got != w.high {
			t.Errorf("%s: HighOf = %d, want %d", row.Name, got, w.high)
		}
		if got := GoMemLimitOf(row.Limit.MemoryMax); got != w.gomem {
			t.Errorf("%s: GoMemLimitOf = %d, want %d", row.Name, got, w.gomem)
		}
		if gomem := GoMemLimitOf(row.Limit.MemoryMax); gomem >= w.high {
			t.Errorf("%s: GoMemLimitOf = %d is not below memory.high %d", row.Name, gomem, w.high)
		}
		if row.Shares != w.sh {
			t.Errorf("%s: Shares = %+v, want %+v", row.Name, row.Shares, w.sh)
		}
		if got := SharesOf(row.Limit); got != w.sh {
			t.Errorf("%s: SharesOf = %+v, want %+v", row.Name, got, w.sh)
		}
		if got, ok := SizeOf(row.Limit); !ok || got != row {
			t.Errorf("%s: SizeOf = %+v, %v; want the row", row.Name, got, ok)
		}
	}
}

// TestTiersAreTheirSizesByteForByte: the two tier names existing callers
// use are the standard and large rows, shares included.
func TestTiersAreTheirSizesByteForByte(t *testing.T) {
	standard, _ := SizeByName("standard")
	large, _ := SizeByName("large")
	if TierDefault != standard.Limit {
		t.Errorf("TierDefault = %+v, want standard %+v", TierDefault, standard.Limit)
	}
	if TierChildren != large.Limit {
		t.Errorf("TierChildren = %+v, want large %+v", TierChildren, large.Limit)
	}
	if got, want := SharesOf(TierChildren), (Shares{CPUWeight: 100, CPUQuotaPercent: 200, IOWeight: 100}); got != want {
		t.Errorf("SharesOf(TierChildren) = %+v, want %+v", got, want)
	}
	if got, want := SharesOf(TierDefault), (Shares{CPUWeight: 100, CPUQuotaPercent: 100, IOWeight: 100}); got != want {
		t.Errorf("SharesOf(TierDefault) = %+v, want %+v", got, want)
	}
}

// TestSharesOfANonSizeIsStandards: a limit that is no size gets standard's
// shares, the safe direction it always got.
func TestSharesOfANonSizeIsStandards(t *testing.T) {
	standard, _ := SizeByName("standard")
	for _, l := range []Limit{{}, {MemoryMax: 7}, {MemoryMax: 768 << 20}} {
		if got := SharesOf(l); got != standard.Shares {
			t.Errorf("SharesOf(%+v) = %+v, want standard's %+v", l, got, standard.Shares)
		}
	}
}

func TestMaxLimit(t *testing.T) {
	if got := MaxLimit(TierDefault, TierChildren); got != TierChildren {
		t.Errorf("MaxLimit(TierDefault, TierChildren) = %+v, want %+v", got, TierChildren)
	}
	if got := MaxLimit(TierChildren, TierDefault); got != TierChildren {
		t.Errorf("MaxLimit(TierChildren, TierDefault) = %+v, want %+v", got, TierChildren)
	}
	if got := MaxLimit(TierDefault, TierDefault); got != TierDefault {
		t.Errorf("MaxLimit(TierDefault, TierDefault) = %+v, want %+v", got, TierDefault)
	}
}

func TestSetupAtRetainingPreservesClaimEvidence(t *testing.T) {
	root := newDelegatedRoot(t)
	retained := filepath.Join(root, "carlos-exec@claim-old.local")
	if err := os.Mkdir(retained, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := SetupAtRetaining(root, t.Logf); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(retained); err != nil {
		t.Fatalf("retained claim tree removed: %v", err)
	}
}

// The plans catalog names memory tiers; the numbers behind them are the
// host's. The public price export quotes the default tier's memory, so the
// two must agree.
func TestPlansTierMemoryAgrees(t *testing.T) {
	if got, want := plans.TierMemoryMB[plans.MemoryDefault], int(TierDefault.MemoryMax>>20); got != want {
		t.Errorf("plans.TierMemoryMB[default] = %d, cgroup TierDefault = %d MB", got, want)
	}
}

// TestLeftoverNamesHostsTheSweepCouldNotRemove: a host whose dir a previous
// agent left populated may still hold that agent's processes, so the
// metrics sampler never vouches for it in this agent's life (remote
// instance metrics note). Swept and never-seen hosts are not leftovers,
// and a nil manager reports none. (A retaining setup reports every host:
// TestLeftoverAfterAnUnreadableSweep.)
func TestLeftoverNamesHostsTheSweepCouldNotRemove(t *testing.T) {
	root := newDelegatedRoot(t)
	if err := os.Mkdir(filepath.Join(root, "carlos-exec@old.example.com"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "carlos-exec@busy.example.com", "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	m, err := SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Leftover("busy.example.com") {
		t.Error("a dir the sweep could not remove is not a leftover")
	}
	for _, h := range []string{"old.example.com", "new.example.com"} {
		if m.Leftover(h) {
			t.Errorf("%s reported as a leftover", h)
		}
	}
	var none *Manager
	if none.Leftover("busy.example.com") {
		t.Error("a nil manager reported a leftover")
	}
}

// TestLeftoverAfterAnUnreadableSweep (Astra, branch round 1, P1): when
// setup cannot list the delegated root, it cannot know which per-host dirs
// a previous agent left, so every host is a leftover for this agent's
// life, even after the root reads again. A retaining setup removes
// nothing, so the same holds there.
func TestLeftoverAfterAnUnreadableSweep(t *testing.T) {
	root := newDelegatedRoot(t)
	if err := os.MkdirAll(filepath.Join(root, "carlos-exec@busy.example.com"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o300); err != nil { // writable, not listable
		t.Fatal(err)
	}
	if _, err := os.ReadDir(root); err == nil {
		t.Skip("the root is listable without read permission here (running as root?)")
	}
	m, err := SetupAt(root, t.Logf)
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"busy.example.com", "new.example.com"} {
		if !m.Leftover(h) {
			t.Errorf("%s is not a leftover after a sweep that could not list the root", h)
		}
	}

	retained, err := SetupAtRetaining(newDelegatedRoot(t), t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if !retained.Leftover("new.example.com") {
		t.Error("a retaining setup reported a host as known clean")
	}
}

// Capped answers from the memory.max a start's cgroup holds: true only
// when it reads back as the limit asked for (#991).
func TestCappedReadsBackMemoryMax(t *testing.T) {
	root := t.TempDir()
	m := &Manager{root: root}
	host := "h.example.com"
	small := Limit{MemoryMax: 256 << 20}
	if m.Capped(host, "", small) {
		t.Error("no cgroup: capped")
	}
	dir := filepath.Join(root, ExecName(host))
	if err := os.MkdirAll(filepath.Join(dir, GenChild(3)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.max"), []byte("268435456\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !m.Capped(host, "", small) {
		t.Error("memory.max at the limit: not capped")
	}
	if m.Capped(host, "", Limit{MemoryMax: 512 << 20}) || m.Capped(host, "", Limit{}) {
		t.Error("another or a zero limit: capped")
	}
	if m.Capped(host, GenChild(3), small) || m.Capped(host, "../x", small) {
		t.Error("a child with no memory.max, or a bad child name: capped")
	}
	if err := os.WriteFile(filepath.Join(dir, GenChild(3), "memory.max"), []byte("max\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if m.Capped(host, GenChild(3), small) {
		t.Error("memory.max = max: capped")
	}
	var none *Manager
	if none.Capped(host, "", small) {
		t.Error("nil manager: capped")
	}
}
