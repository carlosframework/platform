//go:build !linux

package ops

import (
	"context"
	"time"
)

func compareSleeping(context.Context, string, string, time.Time) imageResult {
	return imageResult{state: imageInvalid}
}
