package edge

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// tunnelReq builds a request that is well-formed EXCEPT for the credentials
// under test: valid upgrade headers, so the auth cases below can only fail on
// auth. Pass an empty token to send no Authorization header at all.
func tunnelReq(name, token string) *http.Request {
	req := httptest.NewRequest("GET", "/register", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", tunnelUpgradeProto)
	req.Header.Set("Carlos-Tunnel-Name", name)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func TestTunnelRegisterRejectsBadToken(t *testing.T) {
	// TWO clients on purpose: with only one configured, no test here can tell
	// "every token is bound to its own channel" apart from "any known token
	// admits any known channel" — an implementation looping over h.clients
	// would pass a single-client table unchanged.
	hub := NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit", "hq": "other"})
	for _, tc := range []struct{ desc, name, token string }{
		{"no auth", "", ""},
		{"wrong token", "pi-box", "nope"},
		{"unknown name", "nosuch", "sekrit"},
		{"empty name", "", "sekrit"},
		// The binding property itself: a valid token may only ever claim ITS
		// OWN channel name, in either direction.
		{"cross-name", "hq", "sekrit"},
		{"cross-name reversed", "pi-box", "other"},
	} {
		rec := httptest.NewRecorder()
		hub.ServeHTTP(rec, tunnelReq(tc.name, tc.token))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s (name=%q token=%q): got %d, want 401", tc.desc, tc.name, tc.token, rec.Code)
		}
	}
}

// Scheme-less credential: "Authorization: sekrit" must not authenticate even
// though "sekrit" is the correct configured token — TrimPrefix would have let
// this through unchanged (nothing to strip), which is the bug this pins.
func TestTunnelRegisterRejectsSchemelessAuthorization(t *testing.T) {
	hub := NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"})
	req := tunnelReq("pi-box", "")
	req.Header.Set("Authorization", "sekrit") // no "Bearer " prefix
	rec := httptest.NewRecorder()
	hub.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("scheme-less Authorization: got %d, want 401", rec.Code)
	}
}

func TestTunnelRegisterAuthPrecedesUpgradeCheck(t *testing.T) {
	hub := NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"})
	req := httptest.NewRequest("GET", "/register", nil) // no upgrade headers at all
	req.Header.Set("Authorization", "Bearer nope")
	req.Header.Set("Carlos-Tunnel-Name", "pi-box")
	rec := httptest.NewRecorder()
	hub.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401 — an unauthenticated caller must not learn which upgrade protocols we speak", rec.Code)
	}
}

func TestTunnelRegisterRejectsWrongUpgrade(t *testing.T) {
	hub := NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"})
	for _, tc := range []struct{ desc, conn, upgrade string }{
		{"no upgrade headers", "", ""},
		{"missing Upgrade", "Upgrade", ""},
		{"missing Connection", "", tunnelUpgradeProto},
		{"wrong version", "Upgrade", "carlos-tunnel/2"},
		{"other protocol", "Upgrade", "websocket"},
	} {
		req := httptest.NewRequest("GET", "/register", nil)
		req.Header.Set("Authorization", "Bearer sekrit")
		req.Header.Set("Carlos-Tunnel-Name", "pi-box")
		if tc.conn != "" {
			req.Header.Set("Connection", tc.conn)
		}
		if tc.upgrade != "" {
			req.Header.Set("Upgrade", tc.upgrade)
		}
		rec := httptest.NewRecorder()
		hub.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", tc.desc, rec.Code)
			continue
		}
		// A future carlos-tunnel/2 host must get a diagnosable refusal.
		if !strings.Contains(rec.Body.String(), tunnelUpgradeProto) {
			t.Errorf("%s: body %q should name the expected protocol", tc.desc, rec.Body.String())
		}
	}
}

func TestTunnelRegisterAcceptsTokenWiseConnectionHeader(t *testing.T) {
	hub := NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"})
	req := httptest.NewRequest("GET", "/register", nil)
	req.Header.Set("Authorization", "Bearer sekrit")
	req.Header.Set("Carlos-Tunnel-Name", "pi-box")
	req.Header.Set("Connection", "keep-alive, Upgrade") // token-wise, per RFC 7230
	req.Header.Set("Upgrade", "Carlos-Tunnel/1")        // protocol names are case-insensitive
	rec := httptest.NewRecorder()
	hub.ServeHTTP(rec, req)
	// This request passes auth AND the upgrade gate, then dies at the hijack,
	// which httptest.NewRecorder cannot do — so 500 (not 400) is how we know
	// the gate let it through. The real 101 is Task 10's e2e.
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500 (past the upgrade gate, stopped at the hijack)", rec.Code)
	}
}

func TestTunnelRegisterRejectsUnknownPath(t *testing.T) {
	hub := NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"})
	req := httptest.NewRequest("GET", "/anything-else", nil)
	rec := httptest.NewRecorder()
	hub.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}

func TestParseTunnelClients(t *testing.T) {
	got, err := parseTunnelClients("pi-box=sekrit,hq=other")
	if err != nil || got["pi-box"] != "sekrit" || got["hq"] != "other" {
		t.Fatalf("parse: %v %v", got, err)
	}
	if _, err := parseTunnelClients("malformed"); err == nil {
		t.Fatal("want error on entry without '='")
	}
}

// tunnelRoute upserts one route into a fresh registry (openReg, the package's
// one registry harness — edge_test.go) and returns the registry.
func tunnelRoute(t *testing.T, rt registry.Route) *registry.Registry {
	t.Helper()
	reg := openReg(t)
	if err := reg.Upsert(rt); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	return reg
}

