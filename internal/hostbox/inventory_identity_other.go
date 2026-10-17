//go:build !linux

package hostbox

import "github.com/carlosframework/platform/internal/rootstate"

func CaptureInventoryIdentity(string, string) (rootstate.FileIdentity, error) {
	return rootstate.FileIdentity{}, ErrUnsupported
}
func VerifyInventoryIdentity(string, StopInventoryEntry) error { return ErrUnsupported }
