package activator

import (
	"context"
	"errors"
	"os/exec"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostwrite"
)

type claimSpawnWork struct {
	deny  bool
	calls *int
}

func (w claimSpawnWork) With(_ context.Context, _ hostwrite.Identity, fn func() error) error {
	*w.calls++
	if w.deny {
		return hostwrite.ErrUnavailable
	}
	return fn()
}
func TestClaimSpawnNeverFallsBack(t *testing.T) {
	calls, builds := 0, 0
	build := func() *exec.Cmd { builds++; return exec.Command("must-not-execute") }
	for _, deny := range []bool{true, false} {
		cmd, prepared, err := spawnClaimed(context.Background(), true, nil, "shop.example", cgroup.TierDefault, claimSpawnWork{deny, &calls}, hostwrite.Identity{}, build)
		if err == nil || cmd != nil || prepared != nil {
			t.Fatal(cmd, prepared, err)
		}
		if !errors.Is(err, hostbox.ErrUnsupported) {
			t.Fatal(err)
		}
	}
	if builds != 0 || calls != 0 {
		t.Fatal(builds, calls)
	}
}
