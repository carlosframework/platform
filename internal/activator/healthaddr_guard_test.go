package activator

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/upstreamguard"
	"github.com/carlosframework/platform/internal/upstreamguard/guardtest"
)

// TestWaitHealthyAddrRefusesLinkLocal: a unit route's TCP upstream is
// health-checked on wake before the edge proxies to it, so the check dials
// through upstreamguard too. A name resolving to 169.254.169.254 is refused
// after resolution (nothing is connected), and the refusal ends the wait at
// once instead of polling a destination that can never be allowed.
func TestWaitHealthyAddrRefusesLinkLocal(t *testing.T) {
	base := net.Dialer{Resolver: guardtest.Resolver(t, "imds.test", "169.254.169.254")}
	for _, tc := range []struct {
		name string
		wait func() error
	}{
		{"name resolving to IMDS", func() error { return waitHealthyAddrVia(context.Background(), base, "imds.test:80", 5*time.Second) }},
		{"IMDS literal, production dialer", func() error { return waitHealthyAddrCtx(context.Background(), "169.254.169.254:80", 5*time.Second) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			err := tc.wait()
			if !errors.Is(err, upstreamguard.ErrLinkLocal) {
				t.Fatalf("wait = %v, want ErrLinkLocal", err)
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Fatalf("wait took %v; a refused destination must end the wait at once", d)
			}
		})
	}
}

func TestWaitHealthyAddrLoopbackStillWorks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)
	if err := waitHealthyAddrCtx(context.Background(), strings.TrimPrefix(srv.URL, "http://"), 2*time.Second); err != nil {
		t.Fatalf("waitHealthyAddr on loopback: %v", err)
	}
}
