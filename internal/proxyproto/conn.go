package proxyproto

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// State is a connection's parse state (spec §4.3). It starts pending and
// resolves exactly once.
type State int

const (
	// StatePending: nothing resolved yet.
	StatePending State = iota
	// StateProxied: a trusted peer sent a PROXY header with a usable
	// source; RemoteAddr is that source.
	StateProxied
	// StateNoClient: a trusted peer sent LOCAL, PROXY with UNSPEC, or no
	// header, or completed a header while the barrier was up. RemoteAddr
	// is the kernel peer and there is no client address.
	StateNoClient
	// StatePlain: an untrusted peer. Any well-formed header was consumed
	// and ignored; RemoteAddr is the kernel peer.
	StatePlain
	// StateFailed: the connection was closed (malformed header, unusable
	// or marker source, timeout, or Close while pending).
	StateFailed
)

func (s State) String() string {
	switch s {
	case StatePending:
		return "pending"
	case StateProxied:
		return "proxied"
	case StateNoClient:
		return "no-client"
	case StatePlain:
		return "plain"
	case StateFailed:
		return "failed"
	}
	return fmt.Sprintf("State(%d)", int(s))
}

var (
	errMarker   = errors.New("proxyproto: marker source on a trusted connection")
	errUnusable = errors.New("proxyproto: unusable source on a trusted connection")
)

// Conn is a connection accepted by a Listener. Its parse state resolves on
// the first Read, RemoteAddr (trusted only) or State, on the calling
// goroutine; Accept and Close never wait for it.
type Conn struct {
	inner    net.Conn
	l        *Listener
	peer     netip.AddrPort
	remote   net.Addr // the kernel peer as a net.Addr
	trusted  bool
	accepted time.Time

	// parseMu serialises resolution. Close never takes it.
	parseMu sync.Mutex
	state   atomic.Int64
	// Written under parseMu before state is stored, read only after a
	// resolved state is loaded.
	source  net.Addr
	failErr error

	// readMu guards what the parse read but the caller has not: bytes that
	// were not a header, then the read error that came with them.
	readMu  sync.Mutex
	replay  []byte
	readErr error

	// dlMu guards the caller's read deadline, kept so the header deadline
	// can sit under it while the parse runs and be replaced by it after.
	dlMu     sync.Mutex
	userRead time.Time
	parsing  bool
	headerDL time.Time

	closeOnce sync.Once
	closeErr  error
}

// NetConn returns the wrapped connection, the same shape as tls.Conn's.
func (c *Conn) NetConn() net.Conn { return c.inner }

// Peer is the kernel's peer address (or the test override); it never blocks.
func (c *Conn) Peer() netip.AddrPort { return c.peer }

// Trusted reports whether the peer is in Config.Trusted; it never blocks.
func (c *Conn) Trusted() bool { return c.trusted }

// State resolves the parse if it is pending and returns the result. It may
// read from the connection, so call it on the goroutine that serves it.
func (c *Conn) State() State { return c.resolve() }

// RemoteAddr is the kernel peer for an untrusted connection, at once. For a
// trusted one it resolves the parse first and is the header's source when
// the state is StateProxied, the kernel peer otherwise.
func (c *Conn) RemoteAddr() net.Addr {
	if !c.trusted {
		return c.remote
	}
	if c.resolve() == StateProxied {
		return c.source
	}
	return c.remote
}

// Read resolves the parse, then returns any bytes the parse read that were
// not a header, then reads the connection.
func (c *Conn) Read(p []byte) (int, error) {
	if c.resolve() == StateFailed {
		return 0, c.failErr
	}
	c.readMu.Lock()
	if len(c.replay) > 0 || c.readErr != nil {
		n := copy(p, c.replay)
		c.replay = c.replay[n:]
		var err error
		if len(c.replay) == 0 {
			err, c.readErr = c.readErr, nil
		}
		c.readMu.Unlock()
		return n, err
	}
	c.readMu.Unlock()
	return c.inner.Read(p)
}

func (c *Conn) Write(p []byte) (int, error) { return c.inner.Write(p) }

