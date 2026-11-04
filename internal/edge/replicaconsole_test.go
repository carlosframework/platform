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
