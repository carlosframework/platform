//go:build !linux

package edge

import (
	"errors"
	"net"
)

// unixPeerUID: SO_PEERCRED is Linux's, and so is the console's fleet
// socket; elsewhere no listener is proved, so the socket is never used.
func unixPeerUID(net.Conn) (int, error) {
	return 0, errors.New("listener credentials are not available on this platform")
}
