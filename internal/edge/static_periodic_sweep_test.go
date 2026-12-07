//go:build linux

// Running sweeps need the record lock, which only Linux has
// (static_recordlock_linux.go).

package edge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// openTrees is a started edge's view of cache: the startup sweep has run
// (the lock file existed, so this start was allowed to sweep).
func openTrees(t *testing.T, cache string) *staticTrees {
	t.Helper()
	seenLock(t, cache)
	tr, done := sweepStaticCache(cache)
	<-done
	if tr.lock == nil {
		t.Fatal("no serving lock")
	}
	t.Cleanup(func() { tr.lock.Close() })
	return tr
}

// The 2026-11-08 annie outage: the edge ran for a day while eight apt
// releases shipped, and only a restart swept. A running edge now sweeps by
// itself, keeping each app's current tree, the one current before it, and
// any tree a live handler still serves (another channel of the same app
// shares the app directory and its one current link).
func TestStaticPeriodicSweepKeepsCurrentPreviousAndServed(t *testing.T) {
	cache := t.TempDir()
	tr := openTrees(t, cache)
	base := time.Now().Add(-time.Hour)
	for i, v := range []string{"v1", "v2", "v3", "v4", "v5"} {
		cacheTree(t, cache, "bab", "apt", tree(v))
		madeCurrentAt(t, cache, "bab", "apt", tree(v), base.Add(time.Duration(i)*time.Minute))
	}
	pointAt(t, cache, "bab", "apt", tree("v5"))
	beta := &staticSite{acct: "bab", app: "apt", cacheDir: cache}
	beta.serving.Store(new(tree("v2")))
	tr.register(beta)

	tr.sweepOnce()

	if got, want := joined(t, filepath.Join(cache, "bab", "apt")), strings.Join([]string{"current", tree("v2"), tree("v4"), tree("v5")}, "|"); got != want {
		t.Errorf("bab/apt = %v, want %v (current, previous, and the tree a live handler serves)", got, want)
	}
	runtime.KeepAlive(beta)
}

// A handler choosing a tree (resolving, extracting, swapping current) holds
// its app directory out of the sweep, so a tree it found on disk cannot be
// set aside between its check and its swap, and its temp extraction is not
// taken for debris.
func TestStaticPeriodicSweepSkipsAnAppMidResolve(t *testing.T) {
	cache := t.TempDir()
	tr := openTrees(t, cache)
	for _, v := range []string{"v1", "v2", "v3"} {
		cacheTree(t, cache, "bab", "apt", tree(v))
	}
	cacheTree(t, cache, "bab", "apt", ".extract-42")
	pointAt(t, cache, "bab", "apt", tree("v3"))
	appDir := filepath.Join(cache, "bab", "apt")

	done := tr.begin(appDir)
	tr.sweepOnce()
	if got := entries(t, appDir); len(got) != 5 {
		t.Errorf("bab/apt = %v, want nothing swept while a handler resolves there", got)
	}
	done()
	tr.sweepOnce()
	if got := entries(t, appDir); len(got) != 3 {
		t.Errorf("bab/apt = %v, want current + previous once the resolve is done", got)
	}
}

// Another edge using the cache (one that started beside this one) makes
// the running edge sweep nothing. The refused attempt drops nothing either:
// once the other edge has gone, no third may take the cache exclusively,
// at start (flock) or for a running sweep (the record lock).
func TestStaticPeriodicSweepSkipsWhileAnotherEdgeServesAndKeepsItsLocks(t *testing.T) {
	cache := t.TempDir()
	tr := openTrees(t, cache)
	for _, v := range []string{"v1", "v2", "v3"} {
		cacheTree(t, cache, "bab", "apt", tree(v))
	}
	pointAt(t, cache, "bab", "apt", tree("v3"))
	other, done := sweepStaticCache(cache)
	<-done
	if other.periodic {
		t.Fatal("an edge that started beside another may sweep while running")
	}

	tr.sweepOnce()

	if got := entries(t, filepath.Join(cache, "bab", "apt")); len(got) != 4 {
		t.Errorf("bab/apt = %v, want everything kept while another edge serves", got)
	}
	other.lock.Close()
	probe, err := os.OpenFile(filepath.Join(cache, staticLockName), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	if err := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		t.Fatal("the running edge lost its shared flock after a refused sweep")
	}
	if err := recordLock(probe, false, false); err == nil {
		t.Fatal("the running edge lost its shared record lock after a refused sweep")
	}
	// With the other edge gone, the running one sweeps again.
	tr.sweepOnce()
	if got := entries(t, filepath.Join(cache, "bab", "apt")); len(got) != 3 {
		t.Errorf("bab/apt = %v, want current + previous once the other edge has gone", got)
	}
}

