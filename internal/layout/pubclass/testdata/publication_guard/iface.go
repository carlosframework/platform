package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfiles"
)

func zzIface(ctx context.Context, p *hostfiles.Publisher) {
	var local interface {
		StagePlatform(context.Context, string, []byte) error
	} = p
	local.StagePlatform(ctx, hostfiles.EnvItem, nil)
	var named hostfiles.PlatformStager = p
	named.StagePlatform(ctx, hostfiles.EnvItem, nil)
}
func zzIfacePrepared(ctx context.Context, p *hostfiles.Prepared, path string) {
	var local interface {
		Stage(context.Context, string, []byte, uint32) error
	} = p
	local.Stage(ctx, path, nil, 0600)
}
