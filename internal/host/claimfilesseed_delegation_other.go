//go:build !linux

package host

import (
	"context"
	"github.com/carlosframework/platform/internal/cgroup"
)

func filesSeedEdgePID(context.Context) (int, error)             { return 0, ErrClaimStopUnavailable }
func verifyFilesSeedDelegation(context.Context, StopPeer) error { return ErrClaimStopUnavailable }

func filesSeedManager(context.Context) (*cgroup.Manager, error) { return nil, errFilesSeedDelegation }
