package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfiles"
	"os"
)

var zzStage = hostfiles.SyncDirAt

func zzMySync(context.Context, *hostfiles.Publisher, *os.File, func(string, bool) bool) (hostfiles.SyncStats, error) {
	return hostfiles.SyncStats{}, nil
}
func zzMixedAlias() { zzStage = zzMySync }
func zzMixedAliasCall(ctx context.Context, p *hostfiles.Publisher, root *os.File) {
	zzStage(ctx, p, root, nil)
}

type zzAliasHolder struct {
	stage func(context.Context, string, []byte) error
}

func zzMethodAlias(ctx context.Context, p *hostfiles.Publisher) {
	f := p.StagePlatform
	f(ctx, hostfiles.EnvItem, nil)
}
func zzFieldAlias(ctx context.Context, p *hostfiles.Publisher) {
	h := zzAliasHolder{stage: p.StagePlatform}
	h.stage(ctx, hostfiles.EnvItem, nil)
}
func zzUnknownAlias(f func(context.Context, string, []byte) error) {}
func zzPassAlias(p *hostfiles.Publisher)                           { zzUnknownAlias(p.StagePlatform) }

func zzReturnAlias(p *hostfiles.Publisher) func(context.Context, string, []byte) error {
	return p.StagePlatform
}
func zzSliceAlias(ctx context.Context, p *hostfiles.Publisher) {
	f := []func(context.Context, string, []byte) error{p.StagePlatform}
	f[0](ctx, hostfiles.EnvItem, nil)
}
