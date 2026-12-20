package edge

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/reqrec"
)

// The tree's own not-found page (discussion #2050): a static site with a
// 404.html at its root serves it, under status 404, for a path nothing in the
// tree answers, as GitHub Pages, Netlify, Cloudflare Pages and S3 website
// hosting do. Through the real Edge.ServeHTTP, so the shared cache, the
// compressor and the version stamp are the production ones.

const notFoundBody = "<!doctype html><title>Not found</title><p>No such page on this site."

func notFoundTree() map[string]string {
	return map[string]string{
		"index.html":       "home",
		"404.html":         notFoundBody,
		"docs/index.html":  "the docs",
		"assets/site.css":  "body{}",
		"assets/logo.html": "a page in the assets folder",
		"_redirects":       "/missing-rewrite  /no/such/file  200\n",
	}
}

func TestStaticNotFoundPage(t *testing.T) {
	_, srv, _ := staticHeadersEdge(t, notFoundTree())

	for _, p := range []string{
		"/nope",
		"/nope/",
		"/deep/er/path.html",
		// A folder with no index.html of its own.
		"/assets/",
		"/assets",
		"/assets/missing.css",
		// A missing index is not redirected onto its folder.
		"/nope/index.html",
		// Configuration files are never served, and neither is a folder's
		// 404.html: only the root one counts.
		"/_redirects",
		"/_headers",
		"/docs/404.html",
		// A rewrite onto a missing file: rules are not consulted twice.
		"/missing-rewrite",
	} {
		resp, body := staticDo(t, srv, "GET", p, nil)
		if resp.StatusCode != http.StatusNotFound || body != notFoundBody {
			t.Errorf("GET %s = %d %q, want 404 with the site's page", p, resp.StatusCode, body)
			continue
		}
		if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Errorf("GET %s: Content-Type = %q, want text/html; charset=utf-8", p, ct)
		}
		// Asked before reuse, and never a validator: a 404 must not be
		// revalidated into a URL's content, or kept across a deploy.
		wantHeaders(t, "GET "+p, resp, "no-cache", "")
		if et := resp.Header.Get("Etag"); et != "" {
			t.Errorf("GET %s: Etag = %q, want none", p, et)
		}
		if lm := resp.Header.Get("Last-Modified"); lm != "" {
			t.Errorf("GET %s: Last-Modified = %q, want none", p, lm)
		}
		if v := resp.Header.Get("X-Carlos-Version"); v != "v1" {
			t.Errorf("GET %s: X-Carlos-Version = %q, want v1", p, v)
		}
	}

	// HEAD: the same status and length, no body.
	resp, body := staticDo(t, srv, "HEAD", "/nope", nil)
	if resp.StatusCode != http.StatusNotFound || body != "" {
		t.Errorf("HEAD /nope = %d %q, want 404 with no body", resp.StatusCode, body)
	}
	if cl := resp.Header.Get("Content-Length"); cl != strconv.Itoa(len(notFoundBody)) {
		t.Errorf("HEAD /nope: Content-Length = %q, want %d", cl, len(notFoundBody))
	}

	// Conditional and range requests get the whole page: there is no 304 or
	// 206 of a 404.
	for name, hdr := range map[string]map[string]string{
		"If-None-Match": {"If-None-Match": "*"},
		"Range":         {"Range": "bytes=0-3"},
	} {
		resp, body := staticDo(t, srv, "GET", "/nope", hdr)
		if resp.StatusCode != http.StatusNotFound || body != notFoundBody {
			t.Errorf("GET /nope with %s = %d %q, want 404 with the whole page", name, resp.StatusCode, body)
		}
	}

	// The page itself, asked for by name, is an ordinary file.
	resp, body = staticDo(t, srv, "GET", "/404.html", nil)
	if resp.StatusCode != http.StatusOK || body != notFoundBody || resp.Header.Get("Etag") == "" {
		t.Errorf("GET /404.html = %d %q (Etag %q), want 200 with a validator", resp.StatusCode, body, resp.Header.Get("Etag"))
	}

	// What answered before still answers the same way.
	for _, tc := range []struct {
		path     string
		code     int
		location string
		body     string
	}{
		{"/", 200, "", "home"},
		{"/docs/", 200, "", "the docs"},
		{"/assets/site.css", 200, "", "body{}"},
		{"/docs", 301, "./docs/", ""},
		{"/docs/index.html", 301, "./", ""},
	} {
		resp, body := staticDo(t, srv, "GET", tc.path, nil)
		if resp.StatusCode != tc.code || resp.Header.Get("Location") != tc.location || (tc.body != "" && body != tc.body) {
			t.Errorf("GET %s = %d %q (Location %q), want %d %q (Location %q)",
				tc.path, resp.StatusCode, body, resp.Header.Get("Location"), tc.code, tc.body, tc.location)
		}
	}

	// A ".." element is refused before the tree is asked (by the edge's
	// guard, or serveTree's own 400), never answered with the page.
	if resp, body := staticDo(t, srv, "GET", "/docs/../404.html", nil); resp.StatusCode == http.StatusOK || body == notFoundBody {
		t.Errorf("GET /docs/../404.html = %d %q, want a refusal", resp.StatusCode, body)
	}
}

