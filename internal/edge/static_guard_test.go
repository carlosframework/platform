package edge

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/reqrec"
)

// staticGuardRig is a whole edge over one static route for site.example.com,
// serving files, with a recorder that keeps every record. Requests go through
// ServeHTTP, so the guard state exists as it does in production.
type staticGuardRig struct {
	e   *Edge
	rec *memRecorder
}

func staticGuardEdge(t *testing.T, mode guardMode, files map[string]string) *staticGuardRig {
	t.Helper()
	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	priv, pub := testKeys(t)
	shipSite(t, store, "site", "v1", files)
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
	t.Cleanup(e.probers.Stop)
	e.EnableStatic(store, pub, filepath.Join(t.TempDir(), "cache"))
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	rec := &memRecorder{}
	e.EnableRequestRecords(rec)
	e.guard = mode
	return &staticGuardRig{e: e, rec: rec}
}

func (g *staticGuardRig) get(path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	g.e.ServeHTTP(w, httptest.NewRequest("GET", "http://site.example.com"+path, nil))
	return w
}

// onlyMatch fails unless the recorder holds exactly one Match and no plain
// Response, and returns that Match.
func (g *staticGuardRig) onlyMatch(t *testing.T) reqrec.Match {
	t.Helper()
	if len(g.rec.resp) != 0 || len(g.rec.match) != 1 {
		t.Fatalf("responses %+v, matches %+v; want 0 and 1", g.rec.resp, g.rec.match)
	}
	return g.rec.match[0]
}

// onlyResponse fails unless the recorder holds exactly one plain Response and
// no Match, and returns that Response.
func (g *staticGuardRig) onlyResponse(t *testing.T) reqrec.Response {
	t.Helper()
	if len(g.rec.resp) != 1 || len(g.rec.match) != 0 {
		t.Fatalf("responses %+v, matches %+v; want 1 and 0", g.rec.resp, g.rec.match)
	}
	return g.rec.resp[0]
}

// A site without the file is asked for a probe path: the tree's own answer is
// a 404, and the one record is a watch for the probe rule carrying it. In
// block mode the guard's block page answers instead.
func TestStaticProbeAbsentIsMatched(t *testing.T) {
	files := map[string]string{"index.html": "home"}

	g := staticGuardEdge(t, guardCatalogue, files)
	if w := g.get("/wp-login.php"); w.Code != 404 {
		t.Fatalf("watch: status %d, want 404", w.Code)
	}
	m := g.onlyMatch(t)
	if m.Kind != reqrec.KindWatch || m.Tier != reqrec.TierProbe || m.RuleID != "probe.wordpress.wp-login" || m.Status != 404 || m.Ref != "" {
		t.Fatalf("watch: match %+v", m)
	}

	g = staticGuardEdge(t, guardBlock, files)
	w := g.get("/wp-login.php")
	if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" {
		t.Fatalf("block: %d ref %q", w.Code, w.Header().Get("X-Carlos-Ref"))
	}
	m = g.onlyMatch(t)
	if m.Kind != reqrec.KindBlock || m.RuleID != "probe.wordpress.wp-login" || m.Ref != w.Header().Get("X-Carlos-Ref") {
		t.Fatalf("block: match %+v", m)
	}
}

// A probe-looking path the site really has is the site's own page: served
// with its bytes, in block mode too, and nothing is recorded as a match.
func TestStaticProbePresentIsServed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		path  string
		body  string
	}{
		{"file", map[string]string{"wp-login.php": "a login page of my own"}, "/wp-login.php", "a login page of my own"},
		{"directory index", map[string]string{"administrator/index.html": "our administrators"}, "/administrator/", "our administrators"},
	} {
		for _, mode := range []guardMode{guardCatalogue, guardBlock} {
			g := staticGuardEdge(t, mode, tc.files)
			w := g.get(tc.path)
			if w.Code != 200 || w.Body.String() != tc.body {
				t.Fatalf("%s, mode %d: %d %q", tc.name, mode, w.Code, w.Body.String())
			}
			if r := g.onlyResponse(t); r.Status != 200 {
				t.Fatalf("%s, mode %d: response %+v", tc.name, mode, r)
			}
		}
	}
}

