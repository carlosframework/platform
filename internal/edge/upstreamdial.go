package edge

import (
	"net"

	"github.com/carlosframework/platform/internal/upstreamguard"
)

// upstreamDialer is the dialer for a TCP upstream when no test dialer is set
// (hold.dialer nil, as in production): the plain net.Dialer the transports
// used before, behind upstreamguard, which refuses link-local and IMDS
// addresses after resolution and before connect. tcpProxy, multiProxy and
// the prober use it; unix sockets, backhaul hops and tunnels do not.
func upstreamDialer() *net.Dialer {
	return upstreamguard.Dialer(net.Dialer{})
}
