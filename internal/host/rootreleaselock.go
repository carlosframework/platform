package host

import (
	"context"
	"os"

	"github.com/carlosframework/platform/internal/rootstate"
)

const rootReleasePrivate = "/var/lib/carlos-release/private"

func withClaimRootRelease(ctx context.Context, enabled bool, open func() (rootstate.Store, error), effect func() error) error {
	if !enabled {
		return effect()
	}
	if open == nil || effect == nil {
		return os.ErrPermission
	}
	s, err := open()
	if err != nil {
		return err
	}
	defer s.Close()
	return rootstate.WithRelease(ctx, s, effect)
}
