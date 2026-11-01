package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/layout/pubclass"
)

func zzIgnored(ctx context.Context, p *hostfiles.Publisher, host, path string) error {
	x := path
	pubclass.Of(pubclass.Nested, host, host+"/"+x, false)
	return p.Stage(ctx, x, nil, 0600, false)
}
func zzSwallowed(ctx context.Context, p *hostfiles.Publisher, host, path string) error {
	x := path
	if pubclass.Of(pubclass.Nested, host, host+"/"+x, false) != pubclass.App {
		_ = x
	}
	return p.Stage(ctx, x, nil, 0600, false)
}
