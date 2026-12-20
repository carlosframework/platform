package edge

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// The edge serving a static site's _headers (spec section 4), through the
// real Edge.ServeHTTP with the shared response cache on.

// fiestaHeaders is spec section 2's file.
const fiestaHeaders = `# Exact releases never change.
/1.0.0/*
  Cache-Control: public, max-age=31536000, immutable
  Access-Control-Allow-Origin: *

# The floating major moves to each new 1.x.
/1/*
  Cache-Control: public, max-age=300
  Access-Control-Allow-Origin: *
`

const (
	ccImmutable = "public, max-age=31536000, immutable"
	ccFloating  = "public, max-age=300"
)

// fiestaTree is staticHeadersTree with fiestaHeaders shipped beside it.
func fiestaTree() map[string]string {
	files := staticHeadersTree()
	files[headersFile] = fiestaHeaders
	return files
}

// fiestaKey is the shared cache's key for a GET of /1.0.0/fiesta.css.
var fiestaKey = CacheKey{Host: "site.example.com", Method: "GET", Path: "/1.0.0/fiesta.css"}

// headersEdge is staticHeadersEdge for tests that need only the server and
// the extracted tree.
func headersEdge(t *testing.T, files map[string]string) (srv *httptest.Server, treeDir string) {
	t.Helper()
	_, srv, treeDir = staticHeadersEdge(t, files)
	return srv, treeDir
}

// wantHeaders fails unless resp carries the Cache-Control and
// Access-Control-Allow-Origin given; "" means the header is absent.
func wantHeaders(t *testing.T, what string, resp *http.Response, cc, acao string) {
	t.Helper()
	if got := resp.Header.Values("Cache-Control"); strings.Join(got, ", ") != cc || (cc == "" && got != nil) {
		t.Errorf("%s: Cache-Control = %q, want %q", what, got, cc)
	}
	if got := resp.Header.Values("Access-Control-Allow-Origin"); strings.Join(got, ", ") != acao || (acao == "" && got != nil) {
		t.Errorf("%s: Access-Control-Allow-Origin = %q, want %q", what, got, acao)
	}
}

func TestStaticHeadersFiestaFile(t *testing.T) {
	srv, _ := headersEdge(t, fiestaTree())

	resp, exact := staticDo(t, srv, "GET", "/1.0.0/fiesta.css", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /1.0.0/fiesta.css = %d, want 200", resp.StatusCode)
	}
	wantHeaders(t, "/1.0.0/fiesta.css", resp, ccImmutable, "*")
	if resp.Header.Get("Etag") == "" {
		t.Errorf("/1.0.0/fiesta.css: no Etag")
	}

	// Rewritten onto the same file, but matched on the URL the browser
	// holds: the floating major must not be frozen for a year.
	resp, floating := staticDo(t, srv, "GET", "/1/fiesta.css", nil)
	if resp.StatusCode != http.StatusOK || floating != exact {
		t.Fatalf("GET /1/fiesta.css = %d (%d bytes), want 200 with /1.0.0/fiesta.css's %d bytes", resp.StatusCode, len(floating), len(exact))
	}
	wantHeaders(t, "/1/fiesta.css", resp, ccFloating, "*")

	// A page no rule matches keeps the default.
	resp, body := staticDo(t, srv, "GET", "/", nil)
	if resp.StatusCode != http.StatusOK || body != "home" {
		t.Fatalf("GET / = %d %q, want 200 %q", resp.StatusCode, body, "home")
	}
	wantHeaders(t, "/", resp, "no-cache", "")
}

