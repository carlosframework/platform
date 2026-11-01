//go:build !unix

package hostfiles

import (
	"context"
	"os"

	"github.com/carlosframework/platform/internal/layout/pubclass"
)

// RefuseSecretsAt needs the no-follow walk, which needs openat: off unix
// it refuses every tree (errNoPublish), so nothing it gates publishes.
func RefuseSecretsAt(ctx context.Context, dir *os.File, l pubclass.Layout, host string) error {
	return errNoPublish
}
