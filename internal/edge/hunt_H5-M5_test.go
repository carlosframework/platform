package edge

// Hunt H5-M5 (verifier: opus). A request for a host the sending edge does not
// serve reserves one per-home-box in-flight slot (backhaulTo ->
// backhaulAcquire, default cap 64) and holds it until the hop's ServeHTTP
// returns. The sending edge backhauls a POST /.carlos/gate before any local
// form parse (the !ok branch runs ahead of the loginPost ParseForm), and the
// home edge then runs ParseForm before any gate decision, blocking on a body
// that never arrives. With no body read deadline on either public server,
// slots stay held. Once the cap is reached, every OTHER hostname homed on
// that box answers 503 through that edge.
//
// Production wiring: two real edges over a real TLS hop. The cap is lowered
// (the same backhaulMaxInflight seam homemap_test.go uses) so the proof
// needs a handful of stalled connections, not 64. The secure assertion: a
// second, unrelated host stays reachable while the stalls are open.

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	huntM5GatedHost = e2eHomedHost // reused name, gated below
	huntM5OtherHost = e2eMovedHost // a second host homed on the same box
)

func gateHostOnAnnie(t *testing.T, s *backhaulScene, host, hash string) {
	t.Helper()
	routes, err := s.a.edge.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	var addr string
	for _, rt := range routes {
		if rt.Host == host {
			addr = rt.Addr
		}
	}
	if addr == "" {
		t.Fatalf("test bug: %s is not a route on annie", host)
	}
	if err := s.a.edge.reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: addr, Status: "ready", Gate: hash}); err != nil {
		t.Fatal(err)
	}
	if err := s.a.edge.Reload(); err != nil {
		t.Fatal(err)
	}
}

// stallGatePost opens a raw TLS connection to the sending edge, writes a gate
// POST with a Content-Length it never fulfils, and returns the open conn. The
// sending edge backhauls it and blocks holding a slot.
func stallGatePost(t *testing.T, s *backhaulScene, host string) net.Conn {
	t.Helper()
	raw, err := net.Dial("tcp", s.b.tlsAddr)
	if err != nil {
		t.Fatal(err)
	}
	conn := tls.Client(raw, &tls.Config{ServerName: host, RootCAs: s.ca.pool, MinVersion: tls.VersionTLS12})
	if err := conn.Handshake(); err != nil {
		raw.Close()
		t.Fatalf("handshake: %v", err)
	}
	req := "POST /.carlos/gate HTTP/1.1\r\nHost: " + host +
		"\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 4096\r\n\r\npa"
	if _, err := conn.Write([]byte(req)); err != nil {
		conn.Close()
		t.Fatalf("write: %v", err)
	}
	return conn
}

func TestHunt_H5_M5_StalledGatePostsBlockEveryHost(t *testing.T) {
	const capN = 3
	old := backhaulMaxInflight.Load()
	backhaulMaxInflight.Store(capN)
	t.Cleanup(func() { backhaulMaxInflight.Store(old) })

	reads := watchBodyReads(t)
	s := huntBackhaulScene(t, []string{huntM5GatedHost, huntM5OtherHost})
	h, err := gate.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	gateHostOnAnnie(t, s, huntM5GatedHost, h)

	var conns []net.Conn
	t.Cleanup(func() {
		for _, c := range conns {
			c.Close()
		}
	})
	for i := 0; i < capN; i++ {
		conns = append(conns, stallGatePost(t, s, huntM5GatedHost))
	}

	// Wait until all the stalls are open at the sending edge: on the code
	// this test was written against, each then held a backhaul slot; since
	// the fix, each waits for its body in readBoundedBody and holds no
	// slot, and the read seam signals it there.
	reads.await(t, capN)
	if v, ok := s.b.edge.backhaulInflight.Load("annie"); ok && v.(*atomic.Int64).Load() != 0 {
		t.Errorf("H5-M5: %d backhaul slots toward annie held by bodies that never arrived", v.(*atomic.Int64).Load())
	}

	resp, _ := s.get(t, s.b, "https://"+huntM5OtherHost+"/", nil, false)
	if resp.StatusCode == http.StatusServiceUnavailable {
		t.Fatalf("H5-M5: %d stalled unauthenticated gate POSTs to %s made the unrelated host %s answer %d through the sending edge "+
			"— a few connections disable an ingress-to-home path for every tenant on that box",
			capN, huntM5GatedHost, huntM5OtherHost, resp.StatusCode)
	}
}

// huntM5StallKey is loginClientKey for stallGatePost's connections, which
// dial from the default source address.
func huntM5StallKey(t *testing.T) string {
	t.Helper()
	p, ok := ratelimit.ClientKey("127.0.0.1")
	if !ok {
		t.Fatal("test bug: no client key for 127.0.0.1")
	}
	return p.String()
}

