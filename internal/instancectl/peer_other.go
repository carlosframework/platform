//go:build !linux

package instancectl

import (
	"errors"
	"net"
)

func productionPeerOK() func(net.Conn) error {
	return func(net.Conn) error { return errors.ErrUnsupported }
}
func activatedListener() (net.Listener, bool, error) { return nil, false, errors.ErrUnsupported }
func bindControlSocket(string) (net.Listener, error) { return nil, errors.ErrUnsupported }
func ProbeFixturesOK() error                         { return errors.ErrUnsupported }
func statfsBytes(string) (uint64, uint64, error)     { return 0, 0, errors.ErrUnsupported }
