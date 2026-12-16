//go:build linux

package edge

// The production-wired witness for tunnel WebSockets (#471 spec §8.2,
// plan Task 6). One scene, built from production parts only:
//
//   - the hub: New + EnableTunnels + EnableStatic + Reload on a registry
//     holding fleets home and away (owner fwdOwner) with active boxes
//     home/box-1 and away/box-2, its forward rows minted through
//     PutForward, served by an http.Server on a TLS listener
//     (httptest.NewUnstartedServer + StartTLS) over a listener that keeps
//     every accepted connection;
//   - the box: New on a second registry whose instance rows point at a
//     unix socket, the shop's row behind the password gate, served by the
//     real tunnelclient.Loop dialing the hub over https as home/box-1 (and
//     as the static channel t1 for the -tunnel arm);
//   - the app: an x/net/websocket server on that socket, shaped like Action
//     Cable (subprotocol actioncable-v1-json only, same-origin check on
//     X-Forwarded-Proto and Host, welcome, a 200 ms ping, subscribe and
//     confirm, broadcasts, echoes);
//   - the client: x/net/websocket and raw handshakes over TLS to the hub,
//     with the public name as SNI and Host.
//
// The Loop verifies the hub's certificate against the system pool, so the
// test runs in a trusted child (trusted_child_test.go).
//
// The test seams it touches are the ones earlier tasks added, nil in
// production: openUpgrades.afterInsert (to see each reservation and so
// which releaser acted first). Case 12 also replaces one live proxy's
// ModifyResponse and wraps its ErrorHandler to look from inside it, and
// serves the same hub Edge from a second http.Server behind a wrapping
// writer; no production seam is added.

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

const (
	wsHost        = "shop.example.com"    // forward row on home, gated on the box
	wsTunnelHost  = "t.example.com"       // the hub's -tunnel row, channel t1, gated on the box
	wsHubGateHost = "tg.example.com"      // a -tunnel row on t1 gated on the hub instead
	wsPlainHost   = "plain.example.com"   // an ungated socket row the hub serves itself
	wsLimitedHost = "limited.example.com" // forward row with the hub's burst 2
	wsRawHost     = "raw.example.com"     // forward row the box answers by hand
	wsOldHost     = "old.example.com"     // forward row on away, for the old box
	wsOtherHost   = "other.example.com"   // a host case 16 changes
	wsLoadHost    = "load.example.com"    // forward row on home, ungated, for the load test (Task 7)

	cableProtocol = "actioncable-v1-json"
	cableChannel  = `{"channel":"TestChannel"}`

	wsWideRate    = `{"rate":1,"burst":100000}` // never in the way
	wsLimitedRate = `{"rate":1,"burst":2}`      // the hub's: two, then 429
	wsBoxRate     = `{"rate":1,"burst":1}`      // the box's own row, never judged
	// wsLoadRate never sheds: the load test's 100 held GETs come from one
	// client, past the default busy_at of 64 and client share of 16. The
	// test is about the tunnel's stream slots, not the rate limit.
	wsLoadRate = `{"rate":1,"burst":100000,"busy_at":100000}`

	wsBox1 = "home/box-1"
	wsBox2 = "away/box-2"
)

// errModifyFailed is what case 12's replaced ModifyResponse returns.
var errModifyFailed = errors.New("test: ModifyResponse refused the 101")

// ---- the app ---------------------------------------------------------------

// seenReq is one request as the app saw it.
type seenReq struct {
	Host, Method, Path string
	Header             http.Header
}

// cableApp is the WebSocket app behind the box, Action Cable shaped.
type cableApp struct {
	mu    sync.Mutex
	seen  []seenReq // every request that reached the app, in order
	conns map[*appConn]struct{}
	byID  map[string]chan *appConn // each socket, by its handshake's tws id
	srv   *websocket.Server
}

// appConn is the app's end of one accepted socket.
type appConn struct {
	host   string
	hdr    http.Header
	ws     *websocket.Conn
	raw    net.Conn // the accepted connection under ws
	closed chan struct{}
	// closedAt is when the app's end ended, set before closed closes.
	closedAt time.Time

	mu         sync.Mutex
	id         string
	subscribed bool
	backs      chan string // decoded data of the client's replies to probes
}

func newCableApp() *cableApp {
	a := &cableApp{conns: make(map[*appConn]struct{}), byID: make(map[string]chan *appConn)}
	a.srv = &websocket.Server{
		// Action Cable's same-origin rule and its one subprotocol.
		Handshake: func(cfg *websocket.Config, r *http.Request) error {
			if want := r.Header.Get("X-Forwarded-Proto") + "://" + r.Host; r.Header.Get("Origin") != want {
				return fmt.Errorf("origin %q is not %q", r.Header.Get("Origin"), want)
			}
			if !slices.Contains(cfg.Protocol, cableProtocol) {
				return fmt.Errorf("subprotocols %q lack %s", cfg.Protocol, cableProtocol)
			}
			cfg.Protocol = []string{cableProtocol}
			return nil
		},
		Handler: func(ws *websocket.Conn) { a.serve(ws) },
	}
	return a
}

func (a *cableApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.seen = append(a.seen, seenReq{Host: r.Host, Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone()})
	a.mu.Unlock()
	switch r.URL.Path {
	case "/cable":
		a.srv.ServeHTTP(w, r)
	case "/missing":
		http.NotFound(w, r)
	default:
		io.WriteString(w, "plain:"+r.Host+r.URL.Path)
	}
}

// seenFor is every request the app saw for host.
func (a *cableApp) seenFor(host string) []seenReq {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []seenReq
	for _, s := range a.seen {
		if s.Host == host {
			out = append(out, s)
		}
	}
	return out
}

func (a *cableApp) send(c *appConn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return websocket.Message.Send(c.ws, string(b))
}

func (a *cableApp) serve(ws *websocket.Conn) {
	r := ws.Request()
	raw, _ := r.Context().Value(rawConnKey{}).(net.Conn)
	c := &appConn{host: r.Host, hdr: r.Header.Clone(), ws: ws, raw: raw, closed: make(chan struct{}), backs: make(chan string, 256)}
	a.mu.Lock()
	a.conns[c] = struct{}{}
	a.mu.Unlock()
	defer func() {
		ws.Close()
		a.mu.Lock()
		delete(a.conns, c)
		a.mu.Unlock()
		c.closedAt = time.Now()
		close(c.closed)
	}()
	if id := r.URL.Query().Get(wsIDParam); id != "" {
		select {
		case a.slot(id) <- c:
		default:
		}
	}
	a.send(c, map[string]any{"type": "welcome"})
	go func() {
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for n := 1; ; n++ {
			select {
			case <-c.closed:
				return
			case <-tick.C:
				a.send(c, map[string]any{"type": "ping", "message": n})
			}
		}
	}()
	for {
		var frame string
		if err := websocket.Message.Receive(ws, &frame); err != nil {
			return
		}
		var cmd struct{ Command, Identifier, Data string }
		if json.Unmarshal([]byte(frame), &cmd) != nil {
			continue
		}
		switch cmd.Command {
		case "subscribe":
			c.mu.Lock()
			c.id, c.subscribed = cmd.Identifier, true
			c.mu.Unlock()
			a.send(c, map[string]any{"identifier": cmd.Identifier, "type": "confirm_subscription"})
		case "message":
			var d struct{ Action, Text string }
			if json.Unmarshal([]byte(cmd.Data), &d) != nil {
				continue
			}
			switch d.Action {
			case "echo": // the whole frame, back as it came
				a.send(c, map[string]any{"identifier": cmd.Identifier, "message": map[string]string{"echo": frame}})
			case "back":
				c.backs <- d.Text
			}
		}
	}
}

// rawConnKey carries the app's accepted connection on its requests'
// contexts, so a test can drop it as a dying process would.
type rawConnKey struct{}

// broadcast sends text to every subscribed socket on host.
func (a *cableApp) broadcast(host, text string) int {
	a.mu.Lock()
	var to []*appConn
	for c := range a.conns {
		c.mu.Lock()
		if c.host == host && c.subscribed {
			to = append(to, c)
		}
		c.mu.Unlock()
	}
	a.mu.Unlock()
	for _, c := range to {
		a.send(c, map[string]any{"identifier": c.id, "message": map[string]string{"text": text}})
	}
	return len(to)
}

// probe sends one app-initiated frame on c and returns its exact text.
func (a *cableApp) probe(t *testing.T, c *appConn, payload string) string {
	t.Helper()
	c.mu.Lock()
	id := c.id
	c.mu.Unlock()
	b, err := json.Marshal(map[string]any{"identifier": id, "message": map[string]string{"probe": payload}})
	if err != nil {
		t.Fatal(err)
	}
	if err := websocket.Message.Send(c.ws, string(b)); err != nil {
		t.Fatalf("the app's probe: %v", err)
	}
	return string(b)
}

func (a *cableApp) closeAll() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for c := range a.conns {
		c.ws.Close()
	}
}

// wsIDParam is the query parameter that names one handshake, so the app's
// end of a socket is matched to the client's by identity, not by order.
const wsIDParam = "tws"

// newHandshakeID is a fresh tws value.
func newHandshakeID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return fmt.Sprintf("%x", b)
}

