//go:build !linux

package hostexec

import "context"

func ControllerAlive(context.Context, ControllerProcess) error { return ErrUnsupported }
