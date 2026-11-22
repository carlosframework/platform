// Package egressaddr holds the rules for an operator-granted egress allow
// (#328, spec 2026-10-21-instance-sizes-and-egress-design §4.1): the one
// rule set the console door applies when an operator grants an address and
// root applies again on the box before it writes the allow.
//
// An allow re-opens an address, or a range of addresses, the instance fence
// closes. An entry is a single address or a prefix (#1357). It must lie
// wholly inside the fence (a public address is already reachable) and hold
// none of the classes no tenant may reach from any box: loopback,
// unspecified, link-local, the metadata service, multicast, the reserved
// ranges and the NAT64 prefix. A prefix is allowed exactly when every
// address in it would be allowed alone, checked on the prefix, not by
// enumeration, and it is no wider than MinPrefixV4 or MinPrefixV6.
//
// A single address is stored as the bare address, so a list of singles
// reads the same as before prefixes. Parse stays the single-address
// reader for callers that need one address and refuses a prefix.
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

// MaxAllow is the most entries one app may be granted. A prefix counts as
// one entry.
const MaxAllow = 8

// The widest prefix an entry may be: /16 is the largest AWS VPC, /48 a ULA
// site prefix (RFC 4193).
const (
	MinPrefixV4 = 16
	MinPrefixV6 = 48
)