// CloseWrite half-closes the inner connection when it can (a *net.TCPConn
// can), so net/http keeps its half-close before closing an early error
// reply to a client still sending. It reads nothing and does not resolve
// the parse. An inner connection without one is an error, left open.
func (c *Conn) CloseWrite() error {
	if cw, ok := c.inner.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return errNoCloseWrite
}

var errNoCloseWrite = errors.New("proxyproto: the connection has no CloseWrite")

func (c *Conn) LocalAddr() net.Addr { return c.inner.LocalAddr() }

// Close closes the connection without waiting for a pending parse: closing
// the socket fails the parse's read, which then resolves to StateFailed.
func (c *Conn) Close() error {
	_, err := c.closeInner()
	return err
}

// closeInner closes the connection once and reports whether this call did.
func (c *Conn) closeInner() (bool, error) {
	did := false
	c.closeOnce.Do(func() {
		did = true
		c.closeErr = c.inner.Close()
		if c.trusted {
			c.l.forget(c)
		}
	})
	return did, c.closeErr
}

func (c *Conn) SetDeadline(t time.Time) error {
	c.dlMu.Lock()
	defer c.dlMu.Unlock()
	c.userRead = t
	if err := c.inner.SetWriteDeadline(t); err != nil {
		return err
	}
	return c.inner.SetReadDeadline(c.readDeadlineLocked())
}

func (c *Conn) SetReadDeadline(t time.Time) error {
	c.dlMu.Lock()
	defer c.dlMu.Unlock()
	c.userRead = t
	return c.inner.SetReadDeadline(c.readDeadlineLocked())
}

func (c *Conn) SetWriteDeadline(t time.Time) error { return c.inner.SetWriteDeadline(t) }

// readDeadlineLocked is the read deadline to apply: the caller's, or while
// a trusted parse runs, the earlier of it and the header deadline.
func (c *Conn) readDeadlineLocked() time.Time {
	if !c.parsing {
		return c.userRead
	}
	if c.userRead.IsZero() || c.headerDL.Before(c.userRead) {
		return c.headerDL
	}
	return c.userRead
}

func (c *Conn) beginHeaderDeadline() {
	c.dlMu.Lock()
	defer c.dlMu.Unlock()
	c.parsing = true
	c.headerDL = c.accepted.Add(c.l.cfg.HeaderTimeout)
	c.inner.SetReadDeadline(c.readDeadlineLocked())
}

func (c *Conn) endHeaderDeadline() {
	c.dlMu.Lock()
	defer c.dlMu.Unlock()
	c.parsing = false
	c.inner.SetReadDeadline(c.userRead)
}

// resolve runs the parse once. Callers that find it running wait on
// parseMu; Close does not, and its close ends the running parse.
func (c *Conn) resolve() State {
	if s := State(c.state.Load()); s != StatePending {
		return s
	}
	c.parseMu.Lock()
	defer c.parseMu.Unlock()
	if s := State(c.state.Load()); s != StatePending {
		return s
	}
	s := c.parse()
	c.state.Store(int64(s))
	return s
}

