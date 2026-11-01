//go:build !linux && !darwin

package devbox

import (
	"errors"
	"net"
)

// PeerUID is Linux and macOS only: elsewhere there is no SO_PEERCRED or
// LOCAL_PEERCRED, so no caller has an identity and the registrar refuses
// every request.
func PeerUID(c net.Conn) (uint32, error) {
	return 0, errors.ErrUnsupported
}