// slot is the one-socket channel for handshake id.
func (a *cableApp) slot(id string) chan *appConn {
	a.mu.Lock()
	defer a.mu.Unlock()
	ch := a.byID[id]
	if ch == nil {
		ch = make(chan *appConn, 1)
		a.byID[id] = ch
	}
	return ch
}

// opened is the app's end of the socket that handshake id opened.
func (a *cableApp) opened(t *testing.T, id, host string) *appConn {
	t.Helper()
	select {
	case c := <-a.slot(id):
		if c.host != host {
			t.Fatalf("handshake %s opened a socket for %s, want %s", id, c.host, host)
		}
		return c
	case <-time.After(5 * time.Second):
		t.Fatalf("the app opened no socket for handshake %s (%s) within 5 s", id, host)
		return nil
	}
}

// ---- the box's hand-written answers (case 12) ------------------------------

// rawBox answers wsRawHost on the box in place of the box Edge, to give the
// hub the in-band answers no real app behind the edge's own proxy can give.
type rawBox struct{ arrived chan struct{} }

func (b *rawBox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hijackAndSay := func(s string) {
		conn, brw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		brw.WriteString(s)
		brw.Flush()
		io.Copy(io.Discard, conn) // until the hub resets the stream
	}
	switch r.URL.Path {
	case "/malformed":
		hijackAndSay("HTTP/1.1 101 Switching Protocols\r\nUpgrade websocket\r\n\r\n")
	case "/wrongup":
		hijackAndSay("HTTP/1.1 101 Switching Protocols\r\nUpgrade: h2c\r\nConnection: Upgrade\r\n\r\n")
	case "/hang":
		b.arrived <- struct{}{}
		<-r.Context().Done()
	default:
		http.NotFound(w, r)
	}
}

// ---- plumbing -------------------------------------------------------------

// trackingListener keeps every connection it accepts, so a test can do
// what the kernel does when the process dies: close all of them, hijacked
// ones included (spec §8.2 case 9; Task 7).
type trackingListener struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func (l *trackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.mu.Lock()
		l.conns = append(l.conns, c)
		l.mu.Unlock()
	}
	return c, err
}

func (l *trackingListener) closeAll() {
	l.Listener.Close()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.conns {
		c.Close()
	}
}

// callStore counts every call to a static store (spec §6, case 14).
type callStore struct {
	release.Store
	n atomic.Int64
}

func (s *callStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.n.Add(1)
	return s.Store.Get(ctx, key)
}

func (s *callStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.n.Add(1)
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *callStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.n.Add(1)
	return s.Store.List(ctx, prefix)
}

func (s *callStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.n.Add(1)
	return s.Store.ListDirs(ctx, prefix)
}

func (s *callStore) Delete(ctx context.Context, key string) error {
	s.n.Add(1)
	return s.Store.Delete(ctx, key)
}

// lineLog keeps the box loops' log lines.
type lineLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *lineLog) add(s string) {
	l.mu.Lock()
	l.lines = append(l.lines, s)
	l.mu.Unlock()
}

func (l *lineLog) contains(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// notSupportedWriter's Hijack says http.ErrNotSupported; noHijackWriter
// has no Hijack at all.
type notSupportedWriter struct{ http.ResponseWriter }

func (notSupportedWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, http.ErrNotSupported
}

type noHijackWriter struct{ http.ResponseWriter }

const (
	wrapNone int32 = iota
	wrapNotSupported
	wrapNoHijack
)

// ---- the scene -------------------------------------------------------------

// wsOpts is the scene's shape. The zero value is Task 6's scene: the
// production limits on the box's loops and the production cap at the hub.
type wsOpts struct {
	// limits are the box loops' HTTP/2 limits (Config.Limits); nil is
	// tunnelclient.DefaultLimits.
	limits *tunnelclient.Limits
	// upgradeCap is the hub's cap per channel connection; 0 is
	// tunnelUpgradeCap.
	upgradeCap int
	// app, when set, wraps the app's handler (the load test's paths).
	app func(http.Handler) http.Handler
}

type wsScene struct {
	t                  *testing.T
	fx                 tlsFixture
	opts               wsOpts
	pub                ed25519.PublicKey
	hub, box           *Edge
	hubReg, boxReg     *registry.Registry
	srv, wrapSrv       *httptest.Server
	ln                 *trackingListener
	addr, wrapAddr     string
	app                *cableApp
	raw                *rawBox
	hash               string
	sink               *memErrSink
	hubStore, boxStore *callStore
	logs               *lineLog
	client             *http.Client

	throttle atomic.Bool // the plan throttle hook's answer for fwdOwner
	inserts  atomic.Int64
	inserted chan *upgradeReservation // each reservation, as it is taken
	notedMu  sync.Mutex
	noted    map[*upgradeReservation]bool // guarded by notedMu

	// the wrapping server's mode and the barrier its handler waits on
	// after the hub returns (case 12)
	wrapMode     atomic.Int32
	wrapBarrier  atomic.Pointer[chan struct{}]
	wrapReturned chan struct{}

	loopMu sync.Mutex
	loops  map[string]*loopHandle

	cookieMu sync.Mutex
	cookies  map[string]string
}

// newWSScene builds the scene in opts' shape and starts the box's loops
// as home/box-1 and t1. It does not wait for them to connect.
func newWSScene(t *testing.T, fx tlsFixture, opts wsOpts) *wsScene {
	t.Helper()
	// The hub's environment, read by New and Reload; set first.
	t.Setenv("CARLOS_TUNNEL_HOST", "127.0.0.1")
	t.Setenv("CARLOS_FLEET", "")
	t.Setenv("CARLOS_RATE_LIMIT", "enforce")

	hashB, err := bcrypt.GenerateFromPassword([]byte("right"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	s := &wsScene{
		t: t, fx: fx, opts: opts, hash: string(hashB), app: newCableApp(), raw: &rawBox{arrived: make(chan struct{}, 16)},
		sink: &memErrSink{}, logs: &lineLog{}, inserted: make(chan *upgradeReservation, 1024),
		noted:        make(map[*upgradeReservation]bool),
		wrapReturned: make(chan struct{}, 16), loops: make(map[string]*loopHandle), cookies: make(map[string]string),
	}
	_, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if s.pub, err = release.ParsePublicKey(pubB64, "test"); err != nil {
		t.Fatal(err)
	}

	// The app on a unix socket.
	sock := filepath.Join(t.TempDir(), "app.sock")
	appLn, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var app http.Handler = s.app
	if opts.app != nil {
		app = opts.app(s.app)
	}
	appSrv := &http.Server{Handler: app, ConnContext: func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, rawConnKey{}, c)
	}}
	go appSrv.Serve(appLn)
	t.Cleanup(func() {
		appSrv.Close()
		s.app.closeAll()
	})

	// The hub's registry.
	s.hubReg = openReg(t)
	for _, f := range []string{"home", "away"} {
		if err := s.hubReg.UpsertFleet(registry.Fleet{Name: f, Account: fwdOwner, Bucket: f + "-data"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, b := range []registry.FleetBox{
		{Fleet: "home", Label: "box-1", TokenHash: sha256Hex(fwdBox1Tok), Status: "active"},
		{Fleet: "away", Label: "box-2", TokenHash: sha256Hex(fwdBox2Tok), Status: "active"},
	} {
		if err := s.hubReg.AddFleetBox(b); err != nil {
			t.Fatal(err)
		}
	}
	for _, rt := range []registry.Route{
		wsForward(wsHost, "home", wsWideRate),
		wsForward(wsLimitedHost, "home", wsLimitedRate),
		wsForward(wsRawHost, "home", wsWideRate),
		wsForward(wsOldHost, "away", wsWideRate),
		wsForward(wsLoadHost, "home", wsLoadRate),
	} {
		if err := s.hubReg.PutForward(rt); err != nil {
			t.Fatalf("PutForward(%s): %v", rt.Host, err)
		}
	}
	for _, rt := range []registry.Route{
		wsTunnelRow(wsTunnelHost, "t1"),
		wsTunnelRow(wsHubGateHost, "t1"),
		{Host: wsPlainHost, Kind: "instance", Status: "ready", Socket: sock, Account: fwdOwner, App: "plain", RateLimit: wsWideRate},
	} {
		if err := s.hubReg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	// t.example.com is gated on the box only (spec §4.5: the hub passes the
	// login and the cookie, the box judges them); tg.example.com on the hub
	// only, whose gate judges and strips before the tunnel.
	if err := s.hubReg.SetGate(wsHubGateHost, s.hash, ""); err != nil {
		t.Fatal(err)
	}
	s.hubStore = &callStore{Store: release.NewDirStore(t.TempDir())}
	s.hub = s.newHub(t)

	// The box.
	s.boxReg = openReg(t)
	for _, rt := range []registry.Route{
		wsBoxRow(wsHost, sock, ""),
		wsBoxRow(wsTunnelHost, sock, ""),
		wsBoxRow(wsHubGateHost, sock, ""),
		wsBoxRow(wsLimitedHost, sock, wsBoxRate),
		wsBoxRow(wsOldHost, sock, ""),
		wsBoxRow(wsLoadHost, sock, ""),
	} {
		if err := s.boxReg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range []string{wsHost, wsTunnelHost} {
		if err := s.boxReg.SetGate(h, s.hash, ""); err != nil {
			t.Fatal(err)
		}
	}
	s.box, err = New(s.boxReg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.box.probers.Stop)
	s.boxStore = &callStore{Store: release.NewDirStore(t.TempDir())}
	s.box.EnableStatic(s.boxStore, s.pub, filepath.Join(t.TempDir(), "cache"))
	if err := s.box.Reload(); err != nil {
		t.Fatal(err)
	}
	if s.box.rateMode != RateEnforce {
		t.Fatalf("the box's rate mode %v, want enforce", s.box.rateMode)
	}
	s.box.rateLimiter = ratelimit.NewLimiter(func() time.Time { return wsFrozen }, 1000)
	s.box.planLimiter = ratelimit.NewLimiter(func() time.Time { return wsFrozen }, 1000)
	if got := s.box.current()[wsHost].route.Gate; got != s.hash {
		t.Fatalf("the box's %s row has gate %q, want the scene's", wsHost, got)
	}

	// Everything else first, the hub's server last: cleanups run in
	// reverse, so the hub's connections close before the loops are
	// stopped (a loop whose tunnel is still up returns only when its conn
	// dies).
	t.Cleanup(func() {
		s.stopLoops()
		if b := s.wrapBarrier.Load(); b != nil {
			select {
			case <-*b:
			default:
				close(*b)
			}
		}
		s.wrapSrv.CloseClientConnections()
		s.wrapSrv.Close()
	})
	// A second server serving the same hub behind case 12's wrapping
	// writers.
	s.wrapSrv = httptest.NewUnstartedServer(http.HandlerFunc(s.serveWrapped))
	s.wrapSrv.TLS = fx.ServerTLS
	s.wrapSrv.StartTLS()
	s.wrapAddr = s.wrapSrv.Listener.Addr().String()
	s.serveHub(t, "127.0.0.1:0")
	s.addr = s.ln.Addr().String()
	s.client = &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, s.addr)
			},
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       10 * time.Second,
	}

	s.startLoop(wsBox1, wsBox1, fwdBox1Tok)
	s.startLoop("t1", "t1", fwdT1Tok)
	return s
}

// wsFrozen is the rate limiters' clock: the scene's buckets never refill.
var wsFrozen = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

// newHub is one hub process over the scene's hub registry: New,
// EnableTunnels, EnableStatic, EnableErrors, the plan throttle hook, the
// cap in opts and Reload. Task 7's hub restart calls it a second time.
func (s *wsScene) newHub(t *testing.T) *Edge {
	t.Helper()
	hub, err := New(s.hubReg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.probers.Stop)
	hub.EnableTunnels(NewTunnelHub("127.0.0.1", map[string]string{"t1": fwdT1Tok}))
	if s.opts.upgradeCap != 0 {
		hub.tunnels.upgradeCap = s.opts.upgradeCap
	}
	hub.EnableStatic(s.hubStore, s.pub, filepath.Join(t.TempDir(), "cache"))
	hub.EnableErrors(s.sink)
	hub.SetPlanThrottleFor(func(rt registry.Route) (plans.Throttle, bool) {
		if rt.Account != fwdOwner || !s.throttle.Load() {
			return plans.Throttle{}, false
		}
		return plans.Throttle{Bandwidth: true, Awake: true, Until: time.Now().Add(time.Hour)}, true
	})
	hub.open.afterInsert = func() { s.noteInsert(hub) }
	if err := hub.Reload(); err != nil {
		t.Fatal(err)
	}
	if hub.rateMode != RateEnforce {
		t.Fatalf("the hub's rate mode %v, want enforce", hub.rateMode)
	}
	hub.rateLimiter = ratelimit.NewLimiter(func() time.Time { return wsFrozen }, 1000)
	hub.planLimiter = ratelimit.NewLimiter(func() time.Time { return wsFrozen }, 1000)
	return hub
}

// serveHub serves s.hub over TLS on a new listener at addr, through a
// listener that keeps every accepted connection (s.ln), as s.srv. Its
// cleanup closes every one of them and the server.
func (s *wsScene) serveHub(t *testing.T, addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("the hub's listener on %s: %v", addr, err)
	}
	srv := httptest.NewUnstartedServer(s.hub)
	srv.Listener.Close() // httptest's own; the hub serves on ln
	tl := &trackingListener{Listener: ln}
	srv.Listener = tl
	srv.TLS = s.fx.ServerTLS
	srv.StartTLS()
	s.srv, s.ln = srv, tl
	t.Cleanup(func() {
		tl.closeAll()
		srv.Close()
	})
}

func wsForward(host, fleet, rate string) registry.Route {
	rt := forwardRow(host, fleet, fwdOwner)
	rt.RateLimit = rate
	return rt
}

func wsTunnelRow(host, channel string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", Status: "ready", Tunnel: channel,
		Account: fwdOwner, App: "shop", RateLimit: wsWideRate}
}

func wsBoxRow(host, sock, rate string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", Status: "ready", Socket: sock,
		Account: fwdOwner, App: "shop", RateLimit: rate}
}