func TestStaticHeadersRideTheRevalidationRangeAndHead(t *testing.T) {
	srv, _ := headersEdge(t, fiestaTree())
	resp, body := staticDo(t, srv, "GET", "/1.0.0/fiesta.css", nil)
	etag := resp.Header.Get("Etag")
	if resp.StatusCode != http.StatusOK || etag == "" {
		t.Fatalf("GET = %d, Etag %q; want 200 with an Etag", resp.StatusCode, etag)
	}

	resp, _ = staticDo(t, srv, "GET", "/1.0.0/fiesta.css", map[string]string{"If-None-Match": etag})
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("revalidation = %d, want 304", resp.StatusCode)
	}
	wantHeaders(t, "304", resp, ccImmutable, "*")

	resp, part := staticDo(t, srv, "GET", "/1.0.0/fiesta.css", map[string]string{"Range": "bytes=0-3"})
	if resp.StatusCode != http.StatusPartialContent || part != body[:4] {
		t.Fatalf("range = %d %q, want 206 %q", resp.StatusCode, part, body[:4])
	}
	wantHeaders(t, "206", resp, ccImmutable, "*")

	resp, _ = staticDo(t, srv, "HEAD", "/1.0.0/fiesta.css", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD = %d, want 200", resp.StatusCode)
	}
	wantHeaders(t, "HEAD", resp, ccImmutable, "*")
}

// Each answer here sits under /1.0.0/* and holds no file's bytes, so it keeps
// the headers it has with no _headers file (the golden's: no-cache, or none
// where net/http clears it) and gets none of the rule's.
func TestStaticHeadersStayOffErrorsAndRedirects(t *testing.T) {
	srv, _ := headersEdge(t, fiestaTree())
	for _, c := range []struct {
		name, path string
		hdr        map[string]string
		status     int
		cc         string
	}{
		{"412", "/1.0.0/fiesta.css", map[string]string{"If-Match": `"nope"`}, http.StatusPreconditionFailed, "no-cache"},
		{"416", "/1.0.0/fiesta.css", map[string]string{"Range": "bytes=999999-"}, http.StatusRequestedRangeNotSatisfiable, ""},
		{"404", "/1.0.0/missing.css", nil, http.StatusNotFound, "no-cache"},
		{"folder 301", "/1.0.0", nil, http.StatusMovedPermanently, "no-cache"},
		{"index 301", "/1.0.0/index.html", nil, http.StatusMovedPermanently, "no-cache"},
	} {
		resp, _ := staticDo(t, srv, "GET", c.path, c.hdr)
		if resp.StatusCode != c.status {
			t.Errorf("%s: GET %s = %d, want %d", c.name, c.path, resp.StatusCode, c.status)
			continue
		}
		wantHeaders(t, c.name, resp, c.cc, "")
	}
}

func TestStaticHeadersDirectoryIndex(t *testing.T) {
	srv, _ := headersEdge(t, fiestaTree())
	resp, body := staticDo(t, srv, "GET", "/1.0.0/", nil)
	if resp.StatusCode != http.StatusOK || body != "fiesta 1.0.0" {
		t.Fatalf("GET /1.0.0/ = %d %q, want 200 %q", resp.StatusCode, body, "fiesta 1.0.0")
	}
	wantHeaders(t, "/1.0.0/", resp, ccImmutable, "*")
}