// Refusal text. A person reads these at the door and in root's report.
const (
	msgEmpty       = "an address is empty"
	msgRange       = "%q is a range. allow single addresses only"
	msgPort        = "%q has a port. an allow opens an address, never a port"
	msgZone        = "%q has a zone. name the address without it"
	msgNotAddr     = "%q is not an IP address"
	msgLoopback    = "%s is loopback"
	msgUnspecified = "%s is the unspecified address"
	msgMetadata    = "%s would reach the cloud metadata service"
	msgLinkLocal   = "%s is link-local"
	msgMulticast   = "%s is multicast"
	msgReserved    = "%s is in or overlaps %s, a reserved range"
	msgNAT64       = "%s is in the NAT64 prefix 64:ff9b::/96, which reaches any IPv4 address"
	msgPublic      = "%s is a public address and is already reachable. no allow is needed"
	msgTooMany     = "at most %d entries per app (%d given)"
	msgHostBits    = "%q has host bits set. write it as %s"
	msgWide        = "%s is wider than /%d. allow at most a /%d"
	msgNotPrivate  = "%s is not wholly inside a private range"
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
	// The classes a prefix may not overlap, as Allowed's net/netip tests
	// read them.
	loopback  = mustPrefixes("127.0.0.0/8", "::1/128")
	linkLocal = mustPrefixes("169.254.0.0/16", "fe80::/10")
	multicast = mustPrefixes("224.0.0.0/4", "ff00::/8")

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

// ParseEntry reads one entry as an operator writes it: surrounding space
// trimmed, a single address (as Parse reads it) or a prefix a/n with no
// host bits set, port or zone. A single address becomes its full-length
// prefix. An IPv4-mapped IPv6 prefix is refused.
func ParseEntry(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	slash := strings.LastIndex(s, "/")
	if slash < 0 {
		a, err := Parse(s)
		if err != nil {
			return netip.Prefix{}, err
		}
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	if strings.Contains(s[slash:], ":") {
		return netip.Prefix{}, fmt.Errorf(msgPort, s)
	}
	if strings.Contains(s, "%") {
		return netip.Prefix{}, fmt.Errorf(msgZone, s)
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || p.Addr().Is4In6() {
		return netip.Prefix{}, fmt.Errorf(msgNotAddr, s)
	}
	if m := p.Masked(); m != p {
		return netip.Prefix{}, fmt.Errorf(msgHostBits, s, m)
	}
	return p, nil
}

// AllowedPrefix reports why p may not be granted, or nil if it may. A
// full-length prefix is the single address and gets Allowed's answer. A
// wider one must be no wider than the minimum length, lie wholly inside
// one FenceDeny range, and overlap none of the refused classes, so every
// address in it would pass Allowed.
func AllowedPrefix(p netip.Prefix) error {
	if !p.IsValid() || (p.Addr().Is4In6() && !p.IsSingleIP()) {
		return fmt.Errorf(msgNotAddr, p.String())
	}
	if p.IsSingleIP() {
		return Allowed(p.Addr())
	}
	if m := p.Masked(); m != p {
		return fmt.Errorf(msgHostBits, p.String(), m)
	}
	minBits := MinPrefixV6
	if p.Addr().Is4() {
		minBits = MinPrefixV4
	}
	if p.Bits() < minBits {
		return fmt.Errorf(msgWide, p, minBits, minBits)
	}
	inside := false
	for _, f := range FenceDeny {
		if f.Bits() <= p.Bits() && f.Contains(p.Addr()) {
			inside = true
			break
		}
	}
	if !inside {
		return fmt.Errorf(msgNotPrivate, p)
	}
	// Link-local before metadata: a link-local prefix holding the
	// metadata address reads better as link-local.
	switch {
	case overlapsAny(p, loopback):
		return fmt.Errorf(msgLoopback, p)
	case overlapsAny(p, linkLocal):
		return fmt.Errorf(msgLinkLocal, p)
	case p.Contains(metadataV4), p.Contains(metadataV6):
		return fmt.Errorf(msgMetadata, p)
	case overlapsAny(p, multicast):
		return fmt.Errorf(msgMulticast, p)
	}
	for _, r := range reserved {
		if r.Overlaps(p) {
			return fmt.Errorf(msgReserved, p, r)
		}
	}
	if nat64.Overlaps(p) {
		return fmt.Errorf(msgNAT64, p)
	}
	// Unspecified is inside 0.0.0.0/8 (reserved) for IPv4 and outside
	// the fence for IPv6, so it is refused above; kept for the rule set.
	if p.Contains(netip.IPv4Unspecified()) || p.Contains(netip.IPv6Unspecified()) {
		return fmt.Errorf(msgUnspecified, p)
	}
	return nil
}

func overlapsAny(p netip.Prefix, ps []netip.Prefix) bool {
	for _, q := range ps {
		if q.Overlaps(p) {
			return true
		}
	}
	return false
}

// Normalize turns an operator's list into the stored form: every
// non-empty entry parsed and allowed, exact duplicates collapsed (an entry
// inside another is kept), sorted by address then prefix length (IPv4
// before IPv6), at most MaxAllow after the collapse. A full-length prefix
// is stored as the bare address, any other as its canonical prefix text.
// An empty result is nil. The first refused entry is the error.
func Normalize(in []string) ([]string, error) {
	seen := map[netip.Prefix]bool{}
	var entries []netip.Prefix
	for _, s := range in {
		if strings.TrimSpace(s) == "" {
			continue
		}
		p, err := ParseEntry(s)
		if err != nil {
			return nil, err
		}
		if err := AllowedPrefix(p); err != nil {
			return nil, err
		}
		if !seen[p] {
			seen[p] = true
			entries = append(entries, p)
		}
	}
	if len(entries) > MaxAllow {
		return nil, fmt.Errorf(msgTooMany, MaxAllow, len(entries))
	}
	if len(entries) == 0 {
		return nil, nil
	}
	slices.SortFunc(entries, ComparePrefix)
	out := make([]string, len(entries))
	for i, p := range entries {
		out[i] = EntryString(p)
	}
	return out, nil
}

// ComparePrefix is the stored order: by address (IPv4 before IPv6), then
// by prefix length, so 10.0.64.0/20 comes before 10.0.64.0.
func ComparePrefix(a, b netip.Prefix) int {
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c
	}
	return a.Bits() - b.Bits()
}

// EntryString is p's stored form: a full-length prefix as the bare
// address, any other as its canonical prefix text.
func EntryString(p netip.Prefix) string {
	if p.IsSingleIP() {
		return p.Addr().String()
	}
	return p.String()
}
