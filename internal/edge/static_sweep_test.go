//go:build unix

package edge

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

// tree is a cache entry name as ensureExtracted makes it.
func tree(version string) string { return version + "@" + strings.Repeat("ab", 32) }

// cacheTree makes <cache>/<acct>/<app>/<name>/index.html.
func cacheTree(t *testing.T, cache, acct, app, name string) {
	t.Helper()
	dir := filepath.Join(cache, acct, app, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(name), 0o644); err != nil {
		t.Fatal(err)
	}
}

func pointAt(t *testing.T, cache, acct, app, name string) {
	t.Helper()
	if err := os.Symlink(name, filepath.Join(cache, acct, app, "current")); err != nil {
		t.Fatal(err)
	}
}

// seenLock marks the cache as used by a lock-aware edge before, so this
// start may sweep (first start: sweepStaticCache).
func seenLock(t *testing.T, cache string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(cache, staticLockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// madeCurrentAt dates a tree the way pointCurrent does: its mtime is when it
// last became an app's current tree.
func madeCurrentAt(t *testing.T, cache, acct, app, name string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(cache, acct, app, name), at, at); err != nil {
		t.Fatal(err)
	}
}

func joined(t *testing.T, dir string) string { return strings.Join(entries(t, dir), "|") }

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// recordLocksWork reports whether this platform and filesystem have the
// record lock (static_recordlock_linux.go) the startup set-aside needs since
// #1734: without it the edge sweeps nothing.
func recordLocksWork(t *testing.T) bool {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "probe")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return recordLock(f, true, false) == nil
}

// needRecordLocks skips a test of what the sweep removes where it cannot
// sweep at all (TestStaticStartupSweepSkipsWithoutRecordLocks says so).
func needRecordLocks(t *testing.T) {
	t.Helper()
	if !recordLocksWork(t) {
		t.Skip("no record lock here: the startup sweep is skipped (TestStaticStartupSweepSkipsWithoutRecordLocks)")
	}
}

func sweep(t *testing.T, cache string) {
	t.Helper()
	tr, done := sweepStaticCache(cache)
	lock := tr.lock
	if lock == nil {
		t.Fatal("no serving lock")
	}
	t.Cleanup(func() { lock.Close() })
	<-done
}

// With no other edge holding the cache, every release tree but each app's
// current one and the one current before it (the newest other by mtime) goes, and so does the edge's own debris (a temp extraction,
// an earlier sweep's leftovers) and pre-#253 bare-version trees. Anything
// the sweep does not recognise as its own (an operator's directory, a
// file, a link) is left alone.
func TestStaticStartupSweepKeepsEachAppsCurrentAndPreviousTree(t *testing.T) {
	needRecordLocks(t)
	cache := t.TempDir()
	seenLock(t, cache)
	for i, v := range []string{"v1", "v2", "v3"} {
		cacheTree(t, cache, "bab", "apt", tree(v))
		madeCurrentAt(t, cache, "bab", "apt", tree(v), time.Now().Add(time.Duration(i-10)*time.Minute))
	}
	pointAt(t, cache, "bab", "apt", tree("v3"))
	cacheTree(t, cache, "bab", "apt", ".extract-123")
	cacheTree(t, cache, "bab", "apt", ".sweep-"+tree("v0")+"-17")
	cacheTree(t, cache, "bab", "apt", "v0.5.0-1") // a bare version: left, as an operator's "backup" would be
	cacheTree(t, cache, "bab", "apt", "backup 2026")
	cacheTree(t, cache, "Not An Account", "apt", tree("v1")) // not a valid account: never entered
	if err := os.WriteFile(filepath.Join(cache, "bab", "apt", "note.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cacheTree(t, cache, "bac", "docs", tree("v7"))
	pointAt(t, cache, "bac", "docs", tree("v7"))
	cacheTree(t, cache, "bac", "nolink", tree("v1")) // no current link: the newest tree is the previous one
	cacheTree(t, cache, "bac", "nolink", tree("v0"))
	madeCurrentAt(t, cache, "bac", "nolink", tree("v0"), time.Now().Add(-time.Hour))

	sweep(t, cache)

	if got, want := entries(t, filepath.Join(cache, "bab", "apt")), []string{"backup 2026", "current", "note.txt", "v0.5.0-1", tree("v2"), tree("v3")}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("bab/apt = %v, want %v", got, want)
	}
	if got, want := entries(t, filepath.Join(cache, "bac", "docs")), []string{"current", tree("v7")}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("bac/docs = %v, want %v", got, want)
	}
	if got := joined(t, filepath.Join(cache, "bac", "nolink")); got != tree("v1") {
		t.Errorf("bac/nolink = %v, want only the newest tree", got)
	}
	if got := entries(t, filepath.Join(cache, "Not An Account", "apt")); len(got) != 1 {
		t.Errorf("an invalid account's directory was entered: %v", got)
	}
}

