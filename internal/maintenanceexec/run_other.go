//go:build !linux

package maintenanceexec

import (
	"context"
	"os"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/maintenance"
)

func Run(context.Context, *cgroup.Prepared, *lease.Held, *os.File, maintenance.LaunchContext, maintenance.Input, []string) ([]byte, error) {
	return nil, ErrRefused
}
