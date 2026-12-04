package edge

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// loopbackCert is a self-signed certificate for 127.0.0.1 and the pool
// that trusts it.
func loopbackCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

// ingressEdge is the edge's two public servers as edge.go builds them
// (publicServers): real http.Servers on loopback listeners, :443 over TLS
// with HTTP/2 and its handler going through the connection drain as
// ServeHTTP does, :80 serving the challenge handler through the
// production wrapper, both registered with connDrain.serve, and each
// serve loop's error kept.
type ingressEdge struct {
	e                 *Edge
	https, http       *http.Server
	httpsAddr         string
	httpAddr          string
	pool              *x509.CertPool
	httpsErr, httpErr chan error
}

func newIngressEdge(t *testing.T, e *Edge, h http.HandlerFunc) *ingressEdge {
	t.Helper()
	return newIngressEdgeWith(t, e, h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "redirect")
	}))
}

func newIngressEdgeWith(t *testing.T, e *Edge, h http.HandlerFunc, challenge http.Handler) *ingressEdge {
	t.Helper()
	cert, pool := loopbackCert(t)
	tracked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, done, ok := e.conns.track(w, r)
		if !ok {
			handoverExit(w, r, answerHolderUnreachable)
			return
		}
		defer done()
		h(w, r)
	})
	httpsSrv, httpSrv := e.publicServers(tracked, challenge, &tls.Config{Certificates: []tls.Certificate{cert}}, "", "")
	ie := &ingressEdge{
		e:        e,
		https:    httpsSrv,
		http:     httpSrv,
		pool:     pool,
		httpsErr: make(chan error, 1),
		httpErr:  make(chan error, 1),
	}
	httpsLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ie.httpsAddr, ie.httpAddr = httpsLn.Addr().String(), httpLn.Addr().String()
	e.conns.serve(ie.https, ie.http)
	go func() { ie.httpErr <- ie.http.Serve(httpLn) }()
	go func() { ie.httpsErr <- ie.https.ServeTLS(httpsLn, "", "") }()
	t.Cleanup(func() {
		_ = ie.https.Close()
		_ = ie.http.Close()
	})
	return ie
}

