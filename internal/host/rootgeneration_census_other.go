//go:build !linux

package host

import (
	"context"
	"os"
)

func productionGenerationKernelCensus(context.Context) (string, string, error) {
	return "", "", os.ErrPermission
}
