package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/unixdial"
)

// noHold is D10 off: today's transport, an instant 502 on a refused loopback
// dial. Tests whose point is the failure itself build their Edge on it.
func noHold() localHold { return localHold{probe: probeTimeout} }

// refusedErr is what a dial to a port nobody listens on returns.
func refusedErr() error {
	return &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
}

func TestIsLocalUpstream(t *testing.T) {
	for _, a := range []string{"127.0.0.1:80", "127.9.9.9:80", "[::1]:80", "localhost:80"} {
		if !isLocalUpstream(a) {
			t.Errorf("isLocalUpstream(%q) = false, want true", a)
		}
	}
	for _, a := range []string{"10.0.0.5:80", "example.com:80", "nonsense"} {
		if isLocalUpstream(a) {
			t.Errorf("isLocalUpstream(%q) = true, want false", a)
		}
	}
}

func TestRetryLocalDialServesWhenUpstreamReturns(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	var calls int
	conn, err := retryLocalDial(context.Background(), time.Now().Add(5*time.Second),
		func(context.Context) (net.Conn, error) {
			calls++
			if calls <= 2 {
				return nil, refusedErr()
			}
			return a, nil
		})
	if err != nil {
		t.Fatalf("retryLocalDial: %v", err)
	}
	if conn != a || calls != 3 {
		t.Fatalf("conn ok = %v, calls = %d, want the pipe end after 3 attempts", conn == a, calls)
	}
}

func TestRetryLocalDialReturnsLastRefusalAtDeadline(t *testing.T) {
	start := time.Now()
	_, err := retryLocalDial(context.Background(), start.Add(300*time.Millisecond),
		func(context.Context) (net.Conn, error) { return nil, refusedErr() })
	el := time.Since(start)
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("err = %v, want the last refusal", err)
	}
	if errors.Is(err, errHoldExpired) {
		t.Fatalf("err = %v, a refusal at the deadline is not errHoldExpired", err)
	}
	if el < 300*time.Millisecond || el >= 450*time.Millisecond {
		t.Fatalf("elapsed = %v, want in [300ms, 450ms)", el)
	}
}

func TestRetryLocalDialBlockingAttemptEndsAtDeadline(t *testing.T) {
	start := time.Now()
	_, err := retryLocalDial(context.Background(), start.Add(200*time.Millisecond),
		func(actx context.Context) (net.Conn, error) {
			<-actx.Done()
			return nil, actx.Err()
		})
	el := time.Since(start)
	if !errors.Is(err, errHoldExpired) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want errHoldExpired wrapping DeadlineExceeded", err)
	}
	if el >= 300*time.Millisecond {
		t.Fatalf("elapsed = %v, want < 300ms", el)
	}
}

// An attempt that waits out its deadline and then fails for a reason of
// its own keeps that reason: the deadline having passed does not make it
// a timeout.
func TestRetryLocalDialKeepsUnrelatedErrorAtDeadline(t *testing.T) {
	for _, cause := range []error{unixdial.ErrPeerMismatch, unixdial.ErrControlEndpoint, errors.New("peer mismatch")} {
		start := time.Now()
		_, err := retryLocalDial(context.Background(), start.Add(150*time.Millisecond),
			func(actx context.Context) (net.Conn, error) {
				<-actx.Done()
				return nil, fmt.Errorf("dial: %w", cause)
			})
		if !errors.Is(err, cause) {
			t.Fatalf("cause %v: err = %v, want the cause back", cause, err)
		}
		if errors.Is(err, errHoldExpired) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("cause %v: err = %v, an unrelated error is not a hold timeout", cause, err)
		}
	}
}

// The deadline errors a real dial returns when its context ends it all
// count as the deadline talking.
func TestCutByDeadlineClassifiesDialErrors(t *testing.T) {
	timeoutOp := &net.OpError{Op: "dial", Net: "unix", Err: os.ErrDeadlineExceeded}
	for name, c := range map[string]struct {
		cut  bool
		err  error
		want bool
	}{
		"context deadline":        {true, context.DeadlineExceeded, true},
		"wrapped canceled":        {true, &net.OpError{Op: "dial", Err: context.Canceled}, true},
		"os deadline":             {true, timeoutOp, true},
		"not cut":                 {false, context.DeadlineExceeded, false},
		"peer mismatch":           {true, unixdial.ErrPeerMismatch, false},
		"wrapped control refusal": {true, fmt.Errorf("x: %w", unixdial.ErrControlEndpoint), false},
	} {
		if got := cutByDeadline(c.cut, c.err); got != c.want {
			t.Errorf("%s: cutByDeadline = %v, want %v", name, got, c.want)
		}
	}
}

