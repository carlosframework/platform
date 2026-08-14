package edge

import (
	"os"
	"testing"
)

// tmpSockDir returns a directory to build a unix socket path under, short
// enough that the result fits sockaddr_un.sun_path — 104 bytes on macOS,
// 108 on Linux. bind(2) measures the string it is handed, and overflowing
// the field fails with EINVAL, surfacing as "bind: invalid argument" long
// before any code in this package runs.
//
// t.TempDir() is NOT short enough to build a socket path under, and that is
// not a per-machine quirk: its path is $TMPDIR/<TestName><digits>/NNN, so
// the test's own NAME is part of the budget. On macOS $TMPDIR is a ~49-byte
// per-user path in /var/folders, which leaves ~40 bytes for a test name and
// a socket file — and this package's socket tests are named things like
// TestPurgeHostHeaderScrubbedFromRequestOverUnixSocket. Every one of them
// failed on a stock Mac. internal/activator learned the same lesson in
// tmpSock; this is that fix for the tests here.
//
// Sockets go in a directory rather than straight in $TMPDIR because several
// callers assert on the socket FILE (its mode, its removal on Close), which
// wants a directory nothing else writes to.
func tmpSockDir(t *testing.T) string {
	t.Helper()
	// "cs" and not something descriptive: the prefix is spent from the same
	// ~104-byte budget as everything else in the path.
	dir, err := os.MkdirTemp("", "cs")
	if err != nil {
		t.Fatalf("socket dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}
