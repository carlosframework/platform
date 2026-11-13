package proxyproto

import "net/netip"

// withPeer makes the listener see f(kernel peer) as each accepted
// connection's peer, for trust and counters, so a test on loopback can
// play an NLB node or a private-address client. Set it before Accept.
func (l *Listener) withPeer(f func(kernel netip.AddrPort) netip.AddrPort) *Listener {
	l.peerFor = f
	return l
}