// The page is the site's own, so the edge's shared response cache never
// holds it, and a later request sees what the tree holds then.
func TestStaticNotFoundPageIsNotStored(t *testing.T) {
	e, srv, treeDir := staticHeadersEdge(t, notFoundTree())
	if resp, body := staticDo(t, srv, "GET", "/nope", nil); resp.StatusCode != http.StatusNotFound || body != notFoundBody {
		t.Fatalf("first GET /nope = %d %q", resp.StatusCode, body)
	}
	// A new file renamed over the old one.
	const changed = "<p>a different page"
	fp := filepath.Join(treeDir, notFoundPage)
	if err := os.WriteFile(fp+".new", []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(fp+".new", fp); err != nil {
		t.Fatal(err)
	}
	if resp, body := staticDo(t, srv, "GET", "/nope", nil); resp.StatusCode != http.StatusNotFound || body != changed {
		t.Fatalf("second GET /nope = %d %q, want 404 %q (a stored hit?)", resp.StatusCode, body, changed)
	}
	key := CacheKey{Host: "site.example.com", Method: "GET", Path: "/nope"}
	if _, hit := e.cache.GetFor(key, httptest.NewRequest("GET", "http://site.example.com/nope", nil)); hit {
		t.Errorf("the shared cache holds %v", key)
	}
}

// A tree with no root 404.html keeps the plain 404, and so does one whose
// 404.html is a folder or sits only in a folder.
func TestStaticNotFoundWithoutRootPage(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"none":   {"index.html": "home"},
		"folder": {"index.html": "home", "404.html/index.html": "a folder named 404.html"},
		"nested": {"index.html": "home", "docs/404.html": "the docs' own page"},
	} {
		_, srv, _ := staticHeadersEdge(t, files)
		for _, p := range []string{"/nope", "/docs/nope"} {
			resp, body := staticDo(t, srv, "GET", p, nil)
			if resp.StatusCode != http.StatusNotFound || body != "404 page not found\n" {
				t.Errorf("%s: GET %s = %d %q, want the plain 404", name, p, resp.StatusCode, body)
			}
			wantHeaders(t, name+": GET "+p, resp, "no-cache", "")
		}
	}
}

// A 404.md beside the page is its Markdown twin, chosen by Accept as on any
// other page, and the answer says it varies.
func TestStaticNotFoundPageMarkdownTwin(t *testing.T) {
	files := notFoundTree()
	files["404.md"] = "# Not found\n"
	_, srv, _ := staticHeadersEdge(t, files)

	resp, body := staticDo(t, srv, "GET", "/nope", map[string]string{"Accept": "text/markdown"})
	if resp.StatusCode != http.StatusNotFound || body != files["404.md"] {
		t.Fatalf("GET /nope as Markdown = %d %q, want 404 with 404.md", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != staticMarkdownType {
		t.Errorf("Markdown 404: Content-Type = %q, want %q", ct, staticMarkdownType)
	}
	resp, body = staticDo(t, srv, "GET", "/nope", nil)
	if resp.StatusCode != http.StatusNotFound || body != notFoundBody {
		t.Fatalf("GET /nope = %d %q, want 404 with 404.html", resp.StatusCode, body)
	}
	if v := resp.Header.Values("Vary"); len(v) == 0 {
		t.Errorf("404 page with a twin: no Vary")
	}
}

// The guard decides a probe path before the page is reached: watched, the
// visitor gets the site's 404 page and the probe is recorded; blocked, the
// guard's own answer goes out instead of the page.
func TestStaticNotFoundPageAfterTheGuard(t *testing.T) {
	g := staticGuardEdge(t, guardCatalogue, notFoundTree())
	w := g.get("/wp-login.php")
	if w.Code != 404 || w.Body.String() != notFoundBody {
		t.Fatalf("watch: %d %q, want 404 with the site's page", w.Code, w.Body.String())
	}
	if m := g.onlyMatch(t); m.Kind != reqrec.KindWatch || m.RuleID != "probe.wordpress.wp-login" || m.Status != 404 {
		t.Fatalf("watch: match %+v", m)
	}

	g = staticGuardEdge(t, guardBlock, notFoundTree())
	w = g.get("/wp-login.php")
	if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" || w.Body.String() == notFoundBody {
		t.Fatalf("block: %d ref %q body %q, want the guard's block answer", w.Code, w.Header().Get("X-Carlos-Ref"), w.Body.String())
	}
	if m := g.onlyMatch(t); m.Kind != reqrec.KindBlock {
		t.Fatalf("block: match %+v", m)
	}
}

// Devbox mode (WithLocalStatic) serves the tree through serveTree directly,
// not staticSite.ServeHTTP, so the not-found page sets its own no-cache: a
// _headers Cache-Control matching every path still applies to the 200 and
// never to the page.
func TestStaticNotFoundPageLocalStatic(t *testing.T) {
	root := t.TempDir()
	const immutable = "public, max-age=31536000, immutable"
	localTree(t, root, "site", "t1", map[string]string{
		"index.html": "home",
		"404.html":   notFoundBody,
		"_headers":   "/*\n  Cache-Control: " + immutable + "\n",
	})
	pointCurrent(t, root, "site", "t1")
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "site.example.com", Kind: "static", App: "site", Status: "ready"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	WithLocalStatic(root)(e)
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	if resp, body := staticDo(t, srv, "GET", "/", nil); resp.StatusCode != http.StatusOK || body != "home" {
		t.Fatalf("GET / = %d %q, want 200 home", resp.StatusCode, body)
	} else {
		wantHeaders(t, "GET /", resp, immutable, "")
	}
	for _, method := range []string{"GET", "HEAD"} {
		resp, body := staticDo(t, srv, method, "/nope", nil)
		wantBody := notFoundBody
		if method == "HEAD" {
			wantBody = ""
		}
		if resp.StatusCode != http.StatusNotFound || body != wantBody {
			t.Fatalf("%s /nope = %d %q, want 404 %q", method, resp.StatusCode, body, wantBody)
		}
		wantHeaders(t, method+" /nope", resp, "no-cache", "")
		if et := resp.Header.Get("Etag"); et != "" {
			t.Errorf("%s /nope: Etag = %q, want none", method, et)
		}
	}
}
