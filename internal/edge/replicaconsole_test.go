package edge

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

func TestFleetReplicaConsoleOnTunnelHost(t *testing.T) {
	var hits atomic.Int32
	console := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != `{"op":"acquire"}` || r.Header.Get("Authorization") != "Bearer fleet-token" || r.Header.Get("Carlos-Tunnel-Name") != "fleet/box" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("upstream request: %s %v %q %v", r.URL, r.Header, body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream-Path", r.URL.RequestURI())
		_, _ = io.WriteString(w, `{"lease":{}}`)
	}))
	defer console.Close()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "app") }))
	defer app.Close()
	reg := openReg(t)
	rt := registry.Route{Host: "console.test", App: "console", Unit: "console.service", Kind: "service", Addr: console.Listener.Addr().String(), Status: "ready", Version: "v-test"}
	for _, route := range []registry.Route{rt, {Host: "app.test", Kind: "service", Addr: app.Listener.Addr().String(), Status: "ready"}} {
		if err := reg.Upsert(route); err != nil {
			t.Fatal(err)
		}
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer e.probers.Stop()
	e.EnableTunnels(NewTunnelHub("tunnel.test", nil))
	const prefix = "/api/fleet/replicas/a/app/h/"
	for _, tc := range []struct {
		method, host, path string
		code               int
		body               string
		hit                bool
	}{
		{"POST", "tunnel.test", prefix + "coordinator", 200, `{"lease":{}}`, true},
		{"POST", "tunnel.test:443", prefix + "release", 200, `{"lease":{}}`, true},
		{"POST", "tunnel.test", prefix + "retire-ack", 200, `{"lease":{}}`, true},
		{"GET", "tunnel.test", prefix + "coordinator", 404, "", false},
		{"POST", "tunnel.test", "/api/fleet/replicas", 404, "", false},
		{"POST", "tunnel.test", "/api/fleet/replicas-other/a", 404, "", false},
		{"POST", "tunnel.test", "/api/accounts", 404, "", false},
		{"POST", "tunnel.test", "/api%2Ffleet%2Freplicas%2Fx", 404, "", false},
		{"POST", "tunnel.test", "/api/fleet/replicas/../../cli/apps/x", 404, "", false},
		{"POST", "tunnel.test", "//api/fleet/replicas/x", 404, "", false},
		{"POST", "tunnel.test", "/api/fleet/replicas/%2e%2e/x", 404, "", false},
		{"POST", "tunnel.test", "/api/fleet/replicas/a%2Fb/app/h/coordinator", 404, "", false},
		{"GET", "tunnel.test", "/register", 401, "", false},
		{"POST", "app.test", prefix + "coordinator", 200, "app", false},
		{"POST", "unknown.test", prefix + "coordinator", 404, "", false},
		{"POST", "console.test", prefix + "coordinator", 200, `{"lease":{}}`, true},
	} {
		t.Run(tc.method+tc.host+tc.path, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			req := httptest.NewRequest(tc.method, "https://"+tc.host+tc.path, strings.NewReader(`{"op":"acquire"}`)).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer fleet-token")
			req.Header.Set("Carlos-Tunnel-Name", "fleet/box")
			req.Header.Set("Content-Type", "application/json")
			before := hits.Load()
			w := httptest.NewRecorder()
			e.ServeHTTP(w, req)
			if w.Code != tc.code || tc.body != "" && w.Body.String() != tc.body || (hits.Load() > before) != tc.hit {
				t.Fatalf("response %d %q, console hits %d", w.Code, w.Body.String(), hits.Load()-before)
			}
			if tc.hit && w.Header().Get("X-Upstream-Path") != tc.path {
				t.Fatalf("upstream path: %q", w.Header().Get("X-Upstream-Path"))
			}
			if tc.hit && w.Header().Get("X-Carlos-Version") != "v-test" {
				t.Fatal("missing console version header")
			}
		})
	}
	// A tenant app named console must not become the reserved API upstream.
	rt.Account = "a"
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("POST", "https://tunnel.test"+prefix+"coordinator", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("tenant console: %d", w.Code)
	}
}