func TestRetryLocalDialNonRetryableFailsAtOnce(t *testing.T) {
	var calls int
	boom := errors.New("boom")
	_, err := retryLocalDial(context.Background(), time.Now().Add(5*time.Second),
		func(context.Context) (net.Conn, error) { calls++; return nil, boom })
	if !errors.Is(err, boom) || calls != 1 {
		t.Fatalf("err = %v, calls = %d, want boom after exactly one attempt", err, calls)
	}
}

// holdEdge is an Edge over one ready service route at addr, with the dial
// hold d and nothing else changed.
func holdEdge(t *testing.T, addr string, hold localHold) (*Edge, *httptest.Server) {
	t.Helper()
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "shop.example.com", Kind: "service", Status: "ready", Addr: addr}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	e, err := newEdge(reg, nil, hold)
	if err != nil {
		t.Fatalf("newEdge: %v", err)
	}
	t.Cleanup(e.probers.Stop)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	return e, srv
}

func holdGet(t *testing.T, url string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Host = "shop.example.com"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// listenLater starts handler on addr after delay, reusing a port deadAddr
// reserved. The server is closed with the test.
func listenLater(t *testing.T, addr string, delay time.Duration, h http.Handler) {
	t.Helper()
	var (
		mu sync.Mutex
		ts *httptest.Server
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(delay)
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Errorf("listen %s: %v", addr, err)
			return
		}
		s := httptest.NewUnstartedServer(h)
		s.Listener.Close()
		s.Listener = ln
		s.Start()
		mu.Lock()
		ts = s
		mu.Unlock()
	}()
	t.Cleanup(func() {
		<-done
		mu.Lock()
		defer mu.Unlock()
		if ts != nil {
			ts.Close()
		}
	})
}

func TestLoopbackAddrRouteHolds(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "localhost"} {
		t.Run(host, func(t *testing.T) {
			a := deadAddr(t)
			listenAddr := a
			if host == "localhost" {
				_, port, _ := net.SplitHostPort(a)
				a = net.JoinHostPort("localhost", port)
			}
			listenLater(t, listenAddr, 300*time.Millisecond, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, "back")
			}))
			_, srv := holdEdge(t, a, localHold{dial: 2 * time.Second, probe: probeTimeout})
			start := time.Now()
			code, body := holdGet(t, srv.URL)
			if code != http.StatusOK || body != "back" {
				t.Fatalf("got %d %q after %v, want 200 back", code, body, time.Since(start))
			}
		})
	}
}

func TestLoopbackAddrRouteRefusedPastHold(t *testing.T) {
	e, srv := holdEdge(t, deadAddr(t), localHold{dial: 200 * time.Millisecond, probe: probeTimeout})
	sink := &memErrSink{}
	e.EnableErrors(sink)
	start := time.Now()
	code, _ := holdGet(t, srv.URL)
	if code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", code)
	}
	if el := time.Since(start); el < 200*time.Millisecond {
		t.Fatalf("502 after %v, before the hold ended", el)
	}
	recs := sink.snap()
	if len(recs) != 1 || recs[0].Cause != apperr.CauseRefused {
		t.Fatalf("records = %+v, want one with cause %q", recs, apperr.CauseRefused)
	}
}

func TestNonLoopbackAddrRouteFailsAtOnce(t *testing.T) {
	var calls atomic.Int32
	hold := localHold{dial: 2 * time.Second, probe: probeTimeout,
		dialer: func(context.Context, string, string) (net.Conn, error) {
			calls.Add(1)
			return nil, refusedErr()
		}}
	_, srv := holdEdge(t, "10.0.0.5:80", hold)
	start := time.Now()
	code, _ := holdGet(t, srv.URL)
	if code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", code)
	}
	if el := time.Since(start); el > 500*time.Millisecond {
		t.Fatalf("502 after %v, want within 500ms (a hold would take seconds)", el)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("dialer calls = %d, want exactly 1", n)
	}
}

func TestHeldDialClientCancelReturnsAtOnce(t *testing.T) {
	_, srv := holdEdge(t, deadAddr(t), localHold{dial: 2 * time.Second, probe: probeTimeout})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	req.Host = "shop.example.com"
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
	if el := time.Since(start); el > 300*time.Millisecond {
		t.Fatalf("Do returned after %v, want within 300ms of the client giving up", el)
	}
}

