//go:build !linux

package host

import (
	"context"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
	"net"
)

func (*ClaimRoleAssembly) Prelaunch(context.Context, hostclaim.Observed, hostwrite.Work, ClaimLaunchInputs) (*activator.RoleLaunch, error) {
	return nil, hostwrite.ErrUnavailable
}

func (*ClaimRoleAssembly) Launch(context.Context, hostclaim.Observed, hostwrite.Work, ClaimLaunchInputs, *activator.RoleLaunch) (*activator.RoleLaunch, error) {
	return nil, hostwrite.ErrUnavailable
}

func claimReadyPeer(net.Conn, int) error { return hostwrite.ErrUnavailable }

func (*ClaimRoleAssembly) Preflight(context.Context, ClaimLaunchInputs) error {
	return activator.ErrClaimIsolationUnavailable
}

func (*ClaimRoleAssembly) PrepareState(context.Context, hostclaim.Observed, hostwrite.Work, ClaimLaunchInputs) error {
	return hostwrite.ErrUnavailable
}
