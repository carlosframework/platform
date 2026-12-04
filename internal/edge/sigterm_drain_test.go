package edge

import (
	"bufio"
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
	"sync"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

func drainTestCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "drain.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"drain.test"}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// drainFixture is one public server behind a SigtermDrain, as
// RunWithActivatorReady wires it, on a loopback port.
type drainFixture struct {
	srv  *http.Server
	d    *SigtermDrain
	addr string
	tls  bool
}

func newDrainFixture(t *testing.T, useTLS bool) *drainFixture {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "served") }),
		ReadHeaderTimeout: 10 * time.Second}
	d, gated := NewSigtermDrain([]*http.Server{srv}, ln)
	f := &drainFixture{srv: srv, d: d, addr: ln.Addr().String(), tls: useTLS}
	if useTLS {
		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{drainTestCert(t)}}
		go srv.ServeTLS(gated[0], "", "")
	} else {
		go srv.Serve(gated[0])
	}
	t.Cleanup(func() { srv.Close() })
	return f
}

// dialAccepted opens n connections and returns once the server has
// accepted all of them (each is new: nothing sent yet).
func (f *drainFixture) dialAccepted(t *testing.T, n int) []net.Conn {
	t.Helper()
	var conns []net.Conn
	for range n {
		c, err := net.Dial("tcp", f.addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		conns = append(conns, c)
	}
	deadline := time.After(5 * time.Second)
	for {
		busy, changed := f.d.conns.busy(time.Now())
		if busy == n {
			return conns
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("the server accepted %d of %d connections", busy, n)
		}
	}
}

// request sends one GET on c (after a TLS handshake when the fixture
// serves TLS) and returns the response.
func (f *drainFixture) request(c net.Conn) (*http.Response, error) {
	if f.tls {
		tc := tls.Client(c, &tls.Config{InsecureSkipVerify: true}) // the fixture's own certificate
		if err := tc.Handshake(); err != nil {
			return nil, err
		}
		c = tc
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: drain.test\r\n\r\n"); err != nil {
		return nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err == nil && string(body) != "served" {
		err = errors.New("body " + string(body))
	}
	return resp, err
}

func refused(t *testing.T, addr string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err == nil {
		c.Close()
		t.Fatal("the listener still accepts after SIGTERM's drain began")
	}
}

// The control: http.Server.Shutdown on its own answers nothing on a
// connection it accepted before it began if the request (here, all of it)
// arrives after: the client reads EOF. This is the S4 root runner's
// "EOF" (fix round 1, R1): with the socket kept by systemd, those clients
// had reached the edge.
func TestShutdownAloneDropsAcceptedConnections(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// One-shot signals: the first accepted connection, and the listener's
	// close (Shutdown marks itself shutting down before it closes its
	// listeners, so a closed listener means the request below is read
	// after Shutdown began). Neither can block the accept loop.
	accepted := make(chan struct{})
	var acceptedOnce sync.Once
	closing := &closeSignal{Listener: ln, closed: make(chan struct{})}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "served") }),
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew {
				acceptedOnce.Do(func() { close(accepted) })
			}
		}}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(closing) }()
	defer func() { srv.Close(); <-served }()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not accept the connection")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	shutdown := make(chan struct{})
	go func() { srv.Shutdown(ctx); close(shutdown) }()
	defer func() { cancel(); <-shutdown }()
	select {
	case <-closing.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown never closed the listener")
	}
	f := &drainFixture{}
	if _, err := f.request(c); err == nil || !(errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
		t.Fatalf("Shutdown alone answered a request it read after it began (err %v); this control no longer shows the gap", err)
	}
	select {
	case <-shutdown:
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown did not return once the dropped connection closed")
	}
}

// closeSignal is a listener whose Close is announced, once, on closed.
type closeSignal struct {
	net.Listener
	once   sync.Once
	closed chan struct{}
}

func (l *closeSignal) Close() error {
	err := l.Listener.Close()
	l.once.Do(func() { close(l.closed) })
	return err
}

