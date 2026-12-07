package edge

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// staticAliasWorld is a gated static app on a custom domain as a real box
// holds it (#1760): the site abc/docs shipped and promoted on the channels
// "edge", "beta" and "canary/c1", each with its own body, the instance record's route (docs.example.com,
// Provisioned, Gate set, on "edge"), the platform row the domains pass
// mints for it (mintedRoute: Kind static, the same account, app and
// channel, no socket, no gate) and the account-name address the namespace
// pass derives to the minted host.
type staticAliasWorld struct {
	reg  *registry.Registry
	e    *Edge
	srv  *httptest.Server
	hash string
}

func newStaticAliasWorld(t *testing.T) *staticAliasWorld {
	t.Helper()
	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	priv, pub := testKeys(t)
	for _, v := range []struct{ version, body, channel string }{{"v1", "secret docs", "edge"}, {"v2", "secret beta", "beta"}, {"v3", "secret canary", "canary/c1"}} {
		tarball, err := PackDir(writeTree(t, map[string]string{"index.html": v.body, "p/index.html": v.body + " under p"}))
		if err != nil {
			t.Fatal(err)
		}
		m := release.Manifest{Schema: 1, App: "docs", Version: v.version, Kind: "static",
			Artifacts: map[string]release.Artifact{siteArtifactFile: {}}}
		if err := release.Ship(context.Background(), store, "abc", m, map[string][]byte{siteArtifactFile: tarball}); err != nil {
			t.Fatal(err)
		}
		if err := release.Promote(context.Background(), store, priv, "abc", "docs", v.channel, v.version); err != nil {
			t.Fatal(err)
		}
	}
	h, err := gate.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	w := &staticAliasWorld{reg: openReg(t), hash: h}
	for _, rt := range []registry.Route{
		{Host: "docs.example.com", Kind: "static", Account: "abc", App: "docs", Channel: "edge", Status: "ready", Gate: h, Provisioned: true},
		{Host: "docs.abc.oncarlos.com", Kind: "static", Account: "abc", App: "docs", Channel: "edge", Status: "ready", Platform: true},
	} {
		w.upsert(t, rt)
	}
	if err := w.reg.UpsertAlias(registry.RouteAlias{Alias: "docs.shop.oncarlos.com", Host: "docs.abc.oncarlos.com",
		Account: "abc", App: "docs", CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	w.e, err = New(w.reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.e.EnableStatic(store, pub, filepath.Join(t.TempDir(), "cache"))
	w.reload(t)
	w.srv = httptest.NewServer(w.e)
	t.Cleanup(w.srv.Close)
	return w
}

func (w *staticAliasWorld) upsert(t *testing.T, rt registry.Route) {
	t.Helper()
	if err := w.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
}

func (w *staticAliasWorld) reload(t *testing.T) {
	t.Helper()
	if err := w.e.Reload(); err != nil {
		t.Fatal(err)
	}
}

// get answers host's "/" with cookie, the body read.
func (w *staticAliasWorld) get(t *testing.T, host, cookie string) (int, string) {
	t.Helper()
	resp := doHost(t, w.srv, http.MethodGet, host, "/", cookie)
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// cookie is a valid gate cookie for the record host.
func (w *staticAliasWorld) cookie() string {
	return gate.CookieName + "=" + gate.Mint("docs.example.com", w.hash, time.Now().Add(time.Hour))
}

var staticAliasHosts = []string{"docs.example.com", "docs.abc.oncarlos.com", "docs.shop.oncarlos.com"}

// wantGated fails unless every host answers 401 and no site bytes without
// a cookie, and body with the record host's cookie.
func (w *staticAliasWorld) wantGated(t *testing.T, body string) {
	t.Helper()
	for _, host := range staticAliasHosts {
		if code, b := w.get(t, host, ""); code != http.StatusUnauthorized || strings.Contains(b, "secret") {
			t.Errorf("%s without a cookie: %d %q, want 401 and no site bytes", host, code, b)
		}
		if code, b := w.get(t, host, w.cookie()); code != http.StatusOK || b != body {
			t.Errorf("%s with the record host's cookie: %d %q, want 200 %q", host, code, b, body)
		}
	}
}

// A gated static app's platform addresses are gated by its gate (#1760):
// the minted <app>.<sqid> host and the account-name address derived to it
// answer the gate page and never the site, as the custom host does; the
// record host's gate cookie admits on each.
func TestGatedStaticAppIsGatedOnItsPlatformAliases(t *testing.T) {
	w := newStaticAliasWorld(t)
	w.wantGated(t, "secret docs")
}

// The domains pass never re-mints an apex, so the minted row keeps the
// channel it was minted with. The owner moving to another channel leaves
// the apex gated, serving what the owner serves (Astra R1 P1.1).
func TestGatedStaticAliasStaysGatedWhenTheOwnerChangesChannel(t *testing.T) {
	w := newStaticAliasWorld(t)
	w.upsert(t, registry.Route{Host: "docs.example.com", Kind: "static", Account: "abc", App: "docs", Channel: "beta",
		Status: "ready", Gate: w.hash, Provisioned: true})
	w.reload(t)
	w.wantGated(t, "secret beta")
}

// wantRefused fails unless host is answered by nothing: no 200 and no
// bytes of any site or of the catch-all, with or without the record host's
// gate cookie.
func (w *staticAliasWorld) wantRefused(t *testing.T, host string) {
	t.Helper()
	for _, cookie := range []string{"", w.cookie()} {
		if code, b := w.get(t, host, cookie); code == http.StatusOK || strings.Contains(b, "secret") || strings.Contains(b, "catch-all") {
			t.Errorf("%s (cookie %t): %d %q, want it refused", host, cookie != "", code, b)
		}
	}
	if _, ok := w.e.current()[host]; ok {
		t.Errorf("refused %s has an entry", host)
	}
}

// A refused static apex (an ungated static route of the app beside the
// gated one) is answered by nothing, not even a catch-all of its parent
// (Astra R1 P1.3). The name attached to it is skipped, as main skips an
// attachment of any refused row, and is then an unrouted name: a catch-all
// of its own parent answers it with its own content, never the site's
// (Paul's cut, 2026-12-07).
func TestRefusedStaticAliasIsNotAnsweredByACatchAll(t *testing.T) {
	w := newStaticAliasWorld(t)
	backend, _ := cookieEchoBackend(t, "catch-all page")
	w.upsert(t, registry.Route{Host: "docs-beta.example.com", Kind: "static", Account: "abc", App: "docs", Channel: "beta",
		Status: "ready", Provisioned: true})
	w.upsert(t, registry.Route{Host: "other.example.com", Kind: "service", Account: "abc", App: "other",
		Addr: backend.Listener.Addr().String(), Status: "ready"})
	upsertAlias(t, w.reg, "*.abc.oncarlos.com", "other.example.com")
	upsertAlias(t, w.reg, "*.shop.oncarlos.com", "other.example.com")
	w.reload(t)
	for _, h := range []string{"else.abc.oncarlos.com", "else.shop.oncarlos.com"} {
		if code, b := w.get(t, h, ""); code != http.StatusOK || b != "catch-all page" {
			t.Fatalf("fixture: the catch-all does not answer %s: %d %q", h, code, b)
		}
	}
	w.wantRefused(t, "docs.abc.oncarlos.com")
	for _, cookie := range []string{"", w.cookie()} {
		if code, b := w.get(t, "docs.shop.oncarlos.com", cookie); strings.Contains(b, "secret") || code == http.StatusOK && b != "catch-all page" {
			t.Errorf("attached name (cookie %t): %d %q, want the catch-all's own page or nothing, never the site", cookie != "", code, b)
		}
	}
	if up := w.e.current()["docs.shop.oncarlos.com"]; up.route.Host != "" {
		t.Errorf("the attached name has an exact entry for %s", up.route.Host)
	}
}

// A gated app's canary is not served on its platform name: folding it onto
// the owner would serve the owner's build (Astra R2 P1.3). The owner and
// its apex still serve their own release.
func TestGatedStaticAppsCanaryIsRefused(t *testing.T) {
	w := newStaticAliasWorld(t)
	w.upsert(t, registry.Route{Host: "c1.docs.abc.oncarlos.com", Kind: "static", Account: "abc", App: "docs", Channel: "canary/c1",
		Status: "ready", Platform: true, Canary: true})
	w.reload(t)
	w.wantRefused(t, "c1.docs.abc.oncarlos.com")
	w.wantGated(t, "secret docs")
}

// The owner retired (its record gone, its route removed): the minted apex
// that outlives it is refused, not served open from its copied channel
// (Astra R2 P1.2), and so is the name attached to it.
func TestStaticAliasOfARetiredOwnerIsRefused(t *testing.T) {
	w := newStaticAliasWorld(t)
	if err := w.reg.Delete("docs.example.com"); err != nil {
		t.Fatal(err)
	}
	w.reload(t)
	w.wantRefused(t, "docs.abc.oncarlos.com")
	w.wantRefused(t, "docs.shop.oncarlos.com")
}

// A regional name colliding with a gated static app's folded apex is
// denied, as it was on main when the apex was its own entry (Astra R3
// P1.3): the fold keeps the minted row's identity for the regional fold
// (upstream.staticApex), so an eligible regional target (an ungated
// instance of the same app) never takes the minted name.
func TestRegionalNameOverAFoldedStaticApexIsDenied(t *testing.T) {
	w := newStaticAliasWorld(t)
	w.upsert(t, registry.Route{Host: "inst.example.com", Kind: "instance", Account: "abc", App: "docs",
		Socket: filepath.Join(t.TempDir(), "i.sock"), Status: "ready", Provisioned: true, Region: "eu"})
	if err := w.reg.ReplaceRegionalSet("docs.abc.oncarlos.com", []registry.RegionalDomain{{Host: "docs.abc.oncarlos.com",
		Target: "inst.example.com", Account: "abc", App: "docs", Region: "eu"}}); err != nil {
		t.Fatal(err)
	}
	w.reload(t)
	up := w.e.current()["docs.abc.oncarlos.com"]
	if up.regional != regionalDeny || !up.regionalConflict || up.route.Host == "inst.example.com" {
		t.Fatalf("apex entry = regional %v conflict %t route %q, want the regional deny over a real route", up.regional, up.regionalConflict, up.route.Host)
	}
	if code, b := w.get(t, "docs.abc.oncarlos.com", ""); code != http.StatusServiceUnavailable || strings.Contains(b, "secret") {
		t.Errorf("apex: %d %q, want the regional 503", code, b)
	}
	// The gated owner and the name attached to the apex are unchanged.
	if code, _ := w.get(t, "docs.example.com", ""); code != http.StatusUnauthorized {
		t.Errorf("owner without a cookie: %d, want 401", code)
	}
}

// A gated app's folded apex routes no prefix of its own (Astra R4): every
// request to it goes to the owner under the owner's gate. The stored path
// row names an ungated static route of the same app, bound to a tunnel and
// so not a local owner, which a box with tunnels off still serves through
// the static arm; through the apex's prefix it would answer the protected
// release with no password.
func TestFoldedStaticApexRoutesNoPrefixAroundTheGate(t *testing.T) {
	w := newStaticAliasWorld(t)
	w.upsert(t, registry.Route{Host: "docs-t.example.com", Kind: "static", Account: "abc", App: "docs", Channel: "edge",
		Tunnel: "home", Status: "ready", Provisioned: true})
	if err := w.reg.UpsertPath(registry.RoutePath{Host: "docs.abc.oncarlos.com", Prefix: "p", Target: "docs-t.example.com",
		Account: "abc", App: "docs"}); err != nil {
		t.Fatal(err)
	}
	w.reload(t)
	if code, b := w.getPath(t, "docs-t.example.com", "/", ""); code != http.StatusOK || b != "secret docs" {
		t.Fatalf("fixture: the tunnel-bound route is not served here: %d %q", code, b)
	}
	for _, path := range []string{"/p/", "/p/index.html", "/p"} {
		code, b := w.getPath(t, "docs.abc.oncarlos.com", path, "")
		if code != http.StatusUnauthorized || strings.Contains(b, "secret") {
			t.Errorf("apex %s without a cookie: %d %q, want the gate's 401 and no site bytes", path, code, b)
		}
	}
	if up := w.e.current()["docs.abc.oncarlos.com"]; up.paths != nil {
		t.Errorf("the folded apex has a prefix map: %v", up.paths)
	}
	w.wantGated(t, "secret docs")
}

// getPath answers host's path with cookie, the body read.
func (w *staticAliasWorld) getPath(t *testing.T, host, path, cookie string) (int, string) {
	t.Helper()
	resp := doHost(t, w.srv, http.MethodGet, host, path, cookie)
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}