// loopHandle is one running box loop.
type loopHandle struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// noteInsert is a hub's afterInsert seam: it hands each new reservation to
// the test.
func (s *wsScene) noteInsert(hub *Edge) {
	o := &hub.open
	var all []*upgradeReservation
	o.mu.Lock()
	for _, set := range o.byHost {
		for r := range set {
			all = append(all, r)
		}
	}
	o.mu.Unlock()
	var fresh []*upgradeReservation
	s.notedMu.Lock()
	for _, r := range all {
		if !s.noted[r] {
			s.noted[r] = true
			fresh = append(fresh, r)
		}
	}
	s.notedMu.Unlock()
	s.inserts.Add(int64(len(fresh)))
	for _, r := range fresh {
		select {
		case s.inserted <- r:
		default:
		}
	}
}

func (s *wsScene) drainInserted() {
	for {
		select {
		case <-s.inserted:
		default:
			return
		}
	}
}

func (s *wsScene) nextInserted(t *testing.T) *upgradeReservation {
	t.Helper()
	select {
	case r := <-s.inserted:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no reservation was taken within 5 s")
		return nil
	}
}

// serveWrapped is the second server's handler: the hub behind the current
// wrapping writer, then the barrier, so the request stays live.
func (s *wsScene) serveWrapped(w http.ResponseWriter, r *http.Request) {
	switch s.wrapMode.Load() {
	case wrapNotSupported:
		w = notSupportedWriter{w}
	case wrapNoHijack:
		w = noHijackWriter{w}
	}
	s.hub.ServeHTTP(w, r)
	s.wrapReturned <- struct{}{}
	if b := s.wrapBarrier.Load(); b != nil {
		<-*b
	}
}

// startLoop runs a box loop dialing as channel name, kept under key.
func (s *wsScene) startLoop(key, name, token string) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t := s.t
	go func() {
		defer close(done)
		tunnelclient.Loop(ctx, tunnelclient.Config{
			URL: "https://" + s.addr, Name: name, Token: token, Handler: s.boxHandler(), Limits: s.opts.limits,
			Logf: func(format string, args ...any) {
				line := fmt.Sprintf("box %s: "+format, append([]any{key}, args...)...)
				s.logs.add(line)
				t.Log(line)
			},
		})
	}()
	s.loopMu.Lock()
	if old := s.loops[key]; old != nil {
		s.loopMu.Unlock()
		cancel()
		t.Fatalf("loop %s already running", key)
	}
	s.loops[key] = &loopHandle{cancel: cancel, done: done}
	s.loopMu.Unlock()
}

func (s *wsScene) stopLoop(key string) { s.cancelLoop(key)() }

// cancelLoop cancels a loop's context and returns a func that waits for
// the loop to return.
func (s *wsScene) cancelLoop(key string) (wait func()) {
	s.loopMu.Lock()
	h := s.loops[key]
	s.loopMu.Unlock()
	if h == nil {
		return func() {}
	}
	h.cancel()
	return func() {
		<-h.done
		s.loopMu.Lock()
		if s.loops[key] == h {
			delete(s.loops, key)
		}
		s.loopMu.Unlock()
	}
}

func (s *wsScene) stopLoops() {
	s.loopMu.Lock()
	var names []string
	for n := range s.loops {
		names = append(names, n)
	}
	s.loopMu.Unlock()
	for _, n := range names {
		s.stopLoop(n)
	}
}

// boxHandler is what the box's loops serve: the box Edge, but wsRawHost
// answered by hand.
func (s *wsScene) boxHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == wsRawHost {
			s.raw.ServeHTTP(w, r)
			return
		}
		s.box.ServeHTTP(w, r)
	})
}

func (s *wsScene) channel(t *testing.T, name string) *tunnelConn {
	t.Helper()
	tc := s.hub.tunnels.channel(name)
	if tc == nil {
		t.Fatalf("%s has no channel connection", name)
	}
	return tc
}

