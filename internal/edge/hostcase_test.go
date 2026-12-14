package edge

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"golang.org/x/crypto/acme/autocert"
)

func TestEdgeHostCase(t *testing.T) {
	var calls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Cache-Control", "max-age=60")
		w.Write([]byte(r.Host))
	}))
	t.Cleanup(backend.Close)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "key.example", Kind: "instance", Addr: backend.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	upsertAlias(t, reg, "*.alias.example", "key.example")
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableTunnels(NewTunnelHub("Tunnel.example", nil))

	for _, tc := range []struct {
		host string
		code int
		body string
	}{
		{"KEY.EXAMPLE", 200, "key.example"},
		{"KeY.Example:8443", 200, "key.example:8443"},
		{"One.ALIAS.EXAMPLE", 200, "one.alias.example"},
		{"UNKNOWN.EXAMPLE", 404, "unknown host\n"},
		{"KEY.EXAMPLE.", 404, "unknown host\n"},
		{"KEY.EXAMPLE", 404, "unknown host\n"},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.Host = tc.host
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		if rec.Code != tc.code || rec.Body.String() != tc.body {
			t.Errorf("%s: got %d %q, want %d %q", tc.host, rec.Code, rec.Body.String(), tc.code, tc.body)
		}
	}
	for _, host := range []string{"tunnel.example", "TUNNEL.EXAMPLE:443"} {
		if rec := get(e, "GET", "https://"+host+"/register"); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: got %d, want tunnel authentication (401)", host, rec.Code)
		}
	}

	m := &autocert.Manager{HostPolicy: e.issuerHostPolicy()}
	rec := httptest.NewRecorder()
	m.HTTPHandler(e.httpFallbackHandler()).ServeHTTP(rec, httptest.NewRequest("GET", "http://KEY.EXAMPLE:80/Path?q=X", nil))
	if loc := rec.Header().Get("Location"); rec.Code != 302 || loc != "https://key.example/Path?q=X" {
		t.Errorf("HTTP redirect: got %d %q", rec.Code, loc)
	}

	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	before := calls.Load()
	for _, host := range []string{"KEY.EXAMPLE", "key.example"} {
		if rec := get(e, "GET", "https://"+host+"/cached"); rec.Code != 200 || rec.Body.String() != "key.example" {
			t.Errorf("%s: got %d %q", host, rec.Code, rec.Body.String())
		}
	}
	if n := calls.Load() - before; n != 1 || len(e.cache.entries) != 1 {
		t.Errorf("got %d backend calls and %d entries, want one each", n, len(e.cache.entries))
	}
}

func TestEdgeHostCaseGate(t *testing.T) {
	e, _, _, _ := gatedEdge(t, refusingActivator{t: t}, true)
	if rec := get(e, "GET", "https://GATED.EXAMPLE.COM/docs"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", rec.Code)
	}
}

func TestLowerRequestHost(t *testing.T) {
	for _, raw := range []string{"AK.example:443", "EXAMPLE.\xff", "KEY.EXAMPLE"} {
		if got := lowerRequestHost(raw); got != raw {
			t.Errorf("changed %q to %q", raw, got)
		}
	}
	if got := lowerRequestHost("KEY.EXAMPLE.:443"); got != "key.example.:443" {
		t.Errorf("got %q", got)
	}
	var got string
	if n := testing.AllocsPerRun(100, func() { got = lowerRequestHost("key.example:443") }); n != 0 || got != "key.example:443" {
		t.Errorf("a lowercase host became %q with %v allocations", got, n)
	}
}

// The demo API's site in capitals is that site, not another host.
func TestEdgeHostCaseDemoAPI(t *testing.T) {
	demoAPISettings(t)
	e, promote := markdownEdge(t)
	t.Cleanup(e.probers.Stop)
	if e.staticLock != nil {
		t.Cleanup(func() { e.staticLock.Close() })
	}
	promote(t, "v1", map[string]string{"index.html": "page"})
	demoAPIArm(t, e)
	demoAPIBackend(t, e, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(202) }))
	if w := demoAPIRequest(e, "EXAMPLE.COM", "POST", "/api/demo/apps", nil); w.Code != 202 {
		t.Errorf("got %d, want 202", w.Code)
	}
}
