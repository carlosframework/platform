//go:build !windows && !linux

package edge

import (
	"errors"
	"net"
	"os"
	"sync"
	"syscall"
)

// listenMu guards the umask-wrapped net.Listen below. Since syscall.Umask is
// process-wide and not per-goroutine, concurrent ListenPurge calls (e.g., in
// carlos agent spawning multiple instances) must serialize around the umask
// change to avoid race windows where the socket is created world-connectable
// before being chmod'd to 0600.
var listenMu sync.Mutex

// SecureUnixListen binds socketPath as a unix socket reachable only by its
// owner, removing any stale file left behind by a crashed previous instance.
//
// The owner-only guarantee is the whole point of the function and the reason
// it is split out per-OS rather than shimmed at the syscall: a purge socket
// that anyone on the box can connect to hands out exactly the wake-storm
// lever this feature exists to remove. Making that guarantee unrepresentable
// on an OS without umask is safer than making it a no-op there.
func SecureUnixListen(socketPath string) (net.Listener, error) {
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	// Create the socket with umask 0177 to prevent a world-connectable race window.
	listenMu.Lock()
	prevUmask := syscall.Umask(0177)
	ln, err := net.Listen("unix", socketPath)
	syscall.Umask(prevUmask)
	listenMu.Unlock()

	if err != nil {
		return nil, err
	}

	// Defensive chmod as backstop (no longer load-bearing, but kept for defense-in-depth).
	if err := os.Chmod(socketPath, 0600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}
