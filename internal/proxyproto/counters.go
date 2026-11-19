package proxyproto

import (
	"net/netip"
	"sync"
	"sync/atomic"
)

// Counters is a snapshot of one listener's counters since it was made
// (spec §4.5).
type Counters struct {
	// Proxied: trusted connections that resolved to StateProxied.
	Proxied uint64
	// NoClient: trusted connections that resolved to StateNoClient (LOCAL,
	// UNSPEC, no header, or a header completed while the barrier was up).
	NoClient uint64
	// NoClientRefused: requests refused on a no-client connection, counted
	// by the caller through NoteRefused.
	NoClientRefused uint64
	// Ignored: untrusted connections whose well-formed header was consumed
	// and ignored.
	Ignored uint64
	// IgnoredPrivate: the Ignored ones whose peer is an RFC 1918 address,
	// most likely an NLB node missing from Trusted.
	IgnoredPrivate uint64
	// MarkerTrusted: trusted headers whose source is in Config.Marker.
	MarkerTrusted uint64
	// Malformed: headers refused (bad header, or an unusable source on a
	// trusted connection).
	Malformed uint64
	// Timeout: trusted connections that started a header (sent at least
	// one byte) but did not complete it by the deadline.
	Timeout uint64
	// Idle: trusted connections that sent no byte at all before the header
	// deadline. A load balancer sends its PROXY header with the client's
	// first bytes, so an idle client connection (a browser preconnect) is
	// closed here, exactly as ReadHeaderTimeout closes an idle direct one.
	// Counted apart from Timeout because it is ordinary traffic, not a fault.
	Idle uint64
	// ProxiedByNode splits Proxied by the trusted peer address.
	ProxiedByNode map[netip.Addr]uint64
}

type counters struct {
	proxied         atomic.Uint64
	noClient        atomic.Uint64
	noClientRefused atomic.Uint64
	ignored         atomic.Uint64
	ignoredPrivate  atomic.Uint64
	markerTrusted   atomic.Uint64
	malformed       atomic.Uint64
	timeout         atomic.Uint64
	idle            atomic.Uint64

	mu     sync.Mutex
	byNode map[netip.Addr]uint64
}

func (c *counters) addProxied(node netip.Addr) {
	c.proxied.Add(1)
	c.mu.Lock()
	if c.byNode == nil {
		c.byNode = make(map[netip.Addr]uint64)
	}
	c.byNode[node]++
	c.mu.Unlock()
}

func (c *counters) snapshot() Counters {
	s := Counters{
		Proxied:         c.proxied.Load(),
		NoClient:        c.noClient.Load(),
		NoClientRefused: c.noClientRefused.Load(),
		Ignored:         c.ignored.Load(),
		IgnoredPrivate:  c.ignoredPrivate.Load(),
		MarkerTrusted:   c.markerTrusted.Load(),
		Malformed:       c.malformed.Load(),
		Timeout:         c.timeout.Load(),
		Idle:            c.idle.Load(),
	}
	c.mu.Lock()
	s.ProxiedByNode = make(map[netip.Addr]uint64, len(c.byNode))
	for k, v := range c.byNode {
		s.ProxiedByNode[k] = v
	}
	c.mu.Unlock()
	return s
}