// client is an HTTPS client speaking HTTP/2 (h2) or only HTTP/1.1.
func (ie *ingressEdge) client(t *testing.T, h2 bool) *http.Client {
	t.Helper()
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ie.pool}, ForceAttemptHTTP2: h2}
	if !h2 {
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func (ie *ingressEdge) get(t *testing.T, c *http.Client, path string) *http.Response {
	t.Helper()
	resp, err := c.Get("https://" + ie.httpsAddr + path)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

type closeResult struct {
	out IngressClose
	err error
	in  time.Duration
}

func (ie *ingressEdge) closeIngress(wait time.Duration) chan closeResult {
	done := make(chan closeResult, 1)
	go func() {
		start := time.Now()
		out, err := ie.e.CloseIngress(context.Background(), wait)
		done <- closeResult{out, err, time.Since(start)}
	}()
	return done
}

// listenersClosed waits until a new connection to :443 is refused: step 3
// has begun.
func (ie *ingressEdge) listenersClosed(t *testing.T) {
	t.Helper()
	waitFor(t, 2*time.Second, "the listener to close", func() bool {
		c, err := net.DialTimeout("tcp", ie.httpsAddr, 100*time.Millisecond)
		if err != nil {
			return true
		}
		c.Close()
		return false
	})
}

// Step 1: the health check fails elsewhere; here every response says
// Connection: close and nothing is refused (no barrier), on HTTP/1 and
// HTTP/2 alike.
func TestBeginIngressDrainServesWithConnectionClose(t *testing.T) {
	e := &Edge{}
	var served atomic.Int32
	ie := newIngressEdge(t, e, func(w http.ResponseWriter, r *http.Request) {
		served.Add(1)
		io.WriteString(w, "ok")
	})
	h1, h2 := ie.client(t, false), ie.client(t, true)
	resp := ie.get(t, h1, "/")
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Close {
		t.Fatalf("before the drain: %d, close %v", resp.StatusCode, resp.Close)
	}
	if err := e.BeginIngressDrain(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		resp = ie.get(t, h1, "/")
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !resp.Close || string(body) != "ok" {
			t.Fatalf("HTTP/1 during step 1: %d %q, close %v", resp.StatusCode, body, resp.Close)
		}
		resp = ie.get(t, h2, "/")
		body, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || resp.ProtoMajor != 2 || string(body) != "ok" {
			t.Fatalf("HTTP/2 during step 1: %d %s %q", resp.StatusCode, resp.Proto, body)
		}
	}
	e.conns.mu.Lock()
	barrier := e.conns.barrier
	e.conns.mu.Unlock()
	if barrier || served.Load() != 5 {
		t.Fatalf("barrier %v, served %d of 5", barrier, served.Load())
	}
	if err := e.BeginIngressDrain(); err != nil {
		t.Fatalf("a second step 1: %v", err)
	}
}

// The guard (§4.3): neither drain starts while the other is on.
func TestIngressDrainAndConnectionDrainRefuseEachOther(t *testing.T) {
	e := &Edge{}
	ie := newIngressEdge(t, e, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	h1 := ie.client(t, false)

	if _, err := e.DrainConnections(context.Background(), time.Second); err != nil {
		t.Fatal(err)
	}
	if err := e.BeginIngressDrain(); !errors.Is(err, ErrConnectionDrainOn) {
		t.Fatalf("step 1 during a connection drain: %v", err)
	}
	if _, err := e.CloseIngress(context.Background(), time.Second); !errors.Is(err, ErrConnectionDrainOn) {
		t.Fatalf("step 3 during a connection drain: %v", err)
	}
	e.EndConnectionDrain()
	resp := ie.get(t, h1, "/")
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Close {
		t.Fatalf("after the connection drain: %d, close %v", resp.StatusCode, resp.Close)
	}

	if err := e.BeginIngressDrain(); err != nil {
		t.Fatal(err)
	}
	if n, err := e.DrainConnections(context.Background(), time.Second); n != 0 || !errors.Is(err, ErrIngressDrainOn) {
		t.Fatalf("a connection drain during an ingress drain: %d %v", n, err)
	}
	// The refused drain set nothing, and undoing it (a cancelled §25
	// drain) does not undo the ingress drain's Connection: close.
	e.EndConnectionDrain()
	resp = ie.get(t, h1, "/")
	resp.Body.Close()
	if resp.StatusCode != 200 || !resp.Close {
		t.Fatalf("after the refusal: %d, close %v", resp.StatusCode, resp.Close)
	}
}

// Step 3: an HTTP/1 request in flight and an HTTP/2 stream already open
// both complete; the HTTP/2 client gets GOAWAY and its next request opens
// a new connection (refused here: the listener is closed); nothing is
// cut; the serve loops end with http.ErrServerClosed, which edge.go's
// loops treat as a normal exit; and the SIGTERM shutdown that follows
// returns at once.
func TestCloseIngressFinishesWhatIsInFlight(t *testing.T) {
	e := &Edge{}
	release := make(chan struct{})
	ie := newIngressEdge(t, e, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			<-release
		}
		io.WriteString(w, "done "+r.Proto)
	})
	h1, h2 := ie.client(t, false), ie.client(t, true)
	type got struct {
		body string
		err  error
	}
	start := func(c *http.Client) chan got {
		ch := make(chan got, 1)
		go func() {
			resp, err := c.Get("https://" + ie.httpsAddr + "/slow")
			if err != nil {
				ch <- got{err: err}
				return
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			ch <- got{string(b), err}
		}()
		return ch
	}
	r1, r2 := start(h1), start(h2)
	waitInFlight(t, e, 2)
	if err := e.BeginIngressDrain(); err != nil {
		t.Fatal(err)
	}
	done := ie.closeIngress(10 * time.Second)
	ie.listenersClosed(t)

	// GOAWAY: the HTTP/2 client stops using its connection, so a new
	// request dials (and is refused) rather than riding the old one.
	waitFor(t, 2*time.Second, "an HTTP/2 request on a new connection", func() bool {
		var dialed atomic.Bool
		ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
			ConnectStart: func(string, string) { dialed.Store(true) },
		})
		req, _ := http.NewRequestWithContext(ctx, "GET", "https://"+ie.httpsAddr+"/quick", nil)
		if resp, err := h2.Do(req); err == nil {
			resp.Body.Close()
		}
		return dialed.Load()
	})

	select {
	case r := <-done:
		t.Fatalf("step 3 returned with requests in flight: %+v", r)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if g := <-r1; g.err != nil || g.body != "done HTTP/1.1" {
		t.Fatalf("HTTP/1 in flight: %+v", g)
	}
	if g := <-r2; g.err != nil || g.body != "done HTTP/2.0" {
		t.Fatalf("HTTP/2 in flight: %+v", g)
	}
	r := <-done
	if r.err != nil || r.out.Closed != 0 || r.out.Finished < 2 || r.in > 5*time.Second {
		t.Fatalf("step 3: %+v", r)
	}
	for name, ch := range map[string]chan error{"https": ie.httpsErr, "http": ie.httpErr} {
		select {
		case err := <-ch:
			if !errors.Is(err, http.ErrServerClosed) || listenerFailed(err) {
				t.Fatalf("%s serve loop ended with %v", name, err)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s serve loop still running", name)
		}
	}

	// The SIGTERM path in edge.go, unchanged: its 10 s Shutdown finds the
	// servers already shut.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sigterm := time.Now()
	if err := ie.https.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ie.http.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(sigterm); d > 500*time.Millisecond {
		t.Fatalf("the SIGTERM shutdown took %s", d)
	}
}

// listenerFailed is the serve loops' fatal test; any other error is.
func TestListenerFailed(t *testing.T) {
	if listenerFailed(nil) || listenerFailed(http.ErrServerClosed) || !listenerFailed(errors.New("accept: boom")) {
		t.Fatal("listenerFailed")
	}
}

// The refusal in §3, pinned: a connection accepted before step 3 whose
// request headers have not all arrived is closed by Go's Shutdown without
// an answer (net/http treats it as idle 5 s after it was accepted), before
// the bound and without being counted. A Go upgrade that changes this
// fails here.
func TestCloseIngressClosesPartialHeadersWithoutAnAnswer(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for net/http's 5 s new-connection rule")
	}
	e := &Edge{}
	var served atomic.Int32
	ie := newIngressEdge(t, e, func(w http.ResponseWriter, r *http.Request) {
		served.Add(1)
		io.WriteString(w, "ok")
	})
	c, err := tls.Dial("tcp", ie.httpsAddr, &tls.Config{RootCAs: ie.pool, NextProtos: []string{"http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: 127.0.0.1\r\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // the server reads the partial headers
	if err := e.BeginIngressDrain(); err != nil {
		t.Fatal(err)
	}
	done := ie.closeIngress(20 * time.Second)
	ie.listenersClosed(t)
	_ = c.SetReadDeadline(time.Now().Add(15 * time.Second))
	got, err := io.ReadAll(c)
	if err != nil || len(got) != 0 {
		t.Fatalf("the client read %q, %v; want the connection closed without an answer", got, err)
	}
	r := <-done
	if r.err != nil || r.out.Closed != 0 || r.in > 15*time.Second || served.Load() != 0 {
		t.Fatalf("step 3: %+v, served %d", r, served.Load())
	}
}

// At the bound: a streaming response (a proxied SSE stream) and a
// hijacked connection (a WebSocket) are not singled out early; they run
// until the bound, then are cancelled, their connections closed, counted
// and joined.
func TestCloseIngressCutsLongResponsesAtTheBound(t *testing.T) {
	e := &Edge{}
	cancelled := make(chan struct{}, 1)
	ie := newIngressEdge(t, e, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			io.WriteString(w, "data: one\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			cancelled <- struct{}{}
		case "/ws":
			conn, brw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			defer conn.Close()
			brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			brw.Flush()
			_, _ = io.Copy(io.Discard, conn) // ends when the drain closes the connection
		}
	})
	sse := ie.get(t, ie.client(t, true), "/sse")
	defer sse.Body.Close()
	ws, err := tls.Dial("tcp", ie.httpsAddr, &tls.Config{RootCAs: ie.pool, NextProtos: []string{"http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	io.WriteString(ws, "GET /ws HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	waitInFlight(t, e, 2)

	const wait = 400 * time.Millisecond
	r := <-ie.closeIngress(wait)
	if r.err != nil || r.out.Closed != 2 || r.out.Finished != 0 {
		t.Fatalf("step 3: %+v; want 2 cut and joined", r)
	}
	if r.in < wait {
		t.Fatalf("step 3 cut them after %s, before the %s bound", r.in, wait)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("the streaming handler's context was not cancelled")
	}
	if _, err := readFor(sse.Body, time.Second); err == nil {
		t.Fatal("the stream did not end")
	}
	_ = ws.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := io.ReadAll(ws); err != nil {
		t.Fatalf("the hijacked connection: %v", err)
	}
	if e.InFlight() != 0 {
		t.Fatal("step 3 returned with a request in flight")
	}
}

// A handler that ignores its context and its connection cannot be joined:
// step 3 reports it, it never reports zero.
func TestCloseIngressFailsWhenZeroIsNotReached(t *testing.T) {
	prev := drainJoinBound
	drainJoinBound = 100 * time.Millisecond
	defer func() { drainJoinBound = prev }()
	e := &Edge{}
	stuck := make(chan struct{})
	defer close(stuck)
	ie := newIngressEdge(t, e, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-stuck
	})
	resp := ie.get(t, ie.client(t, false), "/stuck")
	defer resp.Body.Close()
	waitInFlight(t, e, 1)
	r := <-ie.closeIngress(50 * time.Millisecond)
	if r.out.Closed != 1 || !errors.Is(r.err, ErrDrainNotIdle) {
		t.Fatalf("step 3: %+v; want ErrDrainNotIdle", r)
	}
}

// The caller's context bounds the whole of step 3, the join included: the
// driver's absolute deadline (W6 final review F1). A handler that ignores
// its cancel holds the join only until ctx ends, never for a further
// drainJoinBound.
func TestCloseIngressJoinEndsWithTheContext(t *testing.T) {
	prev := drainJoinBound
	drainJoinBound = 10 * time.Second
	defer func() { drainJoinBound = prev }()
	e := &Edge{}
	stuck := make(chan struct{})
	defer close(stuck)
	ie := newIngressEdge(t, e, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-stuck
	})
	resp := ie.get(t, ie.client(t, false), "/stuck")
	defer resp.Body.Close()
	waitInFlight(t, e, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	out, err := e.CloseIngress(ctx, 100*time.Millisecond)
	if in := time.Since(start); in > 2*time.Second {
		t.Fatalf("step 3 ran %s past a 300ms context", in)
	}
	if out.Closed != 1 || !errors.Is(err, ErrDrainNotIdle) {
		t.Fatalf("step 3: %+v %v; want ErrDrainNotIdle", out, err)
	}
}

// With no public server registered (dev mode's plain HTTP listener is not
// one) step 3 closes nothing, and says so rather than reporting the
// listeners closed (W6 final review F7).
func TestCloseIngressWithNoPublicServersFails(t *testing.T) {
	e := &Edge{}
	out, err := e.CloseIngress(context.Background(), time.Second)
	if !errors.Is(err, ErrNoPublicListeners) || out != (IngressClose{}) {
		t.Fatalf("step 3: %+v %v; want ErrNoPublicListeners", out, err)
	}
}

// Edge-held SSE streams are closed at the start of the wait, at an event
// boundary, so they do not hold step 3 to its bound.
func TestCloseIngressClosesHeldStreams(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(int, http.ResponseWriter, *http.Request) {})
	h.act.asleep.Store(true)
	rt := registry.Route{Host: heldTestHost}
	h.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, done, ok := h.e.conns.track(w, r)
		if !ok {
			handoverExit(w, r, answerHolderUnreachable)
			return
		}
		defer done()
		h.e.serveHeld(w, r, rt, h.proxy)
	}))
	h.e.conns.serve(h.srv.Config)
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	waitFor(t, time.Second, "held", func() bool { return len(h.e.held.hosts()) == 1 })
	start := time.Now()
	out, err := h.e.CloseIngress(context.Background(), 10*time.Second)
	if err != nil || out.HeldClosed != 1 || out.Closed != 0 || out.Finished != 1 || time.Since(start) > 5*time.Second {
		t.Fatalf("step 3: %+v %v after %s", out, err, time.Since(start))
	}
	if _, err := readFor(resp.Body, time.Second); err != io.EOF && !strings.Contains(errString(err), "closed") {
		t.Fatalf("held stream did not end: %v", err)
	}
	if r := <-h.ends; r != heldCloseUnmanaged {
		t.Fatalf("close reason %v", r)
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// A §25 cancellation racing a new ingress drain cannot undo it: once
// BeginIngressDrain succeeds, Connection: close stays on. The seam opens
// EndConnectionDrain's transition and starts the ingress drain inside it.
func TestEndConnectionDrainCannotUndoANewIngressDrain(t *testing.T) {
	e := &Edge{}
	if _, err := e.DrainConnections(context.Background(), time.Second); err != nil {
		t.Fatal(err)
	}
	began := make(chan error, 1)
	endConnectionDrainGap = func() {
		go func() { began <- e.BeginIngressDrain() }()
		time.Sleep(50 * time.Millisecond)
	}
	defer func() { endConnectionDrainGap = nil }()
	e.EndConnectionDrain()
	if err := <-began; err != nil {
		t.Fatalf("the ingress drain after the cancellation: %v", err)
	}
	if !e.conns.draining.Load() {
		t.Fatal("the cancellation undid the ingress drain's Connection: close")
	}
}

// :80 takes part in the ingress drain through the production wiring
// (publicServers), and never in §25's barrier: during a §25 drain it is
// not refused; during step 1 its answers say Connection: close;
// at step 3 a challenge still running at the bound is cut, counted and
// joined, and one that finishes in the wait is counted as finished.
func TestPlainListenerTakesPartInTheIngressDrainOnly(t *testing.T) {
	e := &Edge{}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	ie := newIngressEdgeWith(t, e, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") },
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/.well-known/acme-challenge/stuck":
				entered <- struct{}{}
				<-r.Context().Done()
			case "/.well-known/acme-challenge/slow":
				entered <- struct{}{}
				<-release
			}
			io.WriteString(w, "challenge")
		}))
	get := func(path string) (*http.Response, error) {
		return (&http.Client{Transport: &http.Transport{}}).Get("http://" + ie.httpAddr + path)
	}

	// §25's drain leaves :80 alone.
	if _, err := e.DrainConnections(context.Background(), time.Second); err != nil {
		t.Fatal(err)
	}
	resp, err := get("/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// Not refused (its keep-alives are off, as they have been since §25:
	// that is not the barrier).
	if resp.StatusCode != 200 {
		t.Fatalf(":80 during a connection drain: %d", resp.StatusCode)
	}
	e.EndConnectionDrain()

	if err := e.BeginIngressDrain(); err != nil {
		t.Fatal(err)
	}
	resp, err = get("/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || !resp.Close {
		t.Fatalf(":80 during step 1: %d, close %v", resp.StatusCode, resp.Close)
	}

	type got struct {
		body string
		err  error
	}
	start := func(path string) chan got {
		ch := make(chan got, 1)
		go func() {
			resp, err := get(path)
			if err != nil {
				ch <- got{err: err}
				return
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			ch <- got{string(b), err}
		}()
		return ch
	}
	stuck, slow := start("/.well-known/acme-challenge/stuck"), start("/.well-known/acme-challenge/slow")
	<-entered
	<-entered
	const wait = 400 * time.Millisecond
	done := ie.closeIngress(wait)
	ie.listenersClosed(t)
	close(release)
	if g := <-slow; g.err != nil || g.body != "challenge" {
		t.Fatalf("the challenge that finished in the wait: %+v", g)
	}
	r := <-done
	if r.err != nil || r.out.Closed != 1 || r.out.Finished != 1 || r.in < wait {
		t.Fatalf("step 3: %+v; want the stuck challenge cut and joined at the bound", r)
	}
	if g := <-stuck; g.err == nil && g.body == "challenge" {
		t.Fatalf("the stuck challenge was answered: %+v", g)
	}
}

// A hub (hub HA spec §3.2, S0): step 3 keeps both public listeners open,
// so the hops other edges send it during the wait are served. A new TLS
// connection after step 3 is accepted and its answer says Connection:
// close; :80 still answers; neither serve loop has ended.
func TestCloseIngressHubKeepsAccepting(t *testing.T) {
	e := &Edge{}
	e.EnableTunnels(NewTunnelHub("tunnel.example.com", nil))
	ie := newIngressEdge(t, e, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	r := <-ie.closeIngress(30 * time.Second)
	if r.err != nil || !r.out.KeptListening || r.out.Closed != 0 || r.in > 5*time.Second {
		t.Fatalf("step 3 on a hub: %+v", r)
	}
	var dialed atomic.Bool
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		ConnectStart: func(string, string) { dialed.Store(true) },
	})
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://"+ie.httpsAddr+"/", nil)
	resp, err := ie.client(t, false).Do(req)
	if err != nil {
		t.Fatalf("a new connection after step 3: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !dialed.Load() || resp.StatusCode != 200 || !resp.Close || string(body) != "ok" {
		t.Fatalf("after step 3: dialed %v, %d %q, close %v", dialed.Load(), resp.StatusCode, body, resp.Close)
	}
	resp = ie.get(t, ie.client(t, true), "/")
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.ProtoMajor != 2 {
		t.Fatalf("HTTP/2 after step 3: %d %s", resp.StatusCode, resp.Proto)
	}
	resp, err = (&http.Client{Transport: &http.Transport{}}).Get("http://" + ie.httpAddr + "/")
	if err != nil {
		t.Fatalf(":80 after step 3: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || !resp.Close {
		t.Fatalf(":80 after step 3: %d, close %v", resp.StatusCode, resp.Close)
	}
	for name, ch := range map[string]chan error{"https": ie.httpsErr, "http": ie.httpErr} {
		select {
		case err := <-ch:
			t.Fatalf("%s serve loop ended on a hub: %v", name, err)
		default:
		}
	}
}

// hubWaitSeam replaces keepIngressOpen's wait bound for one test: the
// wait starts (started is closed, the cohort already taken) and ends when
// the test closes bound, or with ctx.
func hubWaitSeam(t *testing.T) (started, bound chan struct{}) {
	t.Helper()
	started, bound = make(chan struct{}), make(chan struct{})
	prev := hubWaitBound
	hubWaitBound = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(ctx)
		close(started)
		go func() {
			select {
			case <-bound:
				cancel()
			case <-ctx.Done():
			}
		}()
		return ctx, cancel
	}
	t.Cleanup(func() { hubWaitBound = prev })
	return started, bound
}

// The drain cohort (§3.2, R2-new-2): on a hub only what was admitted
// before step 3 began is cut at the bound. A long response admitted
// before is cut; a POST admitted during the wait, still running at the
// bound, is left running and completes 200.
func TestCloseIngressHubCutsOnlyTheCohort(t *testing.T) {
	e := &Edge{}
	e.EnableTunnels(NewTunnelHub("tunnel.example.com", nil))
	started, bound := hubWaitSeam(t)
	cancelled := make(chan struct{}, 1)
	admitted := make(chan struct{})
	ie := newIngressEdge(t, e, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/long":
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			cancelled <- struct{}{}
		case "/short":
			close(admitted)
			b, _ := io.ReadAll(r.Body)
			io.WriteString(w, "ok "+string(b))
		}
	})
	long := ie.get(t, ie.client(t, false), "/long")
	defer long.Body.Close()
	waitInFlight(t, e, 1)

	done := ie.closeIngress(30 * time.Second)
	<-started
	pr, pw := io.Pipe()
	defer pw.Close()
	type got struct {
		resp *http.Response
		body string
		err  error
	}
	short := make(chan got, 1)
	post := ie.client(t, false)
	go func() {
		req, _ := http.NewRequest("POST", "https://"+ie.httpsAddr+"/short", pr)
		req.ContentLength = -1
		resp, err := post.Do(req)
		if err != nil {
			short <- got{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		short <- got{resp, string(b), err}
	}()
	select {
	case <-admitted:
	case <-time.After(5 * time.Second):
		t.Fatal("the POST was never admitted")
	}
	close(bound)

	r := <-done
	if r.err != nil || !r.out.KeptListening || r.out.Closed != 1 || r.out.Finished != 0 {
		t.Fatalf("step 3: %+v; want the long response cut at the bound and nothing else", r)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("the long response's context was not cancelled")
	}
	if _, err := readFor(long.Body, time.Second); err == nil {
		t.Fatal("the long response did not end")
	}
	if e.InFlight() != 1 {
		t.Fatalf("in flight %d after the cut; want the POST", e.InFlight())
	}
	io.WriteString(pw, "body")
	pw.Close()
	g := <-short
	if g.err != nil || g.resp.StatusCode != 200 || g.body != "ok body" || !g.resp.Close {
		t.Fatalf("the POST admitted during the wait: %+v", g)
	}
}

// Both listeners' cohorts are cut first, then joined under one deadline
// bounded by the caller's context and drainJoinBound (hub HA review F2): a
// handler on :443 and one on :80 that ignore their cancel hold step 3 only
// until the caller's deadline, never one drainJoinBound each.
func TestCloseIngressHubJoinsWithinTheCallersDeadline(t *testing.T) {
	prev := drainJoinBound
	drainJoinBound = 2 * time.Second
	defer func() { drainJoinBound = prev }()
	e := &Edge{}
	e.EnableTunnels(NewTunnelHub("tunnel.example.com", nil))
	started, bound := hubWaitSeam(t)
	stuck := make(chan struct{})
	entered := make(chan struct{}, 2)
	ie := newIngressEdgeWith(t, e, func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-stuck
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-stuck
	}))
	var clients sync.WaitGroup
	for _, url := range []string{"https://" + ie.httpsAddr + "/stuck", "http://" + ie.httpAddr + "/.well-known/acme-challenge/stuck"} {
		c := ie.client(t, false)
		clients.Add(1)
		go func() {
			defer clients.Done()
			if resp, err := c.Get(url); err == nil {
				resp.Body.Close()
			}
		}()
	}
	defer func() {
		close(stuck)
		clients.Wait()
	}()
	<-entered
	<-entered

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		out IngressClose
		err error
		in  time.Duration
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		out, err := e.CloseIngress(ctx, 30*time.Second)
		done <- result{out, err, time.Since(start)}
	}()
	<-started
	close(bound) // the wait ends: both cohorts are cut
	// The caller's deadline, well inside one drainJoinBound.
	time.AfterFunc(200*time.Millisecond, cancel)
	r := <-done
	if r.err != nil || !r.out.KeptListening || r.out.Closed != 2 {
		t.Fatalf("step 3: %+v; want both stuck handlers cut", r)
	}
	if r.in >= drainJoinBound {
		t.Fatalf("step 3 took %s; want it ended by the caller's deadline, not a join per listener", r.in)
	}
}

// On an edge without tunnels step 3 is unchanged: the listeners close and
// the serve loops end.
func TestCloseIngressNonHubStillCloses(t *testing.T) {
	e := &Edge{}
	ie := newIngressEdge(t, e, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	done := ie.closeIngress(time.Second)
	ie.listenersClosed(t)
	r := <-done
	if r.err != nil || r.out.KeptListening {
		t.Fatalf("step 3 on an edge without tunnels: %+v", r)
	}
	for name, ch := range map[string]chan error{"https": ie.httpsErr, "http": ie.httpErr} {
		select {
		case err := <-ch:
			if !errors.Is(err, http.ErrServerClosed) {
				t.Fatalf("%s serve loop ended with %v", name, err)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s serve loop still running", name)
		}
	}
}
