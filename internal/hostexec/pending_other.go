//go:build !linux

package hostexec

import "context"

func currentControllerProcess() (ControllerProcess, error) {
	return ControllerProcess{}, ErrUnsupported
}
func RecoverPending(context.Context, string, string) error { return ErrUnsupported }
