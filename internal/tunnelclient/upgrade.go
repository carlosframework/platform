package tunnelclient

// Both halves of an upgraded connection through the tunnel (#471, spec
// §4.3 to §4.9): the box's shim first, then the hub's RoundTripUpgrade.
//
// HTTP/2 has no Connection or Upgrade header, so the hub carries the
// upgrade token in UpgradeHeader on an ordinary stream whose request body
// stays open. upgradeShim, inside Mark, turns that stream back into an
// HTTP/1.1-shaped upgrade request for the box's edge and hands it a writer
// whose Hijack answers the hub with an HTTP/2 200 marked UpgradedHeader and
// returns a net.Conn over the stream: reads are the request body, writes
// are the response body. The edge's reverse proxy then writes the app's 101
// into that conn and splices, exactly as it does on its own listener.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/http2"
)

const (
	// UpgradeHeader carries the requested Upgrade token from hub to box.
	// Only the hub's RoundTripUpgrade writes it; the hub scrubs a client's
	// copy, and the shim honours it only on the tunnel's serving path.
	UpgradeHeader = "Carlos-Tunnel-Upgrade"
	// UpgradedHeader, set to "1" on an HTTP/2 200, tells the hub the box
	// hijacked the stream and the body starts with the app's in-band 101.
	// The shim deletes an app-set copy from every response it did not
	// hijack, so an app cannot make the hub read its body as a 101.
	UpgradedHeader = "Carlos-Tunnel-Upgraded"
	// LinkAppHeader names the published app a request on a link channel is
	// for (linked deployments spec §6.3): the serving side's app name. Only
	// the hub sets it, on requests it sends down a link channel; it strips a
	// client's copy from every request. The home side maps it to its own
	// app, and refuses a request that names no published app.
	LinkAppHeader = "Carlos-Link-App"
	// CacheBypassHeader is the edge's mark on a request it hands to
	// another edge or down a tunnel that no shared edge cache may read or
	// fill for (internal/edge carryCacheBypass, one-platform P15). The
	// receiving edge deletes it; a tunnel target that is not an edge (a
	// share) deletes it before its app.
	CacheBypassHeader = "X-Carlos-Cache-Bypass"
	// CapsHeader is sent on /register; CapUpgrade says this box runs the
	// shim. Additive: an old hub ignores it (§4.9).
	CapsHeader = "Carlos-Tunnel-Caps"
	CapUpgrade = "upgrade/1"
	// MaxUpgradeTokenLen bounds the Upgrade token, both ends.
	MaxUpgradeTokenLen = 64
)

// Limits are the box's HTTP/2 server limits on the tunnel connection
// (§4.8): how many streams the hub may open, and how much the hub may send
// ahead of the box's reads per stream and per connection.
type Limits struct {
	MaxStreams               uint32
	StreamWindow, ConnWindow int32
}

// DefaultLimits are the production values. MaxStreams is x/net's own
// default, pinned so a library change cannot move it; StreamWindow is
// today's 1 MiB; ConnWindow is raised from 1 MiB so the hub's cap of open
// upgrades, each holding at most StreamWindow, still leaves PlainHeadroom
// for plain request bodies. The hub's cap and the invariant tying these
// together are asserted in internal/edge (§4.8).
var DefaultLimits = Limits{MaxStreams: 250, StreamWindow: 1 << 20, ConnWindow: 160 << 20}

// PlainHeadroom is the connection window that open upgrades can never take
// from plain requests: ConnWindow >= cap x StreamWindow + PlainHeadroom.
const PlainHeadroom = 32 << 20

// ValidUpgradeToken reports whether tok is one RFC 7230 token of at most
// MaxUpgradeTokenLen bytes. Every tchar is printable ASCII.
func ValidUpgradeToken(tok string) bool {
	if tok == "" || len(tok) > MaxUpgradeTokenLen {
		return false
	}
	for i := 0; i < len(tok); i++ {
		if !httpguts.IsTokenRune(rune(tok[i])) {
			return false
		}
	}
	return true
}

