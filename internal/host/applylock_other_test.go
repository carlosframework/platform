//go:build !linux

package host

import "testing"

// awaitApplyLockFree has nothing to wait for where the apply lock is not
// supported (flockExclusiveNonblock is errSystemUnsupported).
func awaitApplyLockFree(*testing.T, *systemApplier) {}
