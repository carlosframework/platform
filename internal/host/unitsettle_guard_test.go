package host

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/upstreamguard"
	"github.com/carlosframework/platform/internal/upstreamguard/guardtest"
)

// TestRouteReadyRefusesLinkLocal: the host's readiness checks dial a
// route's TCP upstream (a bare connect without a health probe, an HTTP GET
// with one), so both go through upstreamguard. A name resolving to
// 169.254.169.254 is refused after resolution, and proofRouteReady, which
// checks each of a route's Addrs, refuses an IMDS literal among them.
func TestRouteReadyRefusesLinkLocal(t *testing.T) {
	base := net.Dialer{Resolver: guardtest.Resolver(t, "imds.test", "169.254.169.254")}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	probe := `{"path":"/healthz","status":200}`
	for _, tc := range []struct {
		name  string
		ready func() error
	}{
		{"connect, name resolving to IMDS", readyConnect(base, "tcp", "imds.test:80", time.Second)},
		{"probe, name resolving to IMDS", readyProbe(base, "tcp", "imds.test:80", provision.Health{Path: "/healthz", Status: 200}, "x", time.Second)},
		{"connect, IMDS literal, production dialer", routeReady(registry.Route{Host: "x", Addr: "169.254.169.254:80"}, time.Second)},
		{"probe, IMDS literal, production dialer", routeReady(registry.Route{Host: "x", Addr: "169.254.169.254:80", Health: probe}, time.Second)},
		{"proof, IMDS among Addrs", proofRouteReady(registry.Route{Host: "x", Addrs: ln.Addr().String() + ",169.254.169.254:80"}, time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.ready(); !errors.Is(err, upstreamguard.ErrLinkLocal) {
				t.Fatalf("ready = %v, want ErrLinkLocal", err)
			}
		})
	}
}

func TestRouteReadyLoopbackStillWorks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	t.Cleanup(srv.Close)
	addr := strings.TrimPrefix(srv.URL, "http://")
	for _, rt := range []registry.Route{
		{Host: "x", Addr: addr},
		{Host: "x", Addr: addr, Health: `{"path":"/healthz","status":200}`},
		{Host: "x", Addrs: addr + "," + addr},
	} {
		if err := proofRouteReady(rt, time.Second)(); err != nil {
			t.Fatalf("ready(%+v) = %v, want nil", rt, err)
		}
	}
}
