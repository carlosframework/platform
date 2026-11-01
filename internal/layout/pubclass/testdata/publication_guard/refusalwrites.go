package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"os"
)

func zzRefusalLoop(ctx context.Context, p *hostfiles.Publisher, root, other *os.File, host string) error {
	if err := hostfiles.RefuseSecretsAt(ctx, root, pubclass.Nested, host); err != nil {
		return err
	}
	for range 2 {
		if _, err := hostfiles.SyncDirAt(ctx, p, root, nil); err != nil {
			return err
		}
		root = other
	}
	return nil
}

func zzRefusalClosure(ctx context.Context, p *hostfiles.Publisher, root, other *os.File, host string) error {
	reset := func() { root = other }
	if err := hostfiles.RefuseSecretsAt(ctx, root, pubclass.Nested, host); err != nil {
		return err
	}
	reset()
	_, err := hostfiles.SyncDirAt(ctx, p, root, nil)
	return err
}

func zzRefusalPointer(ctx context.Context, p *hostfiles.Publisher, root, other *os.File, host string) error {
	ptr := &root
	if err := hostfiles.RefuseSecretsAt(ctx, root, pubclass.Nested, host); err != nil {
		return err
	}
	*ptr = other
	_, err := hostfiles.SyncDirAt(ctx, p, root, nil)
	return err
}