// Review Focus 4: a catch-all rule answers every path, so it says nothing
// about which paths the site has. A probe path it would answer is still a
// probe, and in block mode it is blocked rather than given the fallback page.
func TestStaticSplatIsNotExistence(t *testing.T) {
	files := map[string]string{"index.html": "the fallback page", "_redirects": "/* /index.html 200\n"}

	g := staticGuardEdge(t, guardCatalogue, files)
	if w := g.get("/wp-login.php"); w.Code != 200 || w.Body.String() != "the fallback page" {
		t.Fatalf("watch: %d %q, want the fallback page", w.Code, w.Body.String())
	}
	m := g.onlyMatch(t)
	if m.Kind != reqrec.KindWatch || m.RuleID != "probe.wordpress.wp-login" || m.Status != 200 {
		t.Fatalf("watch: match %+v", m)
	}

	g = staticGuardEdge(t, guardBlock, files)
	w := g.get("/wp-login.php")
	if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" || w.Body.String() == "the fallback page" {
		t.Fatalf("block: %d ref %q body %q", w.Code, w.Header().Get("X-Carlos-Ref"), w.Body.String())
	}
	if m := g.onlyMatch(t); m.Kind != reqrec.KindBlock {
		t.Fatalf("block: match %+v", m)
	}
}

// A rule that names the path outright is the site declaring it has a page
// there, so the answer is served and nothing is matched.
func TestStaticExplicitRedirectIsExistence(t *testing.T) {
	files := map[string]string{"api/rpc.html": "our rpc docs", "_redirects": "/xmlrpc.php /api/rpc.html 200\n"}
	for _, mode := range []guardMode{guardCatalogue, guardBlock} {
		g := staticGuardEdge(t, mode, files)
		if w := g.get("/xmlrpc.php"); w.Code != 200 || w.Body.String() != "our rpc docs" {
			t.Fatalf("mode %d: %d %q", mode, w.Code, w.Body.String())
		}
		g.onlyResponse(t)
	}
}

// A rewrite onto a file the hard tier names is not served as a rewrite: the
// request path looked harmless, the file it would send is a leak. Watching
// records it and serves the file; blocking (the default, and block mode)
// answers with the guard's 404.
func TestStaticRewriteToHardFile(t *testing.T) {
	files := map[string]string{".env": "SECRET=1", "_redirects": "/download /.env 200\n"}

	g := staticGuardEdge(t, guardWatch, files)
	if w := g.get("/download"); w.Code != 200 || w.Body.String() != "SECRET=1" {
		t.Fatalf("watch: %d %q, want the file served", w.Code, w.Body.String())
	}
	m := g.onlyMatch(t)
	if m.Kind != reqrec.KindWatch || m.Tier != reqrec.TierHard || m.RuleID != "hard.secrets.env" || m.Status != 200 {
		t.Fatalf("watch: match %+v", m)
	}

	for _, mode := range []guardMode{guardCatalogue, guardBlock} {
		g = staticGuardEdge(t, mode, files)
		w := g.get("/download")
		if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" || w.Body.String() == "SECRET=1" {
			t.Fatalf("mode %d: %d ref %q body %q", mode, w.Code, w.Header().Get("X-Carlos-Ref"), w.Body.String())
		}
		m = g.onlyMatch(t)
		if m.Kind != reqrec.KindBlock || m.Tier != reqrec.TierHard || m.RuleID != "hard.secrets.env" || m.Ref != w.Header().Get("X-Carlos-Ref") {
			t.Fatalf("mode %d: match %+v", mode, m)
		}
	}
}

// Review I1: a request path the probe tier would note, rewritten onto a file
// the hard tier names. The hard hit on what would be sent is the verdict,
// not the probe hit on what was asked for: blocking answers with the guard's
// 404 rather than the secret, and watching records the leak, not /admin.
func TestStaticRewriteToHardFileOverProbe(t *testing.T) {
	files := map[string]string{".env": "SECRET=1", "_redirects": "/* /.env 200\n"}

	g := staticGuardEdge(t, guardWatch, files)
	if w := g.get("/admin"); w.Code != 200 || w.Body.String() != "SECRET=1" {
		t.Fatalf("watch: %d %q, want the file served", w.Code, w.Body.String())
	}
	m := g.onlyMatch(t)
	if m.Kind != reqrec.KindWatch || m.Tier != reqrec.TierHard || m.RuleID != "hard.secrets.env" || m.Status != 200 || m.Ref != "" {
		t.Fatalf("watch: match %+v", m)
	}

	g = staticGuardEdge(t, guardBlock, files)
	w := g.get("/admin")
	if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" || w.Body.String() == "SECRET=1" {
		t.Fatalf("block: %d ref %q body %q", w.Code, w.Header().Get("X-Carlos-Ref"), w.Body.String())
	}
	m = g.onlyMatch(t)
	if m.Kind != reqrec.KindBlock || m.Tier != reqrec.TierHard || m.RuleID != "hard.secrets.env" || m.Ref != w.Header().Get("X-Carlos-Ref") {
		t.Fatalf("block: match %+v", m)
	}
}

