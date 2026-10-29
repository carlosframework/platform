package edge

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The guard for a tree with no _headers file (spec section 5): every header
// of every answer stays what it was before the edge read _headers at all. The
// golden was captured on the code before that change, through this file's own
// fixture, so it compiles and runs without any of that change's code.

var updateHeadersGolden = flag.Bool("update-headers-golden", false,
	"rewrite testdata/static-headers-golden.json from the current code")

const staticHeadersGolden = "testdata/static-headers-golden.json"

// staticHeadersTree is the Fiesta-shaped tree the _headers tests serve, minus
// its _headers file. fiesta.css is over minCompressSize, so a client that
// accepts gzip gets it compressed.
func staticHeadersTree() map[string]string {
	return map[string]string{
		"1.0.0/fiesta.css": strings.Repeat(".fiesta { color: red; }\n", 64),
		"1.0.0/index.html": "fiesta 1.0.0",
		"index.html":       "home",
		"_redirects":       "/1/*  /1.0.0/:splat  200\n",
	}
}

// staticHeadersEdge serves files as a static site through the real edge,
// with the shared response cache on as production runs it. It returns the
// edge, the server, and the directory the tree is extracted into (it exists
// once the first request has been answered). It is the one fixture for the
// golden and the _headers tests, so the two can never drift apart.
func staticHeadersEdge(t *testing.T, files map[string]string) (*Edge, *httptest.Server, string) {
	t.Helper()
	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	priv, pub := testKeys(t)
	shipSite(t, store, "site", "v1", files)
	if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	rt := registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "canary/x", Status: "ready"}
	reg := openReg(t)
	if err := reg.Upsert(rt); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	cacheDir := filepath.Join(t.TempDir(), "cache")
	e.EnableStatic(store, pub, cacheDir)
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	treeDir := filepath.Join(cacheDir, release.RouteAccount(rt), "site", siteDirOf(t, store, "site", "v1"))
	return e, srv, treeDir
}

// staticClient neither follows redirects nor asks for gzip on its own, so a
// response's headers reach the test as the edge wrote them: Go's transport
// otherwise decompresses and drops Content-Encoding and Content-Length.
var staticClient = &http.Client{
	Transport:     &http.Transport{DisableCompression: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// staticDo sends one request for path on site.example.com with the given
// request headers and returns the response with its body read.
func staticDo(t *testing.T, srv *httptest.Server, method, path string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Host = "site.example.com"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := staticClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return resp, string(b)
}

// goldenAnswer is one response as the golden records it: the status and
// every header but Date.
type goldenAnswer struct {
	Status int         `json:"status"`
	Header http.Header `json:"header"`
}

func TestStaticWithoutHeadersIsUnchanged(t *testing.T) {
	_, srv, _ := staticHeadersEdge(t, staticHeadersTree())
	got := map[string]goldenAnswer{}
	record := func(name string, resp *http.Response) {
		h := resp.Header.Clone()
		h.Del("Date")
		got[name] = goldenAnswer{Status: resp.StatusCode, Header: h}
	}

	resp, _ := staticDo(t, srv, "GET", "/1.0.0/fiesta.css", nil)
	record("200", resp)
	etag := resp.Header.Get("Etag")
	if etag == "" {
		t.Fatalf("GET /1.0.0/fiesta.css has no Etag: %v", resp.Header)
	}
	resp, _ = staticDo(t, srv, "GET", "/1.0.0/fiesta.css", map[string]string{"If-None-Match": etag})
	record("304", resp)
	resp, _ = staticDo(t, srv, "GET", "/1.0.0/fiesta.css", map[string]string{"Range": "bytes=0-3"})
	record("206", resp)
	resp, _ = staticDo(t, srv, "HEAD", "/1.0.0/fiesta.css", nil)
	record("HEAD", resp)
	resp, _ = staticDo(t, srv, "GET", "/1.0.0/fiesta.css", map[string]string{"If-Match": `"nope"`})
	record("412", resp)
	resp, _ = staticDo(t, srv, "GET", "/1.0.0/fiesta.css", map[string]string{"Range": "bytes=999999-"})
	record("416", resp)
	resp, _ = staticDo(t, srv, "GET", "/missing", nil)
	record("404", resp)
	resp, _ = staticDo(t, srv, "GET", "/1.0.0", nil)
	record("301", resp)

	if *updateHeadersGolden {
		b, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(staticHeadersGolden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(staticHeadersGolden, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(staticHeadersGolden)
	if err != nil {
		t.Fatalf("read golden (run with -update-headers-golden on the code it pins): %v", err)
	}
	var want map[string]goldenAnswer
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("parse golden: %v", err)
	}
	for name, w := range want {
		g, ok := got[name]
		if !ok {
			t.Errorf("%s: not captured", name)
			continue
		}
		if g.Status != w.Status {
			t.Errorf("%s: status %d, golden %d", name, g.Status, w.Status)
		}
		for k := range w.Header {
			if gv, wv := strings.Join(g.Header.Values(k), "\n"), strings.Join(w.Header.Values(k), "\n"); gv != wv {
				t.Errorf("%s: %s = %q, golden %q", name, k, gv, wv)
			}
		}
		for k := range g.Header {
			if _, ok := w.Header[k]; !ok {
				t.Errorf("%s: %s = %q, not in the golden", name, k, g.Header.Values(k))
			}
		}
	}
	if len(got) != len(want) {
		t.Errorf("captured %d answers, golden has %d", len(got), len(want))
	}
}
