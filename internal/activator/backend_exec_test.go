package activator

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

// TestExecBackendTierSeam: a nil Tier means the default tier, and a set
// Tier is consulted with the route. The cgroup manager is nil here (no
// delegation in a test), so this pins the seam's contract, not the write.
func TestExecBackendTierSeam(t *testing.T) {
	var b ExecBackend
	rt := registry.Route{Host: "h.example.com"}
	if got := b.tier(rt); got != cgroup.TierDefault {
		t.Fatalf("nil Tier: %v, want TierDefault", got)
	}
	b.Tier = func(registry.Route) cgroup.Limit { return cgroup.TierChildren }
	if got := b.tier(rt); got != cgroup.TierChildren {
		t.Fatalf("set Tier: %v, want TierChildren", got)
	}
}

// TestSpawnInCgroupAppliesTheTier: the seam every spawn site uses really
// writes the route's tier into the host cgroup — a regression that swapped
// a site back to a bare Cgroups.Start(…, cgroup.Limit{}, …) compiles fine
// and this is what catches the class. Real cgroup.SetupAt against a
// temp-dir fixture; the spawn is /bin/true.
func TestSpawnInCgroupAppliesTheTier(t *testing.T) {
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
	b := ExecBackend{Cgroups: m, Tier: func(registry.Route) cgroup.Limit { return cgroup.TierChildren }}
	rt := registry.Route{Host: "h.example.com"}
	cmd, err := b.spawnInCgroup(rt, func() *exec.Cmd { return exec.Command("/bin/true") })
	if err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	got, err := os.ReadFile(filepath.Join(root, "carlos-exec@h.example.com", "memory.max"))
	if err != nil {
		t.Fatalf("memory.max not written: %v", err)
	}
	if string(got) != "1073741824" {
		t.Errorf("memory.max = %q, want the children tier", got)
	}
}
