//go:build !darwin

package launchd

import (
	"errors"
	"net"
)

// Listeners is macOS only: elsewhere there is no launchd to hand over a
// socket.
func Listeners(name string) ([]net.Listener, error) {
	return nil, errors.ErrUnsupported
}