func TestStaticHeadersSurviveCompression(t *testing.T) {
	srv, _ := headersEdge(t, fiestaTree())
	resp, _ := staticDo(t, srv, "GET", "/1.0.0/fiesta.css", map[string]string{"Accept-Encoding": "gzip"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
		t.Errorf("Content-Encoding = %q, want gzip", got)
	}
	if got := joinHeader(resp.Header, "Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Errorf("Vary = %q, want Accept-Encoding", got)
	}
	wantHeaders(t, "gzip", resp, ccImmutable, "*")
}

func TestStaticHeadersFileIsNotServed(t *testing.T) {
	srv, _ := headersEdge(t, fiestaTree())
	resp, body := staticDo(t, srv, "GET", "/"+headersFile, nil)
	if resp.StatusCode != http.StatusNotFound || strings.Contains(body, "max-age") {
		t.Fatalf("GET /%s = %d %q, want a 404 that is not the file", headersFile, resp.StatusCode, body)
	}
}

func TestHeaderWriterKeepsItsOwnMap(t *testing.T) {
	extra := func() http.Header {
		return http.Header{"Cache-Control": {ccImmutable}, "Access-Control-Allow-Origin": {"*"}}
	}
	below := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		rec.Header().Set("Cache-Control", "no-cache")
		rec.Header().Set("X-Gone", "1")
		return rec
	}

	// Edits stay private until the status is written; a deletion reaches
	// the writer below then.
	rec := below()
	hw := newHeaderWriter(rec, extra())
	hw.Header().Set("Etag", `"a"`)
	hw.Header().Del("X-Gone")
	if rec.Header().Get("Etag") != "" {
		t.Fatalf("Etag reached the writer below before WriteHeader")
	}
	hw.WriteHeader(http.StatusOK)
	if rec.Header().Get("Etag") != `"a"` {
		t.Errorf("Etag = %q after WriteHeader, want %q", rec.Header().Get("Etag"), `"a"`)
	}
	if _, ok := rec.Header()["X-Gone"]; ok {
		t.Errorf("X-Gone survived its deletion")
	}

	for status, applied := range map[int]bool{
		http.StatusOK: true, http.StatusPartialContent: true, http.StatusNotModified: true,
		http.StatusPreconditionFailed: false,
	} {
		rec := below()
		newHeaderWriter(rec, extra()).WriteHeader(status)
		cc, acao := rec.Header().Get("Cache-Control"), rec.Header().Get("Access-Control-Allow-Origin")
		if applied && (cc != ccImmutable || acao != "*") {
			t.Errorf("%d: Cache-Control %q, ACAO %q; want the extra headers", status, cc, acao)
		}
		if !applied && (cc != "no-cache" || acao != "") {
			t.Errorf("%d: Cache-Control %q, ACAO %q; want them untouched", status, cc, acao)
		}
	}

	// A Write and a Flush with no status first are an implicit 200.
	rec = below()
	hw = newHeaderWriter(rec, extra())
	hw.Write([]byte("x"))
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != ccImmutable {
		t.Errorf("Write: %d, Cache-Control %q; want 200 with the extra", rec.Code, rec.Header().Get("Cache-Control"))
	}
	rec = below()
	hw = newHeaderWriter(rec, extra())
	hw.Flush()
	if !rec.Flushed || rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != ccImmutable {
		t.Errorf("Flush: flushed %v, %d, Cache-Control %q; want a flushed 200 with the extra", rec.Flushed, rec.Code, rec.Header().Get("Cache-Control"))
	}
	if hw.Unwrap() != http.ResponseWriter(rec) {
		t.Errorf("Unwrap is not the writer below")
	}

	// io.Copy must go through Write, never around the status hook.
	if _, ok := any(hw).(io.ReaderFrom); ok {
		t.Errorf("headerWriter implements io.ReaderFrom")
	}

	// A trailer set after the status reaches the writer below on finish.
	rec = below()
	hw = newHeaderWriter(rec, extra())
	hw.Header().Set("Trailer", "X-T")
	hw.WriteHeader(http.StatusOK)
	hw.Write([]byte("body"))
	hw.Header().Set("X-T", "late")
	if rec.Header().Get("X-T") != "" {
		t.Fatalf("trailer reached the writer below before finish")
	}
	hw.finish()
	if got := rec.Result().Trailer.Get("X-T"); got != "late" {
		t.Errorf("trailer X-T = %q after finish, want %q", got, "late")
	}
}