// ServeWith serves handler over the inverted conn until it dies, with the
// server's stream count and receive windows taken from l.
func ServeWith(conn net.Conn, handler http.Handler, l Limits) {
	serveConn(conn, handler, l, nil)
}

// serveConn is ServeWith for a fleet tunnel when drain is not nil: its
// streams can be refused (refuse.go), and once drain closes it refuses new
// streams (#511 R24, R26). A nil drain serves exactly as ServeWith did.
//
// Draining refuses at the tunnel, before any handler (the upgrade shim,
// the box's edge, its activator or an app) sees a new stream:
//   - streamGate: a stream whose handler starts once drain is closed is
//     reset with REFUSED_STREAM before the handler it wraps runs;
//   - a graceful GOAWAY: once the connection's serve goroutine runs
//     goAway, x/net's processFrame (server.go:1464, v0.62.0) discards
//     every frame of a stream above the last stream it saw, before
//     processHeaders, so no handler starts for it; the hub's ClientConn
//     aborts such a stream with its "graceful shutdown GOAWAY" error, and
//     once it has read the GOAWAY it refuses new streams before writing
//     them. The hub retries all three on another copy whatever the method.
//
// Streams already accepted run to their end: the server closes the
// connection only once they are done (goAwayTimeout after the last), or
// the process exits under them, as before.
func serveConn(conn net.Conn, handler http.Handler, l Limits, drain <-chan struct{}) {
	//lint:ignore SA1019 moving to http.Server.Serve changes how drain's GOAWAY and stream refusal reach this conn
	srv := &http2.Server{
		//lint:ignore SA1019 moving to http.Server.Serve changes how drain's GOAWAY and stream refusal reach this conn
		MaxConcurrentStreams: l.MaxStreams,
		//lint:ignore SA1019 moving to http.Server.Serve changes how drain's GOAWAY and stream refusal reach this conn
		MaxUploadBufferPerStream: l.StreamWindow,
		//lint:ignore SA1019 moving to http.Server.Serve changes how drain's GOAWAY and stream refusal reach this conn
		MaxUploadBufferPerConnection: l.ConnWindow,
	}
	if drain == nil {
		//lint:ignore SA1019 moving to http.Server.Serve changes how drain's GOAWAY and stream refusal reach this conn
		srv.ServeConn(conn, &http2.ServeConnOpts{Handler: handler})
		return
	}
	// The base server exists only to carry the graceful shutdown to this
	// one connection: ConfigureServer registers its onShutdown, and
	// ServeConn registers the connection before its first ConnState call,
	// so the drain waits for that call before shutting down.
	registered := make(chan struct{})
	var once sync.Once
	base := &http.Server{ConnState: func(net.Conn, http.ConnState) { once.Do(func() { close(registered) }) }}
	//lint:ignore SA1019 moving to http.Server.Serve changes how drain's GOAWAY and stream refusal reach this conn
	if err := http2.ConfigureServer(base, srv); err != nil {
		conn.Close()
		return
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-drain:
		case <-done:
			return
		}
		select {
		case <-registered:
		case <-done:
			return
		}
		// No listener and no tracked connection: Shutdown runs the
		// onShutdown hook (the GOAWAY) and returns.
		_ = base.Shutdown(context.Background())
	}()
	rc := newRefusingConn(conn)
	//lint:ignore SA1019 moving to http.Server.Serve changes how drain's GOAWAY and stream refusal reach this conn
	srv.ServeConn(servedConn(rc), &http2.ServeConnOpts{Handler: streamGate{h: handler, drain: drain, conn: rc}, BaseConfig: base})
}

// upgradeShim is the box half of an upgrade, applied by Mark. A request
// without UpgradeHeader passes through unchanged; only its response
// writer is wrapped, to strip an app-set UpgradedHeader.
type upgradeShim struct{ h http.Handler }