// A request holds the tree it was given until it is done: a handler that
// swaps twice meanwhile no longer names it, and it is neither current nor
// previous, but a sweep leaves it.
func TestStaticPeriodicSweepKeepsATreeARequestHolds(t *testing.T) {
	cache := t.TempDir()
	tr := openTrees(t, cache)
	for i, v := range []string{"v1", "v2", "v3"} {
		cacheTree(t, cache, "bab", "apt", tree(v))
		madeCurrentAt(t, cache, "bab", "apt", tree(v), time.Now().Add(time.Duration(i-10)*time.Minute))
	}
	pointAt(t, cache, "bab", "apt", tree("v3"))
	release := tr.pin(filepath.Join(cache, "bab", "apt", tree("v1")))

	tr.sweepOnce()
	if got := entries(t, filepath.Join(cache, "bab", "apt")); len(got) != 4 {
		t.Errorf("bab/apt = %v, want the held tree kept", got)
	}
	release()
	tr.sweepOnce()
	if got := joined(t, filepath.Join(cache, "bab", "apt")); got != "current|"+tree("v2")+"|"+tree("v3") {
		t.Errorf("bab/apt = %v, want the tree swept once the request is done", got)
	}
}

// The previous tree is chosen before the trees handlers serve are set
// apart: a handler serving the previous tree keeps no third one.
func TestStaticPeriodicSweepPreviousIsChosenFromEveryTree(t *testing.T) {
	cache := t.TempDir()
	tr := openTrees(t, cache)
	for i, v := range []string{"v1", "v2", "v3"} {
		cacheTree(t, cache, "bab", "apt", tree(v))
		madeCurrentAt(t, cache, "bab", "apt", tree(v), time.Now().Add(time.Duration(i-10)*time.Minute))
	}
	pointAt(t, cache, "bab", "apt", tree("v3"))
	beta := &staticSite{acct: "bab", app: "apt", cacheDir: cache}
	beta.serving.Store(new(tree("v2")))
	tr.register(beta)

	tr.sweepOnce()

	if got := joined(t, filepath.Join(cache, "bab", "apt")); got != "current|"+tree("v2")+"|"+tree("v3") {
		t.Errorf("bab/apt = %v, want v1 swept", got)
	}
	runtime.KeepAlive(beta)
}

// The first lock-aware start may share the cache with an edge that takes no
// lock, for the whole of its life: it never sweeps, at start or later.
func TestStaticPeriodicSweepNeverOnTheFirstLockAwareStart(t *testing.T) {
	cache := t.TempDir()
	tr, done := sweepStaticCache(cache)
	<-done
	defer tr.lock.Close()
	for _, v := range []string{"v1", "v2", "v3"} {
		cacheTree(t, cache, "bab", "apt", tree(v))
	}
	pointAt(t, cache, "bab", "apt", tree("v3"))
	tr.sweepOnce()
	if got := entries(t, filepath.Join(cache, "bab", "apt")); len(got) != 4 {
		t.Errorf("bab/apt = %v, want nothing swept by the first lock-aware edge", got)
	}
}

// The edge knows the size of the largest tree it keeps: the disk alert
// leaves room for two of them above the cold-wake floor.
func TestStaticTreesMeasureTheLargestKeptTree(t *testing.T) {
	cache := t.TempDir()
	tr := openTrees(t, cache)
	if got := tr.Largest(); got != 0 {
		t.Fatalf("empty cache: largest = %d", got)
	}
	for _, v := range []string{"v1", "v2"} {
		cacheTree(t, cache, "bab", "apt", tree(v))
	}
	big := filepath.Join(cache, "bab", "apt", tree("v1"), "pool.deb")
	if err := os.WriteFile(big, make([]byte, 5000), 0o644); err != nil {
		t.Fatal(err)
	}
	pointAt(t, cache, "bab", "apt", tree("v2"))
	cacheTree(t, cache, "bac", "docs", tree("v9"))
	pointAt(t, cache, "bac", "docs", tree("v9"))

	tr.sweepOnce()

	// v1 = index.html (its own name, 66 bytes) + 5000.
	if got, want := tr.Largest(), int64(len(tree("v1"))+5000); got != want {
		t.Errorf("largest = %d, want %d", got, want)
	}
}

