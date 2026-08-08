package cgroup

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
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
func newDelegatedRoot(t *testing.T) string {
	t.Helper()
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