func (s upgradeShim) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sw := &shimWriter{w: w}
	// A handler that returns having written nothing gets x/net's implicit
	// 200 from the live header map, which the writer's own methods never
	// see: strip once more on the way out. Deferred first, so on an
	// upgrade it runs after finish.
	defer sw.stripUnwritten()
	toks, marked := r.Header[UpgradeHeader]
	if !marked {
		s.h.ServeHTTP(sw, r)
		return
	}
	// The hub validated the token before opening the stream; anything else
	// did not come from a hub that runs this code. No body: nothing here
	// is for a person to read.
	if len(toks) != 1 || !ValidUpgradeToken(toks[0]) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	up := r.Clone(r.Context())
	up.Header.Del(UpgradeHeader)
	up.Header.Set("Connection", "Upgrade")
	up.Header.Set("Upgrade", toks[0])
	// The stream's body is the client-to-app half of the socket: the shim
	// keeps it for the hijacked conn, and the edge sees an upgrade GET
	// with no body, as it would on its own listener.
	up.Body = http.NoBody
	up.ContentLength = 0
	up.GetBody = nil
	up.TransferEncoding = nil
	sw.body = r.Body
	sw.local, _ = r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	sw.remote = r.RemoteAddr
	defer sw.finish()
	s.h.ServeHTTP(hijackWriter{sw}, up)
}

// shimWriter wraps the stream's ResponseWriter. Until a Hijack it is the
// stream's writer with UpgradedHeader deleted whenever the header could go
// out (WriteHeader, the first Write, Flush); after one, it is inert and
// the hijacked conn owns the stream.
type shimWriter struct {
	w           http.ResponseWriter
	wroteHeader bool // a final status has gone out (or is about to)

	// Upgrade requests only.
	body          io.ReadCloser // the stream's request body; nil on a plain request
	local         net.Addr
	remote        string
	conn          *upgradedConn // set by Hijack
	hijackedHdr   http.Header   // what Header returns after Hijack
	hijackStarted bool
}

func (s *shimWriter) Header() http.Header {
	if s.conn != nil {
		return s.hijackedHdr
	}
	return s.w.Header()
}

func (s *shimWriter) strip() { s.w.Header().Del(UpgradedHeader) }

// stripUnwritten strips the marker if no header has gone out and the
// stream was not hijacked (a hijack's 200 carries the marker on purpose).
func (s *shimWriter) stripUnwritten() {
	if s.conn == nil && !s.wroteHeader {
		s.strip()
	}
}

func (s *shimWriter) WriteHeader(code int) {
	if s.conn != nil {
		return
	}
	s.strip()
	if code >= 200 || code == http.StatusSwitchingProtocols {
		s.wroteHeader = true
	}
	s.w.WriteHeader(code)
}

func (s *shimWriter) Write(p []byte) (int, error) {
	if s.conn != nil {
		return 0, http.ErrHijacked
	}
	if !s.wroteHeader {
		s.strip()
		s.wroteHeader = true
	}
	return s.w.Write(p)
}

// Flush implements http.Flusher directly: the box's edge wrappers assert
// it on the writer they are given rather than going through Unwrap.
func (s *shimWriter) Flush() { _ = s.FlushError() }

// FlushError is what http.ResponseController.Flush prefers: it reports the
// stream's error, as the x/net writer does.
func (s *shimWriter) FlushError() error {
	if s.conn != nil {
		return nil
	}
	if !s.wroteHeader {
		s.strip()
		s.wroteHeader = true
	}
	return http.NewResponseController(s.w).Flush()
}

// Unwrap lets http.ResponseController reach the stream's deadlines.
func (s *shimWriter) Unwrap() http.ResponseWriter { return s.w }

