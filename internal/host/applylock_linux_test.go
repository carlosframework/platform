//go:build linux

package host

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

// awaitApplyLockFree waits until nothing holds a's apply lock any more.
//
// An apply closes its lock when it returns, but a parallel test that forked
// while the lock was open has a copy of that descriptor in its child until
// the child execs, and the flock stays held through the copy. On a loaded
// runner that lasts long enough for the next locker in this test to be
// refused: "an update is running on this box ... resource temporarily
// unavailable" (TestInstallChannelPolicyRefusals, CI 2026-10-26 and
// 2026-10-27). The probe unlocks explicitly before closing, so a fork that
// copies its own descriptor cannot hold the lock in turn.
func awaitApplyLockFree(t *testing.T, a *systemApplier) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		f, err := os.OpenFile(a.lockPath(), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			err = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		f.Close()
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the apply lock %s is still held 10s after the apply returned", a.lockPath())
		}
		time.Sleep(time.Millisecond)
	}
}
