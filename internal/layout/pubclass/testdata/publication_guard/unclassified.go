package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/layout/pubclass"
)

func zzUnclassified(ctx context.Context, p *hostfiles.Publisher, host, path, other string) error {
	x := path
	if c := pubclass.Of(pubclass.Nested, host, host+"/"+x, false); c != pubclass.App {
		return nil
	}
	if err := p.Stage(ctx, x, nil, 0600, false); err != nil {
		return err
	}
	y := other
	return p.Stage(ctx, y, nil, 0600, false)
}
func zzNondominating(ctx context.Context, p *hostfiles.Publisher, host, path string, check bool) error {
	x := path
	if check {
		if pubclass.Of(pubclass.Nested, host, host+"/"+x, false) != pubclass.App {
			return nil
		}
	}
	return p.Stage(ctx, x, nil, 0600, false)
}
func zzBypass(ctx context.Context, p *hostfiles.Publisher, host, path string, bypass bool) error {
	x := path
	if bypass {
		goto stage
	}
	if pubclass.Of(pubclass.Nested, host, host+"/"+x, false) != pubclass.App {
		return nil
	}
stage:
	return p.Stage(ctx, x, nil, 0600, false)
}
func zzWrongBreak(ctx context.Context, p *hostfiles.Publisher, host, path string) error {
	x := path
	for {
		if pubclass.Of(pubclass.Nested, host, host+"/"+x, false) != pubclass.App {
			break
		}
		break
	}
	return p.Stage(ctx, x, nil, 0600, false)
}

func zzWrongInventoryPath(ctx context.Context, p *hostfiles.Prepared, host, path string) error {
	x := path
	if pubclass.Of(pubclass.Nested, host, "unrelated/"+x, false) != pubclass.App {
		return nil
	}
	return p.Stage(ctx, x, nil, 0600)
}