// finish runs when the edge's handler returns on an upgrade stream: it
// closes the hijacked conn and waits out any Write still in progress, so
// nothing touches the stream's writer after the handler is done (x/net
// forbids it).
func (s *shimWriter) finish() {
	if s.conn != nil {
		s.conn.Close()
		s.conn.fence()
	}
}

// hijackWriter is the writer an upgrade request gets: a shimWriter that is
// also an http.Hijacker. A plain request's writer is not one, as the
// stream's own writer is not.
type hijackWriter struct{ *shimWriter }

var errHijackAfterResponse = errors.New("tunnelclient: hijack after the response began")

// Hijack answers the hub: an HTTP/2 200 carrying only UpgradedHeader,
// flushed, so the hub's round trip returns and reads the rest of the body
// as the app's bytes. Headers the edge set before hijacking are dropped,
// as a hijack drops them on an HTTP/1.1 listener.
func (h hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	s := h.shimWriter
	if s.conn != nil || s.hijackStarted {
		return nil, nil, http.ErrHijacked
	}
	if s.wroteHeader {
		return nil, nil, errHijackAfterResponse
	}
	s.hijackStarted = true
	hdr := s.w.Header()
	for k := range hdr {
		delete(hdr, k)
	}
	hdr.Set(UpgradedHeader, "1")
	s.w.WriteHeader(http.StatusOK)
	s.wroteHeader = true
	if err := http.NewResponseController(s.w).Flush(); err != nil {
		return nil, nil, err
	}
	c := &upgradedConn{w: s.w, body: s.body, local: s.local, remote: s.remote}
	s.conn = c
	s.hijackedHdr = http.Header{}
	return c, bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c)), nil
}

// upgradedConn is the hijacked stream as a net.Conn: Read is the hub's
// request body (the client's bytes), Write is the response body with a
// flush per Write (the app's bytes reach the client as they are written).
//
// The stream's writer must not be used after the edge's handler returns,
// but the reverse proxy's two copy goroutines may outlive its wait on the
// first. So every use of w holds life for reading, and finish takes it for
// writing after Close: a Write in progress completes (or fails when the
// stream ends) before the handler returns, and every later one sees closed.
type upgradedConn struct {
	w      http.ResponseWriter
	body   io.ReadCloser
	local  net.Addr
	remote string

	life      sync.RWMutex
	wmu       sync.Mutex // one Write+Flush at a time
	closed    atomic.Bool
	closeOnce sync.Once

	// Test hooks, nil in production: hookWrite runs inside Write's guarded
	// section just before the stream write, hookFence as fence starts.
	// Set by a test right after Hijack, before the conn is shared.
	hookWrite, hookFence func()
}

func (c *upgradedConn) Read(p []byte) (int, error) {
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	return c.body.Read(p)
}

func (c *upgradedConn) Write(p []byte) (int, error) {
	c.life.RLock()
	defer c.life.RUnlock()
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	if c.hookWrite != nil {
		c.hookWrite()
	}
	n, err := c.w.Write(p)
	if err != nil {
		return n, err
	}
	return n, http.NewResponseController(c.w).Flush()
}

// Close stops both directions: later reads and writes fail, and a Read
// blocked on the stream's body returns. It does not wait for a Write in
// progress; finish does. The stream itself ends when the handler returns.
func (c *upgradedConn) Close() error {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		c.body.Close()
	})
	return nil
}

// fence waits for every use of the writer in progress to finish. Called
// after Close, so none starts afterwards.
func (c *upgradedConn) fence() {
	if c.hookFence != nil {
		c.hookFence()
	}
	c.life.Lock()
	//lint:ignore SA2001 an empty critical section: a barrier, not a guard
	c.life.Unlock()
}

func (c *upgradedConn) LocalAddr() net.Addr {
	if c.local != nil {
		return c.local
	}
	return streamAddr("")
}

func (c *upgradedConn) RemoteAddr() net.Addr { return streamAddr(c.remote) }

