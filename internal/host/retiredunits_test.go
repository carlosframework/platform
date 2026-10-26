package host

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// writeUnit installs name under root's /etc/systemd/system, enabled the
// way systemctl enable leaves a WantedBy=multi-user.target unit.
func writeUnit(t *testing.T, root, name string) {
	t.Helper()
	dir := filepath.Join(root, "etc", "systemd", "system")
	if err := os.MkdirAll(filepath.Join(dir, "multi-user.target.wants"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(dir, "multi-user.target.wants", name)); err != nil {
		t.Fatal(err)
	}
}

// Region HA P1a Task 2: bootstrap retires the join units. A box that ran
// an earlier bootstrap has them installed and enabled; this one leaves
// neither the unit nor its wants link, and an absent unit is no error.
func TestBootstrapRetiresJoinUnits(t *testing.T) {
	root := t.TempDir()
	writeUnit(t, root, "carlos-system-join.path")
	if err := retireUnits(root, retiredUnits); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "etc", "systemd", "system")
	for _, p := range []string{filepath.Join(dir, "carlos-system-join.path"), filepath.Join(dir, "multi-user.target.wants", "carlos-system-join.path")} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s still installed (%v)", p, err)
		}
	}
	if slices.Contains(enabledUnits, "carlos-system-join.path") {
		t.Fatal("still enabled")
	}
	// Twice is the same as once: nothing left is no error.
	if err := retireUnits(root, retiredUnits); err != nil {
		t.Fatalf("a second retire: %v", err)
	}
	// bootstrap's own path retires them.
	stage := t.TempDir()
	writeUnit(t, stage, "carlos-system-join.path")
	if err := bootstrapWith(stage, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(stage, "etc", "systemd", "system", "carlos-system-join.path")); !os.IsNotExist(err) {
		t.Fatalf("bootstrap left the join unit installed (%v)", err)
	}
}
