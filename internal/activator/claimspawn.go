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
	if selected == nil || build == nil {
		return nil, nil, hostwrite.ErrUnavailable
	}
	var cmd *exec.Cmd
	var prepared *cgroup.Prepared
	err := selected.With(ctx, identity, func() error {
		var err error
		prepared, err = manager.PrepareStrict(host, limit)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if before != nil {
			if err := before(); err != nil {
				return err
			}
		}
		cmd = build()
		return prepared.Start(cmd)
	})
	return cmd, prepared, err
}
