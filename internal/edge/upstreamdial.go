package edge

import (
	"net"
	"time"

	"github.com/carlosframework/platform/internal/upstreamguard"
)

// upstreamDialer is the dialer for a TCP upstream when no test dialer is set
// (hold.dialer nil, as in production): the plain net.Dialer the transports
// used before, behind upstreamguard, which refuses link-local and IMDS
// addresses after resolution and before connect. multiProxy and the prober
// use it; tcpProxy uses tcpUpstreamDialer; unix sockets, backhaul hops and
// tunnels use neither. multiProxy bounds each dial with a context deadline
// (multiDialTimeout). The prober's dial is still unbounded: its
// http.Client.Timeout and ResponseHeaderTimeout do not reach the dial,
// since net/http strips the request's deadline before dialing. Bounding it
// is follow-up work.
func upstreamDialer() *net.Dialer {
	return upstreamguard.Dialer(net.Dialer{})
}

// tcpUpstreamDialTimeout and tcpUpstreamKeepAlive are tcpProxy's dial
// settings. Its transport has no other bound on a connect, so without a
// Timeout a black-holed remote upstream holds the request, its goroutine
// and the client's connection for the kernel's connect timeout (about two
// minutes on Linux) before the 502. The values are net/http's
// DefaultTransport dialer, the same the activator's wake health check uses
// on these route addrs (waitHealthyAddr): a real handshake finishes far
// inside 30 s, so nothing that connects today stops connecting.
const (
	tcpUpstreamDialTimeout = 30 * time.Second
	tcpUpstreamKeepAlive   = 30 * time.Second
)

// tcpUpstreamDialer is upstreamDialer with tcpProxy's connect bound and
// keep-alive: still behind upstreamguard, so the link-local refusal holds.
func tcpUpstreamDialer() *net.Dialer {
	return upstreamguard.Dialer(net.Dialer{Timeout: tcpUpstreamDialTimeout, KeepAlive: tcpUpstreamKeepAlive})
}
