package activator

import (
	"context"
	"os/exec"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/hostwrite"
)

func spawnClaimed(ctx context.Context, enabled bool, manager *cgroup.Manager, host string, limit cgroup.Limit, selected hostwrite.Work, identity hostwrite.Identity, build func() *exec.Cmd) (*exec.Cmd, *cgroup.Prepared, error) {
	return spawnClaimedBefore(ctx, enabled, manager, host, limit, selected, identity, build, nil)
}

func spawnClaimedBefore(ctx context.Context, enabled bool, manager *cgroup.Manager, host string, limit cgroup.Limit, selected hostwrite.Work, identity hostwrite.Identity, build func() *exec.Cmd, before func() error) (*exec.Cmd, *cgroup.Prepared, error) {
	if !enabled {
		cmd, err := manager.Start(host, limit, build)
		return cmd, nil, err
	}
	// Main's isolated root launcher does not yet consume claim reservations.
	// Keep this old helper closed even if a future caller reintroduces it.
	return nil, nil, ErrClaimIsolationUnavailable
}
