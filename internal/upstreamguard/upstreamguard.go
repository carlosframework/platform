// Package upstreamguard refuses connections to link-local addresses and the
// AWS instance metadata service. Every dial to a route's TCP upstream (the
// edge's proxies and prober, the activator's wake health check, the host's
// readiness checks) goes through Dialer, so an upstream of 169.254.169.254,
// or a name resolving to it, is never connected. It imports only the
// standard library.
package upstreamguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
)

// ErrLinkLocal is the dial error for a refused destination.
var ErrLinkLocal = errors.New("upstreamguard: refusing a link-local upstream address")

// refused are the destinations no upstream may have: 169.254.0.0/16 and
// fe80::/10 (link-local, IMDS's IPv4 address among them) and fd00:ec2::254,
// IMDS's IPv6 address, which is not link-local.
var refused = []netip.Prefix{
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
}

// Control is a net.Dialer Control hook. The dialer calls it with the
// address it has already resolved, after creating the socket and before
// connecting it, so a refusal means nothing was connected, and a name is
// judged by what it resolved to rather than how it is spelled. IPv4-mapped
// IPv6 is unmapped first. An address that is not ip:port (a unix socket
// path) is let through.
func Control(network, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil
	}
	ip := ap.Addr().WithZone("").Unmap()
	for _, p := range refused {
		if p.Contains(ip) {
			return fmt.Errorf("%w: %s %s", ErrLinkLocal, network, address)
		}
	}
	return nil
}

// Dialer returns a copy of base with Control in front of base's own hook:
// Timeout, KeepAlive, Resolver and the rest are kept. A base ControlContext
// (which net.Dialer prefers over Control) is chained the same way.
func Dialer(base net.Dialer) *net.Dialer {
	d := base
	switch {
	case base.ControlContext != nil:
		next := base.ControlContext
		d.ControlContext = func(ctx context.Context, network, address string, c syscall.RawConn) error {
			if err := Control(network, address, c); err != nil {
				return err
			}
			return next(ctx, network, address, c)
		}
	case base.Control != nil:
		next := base.Control
		d.Control = func(network, address string, c syscall.RawConn) error {
			if err := Control(network, address, c); err != nil {
				return err
			}
			return next(network, address, c)
		}
	default:
		d.Control = Control
	}
	return &d
}
