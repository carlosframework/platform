package host

import (
	"context"
	"github.com/carlosframework/platform/internal/hostfiles"
	"os"
)

func zzWrapper(ctx context.Context, p *hostfiles.Publisher, root *os.File, skip func(string, bool) bool) {
	hostfiles.SyncDirAt(ctx, p, root, skip)
}
