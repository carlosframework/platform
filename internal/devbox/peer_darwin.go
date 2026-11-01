//go:build darwin

package devbox

import (
	"errors"
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// xucredVersion is XUCRED_VERSION from <sys/ucred.h>, the only layout of
// struct xucred the kernel writes. x/sys/unix does not export it.
const xucredVersion = 0

// PeerUID returns the uid of the process at the other end of a Unix socket,
// as the kernel recorded it at connect time (LOCAL_PEERCRED, macOS's
// SO_PEERCRED). Any other kind of connection, or credentials in a layout
// this code does not know, is an error: no uid, no identity. Uid 0 is a uid
// like any other.
func PeerUID(c net.Conn) (uint32, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errors.New("devbox: not a unix connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Xucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if cerr != nil {
		return 0, cerr
	}
	if cred == nil {
		return 0, errors.New("devbox: no peer credentials")
	}
	if cred.Version != xucredVersion {
		return 0, fmt.Errorf("devbox: peer credentials in xucred version %d, want %d", cred.Version, xucredVersion)
	}
	return cred.Uid, nil
}