// SIGTERM's drain (S4, fix round 1): the listener stops accepting at once,
// and every connection accepted before, its TLS handshake and request not
// yet sent, is still served to completion, each answer closing its
// connection; then the drain returns.
func TestSigtermDrainServesConnectionsAcceptedBeforeIt(t *testing.T) {
	for _, useTLS := range []bool{false, true} {
		name := "http"
		if useTLS {
			name = "https"
		}
		t.Run(name, func(t *testing.T) {
			f := newDrainFixture(t, useTLS)
			conns := f.dialAccepted(t, 3)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			done := make(chan struct{})
			go func() { f.d.Shutdown(ctx); close(done) }()
			select {
			case <-f.d.gates[0].parked:
			case <-time.After(5 * time.Second):
				t.Fatal("the accept loop did not park")
			}
			refused(t, f.addr)
			for i, c := range conns {
				resp, err := f.request(c)
				if err != nil {
					t.Fatalf("connection %d, accepted before SIGTERM: %v", i, err)
				}
				if resp.StatusCode != http.StatusOK || !resp.Close {
					t.Fatalf("connection %d: status %d, close %v; want 200 closing the connection", i, resp.StatusCode, resp.Close)
				}
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the drain did not return once every accepted connection was served")
			}
			if ctx.Err() != nil {
				t.Fatal("the drain ran to its bound")
			}
		})
	}
}

// A connection that never sends anything holds the drain only to the
// caller's bound; and a server that shut down before (the W6 non-hub
// drain closes the public servers ahead of SIGTERM) does not hold it.
func TestSigtermDrainBounded(t *testing.T) {
	f := newDrainFixture(t, false)
	f.dialAccepted(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	f.d.Shutdown(ctx)
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the drain took %s with a 300 ms bound", took)
	}

	g := newDrainFixture(t, false)
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	if err := g.srv.Shutdown(sctx); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	g.d.Shutdown(ctx2)
	if ctx2.Err() != nil {
		t.Fatal("a drain after the server's own Shutdown waited for its bound")
	}
}

// Keep-alive connections that are idle when SIGTERM arrives are closed,
// not waited for, and an accept gate a Close released reports
// net.ErrClosed, which Serve reports as http.ErrServerClosed.
func TestSigtermDrainClosesIdleAndEndsServe(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "served") })}
	d, gated := NewSigtermDrain([]*http.Server{srv}, ln)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(gated[0]) }()
	client := &http.Client{Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://" + ln.Addr().String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d.Shutdown(ctx)
	if ctx.Err() != nil {
		t.Fatal("an idle keep-alive connection held the drain")
	}
	select {
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("Serve ended with %v, want http.ErrServerClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not end")
	}
}

// waitConnStates waits until the drain's tracker holds exactly the states
// in want, counted by state.
func waitConnStates(t *testing.T, d *SigtermDrain, want map[http.ConnState]int) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		d.conns.mu.Lock()
		got := map[http.ConnState]int{}
		for _, c := range d.conns.conns {
			got[c.state]++
		}
		changed := d.conns.changed
		d.conns.mu.Unlock()
		same := len(got) == len(want)
		for s, n := range want {
			same = same && got[s] == n
		}
		if same {
			return
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("connection states %v, want %v", got, want)
		}
	}
}

