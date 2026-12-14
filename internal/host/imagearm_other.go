//go:build !linux

package host

import (
	"context"
	"errors"
)

func imageWorkerUnits(context.Context) (int, error) {
	return 0, errors.New("the image helper runs only on Linux")
}
