package ratelimit

import "net/netip"

// ClientKey maps a client address to the key the limiter counts it under: the
// address itself for IPv4 (an IPv4-mapped IPv6 address counts as IPv4), and
// the /64 for IPv6, since one subscriber normally holds a whole /64 and could
// otherwise take a fresh address per request. It reports false when ip does
// not parse.
func ClientKey(ip string) (netip.Prefix, bool) {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return netip.Prefix{}, false
	}
	a = a.Unmap().WithZone("")
	bits := 64
	if a.Is4() {
		bits = 32
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return netip.Prefix{}, false
	}
	return p, true
}
