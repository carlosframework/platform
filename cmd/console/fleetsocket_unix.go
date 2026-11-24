//go:build unix

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"syscall"
)

// openFleetSocket listens on socket when dir is this process's own runtime
// directory: a real directory (not a symlink), owned by our effective uid,
// writable by nobody else. Anything else is no fleet socket, logged once,
// and the console serves TCP only, as it did before the socket existed. A
// socket file left behind by an earlier run of this console is removed
// first; only its owner could have put one there.
func openFleetSocket(dir, socket string, logf func(string, ...any)) net.Listener {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		logf("console: no fleet socket: %s does not exist (root's drop-in gives console.service that runtime directory); serving TCP only", dir)
		return nil
	}
	if err != nil {
		logf("console: no fleet socket: %v; serving TCP only", err)
		return nil
	}
	if reason := fleetSocketDirRefusal(fi, os.Geteuid()); reason != "" {
		logf("console: no fleet socket: %s %s; serving TCP only", dir, reason)
		return nil
	}
	if err := os.Remove(socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		logf("console: no fleet socket: removing a stale %s: %v; serving TCP only", socket, err)
		return nil
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		logf("console: no fleet socket: %v; serving TCP only", err)
		return nil
	}
	// Connecting is not the threat (anyone on the box can reach the TCP
	// listener too); placing a socket here is, and only our user can.
	if err := os.Chmod(socket, 0o666); err != nil {
		ln.Close()
		logf("console: no fleet socket: chmod %s: %v; serving TCP only", socket, err)
		return nil
	}
	logf("console: fleet socket listening on %s", socket)
	return ln
}

// fleetSocketDirRefusal is why fi cannot hold the fleet socket, or "".
func fleetSocketDirRefusal(fi fs.FileInfo, euid int) string {
	if !fi.IsDir() {
		return fmt.Sprintf("is not a directory (%v)", fi.Mode())
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Sprintf("is writable by others (%v)", fi.Mode())
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "has no owner to check"
	}
	if int(st.Uid) != euid {
		return fmt.Sprintf("is owned by uid %d, not this console's %d", st.Uid, euid)
	}
	return ""
}
