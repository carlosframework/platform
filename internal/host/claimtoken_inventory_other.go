//go:build !linux

package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/registry"
)

func (t claimAdminTokens) prepareState(context.Context, registry.Route) error {
	return hostbox.ErrUnsupported
}