// End to end through the serving handler: releases promoted one after
// another leave the two newest on disk after a sweep, the site keeps
// serving, every swap asks for a sweep, a request's tree outlives swaps
// while it is answered, and a rollback to a swept release extracts it
// again.
func TestStaticPeriodicSweepThroughTheHandler(t *testing.T) {
	storeRoot := filepath.Join(t.TempDir(), "store")
	store := release.NewDirStore(storeRoot)
	priv, pub := testKeys(t)
	cache := filepath.Join(t.TempDir(), "cache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	tr := openTrees(t, cache)

	rt := registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "stable", Status: "ready"}
	h := newStaticHandler(rt, store, pub, cache).(*staticSite)
	h.recheck = 0
	h.trees = tr
	tr.register(h)
	srv := httptest.NewServer(h)
	defer srv.Close()

	for _, v := range []string{"v1", "v2", "v3", "v4"} {
		shipSite(t, store, "site", v, map[string]string{"index.html": "home " + v})
		if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "stable", v); err != nil {
			t.Fatalf("Promote %s: %v", v, err)
		}
		if code, body := getPath(t, srv.URL, "site.example.com", "/"); code != http.StatusOK || body != "home "+v {
			t.Fatalf("GET / after %s = %d %q", v, code, body)
		}
		select {
		case <-tr.kick:
		default:
			t.Fatalf("the swap to %s asked for no sweep", v)
		}
		time.Sleep(20 * time.Millisecond) // mtimes order the trees
	}

	// A request that took v4's tree is still being answered while v5 and v6
	// ship and a sweep runs: its tree stays until it is done.
	held, err := h.currentDir(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"v5", "v6"} {
		shipSite(t, store, "site", v, map[string]string{"index.html": "home " + v})
		if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "stable", v); err != nil {
			t.Fatalf("Promote %s: %v", v, err)
		}
		if code, body := getPath(t, srv.URL, "site.example.com", "/"); code != http.StatusOK || body != "home "+v {
			t.Fatalf("GET / after %s = %d %q", v, code, body)
		}
		time.Sleep(20 * time.Millisecond)
	}
	tr.sweepOnce()
	if _, err := os.Stat(filepath.Join(held.dir, "index.html")); err != nil {
		t.Fatalf("a held tree was swept: %v", err)
	}
	held.release()

	tr.sweepOnce()

	appDir := filepath.Join(cache, h.acct, "site")
	var trees []string
	for _, n := range entries(t, appDir) {
		if m := siteTreeName.FindStringSubmatch(n); m != nil {
			trees = append(trees, m[1])
		}
	}
	if got := strings.Join(trees, ","); got != "v5,v6" {
		t.Errorf("trees after the sweep = %s, want v5,v6", got)
	}
	if code, body := getPath(t, srv.URL, "site.example.com", "/"); code != http.StatusOK || body != "home v6" {
		t.Fatalf("GET / after the sweep = %d %q", code, body)
	}
	if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "stable", "v1"); err != nil {
		t.Fatalf("Promote v1 again: %v", err)
	}
	if code, body := getPath(t, srv.URL, "site.example.com", "/"); code != http.StatusOK || body != "home v1" {
		t.Fatalf("GET / after rolling back to a swept release = %d %q", code, body)
	}
}

// Must-answer 2 (#1734, D6; R8): before the bind only the static cache's
// lock is taken; the startup sweep's enumeration and set-aside run once the
// edge serves, as the running sweep (under the record lock). With one app's
// set-aside held INSIDE its directory work (its app lock held), another
// app's static site answers, and the sweep then finishes.
func TestStaticStartupSetAsideRunsAfterServingWhileTheEdgeAnswers(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	seenLock(t, cache)
	for i, v := range []string{"v1", "v2", "v3"} {
		cacheTree(t, cache, "bab", "apt", tree(v))
		madeCurrentAt(t, cache, "bab", "apt", tree(v), time.Now().Add(time.Duration(i-10)*time.Minute))
	}
	pointAt(t, cache, "bab", "apt", tree("v3"))
	appDir := filepath.Join(cache, "bab", "apt")

	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	priv, pub := testKeys(t)
	shipSite(t, store, "site", "v1", map[string]string{"index.html": "via the edge"})
	if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "canary/x", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()

	e.EnableStatic(store, pub, cache)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if got := entries(t, appDir); len(got) != 4 {
		t.Fatalf("bab/apt = %v: the startup sweep set trees aside before the edge served", got)
	}
	entered, release, swept := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.staticTrees.seam = func(dir string) {
		if dir == "" {
			close(swept)
			return
		}
		once.Do(func() { close(entered) })
		<-release
	}
	e.servingStarted()
	<-entered
	if code, body := getHost(t, srv.URL, "site.example.com"); code != http.StatusOK || body != "via the edge" {
		t.Fatalf("while the set-aside is held the edge answered %d %q", code, body)
	}
	close(release)
	<-swept
	if got, want := joined(t, appDir), strings.Join([]string{"current", tree("v2"), tree("v3")}, "|"); got != want {
		t.Fatalf("bab/apt = %v after the startup sweep, want %v", got, want)
	}
}
