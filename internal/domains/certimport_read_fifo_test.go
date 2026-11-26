//go:build linux || darwin

package domains

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestReadImportedCertRefusesAFIFO: a FIFO named like an entry is refused
// at once, not opened and waited on.
func TestReadImportedCertRefusesAFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, ImportName(simHost)), 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan bool, 1)
	go func() {
		_, _, ok := ReadImportedCert(dir, simHost, time.Now())
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("a FIFO read as an entry")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ReadImportedCert blocked on a FIFO")
	}
}
