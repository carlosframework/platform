//go:build !linux

package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

type linuxClaimLaunchKernel struct {
	OptRoot, CgroupRoot, ProcRoot string
	Owner                         uint32
	BoundApp                      string
}

func (linuxClaimLaunchKernel) Verify(string, hostbox.LaunchFile) error { return hostbox.ErrUnsupported }

func (linuxClaimLaunchKernel) Observe(instancectl.ClaimUnitStarted) (ClaimLaunchObserved, error) {
	return ClaimLaunchObserved{}, hostbox.ErrUnsupported
}

func (linuxClaimLaunchKernel) VerifyDigest(context.Context, string, hostbox.LaunchFile, string) error {
	return hostbox.ErrUnsupported
}
