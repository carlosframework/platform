//go:build linux

package edge

import (
	"errors"
	"net"

	"golang.org/x/sys/unix"
)

// unixPeerUID is the uid the kernel recorded for the other end of a unix
// stream connection: for a connection the edge dialled, the process that
// created the listening socket (SO_PEERCRED).
func unixPeerUID(c net.Conn) (int, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a unix connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) { cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil {
		return 0, err
	}
	if credErr != nil {
		return 0, credErr
	}
	return int(cred.Uid), nil
}