// parse reads the signature byte by byte, stopping at the first byte that
// differs, then at most one header, and decides the state (spec §4.3, §4.4).
func (c *Conn) parse() State {
	if c.trusted {
		c.beginHeaderDeadline()
		defer c.endHeaderDeadline()
	}

	var sig [len(Signature)]byte
	n, full, err := c.detect(sig[:])
	if !full {
		if c.trusted && !mismatched(sig[:n]) {
			// The read failed (err is set) before the stream could be
			// told apart from a header: a trusted connection closes. With
			// no byte at all by the deadline it was idle (the NLB sends its
			// header with the client's first bytes), not a broken header.
			if n == 0 && isTimeout(err) && !c.sentAnything() {
				return c.failIdle(err)
			}
			return c.fail(err)
		}
		// Not a header (or, untrusted, a read error before it could be
		// told): hand the bytes and any error to the caller as they came.
		c.readMu.Lock()
		c.replay = append([]byte(nil), sig[:n]...)
		c.readErr = err
		c.readMu.Unlock()
		if !c.trusted {
			return StatePlain
		}
		c.l.c.noClient.Add(1)
		return StateNoClient
	}

	if hook := c.l.cfg.ParseHook; hook != nil {
		hook("signature-read")
	}
	// ReadHeader checks the signature again, so give it back the bytes
	// already consumed ahead of the rest of the stream.
	h, err := ReadHeader(io.MultiReader(bytes.NewReader(sig[:]), c.inner))
	if err != nil {
		return c.fail(err)
	}

	if !c.trusted {
		c.l.c.ignored.Add(1)
		if a := c.peer.Addr(); a.Is4() && a.IsPrivate() {
			c.l.c.ignoredPrivate.Add(1)
		}
		return StatePlain
	}
	if h.Command != CommandProxy || !h.HasAddresses {
		c.l.c.noClient.Add(1)
		return StateNoClient
	}
	src := netip.AddrPortFrom(h.Source.Addr().Unmap(), h.Source.Port())
	if !UsableSource(src.Addr()) {
		c.l.c.malformed.Add(1)
		return c.fail(fmt.Errorf("%w: %s", errUnusable, src.Addr()))
	}
	if c.l.cfg.Marker.Contains(src.Addr()) {
		c.l.c.markerTrusted.Add(1)
		return c.fail(fmt.Errorf("%w: %s", errMarker, src.Addr()))
	}
	// The barrier (spec §4.7): checked here, when the state resolves, so a
	// header that completes after the barrier went up grants nothing.
	if b := c.l.cfg.Barrier; b != nil && b() {
		c.l.c.noClient.Add(1)
		return StateNoClient
	}
	c.source = net.TCPAddrFromAddrPort(src)
	c.l.c.addProxied(c.peer.Addr())
	return StateProxied
}

// detect reads one byte at a time into sig until a byte differs from the
// signature, the signature is complete, or a read fails. It returns the
// bytes read, whether they are the full signature, and the read error.
func (c *Conn) detect(sig []byte) (n int, full bool, err error) {
	for n < len(sig) {
		m, rerr := c.inner.Read(sig[n : n+1])
		n += m
		if m == 1 && sig[n-1] != Signature[n-1] {
			return n, false, rerr
		}
		if rerr != nil {
			return n, false, rerr
		}
	}
	return n, true, nil
}

// mismatched reports whether b's last byte departs from the signature.
func mismatched(b []byte) bool {
	n := len(b)
	return n > 0 && b[n-1] != Signature[n-1]
}

// fail closes the connection, counts a timeout or a refused header, and
// returns StateFailed. A failure caused by our own Close is not counted.
// Callers count marker and unusable-source refusals themselves.
func (c *Conn) fail(cause error) State {
	switch {
	case errors.Is(cause, errMarker), errors.Is(cause, errUnusable):
	case isTimeout(cause):
		c.l.c.timeout.Add(1)
	case errors.Is(cause, net.ErrClosed):
	case errors.Is(cause, ErrMalformed):
		c.l.c.malformed.Add(1)
	}
	return c.close(cause)
}

// sentAnything reports whether the peer had sent a byte that the header
// read never saw: a read whose deadline had already passed when the parse
// began (it starts on the first Read, not at accept) fails without reading.
// It peeks without a deadline (queuedBytes), so scheduling delay cannot make
// queued bytes look absent, and when it cannot tell it answers true: such a
// connection counts as timeout, never idle.
func (c *Conn) sentAnything() bool {
	// The header deadline has passed; RawConn.Read would refuse before the
	// peek. The connection is closed right after, and endHeaderDeadline
	// restores the caller's deadline in any case.
	c.inner.SetReadDeadline(time.Time{})
	queued, known := queuedBytes(c.inner)
	return queued || !known
}

// failIdle closes a trusted connection that sent nothing before its header
// deadline and counts it as idle, not as a timeout.
func (c *Conn) failIdle(cause error) State {
	c.l.c.idle.Add(1)
	return c.close(cause)
}

func (c *Conn) close(cause error) State {
	c.failErr = fmt.Errorf("proxyproto: connection closed: %w", cause)
	c.closeInner()
	return StateFailed
}

func isTimeout(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
