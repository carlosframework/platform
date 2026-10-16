//go:build !linux

package host

import "testing"

func servingRecoveryFilesystem(t *testing.T, _ string) (string, *servingParkRuntime) {
	t.Helper()
	t.Skip("serving directory verification requires Linux")
	return "", nil
}
