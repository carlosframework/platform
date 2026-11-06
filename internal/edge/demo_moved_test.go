package edge

import (
	"bytes"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/registry"
)

func movedEdgeFixture(t *testing.T, expiry int64) (*Edge, *registry.Registry) {
	t.Helper()
	t.Setenv("CARLOS_DEMO_DOMAIN", "demos.example.com")
	t.Setenv("PLATFORM_APPS_DOMAIN", "apps.example.com")
	reg := openReg(t)
	key := ed25519.NewKeyFromSeed(make([]byte, 32))
	wire, err := democlaim.SignMoved(key, []democlaim.Moved{{DemoID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "shop.demos.example.com", TargetHost: "shop.bab.apps.example.com", ExpiresAt: expiry}})
	if err != nil {
		t.Fatal(err)
	}
	if err = reg.CompareDemoMoved(nil, wire); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.staticPub = key.Public().(ed25519.PublicKey)
	if err = e.Reload(); err != nil {
		t.Fatal(err)
	}
	return e, reg
}
func TestDemoMovedPrecedesCache(t *testing.T) {
	for _, state := range []string{"oldCached200", "noLiveRoute", "pendingRoute"} {
		t.Run(state, func(t *testing.T) {
			e, reg := movedEdgeFixture(t, time.Now().Add(time.Hour).Unix())
			act := &routeRecordingActivator{}
			e.act = act
			if state != "noLiveRoute" {
				if err := reg.Upsert(registry.Route{Host: "shop.demos.example.com", Account: "bab", App: "shop", Kind: "instance", Status: "pending", Addr: "127.0.0.1:1"}); err != nil {
					t.Fatal(err)
				}
				if err := e.Reload(); err != nil {
					t.Fatal(err)
				}
			}
			if state == "oldCached200" {
				cache := NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes)
				cache.Put(CacheKey{Host: "shop.demos.example.com", Method: "GET", Path: "/", RawQuery: "token=secret&target=https://evil.example"}, "", &CachedResponse{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/html"}}, Body: []byte("old app HTML"), StoredAt: time.Now(), TTL: time.Hour})
				e.EnableCache(cache)
			}
			t.Cleanup(func() {
				if len(act.routes) != 0 {
					t.Error("moved notice woke app")
				}
			})
			for _, method := range []string{"GET", "HEAD", "POST", "OPTIONS"} {
				r := httptest.NewRequest(method, "https://shop.demos.example.com/?token=secret&target=https://evil.example", nil)
				r.Header.Set("Cookie", "secret=x")
				w := httptest.NewRecorder()
				e.ServeHTTP(w, r)
				want := 200
				if method == "POST" || method == "OPTIONS" {
					want = 410
				}
				if w.Code != want {
					t.Fatalf("%s: %d %s", method, w.Code, w.Body.String())
				}
				if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Location") != "" {
					t.Fatal(w.Header())
				}
				if method == "GET" && !strings.Contains(w.Body.String(), `href="https://shop.bab.apps.example.com"`) {
					t.Fatal(w.Body.String())
				}
				if method == "HEAD" && w.Body.Len() != 0 {
					t.Fatal("HEAD body")
				}
				for _, bad := range []string{"secret", "evil.example", "<script", "<form", "/claim", "old app HTML"} {
					if strings.Contains(w.Body.String(), bad) {
						t.Fatal("leaked " + bad)
					}
				}
			}
		})
	}
}
func TestDemoMovedExpiry(t *testing.T) {
	e, reg := movedEdgeFixture(t, time.Now().Add(time.Hour).Unix())
	if err := reg.Delete("shop.demos.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if !e.demoMovedPage(w, httptest.NewRequest("GET", "https://shop.demos.example.com", nil), "shop.demos.example.com") {
		t.Fatal("purged source lost notice")
	}
	expired, _ := movedEdgeFixture(t, time.Now().Unix())
	w = httptest.NewRecorder()
	if expired.demoMovedPage(w, httptest.NewRequest("GET", "https://shop.demos.example.com", nil), "shop.demos.example.com") {
		t.Fatal("expiry extended")
	}
	for _, host := range []string{"deep.shop.demos.example.com", "shop.example.com"} {
		w = httptest.NewRecorder()
		if e.demoMovedPage(w, httptest.NewRequest("GET", "https://"+host, nil), host) {
			t.Fatal("foreign host")
		}
	}
}

func TestDemoMovedEscapedLink(t *testing.T) {
	var out bytes.Buffer
	if err := movedPage.Execute(&out, struct{ Title, Body, Host, Link string }{"<title>", "<body>", `shop.example.com" onclick="alert(1)`, "<link>"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), ` onclick="`) || strings.Contains(out.String(), "<title><title>") || strings.Contains(out.String(), "<body><main><h1><title>") {
		t.Fatal(out.String())
	}
}
func TestDemoMovedRevalidatesRegistry(t *testing.T) {
	e, reg := movedEdgeFixture(t, time.Now().Add(time.Hour).Unix())
	wire, err := reg.DemoMoved()
	if err != nil {
		t.Fatal(err)
	}
	if err = reg.CompareDemoMoved(wire, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err = e.Reload(); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if !e.demoMovedPage(w, httptest.NewRequest("GET", "https://shop.demos.example.com", nil), "shop.demos.example.com") {
		t.Fatal("bad refresh lost live verified page")
	}
	restarted, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.probers.Stop)
	restarted.staticPub = e.staticPub
	if err = restarted.Reload(); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	if restarted.demoMovedPage(w, httptest.NewRequest("GET", "https://shop.demos.example.com", nil), "shop.demos.example.com") {
		t.Fatal("startup trusted invalid persisted wire")
	}
	w = httptest.NewRecorder()
	r := httptest.NewRequest("GET", "https://ordinary.example.com/", nil)
	if e.handleDemoRequest(w, r, true) {
		t.Fatal("ordinary host intercepted")
	}
}

func TestDemoMovedCapabilityConfiguration(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey)
	for _, missing := range []string{"none", "key", "short-key", "demo-domain", "apps-domain"} {
		t.Run(missing, func(t *testing.T) {
			e := &Edge{staticPub: key, appsDomain: "apps.example.com"}
			e.demo.Domain = "demos.example.com"
			switch missing {
			case "key":
				e.staticPub = nil
			case "short-key":
				e.staticPub = []byte{1}
			case "demo-domain":
				e.demo.Domain = ""
			case "apps-domain":
				e.appsDomain = ""
			}
			if got := e.DemoMovedReady(); got != (missing == "none") {
				t.Fatalf("configured=%v with missing %s", got, missing)
			}
		})
	}
	var e *Edge
	if e.DemoMovedReady() {
		t.Fatal("absent edge advertised capability")
	}
}
