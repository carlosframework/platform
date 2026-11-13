package proxyproto

import (
	"net"
	"net/netip"
	"sync"
	"time"
)

// DefaultHeaderTimeout is used when Config.HeaderTimeout is zero: the edge
// listeners' ReadHeaderTimeout (spec §4.3).
const DefaultHeaderTimeout = 10 * time.Second

// Config sets how a Listener treats its connections.
type Config struct {
	// Trusted lists the peer addresses (the kernel's, before any rewrite)
	// whose header is believed: the NLB nodes' private addresses. A peer
	// not in the list is untrusted, whatever it sends.
	Trusted []netip.Addr
	// HeaderTimeout bounds, from accept, how long a trusted connection may
	// take to send its header. Zero means DefaultHeaderTimeout.
	HeaderTimeout time.Duration
	// Marker is the forgery probe's source range (spec §6.4). A trusted
	// header whose source is inside it closes the connection.
	Marker netip.Prefix
	// Barrier reports whether the trust barrier is up (spec §4.7). It is
	// asked once, when a trusted connection's state resolves; while it is
	// up a header grants no identity. Nil means never up.
	Barrier func() bool
	// Now gives the accept time. Nil means time.Now.
	Now func() time.Time
	// ParseHook is a test seam and is nil in production. When set, the
	// parser calls it on the connection's goroutine with "signature-read"
	// after it has consumed the 12-byte signature and before it reads the
	// header's fixed part, so a test can hold a parse mid-header.
	ParseHook func(stage string)
}

// Listener wraps a net.Listener so that each accepted connection resolves a
// PPv2 parse state on its own goroutine (spec §4.3). Accept never reads.
type Listener struct {
	inner   net.Listener
	cfg     Config
	trusted map[netip.Addr]struct{}
	c       counters

	mu   sync.Mutex
	live map[*Conn]struct{} // trusted connections not yet closed

	// peerFor replaces the kernel peer; set only by tests.
	peerFor func(kernel netip.AddrPort) netip.AddrPort
}

// NewListener wraps inner with cfg.
func NewListener(inner net.Listener, cfg Config) *Listener {
	if cfg.HeaderTimeout <= 0 {
		cfg.HeaderTimeout = DefaultHeaderTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	trusted := make(map[netip.Addr]struct{}, len(cfg.Trusted))
	for _, a := range cfg.Trusted {
		trusted[a.Unmap()] = struct{}{}
	}
	return &Listener{
		inner:   inner,
		cfg:     cfg,
		trusted: trusted,
		live:    make(map[*Conn]struct{}),
	}
}

// Accept returns the next connection as a *Conn at once; it reads nothing.
// A trusted connection is registered for CloseTrusted until it is closed.
func (l *Listener) Accept() (net.Conn, error) {
	inner, err := l.inner.Accept()
	if err != nil {
		return nil, err
	}
	remote := inner.RemoteAddr()
	peer := addrPortOf(remote)
	if l.peerFor != nil {
		peer = l.peerFor(peer)
		remote = net.TCPAddrFromAddrPort(peer)
	}
	_, trusted := l.trusted[peer.Addr()]
	c := &Conn{
		inner:    inner,
		l:        l,
		peer:     peer,
		remote:   remote,
		trusted:  trusted,
		accepted: l.cfg.Now(),
	}
	if trusted {
		l.mu.Lock()
		l.live[c] = struct{}{}
		l.mu.Unlock()
	}
	return c, nil
}

// Close closes the inner listener. Accepted connections are not closed.
func (l *Listener) Close() error { return l.inner.Close() }

// Addr is the inner listener's address.
func (l *Listener) Addr() net.Addr { return l.inner.Addr() }

// CloseTrusted closes every live trusted connection, pending ones included,
// and returns how many it closed. Untrusted connections are left alone.
// Callers raise the barrier first, so a connection accepted after the
// snapshot resolves to no-client anyway (spec §4.7).
func (l *Listener) CloseTrusted() int {
	l.mu.Lock()
	conns := make([]*Conn, 0, len(l.live))
	for c := range l.live {
		conns = append(conns, c)
	}
	l.mu.Unlock()
	n := 0
	for _, c := range conns {
		if closed, _ := c.closeInner(); closed {
			n++
		}
	}
	return n
}

// Counters returns a copy of the listener's counters.
func (l *Listener) Counters() Counters { return l.c.snapshot() }

// NoteRefused counts one request refused on a no-client connection.
func (l *Listener) NoteRefused() { l.c.noClientRefused.Add(1) }

func (l *Listener) forget(c *Conn) {
	l.mu.Lock()
	delete(l.live, c)
	l.mu.Unlock()
}

// addrPortOf is the address and port of a, with an IPv4-mapped IPv6 address
// unmapped. Anything unparsable is the zero value, which is never trusted.
func addrPortOf(a net.Addr) netip.AddrPort {
	var ap netip.AddrPort
	switch t := a.(type) {
	case *net.TCPAddr:
		ap = t.AddrPort()
	case nil:
		return netip.AddrPort{}
	default:
		p, err := netip.ParseAddrPort(a.String())
		if err != nil {
			return netip.AddrPort{}
		}
		ap = p
	}
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}
