package lease

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// descriptorGuard bounds waitDescriptors. Only a real bug (a descriptor
// that never opens or never closes, such as a snapshot encoder blocked
// on a pipe nobody closed) takes this long.
const descriptorGuard = 30 * time.Second

// waitDescriptors waits until done accepts the number of this process's
// open descriptors on path (Linux: /proc/self/fd), and returns it. A
// litestream snapshot encoder is a goroutine nothing can join: it opens
// and closes the WAL on its own schedule, which a loaded machine can
// stretch, so its tests wait for the descriptor itself, not a short
// window (#810, #1193). The guard fails the test, naming what.
func waitDescriptors(t testing.TB, path, what string, done func(open int) bool) int {
	t.Helper()
	for guard := time.Now().Add(descriptorGuard); ; time.Sleep(10 * time.Millisecond) {
		n := openDescriptors(t, path)
		if done(n) {
			return n
		}
		if time.Now().After(guard) {
			t.Fatalf("%s: %d descriptors on %s after %s", what, n, path, descriptorGuard)
		}
	}
}

// openDescriptors counts this process's open descriptors on path.
func openDescriptors(t testing.TB, path string) int {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, fd := range fds {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name())); err == nil && target == path {
			n++
		}
	}
	return n
}
