// Package egressaddr holds the rules for an operator-granted egress allow
// (#328, spec 2026-10-21-instance-sizes-and-egress-design §4.1): the one
// rule set the console door applies when an operator grants an address and
// root applies again on the box before it writes the allow.
//
// An allow re-opens one address the instance fence closes. So an allow must
// be a single address, inside the fence (a public address is already
// reachable), and never one of the classes no tenant may reach from any
// box: loopback, unspecified, link-local, the metadata service, multicast,
// the reserved ranges and the NAT64 prefix.
//
// FenceDeny is the fence itself, the IPAddressDeny= line the instance unit
// templates write. internal/host's TestInstanceFenceIsEgressaddrFenceDeny
// pins the two to one list, so a range added to the fence is at once a
// range an allow may fall inside.
//
// The package is a leaf: pure Go, no imports from the platform. It does not
// call internal/instancectl's ResolverAllowed (root's package); the
// refusals it shares with it (loopback, unspecified, the two metadata
// addresses, link-local) are mirrored here, not called.
package egressaddr

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// MaxAllow is the most addresses one app may be granted.
const MaxAllow = 8

// Refusal text. A person reads these at the door and in root's report.
const (
	msgEmpty       = "an address is empty"
	msgRange       = "%q is a range. allow single addresses only"
	msgPort        = "%q has a port. an allow opens an address, never a port"
	msgZone        = "%q has a zone. name the address without it"
	msgNotAddr     = "%q is not an IP address"
	msgLoopback    = "%s is a loopback address"
	msgUnspecified = "%s is the unspecified address"
	msgMetadata    = "%s is the cloud metadata service"
	msgLinkLocal   = "%s is link-local"
	msgMulticast   = "%s is a multicast address"
	msgReserved    = "%s is in %s, a reserved range"
	msgNAT64       = "%s is in the NAT64 prefix 64:ff9b::/96, which reaches any IPv4 address"
	msgPublic      = "%s is a public address and is already reachable. no allow is needed"
	msgTooMany     = "at most %d addresses per app (%d given)"
)

// FenceDeny is the instance fence: the IPAddressDeny= line of the instance
// unit templates, in its order, with systemd's "localhost" and "multicast"
// expanded the way systemd expands them.
var FenceDeny = mustPrefixes(
	"127.0.0.0/8", "::1/128", // localhost
	"224.0.0.0/4", "ff00::/8", // multicast
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "169.254.0.0/16", "169.254.169.254/32",
	"172.16.0.0/12", "192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "240.0.0.0/4",
	"64:ff9b::/96", "fc00::/7", "fd00:ec2::254/128", "fe80::/10", "fec0::/10",
)

var (
	// The cloud metadata service's two addresses (as ResolverAllowed).
	metadataV4 = netip.MustParseAddr("169.254.169.254")
	metadataV6 = netip.MustParseAddr("fd00:ec2::254")

	// reserved is the part of the fence no allow may open: ranges that are
	// not a private network a tenant's service could sit on.
	reserved = mustPrefixes("0.0.0.0/8", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4", "fec0::/10")

	// nat64 maps to any IPv4 address, the fence's private ranges included.
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
)

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// Parse reads one address as an operator writes it: surrounding space
// trimmed, a single address with no range, port or zone, and an
// IPv4-mapped IPv6 address unmapped to IPv4.
func Parse(s string) (netip.Addr, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Addr{}, errors.New(msgEmpty)
	}
	if strings.Contains(s, "/") {
		return netip.Addr{}, fmt.Errorf(msgRange, s)
	}
	if _, err := netip.ParseAddrPort(s); err == nil {
		return netip.Addr{}, fmt.Errorf(msgPort, s)
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, fmt.Errorf(msgNotAddr, s)
	}
	if a.Zone() != "" {
		return netip.Addr{}, fmt.Errorf(msgZone, s)
	}
	return a.Unmap(), nil
}

// Allowed reports why a may not be granted, or nil if it may: it is inside
// FenceDeny and in none of the classes refused anywhere.
func Allowed(a netip.Addr) error {
	a = a.Unmap()
	switch {
	case !a.IsValid():
		return fmt.Errorf(msgNotAddr, a.String())
	case a.IsLoopback():
		return fmt.Errorf(msgLoopback, a)
	case a.IsUnspecified():
		return fmt.Errorf(msgUnspecified, a)
	case a == metadataV4, a == metadataV6:
		return fmt.Errorf(msgMetadata, a)
	case a.IsLinkLocalUnicast():
		return fmt.Errorf(msgLinkLocal, a)
	case a.IsMulticast():
		return fmt.Errorf(msgMulticast, a)
	}
	for _, p := range reserved {
		if p.Contains(a) {
			return fmt.Errorf(msgReserved, a, p)
		}
	}
	if nat64.Contains(a) {
		return fmt.Errorf(msgNAT64, a)
	}
	for _, p := range FenceDeny {
		if p.Contains(a) {
			return nil
		}
	}
	return fmt.Errorf(msgPublic, a)
}

// Normalize turns an operator's list into the stored form: every
// non-empty entry parsed and allowed, duplicates collapsed, sorted (IPv4
// before IPv6), at most MaxAllow after the collapse, each in its
// canonical text. An empty result is nil. The first refused entry is the
// error.
func Normalize(in []string) ([]string, error) {
	seen := map[netip.Addr]bool{}
	var addrs []netip.Addr
	for _, s := range in {
		if strings.TrimSpace(s) == "" {
			continue
		}
		a, err := Parse(s)
		if err != nil {
			return nil, err
		}
		if err := Allowed(a); err != nil {
			return nil, err
		}
		if !seen[a] {
			seen[a] = true
			addrs = append(addrs, a)
		}
	}
	if len(addrs) > MaxAllow {
		return nil, fmt.Errorf(msgTooMany, MaxAllow, len(addrs))
	}
	if len(addrs) == 0 {
		return nil, nil
	}
	slices.SortFunc(addrs, netip.Addr.Compare)
	out := make([]string, len(addrs))
	for i, a := range addrs {
		out[i] = a.String()
	}
	return out, nil
}
