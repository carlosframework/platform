//go:build linux

package activator

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

// Amadan #272, real-unit check (d): on the dev box (arm64, kernel 6.12,
// systemd 257) a generation started under a carlos-exec@<host> that still
// held a process directly ran with no memory limit, silently, while the
// strict path refused. This runs the same shape against the real cgroup
// filesystem: a flat start (the older agent's layout) puts a process
// directly in the parent, and a generation start beside it must be refused
// before it creates a g* child or execs anything. The unit-level cases
// (internal/cgroup gen_test.go, containment_test.go) use a fake cgroupfs;
// only this one proves the kernel's side. Same gate as the claim-spawn
// kernel test: a disposable delegated user service, and the synthetic
// child TestClaimSpawnKernelChild.
func TestGenerationStartRefusedBesideADirectParentMember(t *testing.T) {
	if os.Getenv("CARLOS_CLAIM_SPAWN_KERNEL") != "1" {
		t.Skip("requires a disposable delegated user service")
	}
	manager := cgroup.Setup(t.Logf)
	if manager == nil {
		t.Fatal("missing delegated cgroup")
	}
	const host = "genparent.example"
	parent := filepath.Join(manager.Root(), cgroup.ExecName(host))
	t.Cleanup(func() { manager.CleanupHost(host) })

	legacy, err := manager.Start(host, cgroup.TierDefault, func() *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestClaimSpawnKernelChild$", "-test.count=1")
		cmd.Env = []string{"CARLOS_CLAIM_SPAWN_CHILD=1"}
		cmd.Dir = t.TempDir()
		return cmd
	})
	if err != nil || legacy == nil || legacy.Process == nil {
		t.Fatalf("flat start: %v, %v", legacy, err)
	}
	t.Cleanup(func() {
		_ = legacy.Process.Kill()
		_ = legacy.Wait()
	})
	procs, err := os.ReadFile(filepath.Join(parent, "cgroup.procs"))
	if err != nil || !strings.Contains(string(procs), "\n") {
		t.Fatalf("the flat start's process is not a direct member of %s: %q, %v", parent, procs, err)
	}

	b := testExecBackend(t)
	b.Cgroups = manager
	b.GenContainment = true
	ran := false
	cmd, _, err := b.spawnInCgroupAt(registry.Route{Host: host}, cgroup.GenChild(1), true, func() *exec.Cmd {
		ran = true
		return exec.Command("/bin/true")
	})
	if !errors.Is(err, cgroup.ErrLegacyParentPopulated) || cmd != nil {
		t.Fatalf("generation start beside a direct member = %v, %v: want ErrLegacyParentPopulated and no command", cmd, err)
	}
	if ran {
		t.Error("the generation's command was built for exec")
	}
	ents, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.IsDir() {
			t.Errorf("the refused start left %s under the parent", e.Name())
		}
	}
}