// bodyReadWatch watches readBoundedBody through bodyReadHook: each admitted
// read signals arrived, then waits while reads are held.
type bodyReadWatch struct {
	arrived chan string
	mu      sync.Mutex
	hold    chan struct{} // nil: reads go on
}

// watchBodyReads installs the watch for the test's lifetime. Install it
// before the scene starts serving.
func watchBodyReads(t *testing.T) *bodyReadWatch {
	t.Helper()
	w := &bodyReadWatch{arrived: make(chan string, 1024)}
	f := func(key string) {
		w.arrived <- key
		w.mu.Lock()
		h := w.hold
		w.mu.Unlock()
		if h != nil {
			<-h
		}
	}
	old := bodyReadHook.Swap(&f)
	t.Cleanup(func() {
		w.release()
		bodyReadHook.Store(old)
	})
	return w
}

// holdReads keeps every read admitted from now on waiting, its share held,
// until release.
func (w *bodyReadWatch) holdReads() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hold == nil {
		w.hold = make(chan struct{})
	}
}

func (w *bodyReadWatch) release() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hold != nil {
		close(w.hold)
		w.hold = nil
	}
}

// await waits for n more admitted reads.
func (w *bodyReadWatch) await(t *testing.T, n int) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for i := 0; i < n; i++ {
		select {
		case <-w.arrived:
		case <-timeout:
			t.Fatalf("only %d of %d bodies reached the bounded read (readBoundedBody)", i, n)
		}
	}
}

// stallTLSPost opens a TLS connection to addr for host and writes a POST to
// path whose Content-Length promises body but sends its first five bytes.
func stallTLSPost(t *testing.T, addr, host string, pool *x509.CertPool, path, body string) net.Conn {
	t.Helper()
	raw, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	conn := tls.Client(raw, &tls.Config{ServerName: host, RootCAs: pool, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}})
	t.Cleanup(func() { conn.Close() })
	if err := conn.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: %d\r\n\r\n%s",
		path, host, len(body), body[:5])
	return conn
}

// stallPlainPost is stallTLSPost over plain HTTP, for a scene whose edge
// serves on an httptest server.
func stallPlainPost(t *testing.T, addr, host, path, body string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/octet-stream\r\nContent-Length: %d\r\n\r\n%s",
		path, host, len(body), body[:5])
	return conn
}

// stallTLSLogin is stallTLSPost of a whole login form.
func stallTLSLogin(t *testing.T, addr, host string, pool *x509.CertPool) net.Conn {
	t.Helper()
	return stallTLSPost(t, addr, host, pool, gate.LoginPath, url.Values{"password": {fwPassword}, "next": {"/"}}.Encode())
}

// huntM5Upload is a non-login POST body: small enough for an HA forward to
// copy whole (replayBodyLimit).
var huntM5Upload = strings.Repeat("x", 4<<10)

