//go:build linux

package release

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func sumOf(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// settledClock moves the cache's clock a minute ahead, so the files a test
// just wrote count as settled.
func settledClock(t *testing.T) {
	t.Helper()
	digestNow = func() time.Time { return time.Now().Add(time.Minute) }
	t.Cleanup(func() { digestNow = time.Now })
}

// A file changed moments before it is hashed is not cached: a rewrite in
// the same clock tick could keep its identity.
func TestFileSHA256CachedDoesNotCacheAFreshFile(t *testing.T) {
	resetDigestCache()
	path := filepath.Join(t.TempDir(), "app")
	if err := os.WriteFile(path, []byte("build one"), 0o755); err != nil {
		t.Fatal(err)
	}
	hashed := 0
	digestHashHook = func() { hashed++ }
	t.Cleanup(func() { digestHashHook = nil })
	for range 2 {
		if _, err := FileSHA256Cached(path); err != nil {
			t.Fatal(err)
		}
	}
	if hashed != 2 {
		t.Fatalf("hashed %d times, want every time for a file not yet settled", hashed)
	}
}

// A staged build is hashed once per file identity, not once per wake: the
// second check of an unchanged file reads none of it.
func TestFileSHA256CachedHashesAnUnchangedFileOnce(t *testing.T) {
	resetDigestCache()
	settledClock(t)
	path := filepath.Join(t.TempDir(), "app")
	if err := os.WriteFile(path, []byte("build one"), 0o755); err != nil {
		t.Fatal(err)
	}
	hashed := 0
	digestHashHook = func() { hashed++ }
	t.Cleanup(func() { digestHashHook = nil })
	for range 3 {
		got, err := FileSHA256Cached(path)
		if err != nil || got != sumOf([]byte("build one")) {
			t.Fatalf("FileSHA256Cached = %q, %v", got, err)
		}
	}
	if hashed != 1 {
		t.Fatalf("hashed %d times, want once", hashed)
	}
}

// Any change to the file is a new identity: rewritten in place (its mtime
// and ctime move, whatever mtime is set back to) or replaced by a rename (a
// new inode). Each is hashed again, so a changed copy is always caught.
func TestFileSHA256CachedSeesEveryChange(t *testing.T) {
	resetDigestCache()
	settledClock(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "app")
	if err := os.WriteFile(path, []byte("build one"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := FileSHA256Cached(path); err != nil {
		t.Fatal(err)
	}
	// In place, same size, mtime put back: ctime still moves.
	st, _ := os.Stat(path)
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(path, []byte("build two"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if got, err := FileSHA256Cached(path); err != nil || got != sumOf([]byte("build two")) {
		t.Fatalf("after an in-place rewrite = %q, %v", got, err)
	}
	// Replaced by rename.
	tmp := filepath.Join(dir, "app.new")
	if err := os.WriteFile(tmp, []byte("build three"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	if got, err := FileSHA256Cached(path); err != nil || got != sumOf([]byte("build three")) {
		t.Fatalf("after a rename = %q, %v", got, err)
	}
}

// VerifyStaged goes through the cache and still refuses a changed copy.
func TestVerifyStagedStillRefusesAChangedCopy(t *testing.T) {
	resetDigestCache()
	settledClock(t)
	path := filepath.Join(t.TempDir(), "app")
	if err := os.WriteFile(path, []byte("build one"), 0o755); err != nil {
		t.Fatal(err)
	}
	id := StagedIdentity{Version: "v1", StagedPath: path, Digest: sumOf([]byte("build one"))}
	if err := VerifyStaged(id); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(path, []byte("tampered!"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := VerifyStaged(id); err == nil {
		t.Fatal("a changed copy verified")
	}
}