func (c *upgradedConn) SetDeadline(t time.Time) error {
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}
	return c.SetWriteDeadline(t)
}

// The deadlines are the stream's own (x/net supports both on a server
// stream), guarded like Write so they never touch a finished handler's
// writer.
func (c *upgradedConn) SetReadDeadline(t time.Time) error {
	c.life.RLock()
	defer c.life.RUnlock()
	if c.closed.Load() {
		return net.ErrClosed
	}
	return http.NewResponseController(c.w).SetReadDeadline(t)
}

func (c *upgradedConn) SetWriteDeadline(t time.Time) error {
	c.life.RLock()
	defer c.life.RUnlock()
	if c.closed.Load() {
		return net.ErrClosed
	}
	return http.NewResponseController(c.w).SetWriteDeadline(t)
}

// streamAddr names the peer of a hijacked stream: the tunnel conn's remote
// address as the HTTP/2 server reported it.
type streamAddr string

func (streamAddr) Network() string  { return "carlos-tunnel" }
func (a streamAddr) String() string { return string(a) }

// The hub half (#471 spec §4.3 steps 5 and 9, §4.7).

const (
	// MaxUpgradeHeaderBytes caps the in-band response the hub reads off an
	// upgraded stream: status line and headers together.
	MaxUpgradeHeaderBytes = 64 << 10
	// UpgradeHandshakeTimeout bounds the wait for the in-band response
	// once the box has said it hijacked the stream.
	UpgradeHandshakeTimeout = 10 * time.Second
)

// ErrUpgradeHandshake is the error RoundTripUpgrade wraps, with the reason,
// when it refuses a token or the box's in-band response.
var ErrUpgradeHandshake = errors.New("tunnelclient: upgrade handshake failed")

// upgradeHandshakeTimeout is UpgradeHandshakeTimeout, a variable only so
// a test can shorten it. RoundTripUpgrade reads it once per call.
var upgradeHandshakeTimeout = UpgradeHandshakeTimeout

// hookHandshake, nil in production, runs once the box's marked 200 is in
// and before the in-band read: a test's point "the hub is waiting for the
// 101".
var hookHandshake func()