func TestReloadBuildsTunnelBackedRoute(t *testing.T) {
	reg := tunnelRoute(t, registry.Route{
		Host: "demo.example", Kind: "instance", Status: "ready", Tunnel: "pi-box",
	})
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Before EnableTunnels the route has no backend at all: it must not be
	// served, and must not burn an ACME issuance either.
	if e.Allowed("demo.example") {
		t.Fatal("tunnel-backed route served with no hub configured")
	}
	hub := NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"})
	e.EnableTunnels(hub)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if !e.Allowed("demo.example") {
		t.Fatal("tunnel-backed route not served after EnableTunnels+Reload")
	}
	if !e.Allowed("tunnel.test") {
		t.Fatal("reserved tunnel hostname must be Allowed (autocert HostPolicy)")
	}
	// Channel down -> 502, not a hang.
	req := httptest.NewRequest("GET", "http://demo.example/", nil)
	req.Host = "demo.example"
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("disconnected tunnel: got %d, want 502", rec.Code)
	}
}

// The reserved hostname is answered by the hub itself, ahead of the route
// table — so a registration attempt reaches the handshake (401 here, no
// credentials) instead of the unknown-host 404.
func TestEdgeInterceptsReservedTunnelHost(t *testing.T) {
	e, err := New(openReg(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableTunnels(NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"}))
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	req := tunnelReq("pi-box", "nope")
	req.Host = "tunnel.test:443" // host:port must still match the reserved name
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401 — the reserved host must reach the hub, not the route table", rec.Code)
	}
}

// `carlos route -tunnel` is a narrow UPDATE: it does not clear the route's
// socket/addr. So a route can legitimately carry both, and which one wins is
// a real decision, not a moot one:
//   - hub configured  -> the tunnel wins (the newest, most explicit binding).
//   - no hub on this box -> the old addr keeps serving, rather than the host
//     dropping off the air on an edge that cannot honor the tunnel.
func TestTunnelBindingWinsOverAddrOnlyWhenHubConfigured(t *testing.T) {
	backend, _ := hostEchoBackend(t, "local addr backend")
	reg := tunnelRoute(t, registry.Route{
		Host: "both.example", Kind: "service", Status: "ready",
		Addr: backend.Listener.Addr().String(), Tunnel: "pi-box",
	})
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()
	code, body := getHost(t, srv.URL, "both.example")
	if code != http.StatusOK || body != "local addr backend" {
		t.Fatalf("no hub configured: got %d %q, want the addr backend to keep serving", code, body)
	}
	e.EnableTunnels(NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"}))
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if code, _ := getHost(t, srv.URL, "both.example"); code != http.StatusBadGateway {
		t.Fatalf("hub configured: got %d, want 502 from the (disconnected) tunnel", code)
	}
}

// The env wiring is the only place a channel name enters the process from
// config, and a name `carlos route -tunnel` would refuse can never match a
// route — so it must stop the boot, not connect and carry nothing.
func TestEnableTunnelsFromEnv(t *testing.T) {
	newEdge := func() *Edge {
		e, err := New(openReg(t), nil)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	t.Run("unset is not an error", func(t *testing.T) {
		e := newEdge()
		if err := enableTunnelsFromEnv(e); err != nil {
			t.Fatalf("no CARLOS_TUNNEL_HOST: %v", err)
		}
		if e.tunnels != nil {
			t.Fatal("hub armed with no CARLOS_TUNNEL_HOST")
		}
	})
	t.Run("host with no clients", func(t *testing.T) {
		t.Setenv("CARLOS_TUNNEL_HOST", "tunnel.test")
		t.Setenv("CARLOS_TUNNEL_CLIENTS", "")
		if err := enableTunnelsFromEnv(newEdge()); err == nil {
			t.Fatal("want an error: a registration endpoint nobody can authenticate against")
		}
	})
	t.Run("invalid channel name", func(t *testing.T) {
		t.Setenv("CARLOS_TUNNEL_HOST", "tunnel.test")
		t.Setenv("CARLOS_TUNNEL_CLIENTS", "pi-box=sekrit,Pi_Box=other")
		err := enableTunnelsFromEnv(newEdge())
		if err == nil || !strings.Contains(err.Error(), "Pi_Box") {
			t.Fatalf("got %v, want an error naming the bad entry", err)
		}
	})
	t.Run("armed", func(t *testing.T) {
		t.Setenv("CARLOS_TUNNEL_HOST", "tunnel.test")
		t.Setenv("CARLOS_TUNNEL_CLIENTS", "pi-box=sekrit")
		e := newEdge()
		if err := enableTunnelsFromEnv(e); err != nil {
			t.Fatal(err)
		}
		if e.tunnels == nil || e.tunnels.Host() != "tunnel.test" || !e.Allowed("tunnel.test") {
			t.Fatalf("hub not armed on the configured host")
		}
	})
}

// A tunnel-served host is never activator-managed: the process lives on the
// far side of the channel, so a wake here would start a second, local copy.
// The retire pass must also drop it, killing the child a repointed route left
// behind.
func TestTunnelRouteIsNeverActivatorManaged(t *testing.T) {
	reg := tunnelRoute(t, registry.Route{
		Host: "moved.example", Kind: "instance", Status: "ready",
		Tunnel: "pi-box", Hibernate: true,
	})
	act := &fakeActivator{}
	e, err := New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableTunnels(NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"}))
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if last := act.retired[len(act.retired)-1]; last["moved.example"] {
		t.Fatalf("tunnel-served host kept in the activator's managed set: %v", last)
	}
	req := httptest.NewRequest("GET", "http://moved.example/", nil)
	req.Host = "moved.example"
	e.ServeHTTP(httptest.NewRecorder(), req)
	if act.served != 0 {
		t.Fatalf("activator woke a local process for a tunnel-served host (%d call(s))", act.served)
	}
}
