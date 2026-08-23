//go:build windows

package edge

import (
	"errors"
	"net"
)

// secureUnixListen has no Windows implementation, and that is deliberate.
//
// Windows is a CLIENT target for carlos: the CLI is the same binary as the
// box agent, so the whole edge package must COMPILE there, but no part of it
// runs. Recent Windows does support AF_UNIX, which is precisely the hazard —
// a listener would bind and serve while the umask that makes it owner-only
// does not exist, quietly downgrading a security property into a no-op on
// the one platform nobody here can test. An error at the boundary keeps the
// guarantee honest. ListenPurge's caller (internal/activator/backend_exec.go)
// already treats a failure here as "no purge listener".
func secureUnixListen(socketPath string) (net.Listener, error) {
	return nil, errors.New("purge listeners need a unix socket with owner-only permissions; not supported on windows")
}
