package edge

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/upstreamguard"
	"github.com/carlosframework/platform/internal/upstreamguard/guardtest"
)

// proxyErr serves one request through p and returns the status and the
// error p's ErrorHandler was handed (nil if it was not called), keeping the
// production ErrorHandler's answer.
func proxyErr(t *testing.T, p *httputil.ReverseProxy) (int, error) {
	t.Helper()
	var got error
	orig := p.ErrorHandler
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		got = err
		orig(w, r, err)
	}
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://shop.example.com/", nil))
	return rec.Code, got
}

// TestTCPProxyRefusesNameResolvingToIMDS: an upstream NAME is checked after
// resolution, at the address the dialer is about to connect to. imds.test
// resolves (through a fake DNS zone, guardtest.Resolver) to 169.254.169.254; the
// Control hook runs before connect, so nothing is connected and the request
// answers 502 with the refusal as its cause.
func TestTCPProxyRefusesNameResolvingToIMDS(t *testing.T) {
	d := upstreamDialer()
	d.Resolver = guardtest.Resolver(t, "imds.test", "169.254.169.254")
	p := tcpProxy("imds.test:80", localHold{dialer: d.DialContext})
	code, err := proxyErr(t, p)
	if code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", code)
	}
	if !errors.Is(err, upstreamguard.ErrLinkLocal) {
		t.Fatalf("proxy error = %v, want one wrapping upstreamguard.ErrLinkLocal", err)
	}
}

