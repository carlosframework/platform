//go:build !linux

package inferencebox

import (
	"errors"
	"net"
)

// peerUID has no SO_PEERCRED to read off Linux, so no peer has an
// identity and the control socket refuses every request. The gateway
// runs only on a Linux platform box.
func peerUID(net.Conn) (uint32, error) {
	return 0, errors.ErrUnsupported
}
