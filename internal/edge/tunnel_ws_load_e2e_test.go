//go:build linux

package edge

// Tunnel WebSockets (#471) Task 7, over Task 6's production-wired scene
// (tunnel_ws_e2e_test.go): the maximum load (spec §8.2 case 13), a hub
// restart modelled as process death (case 9), and two Reloads interleaved
// with an open socket (case 18 with real endpoints).
//
// Each test runs the real tunnelclient.Loop over TLS, so each starts in a
// trusted child (trusted_child_test.go). The interleavings are driven by
// Task 4's hooks (reloadScript, reload_serial_test.go) and decided by a
// TryLock and an ordered event log; the only waits are failure bounds.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// ---- case 13: maximum load --------------------------------------------------

// loadApp serves the load test's paths in front of the cable app:
//
//   - /stall: a WebSocket (the cable app's handshake rules) that never
//     reads, until the test closes release; then it closes;
//   - /hold: a plain GET held until want of them have arrived;
//   - /sum: the hex SHA-256 of a plain POST's body.
type loadApp struct {
	next        http.Handler
	stall       *websocket.Server
	release     chan struct{}
	releaseOnce sync.Once

	stalls atomic.Int32 // /stall requests that reached the app
	mu     sync.Mutex
	byID   map[string]chan *stalledConn

	want    int32
	held    atomic.Int32
	allHeld chan struct{}
}

// stalledConn is the app's end of one /stall socket.
type stalledConn struct {
	closed   chan struct{}
	closedAt time.Time // set before closed closes
}

func newLoadApp(want int) *loadApp {
	return &loadApp{release: make(chan struct{}), byID: map[string]chan *stalledConn{},
		want: int32(want), allHeld: make(chan struct{})}
}

// closeStalls lets every stalled socket close.
func (a *loadApp) closeStalls() { a.releaseOnce.Do(func() { close(a.release) }) }

// wrap is the scene's opts.app.
func (a *loadApp) wrap(next http.Handler) http.Handler {
	a.next = next
	a.stall = &websocket.Server{
		Handshake: next.(*cableApp).srv.Handshake,
		Handler: func(ws *websocket.Conn) {
			c := &stalledConn{closed: make(chan struct{})}
			defer func() {
				ws.Close()
				c.closedAt = time.Now()
				close(c.closed)
			}()
			select {
			case a.slot(ws.Request().URL.Query().Get(wsIDParam)) <- c:
			default:
			}
			<-a.release // never reads
		},
	}
	return a
}

func (a *loadApp) slot(id string) chan *stalledConn {
	a.mu.Lock()
	defer a.mu.Unlock()
	ch := a.byID[id]
	if ch == nil {
		ch = make(chan *stalledConn, 1)
		a.byID[id] = ch
	}
	return ch
}

// opened is the app's end of the /stall socket handshake id opened.
func (a *loadApp) opened(t *testing.T, id string) *stalledConn {
	t.Helper()
	select {
	case c := <-a.slot(id):
		return c
	case <-time.After(5 * time.Second):
		t.Fatalf("the app opened no stalled socket for handshake %s within 5 s", id)
		return nil
	}
}

func (a *loadApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/stall":
		a.stalls.Add(1)
		a.stall.ServeHTTP(w, r)
	case "/hold":
		if a.held.Add(1) == a.want {
			close(a.allHeld)
		}
		select {
		case <-a.allHeld:
			io.WriteString(w, "held")
		case <-time.After(30 * time.Second): // a failure bound; the test fails first
			http.Error(w, "not every GET arrived", http.StatusGatewayTimeout)
		}
	case "/sum":
		h := sha256.New()
		if _, err := io.Copy(h, r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		io.WriteString(w, hex.EncodeToString(h.Sum(nil)))
	default:
		a.next.ServeHTTP(w, r)
	}
}

// wsChunk is one 32 KiB write: a masked binary WebSocket frame (header 8
// bytes, zero mask) carrying 32760 bytes, so what the stalled sockets
// carry is well-formed even though no one reads it.
var wsChunk = func() []byte {
	const size = 32 << 10
	b := make([]byte, size)
	b[0] = 0x82 // FIN, binary
	b[1] = 0x80 | 126
	binary.BigEndian.PutUint16(b[2:4], size-8)
	// b[4:8] is the zero mask key; the payload is zeros.
	return b
}()

// stallWrite writes wsChunk to c until a write blocks for 500 ms, or
// until ceiling bytes were accepted (a socket flow control never pushed
// back), and returns the bytes the connection accepted and the error that
// stopped it.
func stallWrite(c net.Conn, ceiling int64) (int64, error) {
	var n int64
	for n < ceiling {
		c.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
		m, err := c.Write(wsChunk)
		n += int64(m)
		if err != nil {
			return n, err
		}
	}
	return n, errors.New("never pushed back")
}