// waitChannel waits up to within for name to be connected on a connection
// other than old (nil: any).
func (s *wsScene) waitChannel(t *testing.T, name string, old *tunnelConn, within time.Duration) *tunnelConn {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if tc := s.hub.tunnels.channel(name); tc != nil && tc != old {
			return tc
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not connect (anew) within %s", name, within)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (s *wsScene) dialTLS(t *testing.T, addr, host string) *tls.Conn {
	t.Helper()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, &tls.Config{ServerName: host})
	if err != nil {
		t.Fatalf("TLS to the hub as %s: %v", host, err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// hs is one raw handshake's outcome.
type hs struct {
	conn net.Conn
	br   *bufio.Reader
	resp *http.Response
	body string
	key  string
}

// sendHandshake writes a browser's WebSocket handshake for host and path on
// a new TLS connection to addr, with the gate cookie when cookie is set and
// the Upgrade token tok. It does not read the answer.
func (s *wsScene) sendHandshake(t *testing.T, addr, host, path, cookie, tok string) hs {
	t.Helper()
	return writeHandshake(t, s.dialTLS(t, addr, host), host, path, cookie, tok)
}

// writeHandshake is sendHandshake on a connection the caller dialed.
func writeHandshake(t *testing.T, c net.Conn, host, path, cookie, tok string) hs {
	t.Helper()
	c.SetDeadline(time.Now().Add(15 * time.Second))
	k := make([]byte, 16)
	rand.Read(k)
	key := base64.StdEncoding.EncodeToString(k)
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: %s\r\n", path, host, tok)
	fmt.Fprintf(&b, "Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Protocol: %s\r\nOrigin: https://%s\r\n", key, cableProtocol, host)
	if cookie != "" {
		fmt.Fprintf(&b, "Cookie: %s=%s\r\n", gate.CookieName, cookie)
	}
	b.WriteString("\r\n")
	if _, err := io.WriteString(c, b.String()); err != nil {
		t.Fatalf("handshake write: %v", err)
	}
	return hs{conn: c, br: bufio.NewReader(c), key: key}
}

// read reads the handshake's answer, and its body when it is not a 101.
func (h *hs) read(t *testing.T) {
	t.Helper()
	resp, err := http.ReadResponse(h.br, nil)
	if err != nil {
		t.Fatalf("handshake answer: %v", err)
	}
	h.resp = resp
	if resp.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(resp.Body)
		h.body = string(b)
	}
}

func (s *wsScene) handshake(t *testing.T, host, path, cookie string) hs {
	t.Helper()
	h := s.sendHandshake(t, s.addr, host, path, cookie, "websocket")
	h.read(t)
	return h
}

// wantStatus checks a handshake was answered with status.
func wantStatus(t *testing.T, h hs, status int, what string) {
	t.Helper()
	if h.resp.StatusCode != status {
		t.Fatalf("%s: %d %q, want %d", what, h.resp.StatusCode, h.body, status)
	}
}

func acceptFor(key string) string {
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// do sends one plain request to the hub for host, over TLS.
func (s *wsScene) do(t *testing.T, method, host, path, cookie string, hdr http.Header, body string) (*http.Response, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, "https://"+host+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: gate.CookieName, Value: cookie})
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("%s https://%s%s: %v", method, host, path, err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

// login logs in through the hub, as a browser posts the gate's form, and
// returns the gate cookie.
func (s *wsScene) login(t *testing.T, host string) string {
	t.Helper()
	resp, body := s.do(t, http.MethodPost, host, gate.LoginPath, "",
		http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, "password=right&next=%2Fcable")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/cable" {
		t.Fatalf("login to %s: %d -> %q %q, want 303 -> /cable", host, resp.StatusCode, resp.Header.Get("Location"), body)
	}
	for _, c := range resp.Cookies() {
		if c.Name == gate.CookieName && c.Value != "" {
			return c.Value
		}
	}
	t.Fatalf("login to %s set no %s cookie", host, gate.CookieName)
	return ""
}

// cookie is a gate cookie for host from one login through the hub, kept:
// the gate limits login attempts per client and host.
func (s *wsScene) cookie(t *testing.T, host string) string {
	t.Helper()
	s.cookieMu.Lock()
	defer s.cookieMu.Unlock()
	if c := s.cookies[host]; c != "" {
		return c
	}
	c := s.login(t, host)
	s.cookies[host] = c
	return c
}

// cableClient is the browser's end of one socket.
type cableClient struct {
	ws     *websocket.Conn
	frames chan string // every frame but pings, in order
	pings  atomic.Int32
	closed chan struct{}
	// closedAt is when the client saw its socket end, set before closed
	// closes.
	closedAt time.Time
}

// openCable opens a socket to host through the hub with x/net/websocket
// and returns it with the app's end.
func (s *wsScene) openCable(t *testing.T, host, cookie string) (*cableClient, *appConn) {
	t.Helper()
	id := newHandshakeID()
	conn := s.dialTLS(t, s.addr, host)
	cfg, err := websocket.NewConfig("wss://"+host+"/cable?"+wsIDParam+"="+id, "https://"+host)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Protocol = []string{cableProtocol}
	if cookie != "" {
		cfg.Header = http.Header{"Cookie": {gate.CookieName + "=" + cookie}}
	}
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	ws, err := websocket.NewClient(cfg, conn)
	if err != nil {
		t.Fatalf("the socket to %s: %v", host, err)
	}
	conn.SetDeadline(time.Time{})
	if got := ws.Config().Protocol; len(got) != 1 || got[0] != cableProtocol {
		t.Fatalf("the 101's subprotocol is %q, want %s", got, cableProtocol)
	}
	c := &cableClient{ws: ws, frames: make(chan string, 1024), closed: make(chan struct{})}
	go func() {
		defer func() {
			c.closedAt = time.Now()
			close(c.closed)
		}()
		for {
			var f string
			if err := websocket.Message.Receive(ws, &f); err != nil {
				return
			}
			var m struct{ Type string }
			if json.Unmarshal([]byte(f), &m) == nil && m.Type == "ping" {
				c.pings.Add(1)
				continue
			}
			select {
			case c.frames <- f:
			default:
			}
		}
	}()
	t.Cleanup(func() { ws.Close() })
	return c, s.app.opened(t, id, host)
}

func (c *cableClient) next(t *testing.T) string {
	t.Helper()
	select {
	case f := <-c.frames:
		return f
	case <-c.closed:
		t.Fatal("the client's socket closed while a frame was awaited")
	case <-time.After(5 * time.Second):
		t.Fatal("no frame within 5 s")
	}
	return ""
}

func (c *cableClient) send(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := websocket.Message.Send(c.ws, string(b)); err != nil {
		t.Fatalf("the client's send: %v", err)
	}
	return string(b)
}

// echo sends one message through and checks the app's echo of it.
func (c *cableClient) echo(t *testing.T, text string) {
	t.Helper()
	data, _ := json.Marshal(map[string]string{"action": "echo", "text": text})
	sent := c.send(t, map[string]string{"command": "message", "identifier": cableChannel, "data": string(data)})
	var got struct {
		Identifier string
		Message    struct{ Echo string }
	}
	f := c.next(t)
	if err := json.Unmarshal([]byte(f), &got); err != nil || got.Message.Echo != sent {
		t.Fatalf("echo: got %q, want the app to have seen exactly %q", f, sent)
	}
}

// closedBy requires the client's end c and the app's end ac (either may be
// nil) to have closed no later than deadline: one bound, taken at the
// trigger, for both, judged on each end's recorded close time.
func closedBy(t *testing.T, deadline time.Time, what string, c *cableClient, ac *appConn) {
	t.Helper()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	type end struct {
		name string
		ch   <-chan struct{}
		at   func() time.Time
	}
	var ends []end
	if c != nil {
		ends = append(ends, end{"the client's socket", c.closed, func() time.Time { return c.closedAt }})
	}
	if ac != nil {
		ends = append(ends, end{"the app's socket", ac.closed, func() time.Time { return ac.closedAt }})
	}
	expired := false
	for _, e := range ends {
		if !expired {
			select {
			case <-e.ch:
			case <-timer.C:
				expired = true
			}
		}
		if expired {
			// The timer and a close may both have been ready; only the
			// recorded time below decides.
			select {
			case <-e.ch:
			default:
				t.Fatalf("%s: %s was not closed by the deadline", what, e.name)
			}
		}
		// The close is judged by when it happened, not by when this
		// check got to it: work between the trigger and this call (a
		// read, a count wait) cannot let a late close pass.
		if at := e.at(); at.After(deadline) {
			t.Fatalf("%s: %s closed %s after the deadline", what, e.name, at.Sub(deadline))
		}
	}
}

// notClosed checks ch has not closed.
func notClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("%s closed", what)
	default:
	}
}

// payload is a deterministic test string of mixed bytes: ASCII, JSON
// escapes and multi-byte UTF-8.
func payload(r *mrand.Rand, i int) string {
	const alphabet = "abcXYZ019 \"\\/{}[]:,\t\né✓€😀 <>&"
	runes := []rune(alphabet)
	n := 1 + r.IntN(2048)
	var b strings.Builder
	fmt.Fprintf(&b, "%03d:", i)
	for range n {
		b.WriteRune(runes[r.IntN(len(runes))])
	}
	return b.String()
}

// subscribe sends Action Cable's subscribe and waits for the confirmation.
func (c *cableClient) subscribe(t *testing.T) {
	t.Helper()
	c.send(t, map[string]string{"command": "subscribe", "identifier": cableChannel})
	var got struct{ Identifier, Type string }
	if f := c.next(t); json.Unmarshal([]byte(f), &got) != nil || got.Type != "confirm_subscription" || got.Identifier != cableChannel {
		t.Fatalf("after subscribe: %q, want confirm_subscription for %s", f, cableChannel)
	}
}