func TestHeldDialPOSTBodyArrives(t *testing.T) {
	a := deadAddr(t)
	listenLater(t, a, 300*time.Millisecond, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read it all before the first write: HTTP/1 does not let a handler
		// stream a response while the request body is still arriving.
		b, _ := io.ReadAll(r.Body)
		w.Write(b)
	}))
	_, srv := holdEdge(t, a, localHold{dial: 2 * time.Second, probe: probeTimeout})
	body := strings.Repeat("0123456789abcdef", 4096) // 64 KiB
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(body))
	req.Host = "shop.example.com"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(got) != body {
		t.Fatalf("status %d, echoed %d bytes, want 200 and %d identical bytes", resp.StatusCode, len(got), len(body))
	}
}

func TestHeldDialWebSocketUpgrade(t *testing.T) {
	// The backend is owned for the whole test and the first dials are refused
	// by an injected dialer, so the hold's retry path runs against this exact
	// server. A closed-then-rebound port (deadAddr + listenLater) can be taken
	// by another process in the gap, and the test would then upgrade against
	// a stranger.
	backend := httptest.NewServer(upgradeEchoHandler("ws"))
	t.Cleanup(backend.Close)
	backendAddr := backend.Listener.Addr().String()
	const refusals = 3
	var attempts atomic.Int32
	hold := localHold{dial: 2 * time.Second, probe: probeTimeout,
		dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if attempts.Add(1) <= refusals {
				return nil, refusedErr()
			}
			return (&net.Dialer{}).DialContext(ctx, network, backendAddr)
		}}
	_, srv := holdEdge(t, backendAddr, hold)

	c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatalf("dial edge: %v", err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(c, "GET /ws HTTP/1.1\r\nHost: shop.example.com\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	buf := make([]byte, 0, 512)
	tmp := make([]byte, 256)
	for !strings.Contains(string(buf), "\r\n\r\n") {
		n, err := c.Read(tmp)
		if err != nil {
			t.Fatalf("read handshake: %v (got %q)", err, buf)
		}
		buf = append(buf, tmp[:n]...)
	}
	if !strings.HasPrefix(string(buf), "HTTP/1.1 101") {
		t.Fatalf("handshake = %q, want 101", buf)
	}
	fmt.Fprint(c, "hello\n")
	rest := string(buf[strings.Index(string(buf), "\r\n\r\n")+4:])
	for !strings.Contains(rest, "\n") {
		n, err := c.Read(tmp)
		if err != nil {
			t.Fatalf("read echo: %v (got %q)", err, rest)
		}
		rest += string(tmp[:n])
	}
	if rest != "ws:hello\n" {
		t.Fatalf("echo = %q, want %q", rest, "ws:hello\n")
	}
	if n := attempts.Load(); n != refusals+1 {
		t.Fatalf("dial attempts = %d, want %d (%d refused, then the backend)", n, refusals+1, refusals)
	}
}

func TestHeldDialsReleaseAfterHold(t *testing.T) {
	_, srv := holdEdge(t, deadAddr(t), localHold{dial: 300 * time.Millisecond, probe: probeTimeout})
	http.DefaultClient.CloseIdleConnections()
	base := runtime.NumGoroutine()

	var wg sync.WaitGroup
	codes := make(chan int, 50)
	start := time.Now()
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
			req.Host = "shop.example.com"
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				codes <- -1
				return
			}
			resp.Body.Close()
			codes <- resp.StatusCode
		}()
	}
	wg.Wait()
	close(codes)
	if el := time.Since(start); el > time.Second {
		t.Fatalf("50 held GETs took %v, want within 1s", el)
	}
	for c := range codes {
		if c != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", c)
		}
	}
	http.DefaultClient.CloseIdleConnections()
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > base+10 {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines = %d, baseline %d: held dials did not release", runtime.NumGoroutine(), base)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLocalHoldOffKeepsInstant502(t *testing.T) {
	_, srv := holdEdge(t, deadAddr(t), noHold())
	start := time.Now()
	code, _ := holdGet(t, srv.URL)
	if code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", code)
	}
	if el := time.Since(start); el > 500*time.Millisecond {
		t.Fatalf("502 after %v, want within 500ms (a hold would take seconds)", el)
	}
}