// The stalled clients' TLS records. Each client dials with dynamic
// record sizing off, so every record of a 32 KiB chunk carries
// tlsMaxPlain bytes, and the TLS 1.3 AEAD record adds tlsOverhead: a
// 5-byte header, the 1-byte inner content type and a 16-byte tag (every
// TLS 1.3 suite's tag is 16 bytes).
const (
	tlsMaxPlain = 16 << 10
	tlsOverhead = 5 + 1 + 16
	tlsRecord   = tlsMaxPlain + tlsOverhead
)

// dialStalled dials the hub for host as a stalled client: TLS 1.3 with
// fixed full-size records, so its queued ciphertext converts to a bound
// on the plaintext in it.
func dialStalled(t *testing.T, addr, host string) *tls.Conn {
	t.Helper()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr,
		&tls.Config{ServerName: host, MinVersion: tls.VersionTLS13, DynamicRecordSizingDisabled: true})
	if err != nil {
		t.Fatalf("TLS to the hub as %s: %v", host, err)
	}
	t.Cleanup(func() { c.NetConn().Close() }) // a TLS close would wait behind the stalled bytes
	if v := c.ConnectionState().Version; v != tls.VersionTLS13 {
		t.Fatalf("negotiated TLS version %#x, want 1.3", v)
	}
	return c
}

// plainIn is a lower bound on the plaintext in a span of n contiguous
// bytes of a stream of tlsRecord-sized records: the span touches at most
// ceil(n/tlsRecord)+1 records (a partial one at each end), and only
// tlsOverhead bytes of each are not plaintext. Rounding goes down.
func plainIn(n int64) int64 {
	touched := (n+tlsRecord-1)/tlsRecord + 1
	return max(0, n-touched*tlsOverhead)
}

// kernelQueues samples, for one stalled client, the hub's unread
// receive queue (SIOCINQ, on the connection the hub accepted for it,
// found by address among s.ln's) and then the client's unsent send queue
// (SIOCOUTQNSD). Unsent bytes cannot also be in the hub's queue, as
// SIOCOUTQ's sent-but-unacknowledged bytes can. Sampling the receiver
// first means a byte that moves between the samples is missed by both,
// never counted twice.
func kernelQueues(t *testing.T, s *wsScene, c *tls.Conn) (unsent, unread int64) {
	t.Helper()
	ioctl := func(nc net.Conn, req uint) int64 {
		tcp, ok := nc.(*net.TCPConn)
		if !ok {
			t.Fatalf("%T is not a TCP connection", nc)
		}
		raw, err := tcp.SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		var v int
		var ierr error
		if err := raw.Control(func(fd uintptr) { v, ierr = unix.IoctlGetInt(int(fd), req) }); err != nil || ierr != nil {
			t.Fatalf("ioctl %#x: %v %v", req, err, ierr)
		}
		return int64(v)
	}
	client := c.NetConn()
	unread = -1
	s.ln.mu.Lock()
	for _, ac := range s.ln.conns {
		if ac.RemoteAddr().String() == client.LocalAddr().String() {
			unread = ioctl(ac, unix.SIOCINQ)
		}
	}
	s.ln.mu.Unlock()
	if unread < 0 {
		t.Fatalf("the hub accepted no connection from %s", client.LocalAddr())
	}
	return ioctl(client, unix.SIOCOUTQNSD), unread
}

// processHeld is an upper bound on what the hub and box processes hold
// of one stalled client's accepted plaintext: accepted minus a lower
// bound on the plaintext in the kernel's two queues. The write that hit
// its deadline may have left one partial record in the queues whose
// plaintext Write never counted as accepted, so one record's plaintext
// is taken off the kernel's share too. Every rounding makes the result
// larger.
func processHeld(accepted, unsent, unread int64) int64 {
	kernel := max(0, plainIn(unsent)+plainIn(unread)-tlsMaxPlain)
	return accepted - kernel
}

// tcpMax is the kernel's ceiling for one TCP buffer (the third field of
// /proc/sys/net/ipv4/tcp_wmem or tcp_rmem): what autotuning may grow a
// socket's send or receive buffer to.
func tcpMax(t *testing.T, name string) int64 {
	t.Helper()
	b, err := os.ReadFile("/proc/sys/net/ipv4/" + name)
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(b))
	if len(f) != 3 {
		t.Fatalf("%s: %q", name, b)
	}
	v, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestTunnelWebSocketMaximumLoad is spec §8.2 case 13: with the cap's