// openShop logs in and opens a socket to wsHost.
func (s *wsScene) openShop(t *testing.T) (*cableClient, *appConn) {
	t.Helper()
	c, ac := s.openCable(t, wsHost, s.cookie(t, wsHost))
	if f := c.next(t); f != `{"type":"welcome"}` {
		t.Fatalf("first frame %q, want the welcome", f)
	}
	c.subscribe(t)
	return c, ac
}

// fullExchange is spec §8.2 case 2 against host: login, the handshake
// (101, the app's accept, the subprotocol), welcome, pings, subscribe and
// confirm, a broadcast, 100 echoes each way byte for byte, and what the
// app saw of the handshake.
func (s *wsScene) fullExchange(t *testing.T, host string) {
	cookie := s.login(t, host)

	// The handshake as a browser sends it, read raw.
	h := s.handshake(t, host, "/cable", cookie)
	wantStatus(t, h, http.StatusSwitchingProtocols, "the handshake")
	if got := h.resp.Header.Get("Sec-WebSocket-Protocol"); got != cableProtocol {
		t.Fatalf("101 Sec-WebSocket-Protocol %q, want %s", got, cableProtocol)
	}
	if got, want := h.resp.Header.Get("Sec-WebSocket-Accept"), acceptFor(h.key); got != want {
		t.Fatalf("101 Sec-WebSocket-Accept %q, want the app's %q", got, want)
	}
	h.conn.Close()

	c, ac := s.openCable(t, host, cookie)
	if f := c.next(t); f != `{"type":"welcome"}` {
		t.Fatalf("first frame %q, want the welcome", f)
	}
	deadline := time.Now().Add(2 * time.Second)
	for c.pings.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("%d pings within 2 s, want 2", c.pings.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	c.subscribe(t)
	if n := s.app.broadcast(host, "hello, subscribers"); n != 1 {
		t.Fatalf("the broadcast reached %d sockets, want 1", n)
	}
	var bc struct {
		Identifier string
		Message    struct{ Text string }
	}
	if f := c.next(t); json.Unmarshal([]byte(f), &bc) != nil || bc.Message.Text != "hello, subscribers" || bc.Identifier != cableChannel {
		t.Fatalf("broadcast frame %q", f)
	}

	r := mrand.New(mrand.NewPCG(471, 6))
	for i := range 100 {
		c.echo(t, payload(r, i))
	}
	for i := range 100 {
		sent := s.app.probe(t, ac, payload(r, i))
		got := c.next(t)
		if got != sent {
			t.Fatalf("probe %d: the client got %q, the app sent %q", i, got, sent)
		}
		data, _ := json.Marshal(map[string]string{"action": "back", "text": got})
		c.send(t, map[string]string{"command": "message", "identifier": cableChannel, "data": string(data)})
		select {
		case back := <-ac.backs:
			if back != sent {
				t.Fatalf("probe %d: the app got back %q, sent %q", i, back, sent)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("probe %d: no reply reached the app within 5 s", i)
		}
	}

	if ck := ac.hdr.Get("Cookie"); strings.Contains(ck, gate.CookieName) {
		t.Fatalf("the app saw the gate cookie: Cookie %q", ck)
	}
	if got := ac.hdr.Get("X-Forwarded-Proto"); got != "https" {
		t.Fatalf("the app saw X-Forwarded-Proto %q, want https", got)
	}
	closeBy := time.Now().Add(2 * time.Second)
	c.ws.Close()
	closedBy(t, closeBy, "after the client closed", nil, ac)
}

// ---- the witness ------------------------------------------------------------

func TestTunnelWebSocketEndToEnd(t *testing.T) {
	child, fx := runTrustedChild(t)
	if !child {
		return
	}
	s := newWSScene(t, fx, wsOpts{})

	// First: the real Loop trusted the fixture over real TLS.
	waitForTunnelState(t, s.hub.tunnels, wsBox1, "connected", 5*time.Second)
	waitForTunnelState(t, s.hub.tunnels, "t1", "connected", 5*time.Second)
	if tc := s.channel(t, wsBox1); tc.caps != tunnelclient.CapUpgrade {
		t.Fatalf("%s registered with caps %q, want %s", wsBox1, tc.caps, tunnelclient.CapUpgrade)
	}

	// Case 14's baseline: what plain requests cost the static stores.
	var baseHub, baseBox, markHub, markBox int64
	t.Run("baseline", func(t *testing.T) {
		h0, b0 := s.hubStore.n.Load(), s.boxStore.n.Load()
		cookie := s.cookie(t, wsHost)
		for range 3 {
			if resp, body := s.do(t, "GET", wsHost, "/plain", cookie, nil, ""); resp.StatusCode != 200 || body != "plain:"+wsHost+"/plain" {
				t.Fatalf("a plain GET: %d %q", resp.StatusCode, body)
			}
		}
		baseHub, baseBox = s.hubStore.n.Load()-h0, s.boxStore.n.Load()-b0
		t.Logf("plain-request baseline: hub store %d calls, box store %d", baseHub, baseBox)
		markHub, markBox = s.hubStore.n.Load(), s.boxStore.n.Load()
	})

	t.Run("case01_gate", func(t *testing.T) {
		tc := s.channel(t, wsBox1)
		before := len(s.app.seenFor(wsHost))
		h := s.handshake(t, wsHost, "/cable", "")
		wantStatus(t, h, http.StatusUnauthorized, "a handshake with no cookie")
		// Review Focus 3: a cookie whose expiry has passed is no cookie.
		expired := gate.Mint(wsHost, s.hash, time.Now().Add(-time.Minute))
		h = s.handshake(t, wsHost, "/cable", expired)
		wantStatus(t, h, http.StatusUnauthorized, "a handshake with an expired cookie")
		if n := len(s.app.seenFor(wsHost)); n != before {
			t.Fatalf("the app saw %d requests, want none", n-before)
		}
		waitOpen(t, s.hub, tc, 0, "after the gate's answers")
		// Control: the same handshake with a live cookie is the app's 101.
		h = s.handshake(t, wsHost, "/cable", gate.Mint(wsHost, s.hash, time.Now().Add(time.Hour)))
		wantStatus(t, h, http.StatusSwitchingProtocols, "control: a handshake with a live cookie")
		h.conn.Close()
		waitOpen(t, s.hub, tc, 0, "after the control closed")
	})

	t.Run("case02_full", func(t *testing.T) {
		s.fullExchange(t, wsHost)
		waitOpen(t, s.hub, s.channel(t, wsBox1), 0, "after case 2")
	})

	t.Run("case02b_tunnel_arm", func(t *testing.T) {
		// The brief's shape: the hub's -tunnel row is ungated and the box's
		// row carries the gate, so the login and the cookie cross the
		// tunnel and the box judges both.
		for _, host := range []string{wsTunnelHost, wsHubGateHost} {
			ten, ok := tenancyAt(s.hub, host)
			if !ok || ten.Arm != ArmTunnel || ten.Tunnel != "t1" {
				t.Fatalf("%s is served %v under %+v, want the -tunnel arm on t1", host, ok, ten)
			}
		}
		if g := s.hub.current()[wsTunnelHost].route.Gate; g != "" {
			t.Fatalf("the hub's %s row has a gate", wsTunnelHost)
		}
		if g := s.box.current()[wsTunnelHost].route.Gate; g != s.hash {
			t.Fatalf("the box's %s row has gate %q, want the scene's", wsTunnelHost, g)
		}
		s.fullExchange(t, wsTunnelHost)
		waitOpen(t, s.hub, s.channel(t, "t1"), 0, "after case 2b")
	})

	t.Run("case02b_hub_gated_tunnel_row", func(t *testing.T) {
		// Extra coverage: a -tunnel row with its own gate at the hub. The
		// hub renders, judges and strips; the box's row is ungated.
		if g := s.box.current()[wsHubGateHost].route.Gate; g != "" {
			t.Fatalf("the box's %s row has a gate", wsHubGateHost)
		}
		s.fullExchange(t, wsHubGateHost)
		waitOpen(t, s.hub, s.channel(t, "t1"), 0, "after the hub-gated exchange")
	})

	t.Run("case02b_ungated_row_login_404", func(t *testing.T) {
		// Unchanged: a login POST to an ungated row that is neither a
		// forward row nor a -tunnel row is a 404 and reaches no app.
		before := len(s.app.seenFor(wsPlainHost))
		resp, _ := s.do(t, http.MethodPost, wsPlainHost, gate.LoginPath, "",
			http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, "password=right&next=%2Fcable")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("a login POST to the ungated %s: %d, want 404", wsPlainHost, resp.StatusCode)
		}
		if n := len(s.app.seenFor(wsPlainHost)); n != before {
			t.Fatalf("the app saw %d requests for %s, want none", n-before, wsPlainHost)
		}
		// Control: the row serves.
		if resp, body := s.do(t, "GET", wsPlainHost, "/x", "", nil, ""); resp.StatusCode != 200 || body != "plain:"+wsPlainHost+"/x" {
			t.Fatalf("a GET to %s: %d %q", wsPlainHost, resp.StatusCode, body)
		}
	})

	t.Run("case03_close_account", func(t *testing.T) {
		s.hub.SetPlanGovernedFor(func(rt registry.Route) bool { return rt.Account == fwdOwner })
		defer s.hub.SetPlanGovernedFor(nil)
		c, ac := s.openShop(t)
		c.echo(t, "before the close")
		deadline := time.Now().Add(2 * time.Second)
		if n := s.hub.CloseAccountUpgrades(fwdOwner); n != 1 {
			t.Fatalf("CloseAccountUpgrades(%s) with one socket open closed %d, want 1", fwdOwner, n)
		}
		closedBy(t, deadline, "CloseAccountUpgrades", c, ac)
		if n := s.hub.CloseAccountUpgrades(fwdOwner); n != 0 {
			t.Fatalf("a second CloseAccountUpgrades closed %d, want 0", n)
		}
		waitOpen(t, s.hub, s.channel(t, wsBox1), 0, "after the close")
	})

	t.Run("case04_plan_throttle", func(t *testing.T) {
		cookie := s.cookie(t, wsHost)
		before := len(s.app.seenFor(wsHost))
		s.throttle.Store(true)
		h := s.handshake(t, wsHost, "/cable", cookie)
		s.throttle.Store(false)
		wantStatus(t, h, http.StatusTooManyRequests, "a handshake while awake-throttled")
		if got := h.resp.Header.Get("Retry-After"); got != "60" {
			t.Fatalf("Retry-After %q, want 60", got)
		}
		if n := len(s.app.seenFor(wsHost)); n != before {
			t.Fatalf("the app saw %d requests, want none", n-before)
		}
		// Control: the throttle lifted, the same handshake is a 101.
		h = s.handshake(t, wsHost, "/cable", cookie)
		wantStatus(t, h, http.StatusSwitchingProtocols, "control: unthrottled")
		h.conn.Close()
	})

	t.Run("case05_rate_limit", func(t *testing.T) {
		if got := s.box.current()[wsLimitedHost].rate.Burst; got != 1 {
			t.Fatalf("the box's own row has burst %d, want 1", got)
		}
		if got := s.hub.current()[wsLimitedHost].rate.Burst; got != 2 {
			t.Fatalf("the hub's row has burst %d, want 2", got)
		}
		for i := 1; i <= 2; i++ {
			h := s.handshake(t, wsLimitedHost, "/cable", "")
			wantStatus(t, h, http.StatusSwitchingProtocols, fmt.Sprintf("handshake %d (the box's burst of 1 must never judge)", i))
			h.conn.Close()
		}
		h := s.handshake(t, wsLimitedHost, "/cable", "")
		wantStatus(t, h, http.StatusTooManyRequests, "handshake 3, past the hub's burst")
		if got := h.resp.Header.Get("Retry-After"); got != "1" || h.body != rateLimitBody {
			t.Fatalf("handshake 3: Retry-After %q body %q, want 1 and the edge's body", got, h.body)
		}
		if n := len(s.app.seenFor(wsLimitedHost)); n != 2 {
			t.Fatalf("the app saw %d handshakes, want 2", n)
		}
	})

	t.Run("case06_app_closes", func(t *testing.T) {
		// Two shapes: the app's close frame, and its connection dropped
		// with no frame (a retiring generation's process exiting). The
		// second is the transport's: the box's proxy sees EOF from the
		// app, its handler returns and ends the stream, and the hub's
		// proxy half-closes toward the client, which reads EOF.
		for _, drop := range []bool{false, true} {
			c, ac := s.openShop(t)
			c.echo(t, "before the app closes")
			deadline := time.Now().Add(2 * time.Second)
			if drop {
				ac.raw.Close()
			} else {
				ac.ws.Close()
			}
			closedBy(t, deadline, fmt.Sprintf("the app closed (dropped %v)", drop), c, ac)
			// The hub holds the slot until the client closes its side, as
			// a browser does once it reads the close.
			c.ws.Close()
			waitOpen(t, s.hub, s.channel(t, wsBox1), 0, "after the app closed and the client followed")
		}
	})

	t.Run("case10_plain_with_marker", func(t *testing.T) {
		cookie := s.cookie(t, wsHost)
		inserts := s.inserts.Load()
		resp, body := s.do(t, "GET", wsHost, "/marked", cookie, http.Header{tunnelclient.UpgradeHeader: {"websocket"}}, "")
		if resp.StatusCode != 200 || body != "plain:"+wsHost+"/marked" {
			t.Fatalf("a plain GET with the marker: %d %q, want the app's plain answer", resp.StatusCode, body)
		}
		seen := s.app.seenFor(wsHost)
		last := seen[len(seen)-1]
		if last.Path != "/marked" || last.Method != "GET" {
			t.Fatalf("the app's last request was %s %s", last.Method, last.Path)
		}
		for _, h := range []string{"Upgrade", tunnelclient.UpgradeHeader, tunnelclient.UpgradedHeader} {
			if v, ok := last.Header[h]; ok {
				t.Fatalf("the app saw %s: %q on a plain GET", h, v)
			}
		}
		if strings.Contains(strings.ToLower(last.Header.Get("Connection")), "upgrade") {
			t.Fatalf("the app saw Connection %q", last.Header.Get("Connection"))
		}
		if got := s.inserts.Load(); got != inserts {
			t.Fatalf("the hub took %d reservations for a plain GET, want 0", got-inserts)
		}
		waitOpen(t, s.hub, s.channel(t, wsBox1), 0, "after the plain GET")
	})

	t.Run("case11_old_box", func(t *testing.T) {
		// away/box-2 registers by hand without the capability and serves
		// the box Edge with no shim, as a release before #471 does.
		conn := s.dialTLS(t, s.addr, "127.0.0.1")
		req := tunnelReq(wsBox2, fwdBox2Tok)
		req.Host = s.hub.tunnels.Host()
		if err := req.Write(conn); err != nil {
			t.Fatal(err)
		}
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, req)
		if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("registration: %v, %v; want 101", resp, err)
		}
		var served net.Conn = conn
		if br.Buffered() > 0 {
			served = &readerConn{Conn: conn, r: io.MultiReader(br, conn)}
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			tunnelclient.ServeWith(served, s.box, tunnelclient.DefaultLimits)
		}()
		t.Cleanup(func() {
			s.hub.tunnels.CloseChannel(wsBox2)
			conn.Close()
			<-done
		})
		waitForTunnelState(t, s.hub.tunnels, wsBox2, "connected", 5*time.Second)
		if tc := s.channel(t, wsBox2); tc.caps != "" {
			t.Fatalf("%s has caps %q, want none", wsBox2, tc.caps)
		}
		h := s.handshake(t, wsOldHost, "/cable", "")
		wantStatus(t, h, http.StatusBadGateway, "an upgrade to the old box")
		wantCause(t, s.sink, http.StatusBadGateway, "tunnel_upgrade_unsupported")
		if n := len(s.app.seenFor(wsOldHost)); n != 0 {
			t.Fatalf("the app saw %d requests, want none", n)
		}
		// Control: a plain GET to the old box answers.
		if resp, body := s.do(t, "GET", wsOldHost, "/", "", nil, ""); resp.StatusCode != 200 || body != "plain:"+wsOldHost+"/" {
			t.Fatalf("a plain GET to the old box: %d %q", resp.StatusCode, body)
		}
		s.hub.tunnels.CloseChannel(wsBox2)
		waitForTunnelState(t, s.hub.tunnels, wsBox2, "", 5*time.Second)
	})

	t.Run("case16_no_false_closes", func(t *testing.T) {
		tc := s.channel(t, wsBox1)
		c, ac := s.openShop(t)
		for i := range 20 {
			switch i % 3 {
			case 0: // another host comes and goes
				if i%2 == 0 {
					if err := s.hubReg.Upsert(registry.Route{Host: wsOtherHost, Kind: "instance", Status: "ready", Addr: "127.0.0.1:9", Account: fwdOther, App: "other"}); err != nil {
						t.Fatal(err)
					}
				} else if err := s.hubReg.Delete(wsOtherHost); err != nil {
					t.Fatal(err)
				}
			case 1: // this box's token rotates
				setBoxToken(t, s.hubReg, "home", "box-1", sha256Hex(fmt.Sprintf("rotated-%d", i)))
			case 2: // the same forward row, re-minted unchanged
				if err := s.hubReg.PutForward(wsForward(wsHost, "home", wsWideRate)); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.hub.Reload(); err != nil {
				t.Fatalf("Reload %d: %v", i, err)
			}
			c.echo(t, fmt.Sprintf("after reload %d", i))
			notClosed(t, ac.closed, fmt.Sprintf("the app's socket after reload %d", i))
			notClosed(t, c.closed, fmt.Sprintf("the client's socket after reload %d", i))
			if n, _ := openCount(s.hub, tc); n != 1 {
				t.Fatalf("after reload %d the channel's count is %d, want 1", i, n)
			}
		}
		setBoxToken(t, s.hubReg, "home", "box-1", sha256Hex(fwdBox1Tok))
		if err := s.hub.Reload(); err != nil {
			t.Fatal(err)
		}
		c.echo(t, "after the token came back")
		c.ws.Close()
		waitOpen(t, s.hub, tc, 0, "after case 16")
	})

	t.Run("case08_reregister_detach_rotate", func(t *testing.T) {
		t.Run("reregistration", func(t *testing.T) {
			old := s.channel(t, wsBox1)
			c, ac := s.openShop(t)
			c.echo(t, "before a second loop registers")
			deadline := time.Now().Add(2 * time.Second)
			s.startLoop("second", wsBox1, fwdBox1Tok) // a second loop as home/box-1
			closedBy(t, deadline, "re-registration", c, ac)
			s.stopLoop("second")
			waitOpen(t, s.hub, old, 0, "the replaced connection")
			s.waitServing(t, 15*time.Second)
		})
		t.Run("detach", func(t *testing.T) {
			c, ac := s.openShop(t)
			setBoxStatus(t, s.hubReg, "home", "box-1", "detached")
			if err := s.hub.Reload(); err != nil {
				t.Fatal(err)
			}
			closedBy(t, time.Now().Add(2*time.Second), "detach", c, ac)
			setBoxStatus(t, s.hubReg, "home", "box-1", "active")
			if err := s.hub.Reload(); err != nil {
				t.Fatal(err)
			}
			s.waitServing(t, 15*time.Second)
		})
		t.Run("rotation", func(t *testing.T) {
			tc := s.channel(t, wsBox1)
			c, ac := s.openShop(t)
			setBoxToken(t, s.hubReg, "home", "box-1", sha256Hex("a new token"))
			if err := s.hub.Reload(); err != nil {
				t.Fatal(err)
			}
			c.echo(t, "after the rotation")
			notClosed(t, ac.closed, "the app's socket after the rotation")
			if s.hub.tunnels.channel(wsBox1) != tc {
				t.Fatal("the rotation replaced the live channel")
			}
			setBoxToken(t, s.hubReg, "home", "box-1", sha256Hex(fwdBox1Tok))
			if err := s.hub.Reload(); err != nil {
				t.Fatal(err)
			}
			c.echo(t, "after the token came back")
			c.ws.Close()
			waitOpen(t, s.hub, tc, 0, "after the rotation case")
		})
	})

	t.Run("case07_tunnel_loss", func(t *testing.T) {
		old := s.channel(t, wsBox1)
		c, ac := s.openShop(t)
		c.echo(t, "before the tunnel goes")
		deadline := time.Now().Add(10 * time.Second)
		wait := s.cancelLoop(wsBox1)
		closedBy(t, deadline, "tunnel loss", c, ac)
		wait()
		waitOpen(t, s.hub, old, 0, "the lost connection")
		s.startLoop(wsBox1, wsBox1, fwdBox1Tok)
		s.waitChannel(t, wsBox1, old, e2eReconnectBound)
		c2, _ := s.openShop(t)
		c2.echo(t, "after the loop restarted")
		c2.ws.Close()
	})

	t.Run("case12_no_leaks", func(t *testing.T) { s.noLeaks(t) })

	t.Run("case15_revocation", func(t *testing.T) { s.revocations(t) })

	t.Run("case14_request_budget", func(t *testing.T) {
		if baseHub != 0 || baseBox != 0 {
			t.Logf("note: plain requests cost hub %d and box %d store calls", baseHub, baseBox)
		}
		if dh, db := s.hubStore.n.Load()-markHub, s.boxStore.n.Load()-markBox; dh != 0 || db != 0 {
			t.Fatalf("the upgrade sub-tests made %d hub and %d box store calls, want 0", dh, db)
		}
	})
}

