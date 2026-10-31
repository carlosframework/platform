package edge

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// localTree writes files under <root>/<app>/<name>/ and returns the tree dir.
func localTree(t *testing.T, root, app, name string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(root, app, name)
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// pointCurrent swaps <root>/<app>/current onto name the way the registrar
// does: a new symlink beside it, renamed over it.
func pointCurrent(t *testing.T, root, app, name string) {
	t.Helper()
	cur := filepath.Join(root, app, "current")
	tmp := cur + ".new"
	os.Remove(tmp)
	if err := os.Symlink(name, tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, cur); err != nil {
		t.Fatal(err)
	}
}

func localGet(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", "http://shop.example.com/", nil)
	req.URL.Path = path
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestLocalStaticServesCurrentTree(t *testing.T) {
	root := t.TempDir()
	localTree(t, root, "shop", "t1", map[string]string{"index.html": "hello t1"})
	pointCurrent(t, root, "shop", "t1")
	h := newLocalStaticHandler(registry.Route{Kind: "static", App: "shop"}, root)
	rec := localGet(t, h, "/")
	if rec.Code != 200 || rec.Body.String() != "hello t1" {
		t.Fatalf("GET / = %d %q, want 200 %q", rec.Code, rec.Body.String(), "hello t1")
	}
}

func TestLocalStaticAppliesHeaders(t *testing.T) {
	root := t.TempDir()
	localTree(t, root, "shop", "t1", map[string]string{
		"index.html": "x",
		"_headers":   "/*\n  Access-Control-Allow-Origin: *\n",
	})
	pointCurrent(t, root, "shop", "t1")
	h := newLocalStaticHandler(registry.Route{Kind: "static", App: "shop"}, root)
	rec := localGet(t, h, "/")
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want * (headers %v)", got, rec.Header())
	}
}

func TestLocalStaticFollowsSwap(t *testing.T) {
	root := t.TempDir()
	localTree(t, root, "shop", "t1", map[string]string{
		"index.html": "one",
		"_headers":   "/*\n  Cache-Control: max-age=60\n",
	})
	localTree(t, root, "shop", "t2", map[string]string{
		"index.html": "two",
		"_headers":   "/*\n  Cache-Control: max-age=120\n",
	})
	pointCurrent(t, root, "shop", "t1")
	h := newLocalStaticHandler(registry.Route{Kind: "static", App: "shop"}, root)
	if rec := localGet(t, h, "/"); rec.Body.String() != "one" || rec.Header().Get("Cache-Control") != "max-age=60" {
		t.Fatalf("before swap: %q %q", rec.Body.String(), rec.Header().Get("Cache-Control"))
	}
	pointCurrent(t, root, "shop", "t2")
	rec := localGet(t, h, "/")
	if rec.Body.String() != "two" || rec.Header().Get("Cache-Control") != "max-age=120" {
		t.Fatalf("after swap: %q %q, want two/max-age=120", rec.Body.String(), rec.Header().Get("Cache-Control"))
	}
	// The registrar deletes the old tree once the swap is done; the next
	// request must not care.
	if err := os.RemoveAll(filepath.Join(root, "shop", "t1")); err != nil {
		t.Fatal(err)
	}
	if rec := localGet(t, h, "/"); rec.Code != 200 || rec.Body.String() != "two" {
		t.Fatalf("after old tree removed: %d %q", rec.Code, rec.Body.String())
	}
}

func TestLocalStaticMissingIs404(t *testing.T) {
	root := t.TempDir()
	h := newLocalStaticHandler(registry.Route{Kind: "static", App: "shop"}, root)
	if rec := localGet(t, h, "/"); rec.Code != http.StatusNotFound {
		t.Fatalf("no current: %d, want 404", rec.Code)
	}
	// A dangling link (the tree was deleted under it) is the same answer.
	if err := os.MkdirAll(filepath.Join(root, "shop"), 0o755); err != nil {
		t.Fatal(err)
	}
	pointCurrent(t, root, "shop", "gone")
	if rec := localGet(t, h, "/"); rec.Code != http.StatusNotFound {
		t.Fatalf("dangling current: %d, want 404", rec.Code)
	}
}

func TestLocalStaticRefusesDotDot(t *testing.T) {
	root := t.TempDir()
	localTree(t, root, "shop", "t1", map[string]string{"index.html": "x"})
	pointCurrent(t, root, "shop", "t1")
	h := newLocalStaticHandler(registry.Route{Kind: "static", App: "shop"}, root)
	if rec := localGet(t, h, "/../x"); rec.Code != http.StatusBadRequest {
		t.Fatalf("GET /../x = %d, want 400", rec.Code)
	}
}

// TestLocalStaticSwapReplacesCachedTarget: each swap replaces the one parsed
// rule set with the new target's, so after a run of swaps the cache holds
// the latest target, not one entry per snapshot ever served.
func TestLocalStaticSwapReplacesCachedTarget(t *testing.T) {
	root := t.TempDir()
	h := newLocalStaticHandler(registry.Route{Kind: "static", App: "shop"}, root).(*localStatic)
	for _, n := range []string{"t1", "t2", "t3"} {
		localTree(t, root, "shop", n, map[string]string{"index.html": n, "_headers": "/*\n  Cache-Control: max-age=" + n[1:] + "0\n"})
		pointCurrent(t, root, "shop", n)
		if rec := localGet(t, h, "/"); rec.Header().Get("Cache-Control") != "max-age="+n[1:]+"0" {
			t.Fatalf("%s: Cache-Control = %q", n, rec.Header().Get("Cache-Control"))
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !strings.HasSuffix(h.target, "t3") {
		t.Fatalf("cached target = %q, want the latest", h.target)
	}
}

// TestLocalStaticRouteThroughEdge: staticHandlerFor hands a static route to
// the local tree when WithLocalStatic is set, with no store configured.
func TestLocalStaticRouteThroughEdge(t *testing.T) {
	root := t.TempDir()
	localTree(t, root, "shop", "t1", map[string]string{"index.html": "via edge"})
	pointCurrent(t, root, "shop", "t1")
	e, err := New(openReg(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	WithLocalStatic(root)(e)
	rec := localGet(t, e.staticHandlerFor(registry.Route{Kind: "static", App: "shop"}), "/")
	if rec.Code != 200 || rec.Body.String() != "via edge" {
		t.Fatalf("GET / = %d %q", rec.Code, rec.Body.String())
	}
}

func TestStoreStaticUnchangedWithoutLocalRoot(t *testing.T) {
	e, err := New(openReg(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := localGet(t, e.staticHandlerFor(registry.Route{Kind: "static", App: "shop"}), "/")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "static serving not configured") {
		t.Fatalf("GET / = %d %q, want the 404 stub", rec.Code, rec.Body.String())
	}
}

// A _redirects change takes effect across a swap, as _headers does: the
// rules are parsed again for the new target.
func TestLocalStaticRedirectsFollowSwap(t *testing.T) {
	root := t.TempDir()
	localTree(t, root, "shop", "t1", map[string]string{"index.html": "one", "_redirects": "/go /one.html 302\n"})
	localTree(t, root, "shop", "t2", map[string]string{"index.html": "two", "_redirects": "/go /two.html 301\n"})
	pointCurrent(t, root, "shop", "t1")
	h := newLocalStaticHandler(registry.Route{Kind: "static", App: "shop"}, root)
	if rec := localGet(t, h, "/go"); rec.Code != 302 || rec.Header().Get("Location") != "/one.html" {
		t.Fatalf("before swap: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	pointCurrent(t, root, "shop", "t2")
	if rec := localGet(t, h, "/go"); rec.Code != 301 || rec.Header().Get("Location") != "/two.html" {
		t.Fatalf("after swap: %d %q, want 301 /two.html", rec.Code, rec.Header().Get("Location"))
	}
	// A swap to a tree with no _redirects drops the rules.
	localTree(t, root, "shop", "t3", map[string]string{"index.html": "three"})
	pointCurrent(t, root, "shop", "t3")
	if rec := localGet(t, h, "/go"); rec.Code != http.StatusNotFound {
		t.Fatalf("after swap to no rules: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

// A _headers or _redirects far over the parser's limit is read only to
// the limit plus one byte, never whole, and the tree is served without its
// rules. The files are sparse, so the test costs no disk; a loader that
// read them whole would allocate their full size.
func TestLocalStaticOversizedRuleFiles(t *testing.T) {
	const huge = 64 << 20
	for _, c := range []struct{ file, good string }{
		{headersFile, "/*\n  Cache-Control: max-age=60\n"},
		{redirectsFile, "/go /one.html 302\n"},
	} {
		t.Run(c.file, func(t *testing.T) {
			root := t.TempDir()
			dir := localTree(t, root, "shop", "t1", map[string]string{"index.html": "one", c.file: c.good})
			if err := os.Truncate(filepath.Join(dir, c.file), huge); err != nil {
				t.Fatal(err)
			}
			pointCurrent(t, root, "shop", "t1")
			h := newLocalStaticHandler(registry.Route{Kind: "static", App: "shop"}, root)

			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			rec := localGet(t, h, "/")
			runtime.ReadMemStats(&after)
			if grew := after.TotalAlloc - before.TotalAlloc; grew > 8<<20 {
				t.Fatalf("serving allocated %d bytes for a %d byte %s", grew, huge, c.file)
			}
			if rec.Code != 200 || rec.Body.String() != "one" {
				t.Fatalf("GET / = %d %q", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Cache-Control"); got == "max-age=60" {
				t.Fatalf("rules applied from an oversized %s", c.file)
			}
			if rec := localGet(t, h, "/go"); rec.Code != http.StatusNotFound {
				t.Fatalf("GET /go = %d, want 404 with no rules", rec.Code)
			}
		})
	}
}

// readRuleFile reads at most limit+1 bytes: a file at the limit is read
// whole, one byte over is refused.
func TestReadRuleFileBound(t *testing.T) {
	dir := t.TempDir()
	at := filepath.Join(dir, "at")
	over := filepath.Join(dir, "over")
	if err := os.WriteFile(at, []byte(strings.Repeat("#", headersMaxBytes)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(over, []byte(strings.Repeat("#", headersMaxBytes+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, err := readRuleFile(at, headersMaxBytes); err != nil || len(data) != headersMaxBytes {
		t.Fatalf("at the limit: %d bytes, %v", len(data), err)
	}
	if _, err := readRuleFile(over, headersMaxBytes); err == nil {
		t.Fatal("one byte over the limit was read")
	}
	for _, n := range []string{headersFile, redirectsFile} {
		if l, ok := RuleFileLimit(n); !ok || l != 256<<10 {
			t.Fatalf("RuleFileLimit(%q) = %d, %v", n, l, ok)
		}
	}
	if _, ok := RuleFileLimit("index.html"); ok {
		t.Fatal("RuleFileLimit names index.html")
	}
}