// worth of upgraded sockets open on one tunnel and every app side not
// reading, (a) the plain requests still get stream slots, (b) a plain
// upload still gets connection credit, and (c) each stalled client is
// pushed back by flow control, the hub and box processes holding at most
// StreamWindow + 4 MiB of its bytes (the kernel's TCP queues are outside
// the bound). Production values unless -short, scaled under it.
func TestTunnelWebSocketMaximumLoad(t *testing.T) {
	child, fx := runTrustedChild(t)
	if !child {
		return
	}
	lim, capN, gets, postLen := tunnelclient.DefaultLimits, tunnelUpgradeCap, 100, 16<<20
	opts := wsOpts{}
	if testing.Short() {
		lim, capN, gets, postLen = tunnelclient.Limits{MaxStreams: 16, StreamWindow: 64 << 10, ConnWindow: 768 << 10}, 8, 7, 512<<10
		opts.limits, opts.upgradeCap = &lim, capN
	} else if capN != 128 || lim != (tunnelclient.Limits{MaxStreams: 250, StreamWindow: 1 << 20, ConnWindow: 160 << 20}) {
		t.Fatalf("the production values moved: cap %d, limits %+v", capN, lim)
	}
	// The shape the guarantee needs, at whichever scale: the cap below the
	// stream count with room for the GETs, and connection credit beyond the
	// stalled sockets' windows for the POST.
	if capN+gets >= int(lim.MaxStreams) || int64(lim.ConnWindow) <= int64(capN)*int64(lim.StreamWindow) {
		t.Fatalf("the scale is wrong: cap %d + %d GETs vs %d streams; conn window %d vs %d x %d",
			capN, gets, lim.MaxStreams, lim.ConnWindow, capN, lim.StreamWindow)
	}
	la := newLoadApp(gets)
	opts.app = la.wrap
	s := newWSScene(t, fx, opts)
	t.Cleanup(la.closeStalls) // on a failure; first of the cleanups
	waitForTunnelState(t, s.hub.tunnels, wsBox1, "connected", 5*time.Second)
	tc := s.channel(t, wsBox1)
	if s.hub.tunnels.upgradeCap != capN {
		t.Fatalf("the hub's cap is %d, want %d", s.hub.tunnels.upgradeCap, capN)
	}
	t.Logf("scale: cap %d, limits %+v, %d GETs, a %d-byte POST", capN, lim, gets, postLen)

	// The cap's worth of sockets, each matched to its app end by its id.
	type stalled struct {
		h  hs
		ac *stalledConn
	}
	socks := make([]stalled, capN)
	for i := range socks {
		id := newHandshakeID()
		h := writeHandshake(t, dialStalled(t, s.addr, wsLoadHost), wsLoadHost, "/stall?"+wsIDParam+"="+id, "", "websocket")
		h.read(t)
		wantStatus(t, h, http.StatusSwitchingProtocols, fmt.Sprintf("upgrade %d", i+1))
		if got, want := h.resp.Header.Get("Sec-WebSocket-Accept"), acceptFor(h.key); got != want {
			t.Fatalf("upgrade %d: Sec-WebSocket-Accept %q, want the app's %q", i+1, got, want)
		}
		if h.br.Buffered() != 0 {
			t.Fatalf("upgrade %d: the app sent %d bytes after its 101", i+1, h.br.Buffered())
		}
		socks[i] = stalled{h: h, ac: la.opened(t, id)}
	}
	if n, _ := openCount(s.hub, tc); n != capN {
		t.Fatalf("with %d sockets open the channel's count is %d", capN, n)
	}

	// (c) Every client writes until flow control pushes it back, and
	// what the hub and box processes hold of its bytes is at most
	// StreamWindow + 4 MiB (spec §4.8 (c)). The kernel's own TCP queues
	// are outside the bound (§4.8, known limit): they are measured once
	// the writes stall and taken off, conservatively (processHeld).
	wmax, rmax := tcpMax(t, "tcp_wmem"), tcpMax(t, "tcp_rmem")
	bound := int64(lim.StreamWindow) + 4<<20
	type pushed struct {
		n, unsent, unread, held int64
		err                     error
	}
	res := make([]pushed, capN)
	writing := time.Now()
	var wg sync.WaitGroup
	for i := range socks {
		wg.Go(func() {
			n, err := stallWrite(socks[i].h.conn, bound+wmax+rmax+(4<<20))
			res[i] = pushed{n: n, err: err}
		})
	}
	wg.Wait()
	took := time.Since(writing)
	var lo, hi, maxUnsent, maxUnread, total int64 = 1 << 62, 0, 0, 0, 0
	for i := range res {
		r := &res[i]
		var ne net.Error
		if !errors.As(r.err, &ne) || !ne.Timeout() {
			t.Fatalf("socket %d: its writes stopped with %v after %d bytes, want a write deadline", i+1, r.err, r.n)
		}
		r.unsent, r.unread = kernelQueues(t, s, socks[i].h.conn.(*tls.Conn))
		r.held = processHeld(r.n, r.unsent, r.unread)
		if r.held > bound {
			t.Fatalf("socket %d: %d bytes accepted, at least %d of them in the kernel's queues (%d unsent, %d unread), so the processes hold %d; want at most StreamWindow + 4 MiB = %d",
				i+1, r.n, r.n-r.held, r.unsent, r.unread, r.held, bound)
		}
		lo, hi, total = min(lo, r.held), max(hi, r.held), total+r.n
		maxUnsent, maxUnread = max(maxUnsent, r.unsent), max(maxUnread, r.unread)
	}
	t.Logf("each of %d sockets pushed back in %s, the processes holding %d to %d bytes of it (bound %d, slack at least %d); the kernel's queues at most %d unsent (tcp_wmem %d) and %d unread (tcp_rmem %d); %d bytes accepted in all",
		capN, took.Round(time.Millisecond), lo, hi, bound, bound-hi, maxUnsent, wmax, maxUnread, rmax, total)
	for i, sk := range socks {
		notClosed(t, sk.ac.closed, fmt.Sprintf("the app's end of socket %d", i+1))
	}

	// The next handshake is refused at the cap, and reaches no app.
	stalls := la.stalls.Load()
	h := s.handshake(t, wsLoadHost, "/stall?"+wsIDParam+"="+newHandshakeID(), "")
	wantStatus(t, h, http.StatusServiceUnavailable, fmt.Sprintf("upgrade %d", capN+1))
	if got := h.resp.Header.Get("Retry-After"); got != "5" || h.body != tunnelBusyBody+"\n" {
		t.Fatalf("upgrade %d: Retry-After %q body %q, want 5 and TWS-C03", capN+1, got, h.body)
	}
	wantCause(t, s.sink, http.StatusServiceUnavailable, apperr.CauseTunnelBusy)
	if got := la.stalls.Load(); got != stalls {
		t.Fatalf("the refused upgrade reached the app")
	}

	// (a) While all stay stalled: the GETs, held by the app until every
	// one has arrived, all arrive and then complete.
	type answer struct {
		status int
		body   string
		err    error
	}
	answers := make(chan answer, gets)
	for i := range gets {
		go func() {
			resp, err := s.client.Get(fmt.Sprintf("https://%s/hold?i=%d", wsLoadHost, i))
			if err != nil {
				answers <- answer{err: err}
				return
			}
			b, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			answers <- answer{resp.StatusCode, string(b), err}
		}()
	}
	select {
	case <-la.allHeld:
	case <-time.After(10 * time.Second):
		t.Fatalf("%d of %d concurrent GETs reached the app within 10 s with %d sockets stalled", la.held.Load(), gets, capN)
	}
	for range gets {
		select {
		case a := <-answers:
			if a.err != nil || a.status != http.StatusOK || a.body != "held" {
				t.Fatalf("a held GET: %d %q %v, want 200 held", a.status, a.body, a.err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a held GET did not complete within 10 s of all arriving")
		}
	}

	// (b) A plain upload completes, intact, within 10 s.
	body := make([]byte, postLen)
	rand.Read(body)
	want := sha256.Sum256(body)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+wsLoadHost+"/sum", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("the %d-byte POST with %d sockets stalled: %v after %s", postLen, capN, err, time.Since(start).Round(time.Millisecond))
	}
	got, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || string(got) != hex.EncodeToString(want[:]) {
		t.Fatalf("the POST: %d %q %v, want 200 and %x", resp.StatusCode, got, err, want)
	}
	t.Logf("the %d-byte POST completed in %s", postLen, time.Since(start).Round(time.Millisecond))
	for i, sk := range socks {
		notClosed(t, sk.ac.closed, fmt.Sprintf("the app's end of socket %d after the plain traffic", i+1))
	}
	if n, _ := openCount(s.hub, tc); n != capN {
		t.Fatalf("after the plain traffic the channel's count is %d, want %d", n, capN)
	}

	// Close every socket at both ends: the count returns to 0.
	// The clients drop their connections (a TLS close would first wait to
	// send its alert behind the stalled bytes), and the apps close theirs.
	deadline := time.Now().Add(10 * time.Second)
	for _, sk := range socks {
		sk.h.conn.(*tls.Conn).NetConn().Close()
	}
	la.closeStalls()
	for {
		n, ok := openCount(s.hub, tc)
		if n == 0 && !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("10 s after every socket closed the channel's count is %d", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if held := heldFor(s.hub, wsLoadHost); held != 0 {
		t.Fatalf("the registry still holds %d reservations for %s", held, wsLoadHost)
	}

	// A new upgrade on the same channel.
	c, _ := s.openCable(t, wsLoadHost, "")
	if f := c.next(t); f != `{"type":"welcome"}` {
		t.Fatalf("first frame %q, want the welcome", f)
	}
	c.subscribe(t)
	c.echo(t, "after the load")
	if s.channel(t, wsBox1) != tc {
		t.Fatal("the channel was replaced during the load")
	}
	c.ws.Close()
	waitOpen(t, s.hub, tc, 0, "after the new upgrade closed")
}

// ---- case 9: hub restart ------------------------------------------------------

// TestTunnelWebSocketHubRestart is spec §8.2 case 9 (R1-3). Closing the
// test server is not a restart: neither Server.Close nor Shutdown touches a
// hijacked connection, and the tunnel and the public socket are both
// hijacked. The hub dies as a process does: its listener and every
// connection it accepted close, hijacked ones included.
func TestTunnelWebSocketHubRestart(t *testing.T) {
	child, fx := runTrustedChild(t)
	if !child {
		return
	}

	t.Run("processDeath", func(t *testing.T) {
		s := newWSScene(t, fx, wsOpts{})
		waitForTunnelState(t, s.hub.tunnels, wsBox1, "connected", 5*time.Second)
		oldHub, oldTC, oldSrv := s.hub, s.channel(t, wsBox1), s.srv
		c, ac := s.openShop(t)
		c.echo(t, "before the hub dies")

		// The hub dies.
		deadline := time.Now().Add(2 * time.Second)
		s.ln.closeAll()
		closedBy(t, deadline, "the hub died", c, ac)
		for !s.logs.contains("box " + wsBox1 + ": tunnel lost") {
			if time.Now().After(deadline) {
				t.Fatalf("the box's loop did not see its tunnel close within 2 s")
			}
			time.Sleep(10 * time.Millisecond)
		}
		oldSrv.Close()
		waitOpen(t, oldHub, oldTC, 0, "the dead hub's registry")

		// A new hub process, over the same registry, on the same address.
		s.hub = s.newHub(t)
		if s.hub.tunnels.channel(wsBox1) != nil {
			t.Fatal("the new hub has a channel before it listens")
		}
		s.serveHub(t, s.addr)
		listening := time.Now()
		tc := s.waitChannel(t, wsBox1, nil, tunnelclient.BackoffCap+tunnelclient.BackoffCap/2)
		t.Logf("%s re-registered %s after the new hub listened", wsBox1, time.Since(listening).Round(time.Millisecond))
		if tc.caps != tunnelclient.CapUpgrade {
			t.Fatalf("%s re-registered with caps %q, want %s", wsBox1, tc.caps, tunnelclient.CapUpgrade)
		}

		// A new handshake through the new hub.
		c2, ac2 := s.openShop(t)
		c2.echo(t, "through the new hub")
		notClosed(t, ac2.closed, "the new socket's app end")
		c2.ws.Close()
		waitOpen(t, s.hub, tc, 0, "after the new socket closed")
	})

	// Shutdown alone closes the listener and idle connections, and leaves
	// the hijacked ones, as edge.go's shutdown does: the open socket and
	// the tunnel under it carry on.
	t.Run("listenerShutdownOnly", func(t *testing.T) {
		s := newWSScene(t, fx, wsOpts{})
		waitForTunnelState(t, s.hub.tunnels, wsBox1, "connected", 5*time.Second)
		tc := s.channel(t, wsBox1)
		c, ac := s.openShop(t)
		c.echo(t, "before the shutdown")

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.srv.Config.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		// Control: the shutdown happened; the listener is gone.
		if conn, err := net.DialTimeout("tcp", s.addr, time.Second); err == nil {
			conn.Close()
			t.Fatal("the hub still accepts connections after Shutdown")
		}
		for i := range 20 {
			c.echo(t, fmt.Sprintf("after the shutdown, %d", i))
		}
		notClosed(t, c.closed, "the client's socket after the shutdown")
		notClosed(t, ac.closed, "the app's socket after the shutdown")
		if s.hub.tunnels.channel(wsBox1) != tc {
			t.Fatal("the tunnel was replaced across the shutdown")
		}
		if n, _ := openCount(s.hub, tc); n != 1 {
			t.Fatalf("after the shutdown the channel's count is %d, want 1", n)
		}
		deadline := time.Now().Add(2 * time.Second)
		c.ws.Close()
		closedBy(t, deadline, "the client closed after the shutdown", nil, ac)
		waitOpen(t, s.hub, tc, 0, "after the socket closed")
	})
}

// ---- case 18: two Reloads, with sockets ------------------------------------

// wsReloadSocket opens the shop's socket and returns it with its
// reservation, matched by the afterInsert seam.
func wsReloadSocket(t *testing.T, s *wsScene) (*cableClient, *appConn, *upgradeReservation) {
	t.Helper()
	s.drainInserted()
	c, ac := s.openShop(t)
	r := s.nextInserted(t)
	if r.host != wsHost || r.ten.Arm != ArmForward {
		t.Fatalf("the socket's reservation is for %s under %+v, want %s on the forward arm", r.host, r.ten, wsHost)
	}
	c.echo(t, "before the reloads")
	return c, ac, r
}

// registered reports whether r is in the hub's registry.
func registered(e *Edge, r *upgradeReservation) bool {
	e.open.mu.Lock()
	defer e.open.mu.Unlock()
	_, in := e.open.byHost[r.host][r]
	return in
}

// stillOpen asserts the socket is open, carries an echo and its
// reservation is registered and unreleased.
func stillOpen(t *testing.T, s *wsScene, c *cableClient, ac *appConn, r *upgradeReservation, when string) {
	t.Helper()
	if !registered(s.hub, r) || r.firstReleaser() != relNone {
		t.Fatalf("%s: the reservation is registered %v, released by %v; want open", when, registered(s.hub, r), r.firstReleaser())
	}
	notClosed(t, c.closed, when+": the client's socket")
	notClosed(t, ac.closed, when+": the app's socket")
	c.echo(t, when)
}

// refusedNow asserts a new handshake for the shop is not a 101 and reaches
// no app.
func refusedNow(t *testing.T, s *wsScene, when string) {
	t.Helper()
	before := len(s.app.seenFor(wsHost))
	h := s.handshake(t, wsHost, "/cable", s.cookie(t, wsHost))
	if h.resp.StatusCode == http.StatusSwitchingProtocols {
		t.Fatalf("%s: a new handshake got a 101", when)
	}
	if n := len(s.app.seenFor(wsHost)); n != before {
		t.Fatalf("%s: the app saw %d requests, want none", when, n-before)
	}
	t.Logf("%s: the new handshake got %d", when, h.resp.StatusCode)
}

// wsClosed asserts both ends of a socket have already closed.
func wsClosed(t *testing.T, when string, c *cableClient, ac *appConn) {
	t.Helper()
	for name, ch := range map[string]<-chan struct{}{"the client's socket": c.closed, "the app's socket": ac.closed} {
		select {
		case <-ch:
		default:
			t.Fatalf("%s: %s is still open", when, name)
		}
	}
}

// TestTunnelWebSocketTwoReloads is spec §8.2 case 18 over the real scene:
// Task 4's schedule (TestTwoReloadsInterleave) with a socket open on the
// forward row, and its item 7, the close at both endpoints.
func TestTunnelWebSocketTwoReloads(t *testing.T) {
	child, fx := runTrustedChild(t)
	if !child {
		return
	}
	scene := func(t *testing.T) *wsScene {
		s := newWSScene(t, fx, wsOpts{})
		waitForTunnelState(t, s.hub.tunnels, wsBox1, "connected", 5*time.Second)
		return s
	}

	// Items 1 to 7.
	t.Run("in order", func(t *testing.T) {
		s := scene(t)
		tc := s.channel(t, wsBox1)
		c, ac, res := wsReloadSocket(t, s)
		sc := newReloadScript(t, s.hub, "A", "B")
		sc.hold("A:afterRead", "A:beforePublish", "A:afterPublish", "A:afterSweep", "B:afterPublish", "B:afterSweep",
			"record:before", "record:after")
		tick := startTickedWatch(t, s.hub, sc)

		// 1. A (SIGHUP's stand-in) stops after its registry reads.
		aDone := goReload(s.hub)
		sc.wait("A:afterRead")
		// 2. The owner changes, read back.
		before := fingerprint(t, s.hub)
		setFleetOwner(t, s.hub, "home", fwdOther)
		fp := fingerprint(t, s.hub)
		if fp == before {
			t.Fatal("the owner change did not move the fingerprint")
		}
		// 3. Contention, decided before anything that depends on scheduling.
		heldByAnother(t, s.hub, "A")
		// 4. Watch reads the new fingerprint and calls B, which waits.
		sendTick(t, tick)
		sc.wait("B:enter")
		heldByAnother(t, s.hub, "A")
		if sc.has("B:afterRead") {
			t.Fatalf("B read the registry while A holds the reload: %v", sc.snapshot())
		}
		// 5. A's barriers, one at a time.
		sc.release("A:afterRead")
		sc.wait("A:beforePublish")
		sc.logIs("A:enter", "A:afterRead", "B:enter", "A:beforePublish")
		sc.release("A:beforePublish")
		sc.wait("A:afterPublish")
		sc.logIs("A:enter", "A:afterRead", "B:enter", "A:beforePublish", "A:afterPublish")
		if ten, ok := tenancyAt(s.hub, wsHost); !ok || ten != res.ten {
			t.Fatalf("after A's swap: %s tenancy %+v (served %v), want A's map, %+v", wsHost, ten, ok, res.ten)
		}
		sc.release("A:afterPublish")
		sc.wait("A:afterSweep")
		sc.logIs("A:enter", "A:afterRead", "B:enter", "A:beforePublish", "A:afterPublish", "A:afterSweep")
		stillOpen(t, s, c, ac, res, "after A's sweep")
		heldByAnother(t, s.hub, "A")
		sc.release("A:afterSweep")
		awaitReload(t, aDone, "A")

		// 6. B reads the new registry, publishes and sweeps.
		sc.wait("B:afterPublish")
		if _, ok := tenancyAt(s.hub, wsHost); ok {
			t.Fatalf("after B's swap: %s is still served", wsHost)
		}
		stillOpen(t, s, c, ac, res, "after B's swap, before its sweep")
		// 7. One deadline, taken at the trigger: B's sweep runs when its
		// afterPublish barrier opens.
		deadline := time.Now().Add(2 * time.Second)
		sc.release("B:afterPublish")
		sc.wait("B:afterSweep")
		if sc.has("record:before") {
			t.Fatalf("Watch recorded before B returned: %v", sc.snapshot())
		}
		if registered(s.hub, res) {
			t.Fatal("after B's sweep the reservation is still registered")
		}
		closedBy(t, deadline, "B's sweep", c, ac)
		if got := res.firstReleaser(); got != relSweep {
			t.Fatalf("the first releaser is %v, want relSweep", got)
		}
		sc.release("B:afterSweep")
		// The record, between its barriers: B has returned, its sweep has
		// closed both ends, and Watch holds the fingerprint it read after
		// the owner change.
		sc.wait("record:before")
		sc.logIs("A:enter", "A:afterRead", "B:enter", "A:beforePublish", "A:afterPublish", "A:afterSweep",
			"B:afterRead", "B:beforePublish", "B:afterPublish", "B:afterSweep", "record:before")
		wsClosed(t, "at record:before", c, ac)
		if got := sc.recorded(); !slices.Equal(got, []string{fp}) {
			t.Fatalf("Watch records %q, want the fingerprint read after the owner change, %q", got, fp)
		}
		sc.release("record:before")
		sc.wait("record:after")
		sc.logIs("A:enter", "A:afterRead", "B:enter", "A:beforePublish", "A:afterPublish", "A:afterSweep",
			"B:afterRead", "B:beforePublish", "B:afterPublish", "B:afterSweep", "record:before", "record:after")
		sc.release("record:after")
		waitOpen(t, s.hub, tc, 0, "after B's sweep")
		refusedNow(t, s, "after B")
	})

	// Item 8: B's registry read fails. Nothing of B is published or
	// recorded, the socket stays; the next tick's C swaps, sweeps and closes
	// it, and only then records.
	t.Run("B fails", func(t *testing.T) {
		s := scene(t)
		tc := s.channel(t, wsBox1)
		c, ac, res := wsReloadSocket(t, s)
		sc := newReloadScript(t, s.hub, "A", "B", "C")
		sc.hold("A:afterRead", "C:enter", "record:before", "record:after")
		sc.failAt("B:afterRead", errors.New("registry read failed (test)"))
		tick := startTickedWatch(t, s.hub, sc)

		aDone := goReload(s.hub)
		sc.wait("A:afterRead")
		setFleetOwner(t, s.hub, "home", fwdOther)
		fp := fingerprint(t, s.hub)
		heldByAnother(t, s.hub, "A")
		sendTick(t, tick)
		sc.wait("B:enter")
		heldByAnother(t, s.hub, "A")
		sc.release("A:afterRead")
		awaitReload(t, aDone, "A")
		sc.wait("B:afterRead")
		// Watch takes this tick only after B returned its error.
		sendTick(t, tick)
		sc.wait("C:enter")
		sc.logIs("A:enter", "A:afterRead", "B:enter", "A:beforePublish", "A:afterPublish", "A:afterSweep",
			"B:afterRead", "C:enter")
		if got := sc.recorded(); len(got) != 0 {
			t.Fatalf("Watch recorded %q after B failed", got)
		}
		if ten, ok := tenancyAt(s.hub, wsHost); !ok || ten != res.ten {
			t.Fatalf("after B failed: %s tenancy %+v (served %v), want A's map still current", wsHost, ten, ok)
		}
		stillOpen(t, s, c, ac, res, "after B failed")
		deadline := time.Now().Add(2 * time.Second)
		sc.release("C:enter")
		// C swaps and sweeps before Watch records: the record waits at its
		// barrier while both ends close.
		sc.wait("record:before")
		sc.logIs("A:enter", "A:afterRead", "B:enter", "A:beforePublish", "A:afterPublish", "A:afterSweep",
			"B:afterRead", "C:enter", "C:afterRead", "C:beforePublish", "C:afterPublish", "C:afterSweep",
			"record:before")
		closedBy(t, deadline, "C's sweep", c, ac)
		sc.release("record:before")
		sc.wait("record:after")
		sc.logIs("A:enter", "A:afterRead", "B:enter", "A:beforePublish", "A:afterPublish", "A:afterSweep",
			"B:afterRead", "C:enter", "C:afterRead", "C:beforePublish", "C:afterPublish", "C:afterSweep",
			"record:before", "record:after")
		sc.release("record:after")
		if got := res.firstReleaser(); got != relSweep {
			t.Fatalf("the first releaser is %v, want relSweep", got)
		}
		if got := sc.recorded(); !slices.Equal(got, []string{fp}) {
			t.Fatalf("Watch recorded %q, want %q", got, fp)
		}
		waitOpen(t, s.hub, tc, 0, "after C's sweep")
		refusedNow(t, s, "after C")
	})

	// Item 9: the revoking B runs to its sweep first, closing the socket;
	// A, started after the owner change, reads only after B returned, and
	// the host stays refused.
	t.Run("reversed", func(t *testing.T) {
		s := scene(t)
		tc := s.channel(t, wsBox1)
		c, ac, res := wsReloadSocket(t, s)
		sc := newReloadScript(t, s.hub, "B", "A")
		sc.hold("B:afterSweep", "record:before", "record:after")
		tick := startTickedWatch(t, s.hub, sc)

		setFleetOwner(t, s.hub, "home", fwdOther)
		fp := fingerprint(t, s.hub)
		deadline := time.Now().Add(2 * time.Second)
		sendTick(t, tick)
		sc.wait("B:afterSweep")
		if registered(s.hub, res) {
			t.Fatal("after B's sweep the reservation is still registered")
		}
		closedBy(t, deadline, "B's sweep", c, ac)
		if got := res.firstReleaser(); got != relSweep {
			t.Fatalf("the first releaser is %v, want relSweep", got)
		}
		aDone := goReload(s.hub)
		sc.wait("A:enter")
		heldByAnother(t, s.hub, "B")
		if sc.has("A:afterRead") {
			t.Fatalf("A read the registry while B holds the reload: %v", sc.snapshot())
		}
		sc.release("B:afterSweep")
		// Watch reaches its record once B returns, and waits there; A runs
		// to its end meanwhile, so A never depends on the record.
		sc.wait("record:before")
		awaitReload(t, aDone, "A")
		if sc.has("record:after") {
			t.Fatalf("Watch passed its held record: %v", sc.snapshot())
		}
		sc.release("record:before")
		sc.wait("record:after")
		sc.release("record:after")

		// B's run and Watch's record are one ordered sequence, and so is
		// A's; A entered after B's sweep and read only after B returned.
		// (Watch's record and A's run race once B has returned, so their
		// relative order is not asserted.)
		log := sc.snapshot()
		var bw, a []string
		for _, ev := range log {
			if ev[0] == 'A' {
				a = append(a, ev)
			} else {
				bw = append(bw, ev)
			}
		}
		if want := []string{"B:enter", "B:afterRead", "B:beforePublish", "B:afterPublish", "B:afterSweep", "record:before", "record:after"}; !slices.Equal(bw, want) {
			t.Fatalf("B and Watch: %v, want %v (log %v)", bw, want, log)
		}
		if want := []string{"A:enter", "A:afterRead", "A:beforePublish", "A:afterPublish", "A:afterSweep"}; !slices.Equal(a, want) {
			t.Fatalf("A: %v, want %v (log %v)", a, want, log)
		}
		if slices.Index(log, "A:enter") < slices.Index(log, "B:afterSweep") {
			t.Fatalf("A entered before B's sweep: %v", log)
		}
		if _, ok := tenancyAt(s.hub, wsHost); ok {
			t.Fatalf("after A: %s is served again", wsHost)
		}
		if got := sc.recorded(); !slices.Equal(got, []string{fp}) {
			t.Fatalf("Watch recorded %q, want %q", got, fp)
		}
		waitOpen(t, s.hub, tc, 0, "after B's sweep")
		refusedNow(t, s, "after A")
	})
}
