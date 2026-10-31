//go:build !linux

package devbox

import (
	"errors"
	"net"
)

// PeerUID is Linux only: elsewhere there is no SO_PEERCRED, so no caller has
// an identity and the registrar refuses every request.
func PeerUID(c net.Conn) (uint32, error) {
	return 0, errors.ErrUnsupported
}
