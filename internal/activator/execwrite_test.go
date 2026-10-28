package activator

import (
	"os"
	"syscall"
)

// writeExecutable is os.WriteFile for a file a test will exec. It holds
// syscall.ForkLock for reading while the file is open for writing, so no
// other goroutine can fork in that window. Without it, a parallel test's
// fork could inherit the write descriptor and keep it until its child
// execs, and an exec of this file in between fails with ETXTBSY ("text
// file busy", CI 2026-10-27, TestExecBackendStartSidecarGen; Go issue
// 22315).
func writeExecutable(name string, data []byte, perm os.FileMode) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(name, data, perm)
}