// The other side of that order: a rewrite onto an ordinary file leaves the
// request path's probe hit as the verdict, and so does a rewrite onto a
// hard-tier name the tree does not have, which sends nothing.
func TestStaticRewriteKeepsProbeVerdict(t *testing.T) {
	for _, tc := range []struct {
		name, redirects string
		code            int
	}{
		{"ordinary target", "/* /index.html 200\n", 200},
		{"absent hard target", "/* /.env 200\n", 404},
	} {
		g := staticGuardEdge(t, guardWatch, map[string]string{"index.html": "home", "_redirects": tc.redirects})
		if w := g.get("/wp-login.php"); w.Code != tc.code {
			t.Fatalf("%s: status %d, want %d", tc.name, w.Code, tc.code)
		}
		m := g.onlyMatch(t)
		if m.Kind != reqrec.KindWatch || m.Tier != reqrec.TierProbe || m.RuleID != "probe.wordpress.wp-login" || m.Status != tc.code {
			t.Fatalf("%s: match %+v", tc.name, m)
		}
	}
}

// A hard-tier path asked for directly is decided by the check in ServeHTTP,
// before the static handler runs. The handler must not file it a second time.
func TestStaticHardAtEdgeOnce(t *testing.T) {
	files := map[string]string{".env": "SECRET=1", "index.html": "home"}
	for _, mode := range []guardMode{guardWatch, guardCatalogue, guardBlock} {
		g := staticGuardEdge(t, mode, files)
		w := g.get("/.env")
		if mode != guardWatch && w.Code != 404 {
			t.Fatalf("mode %d: status %d, want 404", mode, w.Code)
		}
		if mode == guardWatch && (w.Code != 200 || w.Body.String() != "SECRET=1") {
			t.Fatalf("watch: %d %q, want the file served", w.Code, w.Body.String())
		}
		m := g.onlyMatch(t)
		if m.Tier != reqrec.TierHard || m.RuleID != "hard.secrets.env" {
			t.Fatalf("mode %d: match %+v", mode, m)
		}
	}
}

// With the guard off for a request there is no state to decide on, so the
// handler checks nothing and serves as it always did.
func TestStaticGuardOffServesAsBefore(t *testing.T) {
	g := staticGuardEdge(t, guardOff, map[string]string{".env": "SECRET=1", "_redirects": "/download /.env 200\n/* /index.html 200\n", "index.html": "home"})
	if w := g.get("/download"); w.Code != 200 || w.Body.String() != "SECRET=1" {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	if w := g.get("/wp-login.php"); w.Code != 200 || w.Body.String() != "home" {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	if len(g.rec.match) != 0 || len(g.rec.resp) != 2 {
		t.Fatalf("responses %d, matches %d; want 2 and 0", len(g.rec.resp), len(g.rec.match))
	}
}

func TestRedirectNames(t *testing.T) {
	rs, err := parseRedirects([]byte("" +
		"/old /new 301\n" +
		"/blog/:slug /posts/:slug 301\n" +
		"/docs/* /d/:splat 200\n" +
		"/xmlrpc.php /api/rpc.html 200\n" +
		"https://other.example.com/only-there /x 301\n" +
		"/nested/deep/page /y 200\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		host, p string
		want    bool
	}{
		{"site.example.com", "/old", true},
		{"site.example.com", "/xmlrpc.php", true},
		{"site.example.com", "/nested/deep/page", true},
		{"site.example.com", "/nested/deep", false},
		{"site.example.com", "/blog/hello", false},
		{"site.example.com", "/docs/a", false},
		{"site.example.com", "/docs", false},
		{"site.example.com", "/wp-login.php", false},
		{"site.example.com", "/only-there", false},
		{"other.example.com", "/only-there", true},
	} {
		if got := rs.names(tc.host, tc.p); got != tc.want {
			t.Errorf("names(%q, %q) = %v, want %v", tc.host, tc.p, got, tc.want)
		}
	}
	var none *redirectRules
	if none.names("site.example.com", "/old") {
		t.Error("a nil rule set names nothing")
	}
	// A catch-all alone names no path in particular.
	all, err := parseRedirects([]byte("/* /index.html 200\n"))
	if err != nil {
		t.Fatal(err)
	}
	if all.names("site.example.com", "/wp-login.php") {
		t.Error("a splat rule must not count as naming a path")
	}
}