// TestReplicaConsoleConfiguredEndpoint (#511): with CARLOS_REPLICA_CONSOLE_ADDR
// set, a box's replica call goes to that endpoint and nowhere else, whatever
// the registry holds. Route rows come from deployment records, which a
// legacy direct-S3 fleet box can write: an injected console.service row, a
// system console row, or the configured console's own row rewritten to
// another loopback port neither take the call nor make it ambiguous. The
// version header the box needs is the hub's build, never a route's.
func TestReplicaConsoleConfiguredEndpoint(t *testing.T) {
	server := func(name string, hits *atomic.Int32) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if r.Header.Get("Authorization") != "Bearer fleet-token" || r.URL.Path != "/api/fleet/replicas/a/app/h/coordinator" {
				t.Errorf("%s got %s %v", name, r.URL, r.Header)
			}
			_, _ = io.WriteString(w, name)
		}))
		t.Cleanup(s.Close)
		return s
	}
	var configuredHits, systemHits, injectedHits, rewrittenHits atomic.Int32
	configured := server("configured", &configuredHits)
	system := server("system", &systemHits)
	injected := server("injected", &injectedHits)
	rewritten := server("rewritten", &rewrittenHits)
	addr, err := parseReplicaConsoleAddr(configured.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	reg := openReg(t)
	rows := []registry.Route{
		// Tito's shape: the console row in its operator account, at the
		// configured address, plus the platform row for the same app.
		{Host: "console.staging.example.com", Account: "bab", App: "console", Unit: "console.service", Kind: "instance", Addr: addr, Status: "ready", Version: "route-version"},
		{Host: "console.bab.staging.example.com", Account: "bab", App: "console", Kind: "instance", Addr: addr, Status: "ready", Platform: true},
		{Host: "console.test", App: "console", Unit: "console.service", Kind: "instance", Addr: system.Listener.Addr().String(), Status: "ready", Version: "route-version"},
		{Host: "injected.test", Account: "x", App: "console", Unit: "console.service", Kind: "instance", Addr: injected.Listener.Addr().String(), Status: "ready", Version: "route-version"},
	}
	for _, rt := range rows {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer e.probers.Stop()
	WithReplicaConsoleAddr(addr)(e)
	e.EnableTunnels(NewTunnelHub("tunnel.test", nil))
	post := func() *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", "https://tunnel.test/api/fleet/replicas/a/app/h/coordinator", strings.NewReader(`{"op":"acquire"}`))
		req.Header.Set("Authorization", "Bearer fleet-token")
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w
	}
	check := func(stage string) {
		t.Helper()
		w := post()
		if w.Code != 200 || w.Body.String() != "configured" {
			t.Fatalf("%s: %d %q", stage, w.Code, w.Body.String())
		}
		if v := w.Header().Get("X-Carlos-Version"); v == "" || v == "route-version" {
			t.Fatalf("%s: version header %q, want the hub's build", stage, v)
		}
	}
	check("configured")
	// The configured console's own row rewritten to another loopback
	// port, as a record writer could: the call still goes to the endpoint.
	rows[0].Addr = rewritten.Listener.Addr().String()
	if err := reg.Upsert(rows[0]); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	check("row rewritten")
	if systemHits.Load()+injectedHits.Load()+rewrittenHits.Load() != 0 {
		t.Fatalf("route upstreams reached: system %d injected %d rewritten %d", systemHits.Load(), injectedHits.Load(), rewrittenHits.Load())
	}
	// The endpoint down: 502 with no version, which the box reads as the
	// console unreachable; no route upstream stands in.
	configured.Close()
	if w := post(); w.Code != http.StatusBadGateway || w.Header().Get("X-Carlos-Version") != "" {
		t.Fatalf("endpoint down: %d %q", w.Code, w.Header().Get("X-Carlos-Version"))
	}
	if systemHits.Load()+injectedHits.Load()+rewrittenHits.Load() != 0 {
		t.Fatal("a route upstream stood in for the configured endpoint")
	}
}

// TestReplicaConsoleUnconfiguredIgnoresAccountRows: without the setting, an
// account-owned console.service row beside the system console neither takes
// the call nor makes it ambiguous, and alone it is not the console.
func TestReplicaConsoleUnconfiguredIgnoresAccountRows(t *testing.T) {
	var systemHits, ownedHits atomic.Int32
	system := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { systemHits.Add(1) }))
	defer system.Close()
	owned := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ownedHits.Add(1) }))
	defer owned.Close()
	ownedRow := registry.Route{Host: "console.staging.example.com", Account: "bab", App: "console", Unit: "console.service", Kind: "instance", Addr: owned.Listener.Addr().String(), Status: "ready", Version: "v"}
	systemRow := registry.Route{Host: "console.test", App: "console", Unit: "console.service", Kind: "instance", Addr: system.Listener.Addr().String(), Status: "ready", Version: "v"}
	for _, tc := range []struct {
		name   string
		rows   []registry.Route
		code   int
		answer string
	}{
		{"system beside account-owned", []registry.Route{systemRow, ownedRow}, 200, ""},
		{"account-owned alone", []registry.Route{ownedRow}, 503, "replica-console-missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			systemHits.Store(0)
			ownedHits.Store(0)
			reg := openReg(t)
			for _, rt := range tc.rows {
				if err := reg.Upsert(rt); err != nil {
					t.Fatal(err)
				}
			}
			e, err := New(reg, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer e.probers.Stop()
			e.EnableTunnels(NewTunnelHub("tunnel.test", nil))
			w := httptest.NewRecorder()
			e.ServeHTTP(w, httptest.NewRequest("POST", "https://tunnel.test/api/fleet/replicas/a/app/h/coordinator", strings.NewReader(`{}`)))
			if w.Code != tc.code || w.Header().Get("X-Carlos-Answer") != tc.answer || ownedHits.Load() != 0 || (systemHits.Load() == 1) != (tc.code == 200) {
				t.Fatalf("%d %q system %d owned %d", w.Code, w.Header().Get("X-Carlos-Answer"), systemHits.Load(), ownedHits.Load())
			}
		})
	}
}

