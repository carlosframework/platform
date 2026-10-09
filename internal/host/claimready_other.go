//go:build !linux

package host

import (
	"context"
	"os/exec"

	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/registry"
)

// claimProbeSocketReady needs SO_PEERCRED, /proc and cgroup v2.
func claimProbeSocketReady(context.Context, *exec.Cmd, registry.Route, ClaimLaunchInputs, string) error {
	return hostwrite.ErrUnavailable
}
