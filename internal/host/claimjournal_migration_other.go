//go:build !linux

package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostbox"
)

func quiesceLegacyClaimJournals(context.Context) (func(), error) { return nil, hostbox.ErrUnsupported }

func recoverLegacyClaimEdgeMask(context.Context) error { return hostbox.ErrUnsupported }
