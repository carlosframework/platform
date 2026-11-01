package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/release"
)

func zzRawContinue(ctx context.Context, s release.Store, prefix string) (*hostfiles.Publisher, error) {
	return hostfiles.Open(ctx, s, prefix)
}

func zzRawPrepared(s release.Store, prefix string, body []byte, token string) (*hostfiles.Publisher, error) {
	return hostfiles.OpenAt(s, prefix, body, token)
}

func zzRawBaseline(s release.Store, prefix string, base hostfiles.Baseline) (*hostfiles.Publisher, error) {
	return hostfiles.OpenBaseline(s, prefix, base)
}

func zzCopyEscape() any { return hostfiles.NewFromCopy }