func TestParseReplicaConsoleAddr(t *testing.T) {
	for in, want := range map[string]string{"": "", " 127.0.0.1:8090 ": "127.0.0.1:8090", "[::1]:8090": "[::1]:8090", "127.0.0.2:1": "127.0.0.2:1"} {
		got, err := parseReplicaConsoleAddr(in)
		if err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"localhost:8090", "10.0.0.1:8090", "0.0.0.0:8090", "console.example.com:8090", "127.0.0.1", "127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:http", "http://127.0.0.1:8090", "[fe80::1%eth0]:8090"} {
		if got, err := parseReplicaConsoleAddr(bad); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}

// TestReplicaConsoleAddrFromHostEnv: the hub reads the setting when it arms
// its tunnels, and a bad value fails the boot.
func TestReplicaConsoleAddrFromHostEnv(t *testing.T) {
	reg := openReg(t)
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer e.probers.Stop()
	t.Setenv("CARLOS_FLEET", "")
	t.Setenv("CARLOS_TUNNEL_HOST", "tunnel.test")
	t.Setenv(replicaConsoleAddrEnv, "10.0.0.1:8090")
	if err := enableTunnelsFromEnv(e); err == nil || !strings.Contains(err.Error(), replicaConsoleAddrEnv) {
		t.Fatalf("bad value: %v", err)
	}
	t.Setenv(replicaConsoleAddrEnv, "127.0.0.1:8090")
	if err := enableTunnelsFromEnv(e); err != nil || e.replicaConsole == nil {
		t.Fatalf("good value: %v, configured %v", err, e.replicaConsole != nil)
	}
}

// TestHubRoutesFleetSeedsToConsole: the seeds door rides the same hub-to-
// console hand-off as the replica door, POST only, clean paths only.
func TestHubRoutesFleetSeedsToConsole(t *testing.T) {
	var hits atomic.Int32
	console := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("X-Upstream-Path", r.URL.RequestURI())
		_, _ = io.WriteString(w, `{}`)
	}))
	defer console.Close()
	reg := openReg(t)
	rt := registry.Route{Host: "console.test", App: "console", Unit: "console.service", Kind: "service", Addr: console.Listener.Addr().String(), Status: "ready", Version: "v-test"}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer e.probers.Stop()
	e.EnableTunnels(NewTunnelHub("tunnel.test", nil))
	const prefix = "/api/fleet/seeds/a/app/h/"
	for _, tc := range []struct {
		method, path string
		hit          bool
	}{
		{"POST", prefix + "placed", true},
		{"POST", prefix + "failed", true},
		{"GET", prefix + "placed", false},
		{"POST", "/api/fleet/seeds", false},
		{"POST", "/api/fleet/seeds-other/a", false},
		{"POST", "/api/fleet/seeds/../../cli/apps/x", false},
		{"POST", "//api/fleet/seeds/x", false},
		{"POST", "/api/fleet/seeds/%2e%2e/x", false},
		{"POST", "/api/fleet/seeds/a%2Fb/app/h/placed", false},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			req := httptest.NewRequest(tc.method, "https://tunnel.test"+tc.path, strings.NewReader(`{}`)).WithContext(ctx)
			before := hits.Load()
			w := httptest.NewRecorder()
			e.ServeHTTP(w, req)
			if got := hits.Load() > before; got != tc.hit {
				t.Fatalf("console hit = %v, want %v (status %d)", got, tc.hit, w.Code)
			}
			if tc.hit && w.Header().Get("X-Upstream-Path") != tc.path {
				t.Fatalf("upstream path: %q", w.Header().Get("X-Upstream-Path"))
			}
		})
	}
}
