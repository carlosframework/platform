package edge

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDemoMovedHookInert(t *testing.T) {
	e, rt, counter := demoTrafficFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://example.com/moved")
		w.Header().Set("X-Carlos-Demo-Moved", "https://example.com/moved")
		w.WriteHeader(http.StatusMovedPermanently)
	}))
	r := httptest.NewRequest("GET", "https://"+rt.Host+"/", nil)
	out := httptest.NewRecorder()
	if e.demoMovedPage(out, r, rt.Host) || out.Body.Len() != 0 || len(out.Header()) != 0 {
		t.Fatal("inert hook wrote a response")
	}
	e.ServeHTTP(out, r)
	if out.Code != 502 || out.Header().Get("Location") != "" {
		t.Fatalf("app selected moved page: %d %v", out.Code, out.Header())
	}
	rt.DemoExpiresAt = time.Now().Add(-time.Second).Unix()
	demoSetProxy(e, rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("expired app dispatched") }))
	for _, host := range []string{rt.Host, "unknown.example.com"} {
		out = httptest.NewRecorder()
		e.ServeHTTP(out, httptest.NewRequest("GET", "https://"+host+"/", nil))
		if out.Code != 404 || out.Header().Get("Location") != "" || out.Body.String() != demoCopy["DEMO-GONE"]+"\n" || strings.Contains(out.Body.String(), "claim") {
			t.Fatalf("gone response: %d %s", out.Code, out.Body.String())
		}
		assertDemoPolicy(t, out.Header())
	}
	if counter.requests != 1 {
		t.Fatalf("expired host spent request: %d", counter.requests)
	}
}

func TestDemoProtectionsOrdinaryUnchanged(t *testing.T) {
	t.Run("headers-and-fallback", TestDemoPolicyOrdinaryUnchanged)
	t.Setenv("CARLOS_DEMO_DOMAIN", "demos.example.com")
	t.Run("cache-and-compression", TestEdgeCacheStoresIdentityBodies)
	t.Run("upgrades", TestUpgradesUntrackedWhenNotGoverned)
}
