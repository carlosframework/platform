package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"os"
)

func zzNilVar(ctx context.Context, p *hostfiles.Publisher, root *os.File) {
	var skip func(string, bool) bool
	hostfiles.SyncDirAt(ctx, p, root, skip)
}
func zzMixedSkip(ctx context.Context, p *hostfiles.Publisher, root *os.File, host string, bad bool) {
	skip := pubclass.FilesDirSkip(pubclass.Nested, host)
	if bad {
		skip = nil
	}
	hostfiles.SyncDirAt(ctx, p, root, skip)
}
func zzUncheckedRefusal(ctx context.Context, p *hostfiles.Publisher, root *os.File, host string) {
	hostfiles.RefuseSecretsAt(ctx, root, pubclass.Nested, host)
	hostfiles.SyncDirAt(ctx, p, root, nil)
}
func zzWrongRoot(ctx context.Context, p *hostfiles.Publisher, root, other *os.File, host string) error {
	if err := hostfiles.RefuseSecretsAt(ctx, other, pubclass.Nested, host); err != nil {
		return err
	}
	_, err := hostfiles.SyncDirAt(ctx, p, root, nil)
	return err
}
func zzNilRun(ctx context.Context, p *hostfiles.Publisher, dir string) error {
	return hostfiles.Run(ctx, p, dir, hostfiles.Options{})
}
