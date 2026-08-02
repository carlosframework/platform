package edge

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// getPath GETs base+path with an explicit Host header (getHost, but with a
// request path — static trees are about more URLs than "/").
func getPath(t *testing.T, base, host, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("GET", base+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s%s (host %s): %v", base, path, host, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(b)
}

func testKeys(t *testing.T) (ed25519.PrivateKey, ed25519.PublicKey) {
	t.Helper()
	seedB64, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	priv, err := release.ParseSigningKey(seedB64, "test")
	if err != nil {
		t.Fatalf("parse signing key: %v", err)
	}
	pub, err := release.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatalf("parse public key: %v", err)
	}
	return priv, pub
}

// writeTree materialises files (rel path -> body) under a fresh temp dir.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", name, err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}

// shipSite packs a tree and ships it as a static release of app@version.
func shipSite(t *testing.T, store release.Store, app, version string, files map[string]string) {
	t.Helper()
	tarball, err := PackDir(writeTree(t, files))
	if err != nil {
		t.Fatalf("PackDir: %v", err)
	}
	m := release.Manifest{
		Schema: 1, App: app, Version: version, Kind: "static",
		Artifacts: map[string]release.Artifact{siteArtifactFile: {}},
	}
	if err := release.Ship(context.Background(), store, release.OpsAccount, m, map[string][]byte{siteArtifactFile: tarball}); err != nil {
		t.Fatalf("Ship %s %s: %v", app, version, err)
	}
}

// staticFixture is a shipped+promoted site behind a fresh static handler
// whose pointer cache is disabled (recheck 0: every request re-resolves).
func staticFixture(t *testing.T) (release.Store, string, ed25519.PrivateKey, *httptest.Server) {
	t.Helper()
	storeRoot := filepath.Join(t.TempDir(), "store")
	store := release.NewDirStore(storeRoot)
	priv, pub := testKeys(t)

	shipSite(t, store, "site", "v1", map[string]string{
		"index.html":     "home v1",
		"docs/page.html": "docs v1",
		"style.css":      "body{}",
	})
	if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote v1: %v", err)
	}

	rt := registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "canary/x", Status: "ready"}
	h := newStaticHandler(rt, store, pub, filepath.Join(t.TempDir(), "cache"))
	h.(*staticSite).recheck = 0 // re-check the pointer on every request
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return store, storeRoot, priv, srv
}

func TestServesShippedTree(t *testing.T) {
	_, _, _, srv := staticFixture(t)

	for path, want := range map[string]string{
		"/":               "home v1", // directory -> index.html fallback
		"/docs/page.html": "docs v1",
		"/style.css":      "body{}",
	} {
		code, body := getPath(t, srv.URL, "site.example.com", path)
		if code != http.StatusOK || body != want {
			t.Fatalf("GET %s = %d %q, want 200 %q", path, code, body, want)
		}
	}
	if code, _ := getPath(t, srv.URL, "site.example.com", "/missing.html"); code != http.StatusNotFound {
		t.Fatalf("GET /missing.html = %d, want 404", code)
	}
	// A directory with no index.html is a clean 404, never a listing.
	if code, body := getPath(t, srv.URL, "site.example.com", "/docs/"); code != http.StatusNotFound {
		t.Fatalf("GET /docs/ = %d %q, want 404 (no index.html, no listing)", code, body)
	}
}

func TestChannelAdvanceSwapsContent(t *testing.T) {
	store, _, priv, srv := staticFixture(t)

	if code, body := getPath(t, srv.URL, "site.example.com", "/"); code != 200 || body != "home v1" {
		t.Fatalf("pre-advance GET / = %d %q, want 200 %q", code, body, "home v1")
	}

	shipSite(t, store, "site", "v2", map[string]string{"index.html": "home v2"})
	if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "canary/x", "v2"); err != nil {
		t.Fatalf("Promote v2: %v", err)
	}

	// recheck is 0, so the very next request re-reads the pointer and swaps.
	if code, body := getPath(t, srv.URL, "site.example.com", "/"); code != 200 || body != "home v2" {
		t.Fatalf("post-advance GET / = %d %q, want 200 %q", code, body, "home v2")
	}
	// v2's tree has no docs/ — the old version's files must not bleed through.
	if code, _ := getPath(t, srv.URL, "site.example.com", "/docs/page.html"); code != http.StatusNotFound {
		t.Fatalf("GET /docs/page.html after advance = %d, want 404", code)
	}
}

func TestTamperedTarRejected(t *testing.T) {
	_, storeRoot, _, srv := staticFixture(t)

	// Corrupt the stored artifact bytes underneath the store (an attacker or
	// bit-rot on the bucket): flip one byte in the middle of the tar.
	artPath := filepath.Join(storeRoot, filepath.FromSlash(release.ArtifactKey(release.OpsAccount, "site", "v1", siteArtifactFile)))
	raw, err := os.ReadFile(artPath)
	if err != nil {
		t.Fatalf("read stored artifact: %v", err)
	}
	raw[len(raw)/2] ^= 0xff
	if err := os.WriteFile(artPath, raw, 0o644); err != nil {
		t.Fatalf("corrupt stored artifact: %v", err)
	}

	code, body := getPath(t, srv.URL, "site.example.com", "/")
	if code < 500 || code > 599 {
		t.Fatalf("GET / over tampered tar = %d %q, want 5xx", code, body)
	}
	if bytes.Contains([]byte(body), []byte("home v1")) {
		t.Fatalf("tampered tar was served: %q", body)
	}
}

func TestPackDirDeterministic(t *testing.T) {
	files := map[string]string{
		"index.html": "same tree",
		"b/two.txt":  "2",
		"a/one.txt":  "1",
	}
	// Two independent checkouts of the same tree must pack byte-identically,
	// so re-shipping an unchanged site is Ship's idempotent no-op.
	p1, err := PackDir(writeTree(t, files))
	if err != nil {
		t.Fatalf("PackDir 1: %v", err)
	}
	p2, err := PackDir(writeTree(t, files))
	if err != nil {
		t.Fatalf("PackDir 2: %v", err)
	}
	if !bytes.Equal(p1, p2) {
		t.Fatalf("PackDir is not deterministic: %d vs %d bytes differ", len(p1), len(p2))
	}
}

func TestEdgeServesStaticRouteWhenEnabled(t *testing.T) {
	storeRoot := filepath.Join(t.TempDir(), "store")
	store := release.NewDirStore(storeRoot)
	priv, pub := testKeys(t)
	shipSite(t, store, "site", "v1", map[string]string{"index.html": "via the edge"})
	if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}

	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "canary/x", Status: "ready"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()

	// Before EnableStatic the route exists but answers 404 (cert-first shape).
	if code, _ := getHost(t, srv.URL, "site.example.com"); code != http.StatusNotFound {
		t.Fatalf("pre-enable GET = %d, want 404", code)
	}

	e.EnableStatic(store, pub, filepath.Join(t.TempDir(), "cache"))
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	code, body := getHost(t, srv.URL, "site.example.com")
	if code != 200 || body != "via the edge" {
		t.Fatalf("post-enable GET = %d %q, want 200 %q", code, body, "via the edge")
	}
}
