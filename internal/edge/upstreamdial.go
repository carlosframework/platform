package edge

import (
	"net"
	"time"

	"github.com/carlosframework/platform/internal/upstreamguard"
)

// upstreamDialer is the dialer for a TCP upstream when no test dialer is set
// (hold.dialer nil, as in production): the plain net.Dialer the transports
// used before, behind upstreamguard, which refuses link-local and IMDS
// addresses after resolution and before connect. multiProxy uses it, and
// bounds each dial with a context deadline (multiDialTimeout); tcpProxy
// uses tcpUpstreamDialer and the prober probeDialer, which carry their own
// connect bounds; unix sockets, backhaul hops and tunnels use none of them.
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

// probeDialer is the prober's dialer when no test dialer is set: base (a
// plain net.Dialer in production) with a connect bound of the probe
// timeout, behind upstreamguard, so the link-local refusal holds. The
// bound has to be on the dialer: the prober's http.Client.Timeout and
// ResponseHeaderTimeout end the request, but net/http dials outside the
// request's deadline, so without it every tick against a black-holed
// upstream leaves a dial behind for the kernel's connect timeout (about
// two minutes on Linux). The probe timeout is the right size because the
// spec gives a whole probe, connect through body, that long (probeTimeout,
// 2 s): a connect that takes longer has already failed its probe.
func probeDialer(base net.Dialer, timeout time.Duration) *net.Dialer {
	base.Timeout = timeout
	return upstreamguard.Dialer(base)
}
