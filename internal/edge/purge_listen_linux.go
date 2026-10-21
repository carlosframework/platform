//go:build linux

package edge

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
)

// SecureUnixListen binds socketPath as a unix socket reachable only by its
// owner, removing any stale file left behind by a crashed previous instance.
//
// The owner-only guarantee is the whole point of the function and the reason
// it is split out per-OS rather than shimmed at the syscall: a purge socket
// that anyone on the box can connect to hands out exactly the wake-storm
// lever this feature exists to remove. Making that guarantee unrepresentable
// on an OS without umask is safer than making it a no-op there.
//
// On Linux the socket is made 0600 before it is bound: bind creates the
// file with the socket's own mode less the umask, so it appears owner-only
// at socketPath with no window in between. The file is bound where it will
// be served because unixdial checks the path a listener was bound under
// against the path it dialled, so binding elsewhere and renaming is out.
// This replaces setting the process umask to 0177 around the bind: the
// umask belongs to the whole process, so every file and directory any
// other goroutine made in that window lost its group and other bits, and a
// directory lost its execute bit with them (amadan #337). Nothing here
// touches the umask.
func SecureUnixListen(socketPath string) (net.Listener, error) {
	// An abstract address (a leading @) has no file and so no permissions:
	// any uid could connect to it. Refuse it rather than serve it.
	if socketPath == "" || socketPath[0] == '@' {
		return nil, fmt.Errorf("unix socket %q: need a filesystem path, which is what makes it owner-only", socketPath)
	}
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, os.NewSyscallError("socket", err)
	}
	f := os.NewFile(uintptr(fd), socketPath)
	defer f.Close() // net.FileListener holds its own duplicate
	if err := syscall.Fchmod(fd, 0600); err != nil {
		return nil, os.NewSyscallError("fchmod", err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: socketPath}); err != nil {
		return nil, &net.OpError{Op: "listen", Net: "unix", Addr: &net.UnixAddr{Name: socketPath, Net: "unix"}, Err: os.NewSyscallError("bind", err)}
	}
	bound := true
	defer func() {
		if bound {
			os.Remove(socketPath)
		}
	}()
	// The kernel caps the backlog at net.core.somaxconn.
	if err := syscall.Listen(fd, 4096); err != nil {
		return nil, os.NewSyscallError("listen", err)
	}
	// Fail closed if the file came out reachable by group or other: that
	// would mean the kernel ignored the socket's mode, and the window this
	// function exists to close was open.
	fi, err := os.Lstat(socketPath)
	if err != nil {
		return nil, err
	}
	if fi.Mode().Type() != os.ModeSocket || fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("unix socket %s was created %v, not owner-only", socketPath, fi.Mode())
	}
	// The umask can only have taken bits away; give the owner back read
	// and write so it can connect.
	if err := os.Chmod(socketPath, 0600); err != nil {
		return nil, err
	}
	fl, err := net.FileListener(f)
	if err != nil {
		return nil, err
	}
	ln, ok := fl.(*net.UnixListener)
	if !ok {
		fl.Close()
		return nil, fmt.Errorf("unix socket %s: listener is %T, not a unix listener", socketPath, fl)
	}
	// A listener made from a file does not remove its path on Close; one
	// from net.Listen("unix") does, and callers rely on it.
	ln.SetUnlinkOnClose(true)
	bound = false
	return ln, nil
}