func TestStaticWithMaxAgeIsNeverStoredInTheSharedCache(t *testing.T) {
	e, srv, treeDir := staticHeadersEdge(t, fiestaTree())
	resp, first := staticDo(t, srv, "GET", "/1.0.0/fiesta.css", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first GET = %d, want 200", resp.StatusCode)
	}
	firstTag := resp.Header.Get("Etag")

	// A new file renamed over the old one, so the tag cache sees a new file.
	fp := filepath.Join(treeDir, "1.0.0", "fiesta.css")
	tmp := fp + ".new"
	if err := os.WriteFile(tmp, []byte(".fiesta { color: blue; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, fp); err != nil {
		t.Fatal(err)
	}

	resp, second := staticDo(t, srv, "GET", "/1.0.0/fiesta.css", nil)
	if second == first || second != ".fiesta { color: blue; }\n" {
		t.Fatalf("second GET served %d bytes, want the new file's %d (a stored hit?)", len(second), len(".fiesta { color: blue; }\n"))
	}
	if tag := resp.Header.Get("Etag"); tag == "" || tag == firstTag {
		t.Errorf("second Etag = %q, first %q; want a new one", tag, firstTag)
	}
	if _, hit := e.cache.GetFor(fiestaKey, siteRequest()); hit {
		t.Errorf("the shared cache holds %v", fiestaKey)
	}
}

func TestStaticIgnoresASeededSharedCacheEntry(t *testing.T) {
	e, srv, _ := staticHeadersEdge(t, fiestaTree())
	seedSentinel(t, e)
	_, body := staticDo(t, srv, "GET", "/1.0.0/fiesta.css", nil)
	if body != staticHeadersTree()["1.0.0/fiesta.css"] {
		t.Fatalf("GET served %q, want the file's bytes", body)
	}
}

func TestProxiedStaticRouteBypassesTheSharedCache(t *testing.T) {
	var n atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "backend %d", n.Add(1))
	}))
	t.Cleanup(backend.Close)

	reg := openReg(t)
	addr := strings.TrimPrefix(backend.URL, "http://")
	if err := reg.Upsert(registry.Route{Host: "site.example.com", Kind: "static", Addr: addr, Status: "ready"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	for i := 1; i <= 2; i++ {
		if _, body := staticDo(t, srv, "GET", "/1.0.0/fiesta.css", nil); body != fmt.Sprintf("backend %d", i) {
			t.Fatalf("GET %d = %q, want %q", i, body, fmt.Sprintf("backend %d", i))
		}
	}
	if got := n.Load(); got != 2 {
		t.Errorf("backend counted %d requests, want 2", got)
	}
	if _, hit := e.cache.GetFor(fiestaKey, siteRequest()); hit {
		t.Errorf("the shared cache holds %v", fiestaKey)
	}

	seedSentinel(t, e)
	if _, body := staticDo(t, srv, "GET", "/1.0.0/fiesta.css", nil); body != "backend 3" {
		t.Fatalf("GET after seeding = %q, want %q", body, "backend 3")
	}
}

// siteRequest is a GET of /1.0.0/fiesta.css as staticDo's arrives at the
// edge: Host site.example.com, nothing a stored variant could vary on.
func siteRequest() *http.Request {
	return httptest.NewRequest("GET", "http://site.example.com/1.0.0/fiesta.css", nil)
}

// seedSentinel stores a fresh entry for fiestaKey that no tree holds.
func seedSentinel(t *testing.T, e *Edge) {
	t.Helper()
	putServed(t, e, fiestaKey, &CachedResponse{
		StatusCode: 200,
		Header:     http.Header{"Cache-Control": {"max-age=300"}},
		Body:       []byte("sentinel"),
		StoredAt:   time.Now(),
		TTL:        time.Minute,
	})
}

// A devbox preview's security headers (discussion 1323) reach the browser
// through the real edge, on the page and on a HEAD of it.
func TestStaticHeadersSecurityHeadersServed(t *testing.T) {
	files := staticHeadersTree()
	files[headersFile] = "/*\n" +
		"  Content-Security-Policy: default-src 'none'; style-src 'self'; frame-ancestors https://equipo.example\n" +
		"  X-Content-Type-Options: nosniff\n" +
		"  Referrer-Policy: no-referrer\n" +
		"  X-DNS-Prefetch-Control: off\n"
	srv, _ := headersEdge(t, files)
	for _, method := range []string{"GET", "HEAD"} {
		resp, _ := staticDo(t, srv, method, "/", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s / = %d, want 200", method, resp.StatusCode)
		}
		for name, want := range map[string]string{
			"Content-Security-Policy": "default-src 'none'; style-src 'self'; frame-ancestors https://equipo.example",
			"X-Content-Type-Options":  "nosniff",
			"Referrer-Policy":         "no-referrer",
			"X-Dns-Prefetch-Control":  "off",
		} {
			if got := resp.Header.Values(name); len(got) != 1 || got[0] != want {
				t.Errorf("%s /: %s = %q, want %q", method, name, got, want)
			}
		}
	}
}

// A site's own 404 page is HTML any visitor reaches by mistyping a URL, so it
// carries the page-policy headers its path matches, as a 200 does. It keeps
// the default Cache-Control and takes no cross-origin header: a 404 marked
// immutable would pin a typo for a year. The tree's root 404.html, served
// with no rule (discussion #2050), is the same page and takes the same
// headers. The edge's own plain 404 gets none of the site's.
func TestStaticHeadersSecurityHeadersOnTheSitesErrorPage(t *testing.T) {
	files := staticHeadersTree()
	files["404.html"] = "<p>not here</p>"
	files["_redirects"] += "/docs/*  /404.html  404\n"
	files[headersFile] = "/*\n" +
		"  Content-Security-Policy: default-src 'none'; frame-ancestors https://equipo.example\n" +
		"  X-Content-Type-Options: nosniff\n" +
		"  Referrer-Policy: no-referrer\n" +
		"  X-DNS-Prefetch-Control: off\n" +
		"  Cache-Control: public, max-age=31536000, immutable\n" +
		"  Access-Control-Allow-Origin: *\n" +
		"  Cross-Origin-Resource-Policy: cross-origin\n" +
		"  Timing-Allow-Origin: *\n"
	srv, _ := headersEdge(t, files)
	policy := map[string]string{
		"Content-Security-Policy": "default-src 'none'; frame-ancestors https://equipo.example",
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
		"X-Dns-Prefetch-Control":  "off",
	}
	// /docs/missing reaches the page through the rule, /missing through the
	// root 404.html alone.
	for _, p := range []string{"/docs/missing", "/missing"} {
		for _, method := range []string{"GET", "HEAD"} {
			resp, body := staticDo(t, srv, method, p, nil)
			wantBody := files["404.html"]
			if method == "HEAD" {
				wantBody = ""
			}
			if resp.StatusCode != http.StatusNotFound || body != wantBody {
				t.Fatalf("%s %s = %d %q, want 404 %q", method, p, resp.StatusCode, body, wantBody)
			}
			for name, want := range policy {
				if got := resp.Header.Values(name); len(got) != 1 || got[0] != want {
					t.Errorf("%s %s error page: %s = %q, want %q", method, p, name, got, want)
				}
			}
			wantHeaders(t, method+" "+p+" error page", resp, "no-cache", "")
			for _, name := range []string{"Cross-Origin-Resource-Policy", "Timing-Allow-Origin"} {
				if got := resp.Header.Values(name); got != nil {
					t.Errorf("%s %s error page: %s = %q, want none", method, p, name, got)
				}
			}
		}
	}

	delete(files, "404.html")
	srv, _ = headersEdge(t, files)
	resp, body := staticDo(t, srv, "GET", "/missing", nil)
	if resp.StatusCode != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("GET /missing with no 404.html = %d %q, want the plain 404", resp.StatusCode, body)
	}
	// net/http's own nosniff on its error text is not the site's.
	for _, name := range []string{"Content-Security-Policy", "Referrer-Policy", "X-Dns-Prefetch-Control"} {
		if got := resp.Header.Values(name); got != nil {
			t.Errorf("edge's own 404: %s = %q, want none", name, got)
		}
	}
}