// Fable I2: an idle HTTP/2 connection gets GOAWAY at once on SIGTERM
// while a long response runs on another connection. Keep-alives off does
// not reach an idle HTTP/2 connection, so the drain must not hold
// Shutdown (which sends GOAWAY) until the long response ends: it waits
// only until every accepted connection's request has been read. Shutdown
// then waits for the long response itself.
func TestSigtermDrainGoawayWhileLongResponse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/long" {
				entered <- struct{}{}
				<-release
			}
			io.WriteString(w, "served")
		}),
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{drainTestCert(t)}},
	}
	d, gated := NewSigtermDrain([]*http.Server{srv}, ln)
	go srv.ServeTLS(gated[0], "", "")
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }); srv.Close() })
	addr := ln.Addr().String()

	// The long response, on an HTTP/1.1 connection.
	long, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}}) // the fixture's own certificate
	if err != nil {
		t.Fatal(err)
	}
	defer long.Close()
	long.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.WriteString(long, "GET /long HTTP/1.1\r\nHost: drain.test\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the long request did not reach the handler")
	}

	// An idle HTTP/2 connection: preface and settings exchanged, no stream.
	h2c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}}) // the fixture's own certificate
	if err != nil {
		t.Fatal(err)
	}
	defer h2c.Close()
	if p := h2c.ConnectionState().NegotiatedProtocol; p != "h2" {
		t.Fatalf("negotiated %q, want h2", p)
	}
	h2c.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.WriteString(h2c, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	fr := http2.NewFramer(h2c, h2c)
	if err := fr.WriteSettings(); err != nil {
		t.Fatal(err)
	}
	for acked := false; !acked; {
		f, err := fr.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		if sf, ok := f.(*http2.SettingsFrame); ok {
			if sf.IsAck() {
				acked = true
			} else if err := fr.WriteSettingsAck(); err != nil {
				t.Fatal(err)
			}
		}
	}
	waitConnStates(t, d, map[http.ConnState]int{http.StateActive: 1, http.StateIdle: 1})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { d.Shutdown(ctx); close(done) }()
	h2c.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		f, err := fr.ReadFrame()
		if err != nil {
			t.Fatalf("no GOAWAY on the idle HTTP/2 connection within 3 s of SIGTERM while a long response runs: %v", err)
		}
		if _, ok := f.(*http2.GoAwayFrame); ok {
			break
		}
	}
	select {
	case <-done:
		t.Fatal("the drain returned while the long response was still running")
	default:
	}
	releaseOnce.Do(func() { close(release) })
	resp, err := http.ReadResponse(bufio.NewReader(long), nil)
	if err != nil {
		t.Fatalf("the long response: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "served" || !resp.Close {
		t.Fatalf("the long response: %d %q close=%v, want 200 served, closing", resp.StatusCode, body, resp.Close)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the drain did not return once the long response ended")
	}
	if ctx.Err() != nil {
		t.Fatal("the drain ran to its bound")
	}
}

// A connection that has just turned active is waited for until its
// request reaches the handler: net/http drops, unanswered, a request
// whose connection finds Shutdown begun right after readRequest.
func TestSigtermDrainWaitsForReadRequestToReachHandler(t *testing.T) {
	tr := newConnTracker()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	hook := tr.hook(nil)
	hook(a, http.StateNew)
	if n, _ := tr.busy(time.Now()); n != 1 {
		t.Fatalf("new: busy %d, want 1", n)
	}
	hook(a, http.StateActive)
	if n, _ := tr.busy(time.Now()); n != 1 {
		t.Fatalf("active, request not handed on: busy %d, want 1", n)
	}
	ctx := tr.connContext(nil)(context.Background(), a)
	var ran bool
	tr.handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran = true })).ServeHTTP(nil, (&http.Request{}).WithContext(ctx))
	if n, _ := tr.busy(time.Now()); n != 0 || !ran {
		t.Fatalf("active, request handed on: busy %d ran %v, want 0 and the handler run", n, ran)
	}
	hook(a, http.StateIdle)
	hook(a, http.StateActive)
	if n, _ := tr.busy(time.Now()); n != 1 {
		t.Fatalf("active again: busy %d, want 1 until its next request is handed on", n)
	}
}

// sigtermOrder is a drain that records what had happened when its
// Shutdown ran.
type sigtermOrder struct {
	st          *heldStream
	heldClosed  bool
	deadline    time.Duration
	hasDeadline bool
}

func (o *sigtermOrder) Shutdown(ctx context.Context) {
	select {
	case <-o.st.closeC:
		o.heldClosed = true
	default:
	}
	var dl time.Time
	dl, o.hasDeadline = ctx.Deadline()
	o.deadline = time.Until(dl)
}

// Deferred T6 item: on SIGTERM the edge closes its edge-held streams
// before the drain's Shutdown starts, and the drain runs within 10 s.
func TestSigtermClosesHeldStreamsBeforeShutdown(t *testing.T) {
	e := &Edge{held: newHeldSet(DefaultHeldConfig)}
	st := e.held.register("shop.example.com", false)
	if st == nil {
		t.Fatal("no held stream registered")
	}
	o := &sigtermOrder{st: st}
	e.sigtermShutdown(o)
	if !o.heldClosed {
		t.Fatal("Shutdown began with an edge-held stream still open")
	}
	if !o.hasDeadline || o.deadline <= 9*time.Second || o.deadline > 10*time.Second {
		t.Fatalf("drain context deadline in %v (set %v), want 10 s", o.deadline, o.hasDeadline)
	}
}
