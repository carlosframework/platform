//go:build unix

package proxyproto

import (
	"errors"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// queuedBytes reports whether conn's socket holds unread bytes, without
// reading them and without waiting: one recv with MSG_PEEK|MSG_DONTWAIT on
// the raw descriptor. No read deadline takes part, so how late the caller
// runs cannot hide bytes already queued. known is false when it cannot
// tell (not a socket, or an unexpected error); callers treat that as bytes
// present.
func queuedBytes(conn net.Conn) (queued, known bool) {
	sc, ok := conn.(syscall.Conn)
	if !ok {
		return false, false
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return false, false
	}
	var (
		n    int
		rerr error
	)
	if err := rc.Read(func(fd uintptr) bool {
		var b [1]byte
		n, _, rerr = unix.Recvfrom(int(fd), b[:], unix.MSG_PEEK|unix.MSG_DONTWAIT)
		return true // never wait for readiness
	}); err != nil {
		return false, false
	}
	switch {
	case rerr == nil:
		return n > 0, true // n == 0: the peer closed having sent nothing
	case errors.Is(rerr, unix.EAGAIN), errors.Is(rerr, unix.EWOULDBLOCK):
		return false, true
	}
	return false, false
}
