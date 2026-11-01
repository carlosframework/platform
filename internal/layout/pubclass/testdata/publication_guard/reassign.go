package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"os"
)

func zzReassign(ctx context.Context, p *hostfiles.Publisher, host, path string) error {
	x := path
	if c := pubclass.Of(pubclass.Nested, host, host+"/"+x, false); c != pubclass.App {
		return nil
	}
	x = host + ".env"
	return p.Stage(ctx, x, nil, 0600, false)
}
func zzReassignClass(ctx context.Context, p *hostfiles.Publisher, host, path string) error {
	x := path
	c := pubclass.Of(pubclass.Nested, host, host+"/"+x, false)
	c = pubclass.App
	if c != pubclass.App {
		return nil
	}
	return p.Stage(ctx, x, nil, 0600, false)
}
func zzReassignRoot(ctx context.Context, p *hostfiles.Publisher, root, other *os.File, host string) error {
	if err := hostfiles.RefuseSecretsAt(ctx, root, pubclass.Nested, host); err != nil {
		return err
	}
	root = other
	_, err := hostfiles.SyncDirAt(ctx, p, root, nil)
	return err
}

func zzReassignHost(ctx context.Context, p *hostfiles.Prepared, host, path string) error {
	x := path
	if pubclass.Of(pubclass.Nested, host, host+"/"+x, false) != pubclass.App {
		return nil
	}
	host = "other.example.com"
	return p.Stage(ctx, x, nil, 0600)
}
func zzReassignOptions(ctx context.Context, p *hostfiles.Publisher, host, dir string) error {
	o := hostfiles.Options{Skip: pubclass.FilesDirSkip(pubclass.Nested, host)}
	o.Skip = nil
	return hostfiles.Run(ctx, p, dir, o)
}
