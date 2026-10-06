//go:build linux

package activator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/hostwrite"
)

func TestClaimSpawnKernelChild(t *testing.T) {
	if os.Getenv("CARLOS_CLAIM_SPAWN_CHILD") != "1" {
		t.Skip("synthetic contained child only")
	}
	time.Sleep(time.Minute)
}

func TestClaimSpawnCleanupRespawn(t *testing.T) {
	if os.Getenv("CARLOS_CLAIM_SPAWN_KERNEL") != "1" {
		t.Skip("requires a disposable delegated user service")
	}
	manager := cgroup.Setup(t.Logf)
	if manager == nil {
		t.Fatal("missing delegated cgroup")
	}
	const host = "claimspawn.example"
	calls := 0
	dir := t.TempDir()
	build := func() *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestClaimSpawnKernelChild$", "-test.count=1")
		cmd.Env = []string{"CARLOS_CLAIM_SPAWN_CHILD=1"}
		cmd.Dir = dir
		return cmd
	}
	for attempt := range 2 {
		cmd, prepared, err := spawnClaimed(t.Context(), true, manager, host, cgroup.TierDefault, claimSpawnWork{false, &calls}, hostwrite.Identity{}, build)
		if err != nil || cmd == nil || prepared == nil {
			t.Fatalf("spawn %d: cmd=%v prepared=%v err=%v", attempt, cmd, prepared, err)
		}
		// The unit's KillMode covers fatal test exits. Normal cleanup below
		// must release the original reservation without removing the group.
		if err := prepared.Close(); !errors.Is(err, cgroup.ErrStrictRefused) {
			t.Fatalf("populated close: %v", err)
		}
		cleanup, err := manager.OpenCleanup(host)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		err = cleanup.KillAndEmpty(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		var exitErr *exec.ExitError
		if err := cmd.Wait(); err != nil && !errors.As(err, &exitErr) {
			t.Fatal(err)
		}
		if cmd.ProcessState == nil {
			t.Fatal("child was not reaped")
		}
		if err := cleanup.Close(); err != nil {
			t.Fatal(err)
		}
		if other, err := manager.PrepareStrict(host, cgroup.TierDefault); other != nil || !errors.Is(err, cgroup.ErrStrictState) {
			t.Fatalf("cleanup close released original reservation: %v", err)
		}
		if populated, err := prepared.Populated(); err != nil || populated {
			t.Fatalf("pinned group not proven empty: %v %v", populated, err)
		}
		if err := prepared.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatal(calls)
	}
}
