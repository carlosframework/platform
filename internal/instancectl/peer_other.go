//go:build !linux

package instancectl

import (
	"errors"
	"net"
)

func productionPeerOK() func(net.Conn) error {
	return func(net.Conn) error { return errors.ErrUnsupported }
}

// EdgeMainPIDPeer refuses every peer off Linux: there is no SO_PEERCRED
// and no systemd to name the edge's main pid.
func EdgeMainPIDPeer() func(net.Conn) error {
	return func(net.Conn) error { return errors.ErrUnsupported }
}

// EdgePeerRuleFor refuses every peer off Linux, as EdgeMainPIDPeer does.
func EdgePeerRuleFor(int, func() (int, error)) func(net.Conn) error {
	return func(net.Conn) error { return errors.ErrUnsupported }
}

func activatedListener() (net.Listener, bool, error) { return nil, false, errors.ErrUnsupported }
func bindControlSocket(string) (net.Listener, error) { return nil, errors.ErrUnsupported }
func ProbeFixturesOK() error                         { return errors.ErrUnsupported }
func statfsBytes(string) (uint64, uint64, error)     { return 0, 0, errors.ErrUnsupported }