// TestUpstreamDialSitesRefuseLinkLocal checks the production wiring: with
// hold.dialer nil, as New leaves it, each of the three upstream dial sites
// (tcpProxy, multiProxy, the prober's transport) dials through the guarded
// dialer rather than the stdlib's default. Each nil check comes before any
// dial, so a missing guard fails the test without connecting anywhere.
func TestUpstreamDialSitesRefuseLinkLocal(t *testing.T) {
	hold := defaultLocalHold()
	if hold.dialer != nil {
		t.Fatal("defaultLocalHold has a dialer; this test is about the nil (production) path")
	}

	t.Run("tcpProxy", func(t *testing.T) {
		p := tcpProxy("169.254.169.254:80", hold)
		tr, ok := p.Transport.(*http.Transport)
		if !ok || tr.DialContext == nil {
			t.Fatal("tcpProxy transport has no DialContext: it would dial with the stdlib's unguarded default")
		}
		code, err := proxyErr(t, p)
		if code != http.StatusBadGateway || !errors.Is(err, upstreamguard.ErrLinkLocal) {
			t.Fatalf("status = %d, err = %v; want 502 wrapping upstreamguard.ErrLinkLocal", code, err)
		}
	})

	t.Run("prober", func(t *testing.T) {
		ps := newProberSet(hold)
		tr, ok := ps.client.Transport.(*http.Transport)
		if !ok || tr.DialContext == nil {
			t.Fatal("prober transport has no DialContext: it would dial with the stdlib's unguarded default")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, err := tr.DialContext(ctx, "tcp", "169.254.169.254:80")
		if conn != nil {
			conn.Close()
		}
		if !errors.Is(err, upstreamguard.ErrLinkLocal) {
			t.Fatalf("probe dial err = %v, want upstreamguard.ErrLinkLocal", err)
		}
	})

	// multiProxy's fallback dialer is a closure variable the test cannot
	// inspect, so its upstream is fe80::1 with no zone: unguarded, the kernel
	// refuses that connect locally (no interface to send on); guarded, the
	// Control hook refuses it first. Either way nothing leaves the box.
	t.Run("multiProxy", func(t *testing.T) {
		const host = "ha.example.com"
		ps := newProberSet(hold)
		defer ps.Stop()
		ps.Sync(map[string]probeSpec{host: {Host: host, Addrs: []string{"[fe80::1]:80"}, Health: frozenHealth()}})
		tr, ok := multiProxy(host, ps, hold).Transport.(*http.Transport)
		if !ok {
			t.Fatal("multiProxy transport is not an *http.Transport")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, err := tr.DialContext(ctx, "tcp", multiDialHost)
		if conn != nil {
			conn.Close()
		}
		if !errors.Is(err, errNoLiveUpstream) || !strings.Contains(err.Error(), upstreamguard.ErrLinkLocal.Error()) {
			t.Fatalf("multi dial err = %v, want errNoLiveUpstream naming upstreamguard.ErrLinkLocal", err)
		}
	})

	// The guard must not cost a real upstream anything: loopback, through
	// tcpProxy's local-hold path and through the prober.
	t.Run("loopback allowed", func(t *testing.T) {
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer backend.Close()
		addr := backend.Listener.Addr().String()

		p := tcpProxy(addr, hold)
		code, err := proxyErr(t, p)
		if code != http.StatusOK || err != nil {
			t.Fatalf("tcpProxy to %s: status = %d, err = %v; want 200", addr, code, err)
		}

		ps := newProberSet(hold)
		tr := ps.client.Transport.(*http.Transport)
		if tr.DialContext == nil {
			t.Fatal("prober transport has no DialContext")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, err := tr.DialContext(ctx, "tcp", addr)
		if err != nil {
			t.Fatalf("probe dial %s: %v", addr, err)
		}
		conn.Close()
	})
}

// TestTCPUpstreamDialerIsBounded: tcpProxy's production dialer gives up on a
// connect after tcpUpstreamDialTimeout instead of the kernel's two minutes,
// keeps TCP keep-alives on, and is still behind upstreamguard.
func TestTCPUpstreamDialerIsBounded(t *testing.T) {
	d := tcpUpstreamDialer()
	if d.Timeout != tcpUpstreamDialTimeout || d.KeepAlive != tcpUpstreamKeepAlive {
		t.Fatalf("Timeout %v KeepAlive %v, want %v and %v", d.Timeout, d.KeepAlive, tcpUpstreamDialTimeout, tcpUpstreamKeepAlive)
	}
	if d.Timeout <= 0 || d.Timeout > 30*time.Second {
		t.Fatalf("Timeout %v: want a bound no longer than net/http's 30 s default", d.Timeout)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := d.DialContext(ctx, "tcp", "169.254.169.254:80")
	if conn != nil {
		conn.Close()
	}
	if !errors.Is(err, upstreamguard.ErrLinkLocal) {
		t.Fatalf("dial err = %v, want upstreamguard.ErrLinkLocal", err)
	}
}

// TestProberDialIsBounded: a probe whose connect never completes gives up
// at the probe timeout. The prober's http.Client.Timeout ends the request
// but not the dial, which net/http runs outside the request's deadline, so
// without a dialer Timeout a black-holed upstream leaves a dial behind on
// every tick for the kernel's two minutes. The black hole is a Control
// hook that holds the connect until the dial's own context ends: the dial
// gives up only if the dialer carries the bound. Nothing is connected.
func TestProberDialIsBounded(t *testing.T) {
	const bound = 200 * time.Millisecond
	stop := make(chan struct{})
	defer close(stop)
	gaveUp := make(chan time.Duration, 8)
	base := net.Dialer{ControlContext: func(ctx context.Context, _, _ string, _ syscall.RawConn) error {
		start := time.Now()
		select {
		case <-ctx.Done():
			gaveUp <- time.Since(start)
			return ctx.Err()
		case <-stop:
			return errors.New("test over")
		}
	}}
	ps := newProberSetDialing(localHold{probe: bound}, base)
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:9/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := ps.client.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("a black-holed probe answered")
	}
	select {
	case took := <-gaveUp:
		if took > bound+time.Second {
			t.Fatalf("the dial gave up after %s, want about the %s probe timeout", took, bound)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the probe's dial is still connecting 5 s after its request ended: it has no bound")
	}

	// The bound keeps the link-local refusal in front of it.
	d := probeDialer(net.Dialer{}, bound)
	if d.Timeout != bound {
		t.Fatalf("probe dialer Timeout %v, want %v", d.Timeout, bound)
	}
	conn, err := d.DialContext(context.Background(), "tcp", "169.254.169.254:80")
	if conn != nil {
		conn.Close()
	}
	if !errors.Is(err, upstreamguard.ErrLinkLocal) {
		t.Fatalf("dial err = %v, want upstreamguard.ErrLinkLocal", err)
	}
}
