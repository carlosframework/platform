//go:build !linux

package instancectl

import (
	"errors"
	"net"
)

type AuthenticatedPeer struct {
	UID                                uint32
	PID                                int
	ProcessStart, BootID, ControllerID string
}

func AuthenticatePeerTuple(net.Conn, uint32, int, string) (AuthenticatedPeer, error) {
	return AuthenticatedPeer{}, errors.ErrUnsupported
}