// A release may be named like the edge's debris (.extract-x, .sweep-x-1
// are valid version names). Its tree is a release tree, recognised by its
// @digest, and is never taken for debris: kept when current, renamed out
// of reach before it is removed otherwise.
func TestStaticStartupSweepNeverTakesAReleaseForDebris(t *testing.T) {
	needRecordLocks(t)
	cache := t.TempDir()
	seenLock(t, cache)
	cacheTree(t, cache, "bab", "a", tree(".sweep-x-1"))
	pointAt(t, cache, "bab", "a", tree(".sweep-x-1"))
	cacheTree(t, cache, "bab", "b", tree(".extract-9"))
	madeCurrentAt(t, cache, "bab", "b", tree(".extract-9"), time.Now().Add(-time.Hour))
	cacheTree(t, cache, "bab", "b", tree("v1")) // the previous tree
	cacheTree(t, cache, "bab", "b", tree("v2"))
	pointAt(t, cache, "bab", "b", tree("v2"))

	tr, done := sweepStaticCache(cache)
	defer tr.lock.Close()
	// Before the background removal ends, the non-current release is
	// already gone from its own name: nothing can select it.
	if _, err := os.Stat(filepath.Join(cache, "bab", "b", tree(".extract-9"))); !os.IsNotExist(err) {
		t.Errorf("a non-current release tree was still at its own name after the sweep returned: %v", err)
	}
	<-done
	if got := entries(t, filepath.Join(cache, "bab", "a")); strings.Join(got, "|") != tree(".sweep-x-1")+"|current" {
		t.Errorf("bab/a = %v, want the current release kept", got)
	}
	if got := entries(t, filepath.Join(cache, "bab", "b")); strings.Join(got, "|") != "current|"+tree("v1")+"|"+tree("v2") {
		t.Errorf("bab/b = %v", got)
	}
}

// The first lock-aware edge on a cache creates the lock file and sweeps
// nothing: an edge from before this change may still be serving from it
// without taking the lock. From the next start on, every edge using the
// cache is known to take it.
func TestStaticStartupSweepFirstStartOnlyCreatesTheLock(t *testing.T) {
	cache := t.TempDir()
	cacheTree(t, cache, "bab", "apt", tree("v0"))
	cacheTree(t, cache, "bab", "apt", tree("v1"))
	cacheTree(t, cache, "bab", "apt", tree("v2"))
	pointAt(t, cache, "bab", "apt", tree("v2"))
	sweep(t, cache)
	if got := entries(t, filepath.Join(cache, "bab", "apt")); len(got) != 4 {
		t.Errorf("bab/apt = %v, want nothing swept on the first lock-aware start", got)
	}
	if _, err := os.Stat(filepath.Join(cache, staticLockName)); err != nil {
		t.Fatalf("no lock file: %v", err)
	}
}

// Another edge process serving from the same cache holds its lock: the
// sweep does nothing, and still returns a shared lock for this process.
func TestStaticStartupSweepSkipsWhileAnotherEdgeServes(t *testing.T) {
	cache := t.TempDir()
	cacheTree(t, cache, "bab", "apt", tree("v0"))
	cacheTree(t, cache, "bab", "apt", tree("v1"))
	cacheTree(t, cache, "bab", "apt", tree("v2"))
	pointAt(t, cache, "bab", "apt", tree("v2"))
	seenLock(t, cache)
	other, err := os.OpenFile(filepath.Join(cache, staticLockName), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	sweep(t, cache)
	if got := entries(t, filepath.Join(cache, "bab", "apt")); len(got) != 4 {
		t.Errorf("bab/apt = %v, want everything kept while another edge serves", got)
	}
}

// This process's lock is shared once the sweep is done: a second edge
// starting beside it cannot sweep either.
func TestStaticStartupSweepLeavesASharedLock(t *testing.T) {
	cache := t.TempDir()
	seenLock(t, cache)
	sweep(t, cache)
	probe, err := os.OpenFile(filepath.Join(cache, staticLockName), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	if err := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		t.Fatal("an exclusive lock was granted while this edge serves")
	}
	if err := syscall.Flock(int(probe.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatalf("a second edge could not share the lock: %v", err)
	}
}

// Where there is no record lock (#1734 R8, R17), the startup sweep removes
// nothing, even with the cache to itself: no exclusion holds after the bind.
// The positive cases above run only where the lock works.
func TestStaticStartupSweepSkipsWithoutRecordLocks(t *testing.T) {
	if recordLocksWork(t) {
		t.Skip("record locks work here: the sweep's removals are tested above")
	}
	cache := t.TempDir()
	seenLock(t, cache)
	for _, v := range []string{"v0", "v1", "v2"} {
		cacheTree(t, cache, "bab", "apt", tree(v))
	}
	pointAt(t, cache, "bab", "apt", tree("v2"))
	sweep(t, cache)
	if got := entries(t, filepath.Join(cache, "bab", "apt")); len(got) != 4 {
		t.Errorf("bab/apt = %v, want nothing swept without a record lock", got)
	}
}