// A forwarded login still reaches the holder whole once it is buffered.
func TestStalledLoginForwardedToTheHAHolderIsBounded(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	req, err := http.NewRequest(http.MethodPost, "https://"+fwGatedHost+gate.LoginPath,
		strings.NewReader(url.Values{"password": {fwPassword}, "next": {"/"}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c := *x.a.client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Set-Cookie"), gate.CookieName) {
		t.Fatalf("a whole login: %d %q, want the holder's 303 with the gate cookie", resp.StatusCode, resp.Header.Get("Set-Cookie"))
	}
	if got := x.bAct.asked.Load(); got != 0 {
		t.Fatalf("betty asked its activator %d times; the login should have arrived as a hop", got)
	}
}

// bodyBoundCase is one way a client's body is buffered by an edge before
// that edge hands the request to another box: scene builds it and answers
// the edge that buffers and how to open a request there whose body never
// finishes; want is the answer to that request once the time bound passes.
type bodyBoundCase struct {
	name  string
	want  int
	scene func(t *testing.T) (*Edge, func(t *testing.T) net.Conn)
}

// The body-admission invariant (hunt H5-M5, O4 round 2): every request
// body an edge buffers before handing the request to another box or hop,
// login or not, is bounded in time and per client by the one read
// (readBoundedBody), before any hop is admitted. One witness per path that
// buffers: a backhaul, an in-region HA front forward (a login, and a
// non-login POST it copies whole to replay), the same forward for a path
// route's target, a draining box's streaming release to the holder, and a
// hub's replica set, which copies a body whole to try it on another copy.
// Before round 2 the HA forward's replay copy of a non-login body waited
// for as long as the client liked, with no per-client count; before round 3
// so did the replica set's. Every scene is the production wiring: real
// edges, real TLS or a real hub and tunnel, real signed hops.
func TestEveryBufferedBodyIsBounded(t *testing.T) {
	cases := []bodyBoundCase{
		{"backhaul, a login", http.StatusRequestEntityTooLarge, func(t *testing.T) (*Edge, func(*testing.T) net.Conn) {
			s := huntBackhaulScene(t, []string{huntM5GatedHost, huntM5OtherHost})
			h, err := gate.Hash(fwPassword)
			if err != nil {
				t.Fatal(err)
			}
			gateHostOnAnnie(t, s, huntM5GatedHost, h)
			return s.b.edge, func(t *testing.T) net.Conn { return stallTLSLogin(t, s.b.tlsAddr, huntM5GatedHost, s.ca.pool) }
		}},
		{"HA front forward, a login", http.StatusRequestEntityTooLarge, func(t *testing.T) (*Edge, func(*testing.T) net.Conn) {
			x := newFwScene(t, fwOpts{})
			return x.a.edge, func(t *testing.T) net.Conn { return stallTLSLogin(t, x.a.tlsAddr, fwGatedHost, x.ca.pool) }
		}},
		{"HA front forward, a non-login POST", http.StatusRequestTimeout, func(t *testing.T) (*Edge, func(*testing.T) net.Conn) {
			x := newFwScene(t, fwOpts{})
			return x.a.edge, func(t *testing.T) net.Conn {
				return stallTLSPost(t, x.a.tlsAddr, fwHost, x.ca.pool, "/upload", huntM5Upload)
			}
		}},
		{"path hop to an HA target, a non-login POST", http.StatusRequestTimeout, func(t *testing.T) (*Edge, func(*testing.T) net.Conn) {
			// C serves T, held by B: a request for H's prefix is
			// front-forwarded to B under T (TestPathAcrossHATargetFromThirdBox).
			s := newPathAcrossHAScene(t, acrossHAOpts{target: true, tHolder: "betty", hub: true, hubHolder: "annie"})
			return s.third.edge, func(t *testing.T) net.Conn {
				return stallTLSPost(t, s.third.tlsAddr, acrossHub, s.ca.pool, "/acme/upload", huntM5Upload)
			}
		}},
		{"draining box's streaming release, a login", http.StatusRequestEntityTooLarge, func(t *testing.T) (*Edge, func(*testing.T) net.Conn) {
			x := newHoScene(t)
			x.mv.mu.Lock()
			x.mv.phase, x.mv.holder, x.mv.gen = MoveTaken, "betty", 9
			x.mv.confirm = MoveDecision{Phase: MoveTaken, Holder: "betty", Gen: 9}
			x.mv.mu.Unlock()
			return x.a.edge, func(t *testing.T) net.Conn { return stallTLSLogin(t, x.a.tlsAddr, fwGatedHost, x.ca.pool) }
		}},
		{"replica set, a non-login POST", http.StatusRequestTimeout, func(t *testing.T) (*Edge, func(*testing.T) net.Conn) {
			// An ungated set of two live copies on fleet pi, behind a real
			// hub (TestReplicaBoxDrainRefusedAtTunnel's rig).
			rig := newReplicaDrainRig(t, drainRigOpts{})
			addr := strings.TrimPrefix(rig.url, "http://")
			return rig.edge, func(t *testing.T) net.Conn {
				return stallPlainPost(t, addr, "shop.example.com", "/upload", huntM5Upload)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			old := bodyReadTimeout
			bodyReadTimeout = 300 * time.Millisecond
			t.Cleanup(func() { bodyReadTimeout = old })
			reads := watchBodyReads(t)
			e, stall := tc.scene(t)

			// In time: answered once the bound passes, not held open.
			resp, elapsed := readAnswer(t, stall(t), 5*time.Second)
			if resp.StatusCode != tc.want || elapsed > 2*time.Second {
				t.Fatalf("a body that never finishes: %d after %s, want %d within the bound (%s)", resp.StatusCode, elapsed, tc.want, bodyReadTimeout)
			}
			reads.await(t, 1)

			// Per client: with bodyReadsPerClient reads waiting, the next is
			// refused at once and never read.
			reads.holdReads()
			for i := 0; i < bodyReadsPerClient; i++ {
				stall(t)
			}
			reads.await(t, bodyReadsPerClient)
			k := huntM5StallKey(t)
			if got := e.bodyReadShares().Held(k); got != bodyReadsPerClient {
				t.Fatalf("%d bodies counted against their client, want %d", got, bodyReadsPerClient)
			}
			resp, elapsed = readAnswer(t, stall(t), 5*time.Second)
			if resp.StatusCode != http.StatusTooManyRequests || elapsed > 2*time.Second {
				t.Fatalf("body %d from one client: %d after %s, want 429 at once", bodyReadsPerClient+1, resp.StatusCode, elapsed)
			}
			reads.release()
		})
	}
}
