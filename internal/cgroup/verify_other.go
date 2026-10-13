//go:build !linux

package cgroup

import (
	"context"
	"errors"
)

// VerifyPlacement needs cgroup v2 and the placement shim, so it is linux
// only: elsewhere every check fails.
func (m *Manager) VerifyPlacement(ctx context.Context) error {
	if m == nil {
		return ErrNoDelegation
	}
	return errors.New("cgroup: placement check: placement before exec needs linux")
}
