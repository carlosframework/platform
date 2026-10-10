//go:build !linux

package activator

import (
	"context"
	"net"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
	"os/exec"
)

func (l RoleLaunch) Start(context.Context, string, hostclaim.WakeRetryAttempt, func() *exec.Cmd, func() error) (*exec.Cmd, *cgroup.Prepared, func(context.Context) error, RoleProducer, error) {
	return nil, nil, nil, RoleProducer{}, ErrClaimIsolationUnavailable
}

func (l RoleLaunch) ExactHealth(context.Context, *exec.Cmd, hostclaim.WakeRetryAttempt) error {
	return hostwrite.ErrUnavailable
}

func (l RoleLaunch) RoleCgroup(context.Context, *exec.Cmd, hostclaim.WakeRetryAttempt) (string, error) {
	return "", hostwrite.ErrUnavailable
}

func (l RoleLaunch) PeerInRole(context.Context, net.Conn, *exec.Cmd) error {
	return hostwrite.ErrUnavailable
}
