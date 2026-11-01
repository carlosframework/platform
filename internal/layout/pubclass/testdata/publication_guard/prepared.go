package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfiles"
)

func zzPrepared(ctx context.Context, p *hostfiles.Prepared, path string) {
	p.Stage(ctx, path, nil, 0600)
	p.StagePlatform(ctx, hostfiles.EnvItem, nil)
}
func zzRelay(p *hostfiles.Publisher) {
	_ = &hostfiles.PlatformRelay{Name: hostfiles.EnvItem, Stage: p}
}
func zzRelayAssign(r *hostfiles.PlatformRelay) { r.Name = hostfiles.EnvItem }

func zzRelayZero() { _ = new(hostfiles.PlatformRelay) }