// RoundTripUpgrade sends an HTTP/1.1 upgrade request (Connection: Upgrade,
// Upgrade: <tok>) to the box on a new stream of cc. The stream's request
// body stays open as the hub's send side.
//
// If the box answers without UpgradedHeader on a 200 (the gate, a 404, a
// 502: any refusal), that response comes back unchanged and its body is
// the stream.
// If it hijacked, the app's in-band response must be a 101 for the same
// token, read within upgradeHandshakeTimeout and MaxUpgradeHeaderBytes;
// it comes back with Body an *UpgradeConn. Anything else is an error
// wrapping ErrUpgradeHandshake, and the stream is reset before it returns.
//
// ctx becomes the stream's context, and its end resets the stream, before
// or after the 101. x/net alone does not watch the context while it waits
// on an open request body, so the context's end fails the pipe, which
// x/net answers with RST_STREAM.
//
//lint:ignore SA1019 the hub's tunnel connection is x/net's ClientConn (internal/edge/tunnel.go)
func RoundTripUpgrade(ctx context.Context, cc *http2.ClientConn, req *http.Request) (*http.Response, error) {
	tok := req.Header.Get("Upgrade")
	if !ValidUpgradeToken(tok) {
		return nil, fmt.Errorf("%w: the Upgrade token is not one token of at most %d bytes", ErrUpgradeHandshake, MaxUpgradeTokenLen)
	}
	timeout := upgradeHandshakeTimeout

	out := req.Clone(ctx)
	out.Header.Del("Connection")
	out.Header.Del("Upgrade")
	out.Header.Set(UpgradeHeader, tok)
	// Unknown length: HEADERS go without END_STREAM, and the pipe is the
	// client-to-app half of the socket.
	pr, pw := io.Pipe()
	out.Body = pr
	out.ContentLength = -1
	out.GetBody = nil
	out.TransferEncoding = nil
	stopCtx := context.AfterFunc(ctx, func() { pw.CloseWithError(context.Cause(ctx)) })

	resp, err := cc.RoundTrip(out)
	if err != nil {
		stopCtx()
		pw.CloseWithError(err)
		return nil, err
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get(UpgradedHeader) != "1" {
		// The box answered without upgrading: nothing more goes to it.
		// The request body is complete, so x/net watches ctx itself.
		// The marker counts only on the shim's 200: a box that marks any
		// other status is not keeping the shim's contract, and its answer
		// is a refusal like any other.
		stopCtx()
		pw.Close()
		return resp, nil
	}

	// Reset the stream on every way out but success.
	fail := func(reason string, err error) (*http.Response, error) {
		stopCtx()
		resp.Body.Close()
		pw.CloseWithError(net.ErrClosed)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrUpgradeHandshake, reason, err)
		}
		return nil, fmt.Errorf("%w: %s", ErrUpgradeHandshake, reason)
	}
	timer := time.AfterFunc(timeout, func() {
		resp.Body.Close() // unblocks the read below
	})
	if hookHandshake != nil {
		hookHandshake()
	}
	br := bufio.NewReader(io.LimitReader(resp.Body, MaxUpgradeHeaderBytes))
	in, err := http.ReadResponse(br, out)
	if !timer.Stop() { // it fired: the body is closed, whatever the read got
		return fail(fmt.Sprintf("no response within %s", timeout), nil)
	}
	if err != nil {
		return fail(fmt.Sprintf("reading the response (at most %d header bytes)", MaxUpgradeHeaderBytes), err)
	}
	if in.StatusCode != http.StatusSwitchingProtocols {
		return fail(fmt.Sprintf("status %d, want 101", in.StatusCode), nil)
	}
	if got := in.Header.Get("Upgrade"); !strings.EqualFold(got, tok) {
		return fail(fmt.Sprintf("switched to %q, %q was requested", got, tok), nil)
	}
	// Bytes the app sent after its 101 that the read above already took.
	early, _ := br.Peek(br.Buffered())
	in.Body = &UpgradeConn{early: bytes.Clone(early), body: resp.Body, pw: pw, stopCtx: stopCtx}
	return in, nil
}

// UpgradeConn is the hub's end of an upgraded stream, the body of the 101
// RoundTripUpgrade returns: the reverse proxy splices it with the client.
// One goroutine reads at a time; writes may come from any.
type UpgradeConn struct {
	early     []byte        // what followed the 101 in the handshake read
	body      io.ReadCloser // the stream's response body: the app's bytes
	pw        *io.PipeWriter
	stopCtx   func() bool // unregisters the context's reset
	closeOnce sync.Once
}

// Read returns the bytes that came with the 101, then the stream's.
func (c *UpgradeConn) Read(p []byte) (int, error) {
	if len(c.early) > 0 {
		n := copy(p, c.early)
		c.early = c.early[n:]
		return n, nil
	}
	return c.body.Read(p)
}

// Write sends p to the box on the stream's request body.
func (c *UpgradeConn) Write(p []byte) (int, error) { return c.pw.Write(p) }

// CloseWrite ends the request body, which sends END_STREAM: the box reads
// EOF and can still write.
func (c *UpgradeConn) CloseWrite() error { return c.pw.Close() }

// Close resets the stream (RST_STREAM CANCEL, unless both sides had
// already ended it): the box's reads and writes fail, so its handler
// returns even if a write was blocked on the hub's flow control. Later
// reads and writes here fail. Idempotent.
func (c *UpgradeConn) Close() error {
	c.closeOnce.Do(func() {
		c.stopCtx()
		c.body.Close()
		c.pw.CloseWithError(net.ErrClosed)
	})
	return nil
}
