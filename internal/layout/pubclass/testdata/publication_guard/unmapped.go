package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/layout/pubclass"
)

func zzUnmapped(ctx context.Context, p *hostfiles.Publisher, q *hostfiles.Prepared, host string) error {
	x := "instance.key"
	if pubclass.Of(pubclass.Nested, host, x, false) != pubclass.App {
		return nil
	}
	if err := p.Stage(ctx, x, nil, 0600, false); err != nil {
		return err
	}
	return q.Stage(ctx, x, nil, 0600)
}
