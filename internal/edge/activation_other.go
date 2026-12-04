//go:build !linux

package edge

import (
	"errors"
	"net"
	"os"
)

// activatedListeners is Linux-only (systemd); elsewhere nothing is ever
// passed, so the edge binds its listeners itself.
func activatedListeners(func(string) string, int, func(uintptr, string) *os.File) (map[string]net.Listener, error) {
	return map[string]net.Listener{}, nil
}

// storeListener is Linux-only (systemd's file-descriptor store).
func storeListener(string, string, net.Listener) error {
	return errors.New("edge: no file-descriptor store on this platform")
}