// readerConn replays what a bufio.Reader over-read before the conn.
type readerConn struct {
	net.Conn
	r io.Reader
}

func (c *readerConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// setBoxToken rotates a fleet box's token hash and reads it back.
func setBoxToken(t *testing.T, reg *registry.Registry, fleet, label, hash string) {
	t.Helper()
	if err := reg.SetFleetBoxToken(fleet, label, hash); err != nil {
		t.Fatal(err)
	}
	if got := fleetBox(t, reg, fleet, label).TokenHash; got != hash {
		t.Fatalf("read back: %s/%s token hash %q, want %q", fleet, label, got, hash)
	}
}

// setBoxStatus sets a fleet box's status and reads it back.
func setBoxStatus(t *testing.T, reg *registry.Registry, fleet, label, status string) {
	t.Helper()
	if err := reg.SetFleetBoxStatus(fleet, label, status); err != nil {
		t.Fatal(err)
	}
	if got := fleetBox(t, reg, fleet, label).Status; got != status {
		t.Fatalf("read back: %s/%s status %q, want %q", fleet, label, got, status)
	}
}

func fleetBox(t *testing.T, reg *registry.Registry, fleet, label string) registry.FleetBox {
	t.Helper()
	boxes, err := reg.ListFleetBoxes(fleet)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range boxes {
		if b.Label == label {
			return b
		}
	}
	t.Fatalf("fleet %s has no box %s", fleet, label)
	return registry.FleetBox{}
}

// waitServing waits for the shop's socket to open again through the hub
// (a box re-dialing after a revocation, whose backoff may have grown).
func (s *wsScene) waitServing(t *testing.T, within time.Duration) {
	t.Helper()
	cookie := gate.Mint(wsHost, s.hash, time.Now().Add(time.Hour))
	deadline := time.Now().Add(within)
	for {
		if s.hub.tunnels.channel(wsBox1) != nil {
			h := s.sendHandshake(t, s.addr, wsHost, "/cable", cookie, "websocket")
			resp, err := http.ReadResponse(h.br, nil)
			h.conn.Close()
			if err == nil && resp.StatusCode == http.StatusSwitchingProtocols {
				waitOpen(t, s.hub, s.channel(t, wsBox1), 0, "after the serving probe")
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the shop's socket did not open again within %s", within)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// noLeaks is spec §8.2 case 12: 200 failed attempts on one channel at the
// production cap, mixing every terminal path; the channel's count is 0
// after each; two paths asserted by their first releaser; then a
// successful upgrade on the same channel.
func (s *wsScene) noLeaks(t *testing.T) {
	if s.hub.tunnels.upgradeCap != tunnelUpgradeCap || tunnelUpgradeCap != 128 {
		t.Fatalf("the hub's cap is %d (const %d), want the production 128", s.hub.tunnels.upgradeCap, tunnelUpgradeCap)
	}
	cookie := s.cookie(t, wsHost)
	tc := s.channel(t, wsBox1)
	cycle := []string{"no cookie", "404", "malformed 101", "wrong Upgrade", "long token", "client gone"}
	special := map[int]string{40: "channel killed", 140: "channel killed", 70: "ModifyResponse fails", 100: "Hijack not supported", 130: "no Hijack"}
	tally := map[string]int{}
	for i := range 200 {
		kind, ok := special[i]
		if !ok {
			kind = cycle[i%len(cycle)]
		}
		tally[kind]++
		what := fmt.Sprintf("attempt %d (%s)", i, kind)
		switch kind {
		case "no cookie":
			wantStatus(t, s.handshake(t, wsHost, "/cable", ""), http.StatusUnauthorized, what)
		case "404":
			wantStatus(t, s.handshake(t, wsHost, "/missing", cookie), http.StatusNotFound, what)
		case "malformed 101":
			wantStatus(t, s.handshake(t, wsRawHost, "/malformed", ""), http.StatusBadGateway, what)
		case "wrong Upgrade":
			wantStatus(t, s.handshake(t, wsRawHost, "/wrongup", ""), http.StatusBadGateway, what)
		case "long token":
			h := s.sendHandshake(t, s.addr, wsHost, "/cable", cookie, strings.Repeat("w", tunnelclient.MaxUpgradeTokenLen+1))
			h.read(t)
			wantStatus(t, h, http.StatusBadGateway, what)
		case "client gone":
			h := s.sendHandshake(t, s.addr, wsRawHost, "/hang", "", "websocket")
			s.waitArrived(t, what)
			h.conn.Close()
		case "channel killed":
			h := s.sendHandshake(t, s.addr, wsRawHost, "/hang", "", "websocket")
			s.waitArrived(t, what)
			s.hub.tunnels.CloseChannel(wsBox1)
			h.read(t)
			wantStatus(t, h, http.StatusBadGateway, what)
			waitOpen(t, s.hub, tc, 0, what+": the killed connection")
			tc = s.waitChannel(t, wsBox1, tc, e2eReconnectBound)
		case "ModifyResponse fails":
			s.modifyResponseFails(t, cookie, what)
		case "Hijack not supported":
			s.hijackNotSupported(t, cookie, what)
		case "no Hijack":
			s.noHijack(t, cookie, what)
		}
		waitOpen(t, s.hub, tc, 0, what)
	}
	t.Logf("case 12 attempts by path: %v", tally)
	c, _ := s.openShop(t)
	c.echo(t, "after 200 failures")
	c.ws.Close()
	waitOpen(t, s.hub, tc, 0, "after the successful upgrade")
}

func (s *wsScene) waitArrived(t *testing.T, what string) {
	t.Helper()
	select {
	case <-s.raw.arrived:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: the handshake did not reach the box within 5 s", what)
	}
}

// modifyResponseFails: the scene's own fleetProxy for wsHost, with only its
// ModifyResponse replaced by one that refuses the 101, and its error
// handler wrapped to look before it answers. The proxy closes the 101's
// body before calling the handler (reverseproxy.go:395-397), so from
// inside it the reservation is already released, by the body.
func (s *wsScene) modifyResponseFails(t *testing.T, cookie, what string) {
	t.Helper()
	// Reload installs the fleetProxy inside assetScrubbedProxy.
	sp, ok := s.hub.current()[wsHost].proxy.(assetScrubbedProxy)
	if !ok {
		t.Fatalf("%s's proxy is %T", wsHost, s.hub.current()[wsHost].proxy)
	}
	rp := sp.proxy
	s.drainInserted()
	prodEH := rp.ErrorHandler
	var inside atomic.Int32
	inside.Store(-1)
	rp.ModifyResponse = func(*http.Response) error { return errModifyFailed }
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if errors.Is(err, errModifyFailed) {
			select {
			case res := <-s.inserted:
				inside.Store(int32(res.firstReleaser()))
			default:
			}
		}
		prodEH(w, r, err)
	}
	s.channel(t, wsBox1) // orders the writes above before the serving goroutine's reads (TunnelHub.mu)
	h := s.handshake(t, wsHost, "/cable", cookie)
	wantStatus(t, h, http.StatusBadGateway, what)
	if got := releaser(inside.Load()); got != relBody {
		t.Fatalf("%s: from inside the error handler the first releaser is %d, want relBody (%d)", what, got, relBody)
	}
	// A fresh map, with a fresh proxy.
	if err := s.hub.Reload(); err != nil {
		t.Fatal(err)
	}
}

// openWrapped sends the shop's handshake to the wrapping server in mode
// and waits for the hub to return inside it, the barrier still held.
func (s *wsScene) openWrapped(t *testing.T, cookie string, mode int32, what string) (hs, chan struct{}, *upgradeReservation, *appConn) {
	t.Helper()
	s.drainInserted()
	id := newHandshakeID()
	barrier := make(chan struct{})
	s.wrapBarrier.Store(&barrier)
	s.wrapMode.Store(mode)
	h := s.sendHandshake(t, s.wrapAddr, wsHost, "/cable?"+wsIDParam+"="+id, cookie, "websocket")
	res := s.nextInserted(t)
	select {
	case <-s.wrapReturned:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: the hub did not return within 5 s", what)
	}
	return h, barrier, res, s.app.opened(t, id, wsHost)
}

// hijackNotSupported: the hub behind a writer whose Hijack answers
// http.ErrNotSupported, which countingWriter and slotWriter pass through
// unchanged; the proxy returns before installing its body closer
// (reverseproxy.go:854-857), so only the backstop releases.
func (s *wsScene) hijackNotSupported(t *testing.T, cookie, what string) {
	t.Helper()
	tc := s.channel(t, wsBox1)
	h, barrier, res, ac := s.openWrapped(t, cookie, wrapNotSupported, what)
	if n, _ := openCount(s.hub, tc); n != 1 {
		t.Fatalf("%s: with the request live the count is %d, want 1", what, n)
	}
	if got := res.firstReleaser(); got != relNone {
		t.Fatalf("%s: with the request live the reservation was released by %d", what, got)
	}
	deadline := time.Now().Add(2 * time.Second)
	close(barrier)
	h.read(t)
	wantStatus(t, h, http.StatusBadGateway, what)
	waitOpen(t, s.hub, tc, 0, what)
	if got := res.firstReleaser(); got != relBackstop {
		t.Fatalf("%s: the first releaser is %d, want relBackstop (%d)", what, got, relBackstop)
	}
	closedBy(t, deadline, what, nil, ac)
}

// noHijack: a writer with no Hijack at all. slotWriter's Hijack then
// answers its own error, not http.ErrNotSupported, so the proxy installs
// its body closer and closes the 101's body as it returns: the body
// releases, while the request is still live.
func (s *wsScene) noHijack(t *testing.T, cookie, what string) {
	t.Helper()
	tc := s.channel(t, wsBox1)
	h, barrier, res, ac := s.openWrapped(t, cookie, wrapNoHijack, what)
	deadline := time.Now().Add(2 * time.Second)
	for res.firstReleaser() == relNone {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not released within 2 s of the hub returning", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := res.firstReleaser(); got != relBody {
		t.Fatalf("%s: the first releaser is %d, want relBody (%d)", what, got, relBody)
	}
	deadline = time.Now().Add(2 * time.Second)
	close(barrier)
	h.read(t)
	wantStatus(t, h, http.StatusBadGateway, what)
	waitOpen(t, s.hub, tc, 0, what)
	closedBy(t, deadline, what, nil, ac)
}

// revocations is spec §8.2 case 15: on an account plans do not govern, a
// change to what admitted an open socket closes it at both ends, after a
// direct Reload within 2 s and with Watch on its real 2 s tick within 5 s
// of the write; a new handshake is refused; the change undone, it opens
// again.
func (s *wsScene) revocations(t *testing.T) {
	s.hub.SetPlanGovernedFor(nil)
	for _, rv := range []struct {
		name, host string
		revoke     func(t *testing.T)
		restore    func(t *testing.T)
	}{
		{"owner change", wsHost,
			func(t *testing.T) { setFleetOwner(t, s.hub, "home", fwdOther) },
			func(t *testing.T) { setFleetOwner(t, s.hub, "home", fwdOwner) }},
		{"moved to away", wsHost,
			func(t *testing.T) { s.putForward(t, wsForward(wsHost, "away", wsWideRate)) },
			func(t *testing.T) { s.putForward(t, wsForward(wsHost, "home", wsWideRate)) }},
		{"deleted", wsHost,
			func(t *testing.T) {
				if ok, err := s.hubReg.DeleteForward(wsHost); err != nil || !ok {
					t.Fatalf("DeleteForward: %v, %v", ok, err)
				}
				if rt, err := s.hubReg.Get(wsHost); err != nil || rt != nil {
					t.Fatalf("read back: %+v, %v; want no row", rt, err)
				}
			},
			func(t *testing.T) { s.putForward(t, wsForward(wsHost, "home", wsWideRate)) }},
		{"-tunnel row re-pointed", wsTunnelHost,
			func(t *testing.T) { s.pointTunnel(t, "t2") },
			func(t *testing.T) { s.pointTunnel(t, "t1") }},
	} {
		for _, watch := range []bool{false, true} {
			name := rv.name + map[bool]string{false: ", direct Reload", true: ", Watch"}[watch]
			t.Run(name, func(t *testing.T) {
				cookie := s.cookie(t, rv.host)
				c, ac := s.openCable(t, rv.host, cookie)
				c.next(t) // welcome
				c.subscribe(t)
				c.echo(t, "before the revocation")
				var stopWatch func()
				if watch {
					stop, done := make(chan struct{}), make(chan struct{})
					go func() { defer close(done); s.hub.Watch(stop) }()
					stopWatch = func() { close(stop); <-done }
					defer func() {
						if stopWatch != nil {
							stopWatch()
						}
					}()
				}
				// One deadline for both ends, from the trigger: the registry
				// write under Watch, Reload's return when called directly.
				deadline := time.Now().Add(5 * time.Second)
				rv.revoke(t)
				if !watch {
					if err := s.hub.Reload(); err != nil {
						t.Fatal(err)
					}
					deadline = time.Now().Add(2 * time.Second)
				}
				closedBy(t, deadline, name, c, ac)
				before := len(s.app.seenFor(rv.host))
				h := s.handshake(t, rv.host, "/cable", cookie)
				if h.resp.StatusCode == http.StatusSwitchingProtocols {
					t.Fatal("a new handshake after the revocation got a 101")
				}
				if n := len(s.app.seenFor(rv.host)); n != before {
					t.Fatalf("the app saw %d requests after the revocation, want none", n-before)
				}
				t.Logf("the refused handshake: %d", h.resp.StatusCode)
				if stopWatch != nil {
					stopWatch()
					stopWatch = nil
				}
				rv.restore(t)
				if err := s.hub.Reload(); err != nil {
					t.Fatal(err)
				}
				// Control: undone, the same handshake opens a socket.
				c2, _ := s.openCable(t, rv.host, cookie)
				c2.next(t)
				c2.subscribe(t)
				c2.echo(t, "after the restore")
				c2.ws.Close()
			})
		}
	}
}

func (s *wsScene) putForward(t *testing.T, rt registry.Route) {
	t.Helper()
	if err := s.hubReg.PutForward(rt); err != nil {
		t.Fatal(err)
	}
	got, err := s.hubReg.Get(rt.Host)
	if err != nil || got == nil || got.Region != rt.Region {
		t.Fatalf("read back %s: %+v, %v; want region %q", rt.Host, got, err, rt.Region)
	}
}

func (s *wsScene) pointTunnel(t *testing.T, channel string) {
	t.Helper()
	if err := s.hubReg.Upsert(wsTunnelRow(wsTunnelHost, channel)); err != nil {
		t.Fatal(err)
	}
	got, err := s.hubReg.Get(wsTunnelHost)
	if err != nil || got == nil || got.Tunnel != channel {
		t.Fatalf("read back %s: %+v, %v; want tunnel %q", wsTunnelHost, got, err, channel)
	}
}

// TestTrustedChildIsNeeded is the trusted child's negative control: the
// same scene in a child that trusts an unrelated CA never connects, and
// the box's log shows why. Verification is on; the fixture CA is what the
// witnesses' loops trust, not a bypass.
func TestTrustedChildIsNeeded(t *testing.T) {
	child, fx := runChild(t, true)
	if !child {
		return
	}
	s := newWSScene(t, fx, wsOpts{})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if s.hub.tunnels.State(wsBox1) == "connected" {
			t.Fatalf("%s connected while its loop trusts an unrelated CA", wsBox1)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !s.logs.contains("x509: certificate signed by unknown authority") {
		t.Fatal("the box's log does not show the certificate refused")
	}
}
