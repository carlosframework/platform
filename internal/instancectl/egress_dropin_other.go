//go:build !linux

package instancectl

import "errors"

// readTrustedDropin reads systemd's runtime drop-ins, which only a linux
// box has; elsewhere it fails, and a start that needs it is refused.
func readTrustedDropin(string, string, string, uint32) ([]byte, error) {
	return nil, errors.New("systemd drop-ins are read on linux only")
}
