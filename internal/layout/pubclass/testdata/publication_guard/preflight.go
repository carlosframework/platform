package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"os"
)

func zzPreflightOnly(ctx context.Context, p *hostfiles.Publisher, root *os.File, host string) error {
	if err := hostfiles.RefuseSecretsAt(ctx, root, pubclass.Nested, host); err != nil {
		return err
	}
	if _, err := hostfiles.Seed(ctx, p, root, hostfiles.WakeState{}, nil); err != nil {
		return err
	}
	_, err := hostfiles.SyncDirAt(ctx, p, root, nil)
	return err
}
