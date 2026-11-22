package egressaddr

import (
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// allowed is every class of address an operator may open: RFC 1918,
// CGNAT, ULA, and a ULA neighbour of the metadata address.
var allowed = []string{"10.0.5.20", "100.64.0.9", "172.16.3.4", "192.168.1.10", "fd00:5::20", "fc00::1", "fd00:ec2::253"}

func TestParseRefusesNonAddresses(t *testing.T) {
	for in, want := range map[string]string{
		"":                "an address is empty",
		"   ":             "an address is empty",
		"10.0.5.0/24":     "is a range",
		"10.0.5.20:5432":  "has a port",
		"[fd00:5::20]:80": "has a port",
		"fe80::1%eth0":    "has a zone",
		"db.example.com":  "is not an IP address",
		"010.0.5.20":      "is not an IP address",
	} {
		a, err := Parse(in)
		if err == nil {
			t.Errorf("Parse(%q) = %s, want an error containing %q", in, a, want)
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%q) error %q, want it to contain %q", in, err, want)
		}
	}
}

func TestParseUnmapsAndCanonicalizes(t *testing.T) {
	for in, want := range map[string]string{
		"::ffff:10.0.5.20": "10.0.5.20",
		" 10.0.5.20 ":      "10.0.5.20",
		"FD00:5::20":       "fd00:5::20",
	} {
		a, err := Parse(in)
		if err != nil {
			t.Errorf("Parse(%q): %v", in, err)
			continue
		}
		if a.String() != want {
			t.Errorf("Parse(%q) = %s, want %s", in, a, want)
		}
	}
	if a, _ := Parse("::ffff:10.0.5.20"); !a.Is4() {
		t.Errorf("Parse(::ffff:10.0.5.20) = %s, not unmapped to IPv4", a)
	}
}

func TestAllowedRefusesEveryClass(t *testing.T) {
	refused := map[string]string{
		"127.0.0.1": "loopback", "::1": "loopback", "0.0.0.0": "unspecified", "::": "unspecified",
		"169.254.169.254": "metadata", "fd00:ec2::254": "metadata", "169.254.1.1": "link-local",
		"fe80::1": "link-local", "224.0.0.1": "multicast", "ff02::1": "multicast",
		"0.1.2.3": "reserved", "192.0.0.8": "reserved", "198.18.0.1": "reserved", "240.0.0.1": "reserved",
		"255.255.255.255": "reserved", "fec0::1": "reserved", "64:ff9b::a00:514": "NAT64",
		"8.8.8.8": "already reachable", "2001:db8::1": "already reachable",
	}
	for in, want := range refused {
		err := Allowed(netip.MustParseAddr(in))
		if err == nil {
			t.Errorf("Allowed(%s) = nil, want an error containing %q", in, want)
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Allowed(%s) error %q, want it to contain %q", in, err, want)
		}
	}
	for _, in := range allowed {
		if err := Allowed(netip.MustParseAddr(in)); err != nil {
			t.Errorf("Allowed(%s) = %v, want nil", in, err)
		}
	}
}

// Allowed's last rule, read the other way round: nothing it lets through
// lies outside the fence the templates write.
func TestEveryAllowedAddressIsInsideTheFence(t *testing.T) {
	for _, in := range allowed {
		a := netip.MustParseAddr(in)
		inside := false
		for _, p := range FenceDeny {
			if p.Contains(a) {
				inside = true
				break
			}
		}
		if !inside {
			t.Errorf("%s is allowed but no FenceDeny prefix contains it", in)
		}
	}
}

func TestNormalize(t *testing.T) {
	got, err := Normalize([]string{"fd00:5::20", "10.0.5.20", "10.0.5.20", ""})
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if want := []string{"10.0.5.20", "fd00:5::20"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Normalize = %q, want %q", got, want)
	}
	for _, in := range [][]string{nil, {""}} {
		got, err := Normalize(in)
		if got != nil || err != nil {
			t.Errorf("Normalize(%q) = %q, %v; want nil, nil", in, got, err)
		}
	}
	var nine []string
	for i := 1; i <= 9; i++ {
		nine = append(nine, fmt.Sprintf("10.0.5.%d", i))
	}
	if _, err := Normalize(nine); err == nil || !strings.Contains(err.Error(), "at most 8 entries per app (9 given)") {
		t.Errorf("Normalize(nine) error %v, want the cap", err)
	}
	// The cap counts after the dedupe: eight addresses given twice each fit.
	if got, err := Normalize(append(nine[:8:8], nine[:8]...)); err != nil || len(got) != MaxAllow {
		t.Errorf("Normalize(eight twice) = %q, %v; want eight and no error", got, err)
	}
	if _, err := Normalize([]string{"10.0.5.20", "8.8.8.8"}); err == nil || !strings.Contains(err.Error(), "8.8.8.8 is a public address") {
		t.Errorf("Normalize with a public address error %v, want it refused", err)
	}
}

// acceptedEntries are entries an operator may grant, each with its
// stored form.
var acceptedEntries = map[string]string{
	"10.0.64.0/20":   "10.0.64.0/20",
	"10.0.0.0/16":    "10.0.0.0/16",
	"172.16.0.0/16":  "172.16.0.0/16",
	"192.168.0.0/16": "192.168.0.0/16",
	"100.64.0.0/16":  "100.64.0.0/16",
	"fd00:5::/64":    "fd00:5::/64",
	"fd00:5::/48":    "fd00:5::/48",
	"10.0.5.20/32":   "10.0.5.20",
	"fd00:5::20/128": "fd00:5::20",
	"10.0.5.20":      "10.0.5.20",
	" fd00:5::20 ":   "fd00:5::20",
}

func TestEntriesAccepted(t *testing.T) {
	for in, want := range acceptedEntries {
		got, err := Normalize([]string{in})
		if err != nil {
			t.Errorf("Normalize(%q): %v", in, err)
			continue
		}
		if len(got) != 1 || got[0] != want {
			t.Errorf("Normalize(%q) = %q, want [%s]", in, got, want)
		}
	}
}

func TestEntriesRefused(t *testing.T) {
	for in, want := range map[string]string{
		"10.0.0.0/8":          "10.0.0.0/8 is wider than /16. allow at most a /16",
		"10.0.0.0/15":         "10.0.0.0/15 is wider than /16. allow at most a /16",
		"fd00::/47":           "fd00::/47 is wider than /48. allow at most a /48",
		"10.0.64.5/20":        `"10.0.64.5/20" has host bits set. write it as 10.0.64.0/20`,
		"169.254.0.0/16":      "169.254.0.0/16 is link-local",
		"169.254.169.0/24":    "169.254.169.0/24 is link-local",
		"fd00:ec2::/48":       "fd00:ec2::/48 would reach the cloud metadata service",
		"64:ff9b::/96":        "64:ff9b::/96 is in the NAT64 prefix 64:ff9b::/96, which reaches any IPv4 address",
		"198.18.0.0/16":       "198.18.0.0/16 is in or overlaps 198.18.0.0/15, a reserved range",
		"8.8.8.0/24":          "8.8.8.0/24 is not wholly inside a private range",
		"0.0.0.0/16":          "0.0.0.0/16 is in or overlaps 0.0.0.0/8, a reserved range",
		"224.0.0.0/16":        "224.0.0.0/16 is multicast",
		"127.0.0.0/16":        "127.0.0.0/16 is loopback",
		"fe80::/64":           "fe80::/64 is link-local",
		"10.0.64.0/20:5432":   `"10.0.64.0/20:5432" has a port. an allow opens an address, never a port`,
		"::ffff:10.0.0.0/112": `"::ffff:10.0.0.0/112" is not an IP address`,
		"10.0.0.0/16%eth0":    "has a zone",
		"10.0.0.0/33":         "is not an IP address",
		"10.0.0.0/":           "is not an IP address",
		"fd00:5::/129":        "is not an IP address",
		"172.16.0.0/12":       "172.16.0.0/12 is wider than /16",
		"fec0::/48":           "fec0::/48 is in or overlaps fec0::/10, a reserved range",
		"2001:db8::/48":       "2001:db8::/48 is not wholly inside a private range",
		"8.8.8.8/32":          "8.8.8.8 is a public address",
		"169.254.169.254/32":  "169.254.169.254 would reach the cloud metadata service",
	} {
		got, err := Normalize([]string{in})
		if err == nil {
			t.Errorf("Normalize(%q) = %q, want an error containing %q", in, got, want)
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Normalize(%q) error %q, want it to contain %q", in, err, want)
		}
	}
}

func TestParseEntryUnmapsAndKeepsParseStrict(t *testing.T) {
	p, err := ParseEntry("::ffff:10.0.5.20")
	if err != nil || p != netip.MustParsePrefix("10.0.5.20/32") {
		t.Errorf("ParseEntry(::ffff:10.0.5.20) = %s, %v; want 10.0.5.20/32", p, err)
	}
	if _, err := ParseEntry(""); err == nil || err.Error() != "an address is empty" {
		t.Errorf("ParseEntry(\"\") error %v, want empty", err)
	}
	// Parse stays the single-address reader: an old box refuses a range.
	if _, err := Parse("10.0.64.0/20"); err == nil || !strings.Contains(err.Error(), "is a range") {
		t.Errorf("Parse(10.0.64.0/20) error %v, want the range refusal", err)
	}
}

func TestNormalizeSortsAndDedupsEntries(t *testing.T) {
	got, err := Normalize([]string{"fd00:5::/64", "10.0.64.0", "10.0.64.0/20", "10.0.64.0/20", "10.0.64.0/32"})
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if want := []string{"10.0.64.0/20", "10.0.64.0", "fd00:5::/64"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Normalize = %q, want %q", got, want)
	}
	got, err = Normalize([]string{"10.0.64.0", "10.0.64.0/20", "10.0.64.0/20"})
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if want := []string{"10.0.64.0/20", "10.0.64.0"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Normalize = %q, want %q", got, want)
	}
}

func TestNormalizeCountsPrefixesAsEntries(t *testing.T) {
	var nine []string
	for i := 1; i <= 9; i++ {
		nine = append(nine, fmt.Sprintf("10.%d.0.0/16", i))
	}
	if _, err := Normalize(nine); err == nil || !strings.Contains(err.Error(), "at most 8 entries per app (9 given)") {
		t.Errorf("Normalize(nine prefixes) error %v, want the cap", err)
	}
	if got, err := Normalize(nine[:8]); err != nil || len(got) != MaxAllow {
		t.Errorf("Normalize(eight prefixes) = %q, %v; want eight and no error", got, err)
	}
}

// lastAddr is the highest address in p.
func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

// AllowedPrefix agrees with Allowed at the edges: an accepted prefix's
// first and last addresses would each be accepted alone.
func TestAcceptedPrefixEdgesPassAllowed(t *testing.T) {
	for in := range acceptedEntries {
		p, err := ParseEntry(in)
		if err != nil {
			t.Fatalf("ParseEntry(%q): %v", in, err)
		}
		if err := AllowedPrefix(p); err != nil {
			t.Fatalf("AllowedPrefix(%s): %v", p, err)
		}
		for _, a := range []netip.Addr{p.Addr(), lastAddr(p)} {
			if err := Allowed(a); err != nil {
				t.Errorf("%s is accepted but its edge %s is not: %v", p, a, err)
			}
		}
	}
}

// Parse is the single-address reader an old box's code shape still uses:
// it refuses every prefix form, a full-length one included, so an old
// box's Validate fails on a prefix and never reads it as an address.
func TestParseRefusesEveryPrefixForm(t *testing.T) {
	for _, in := range []string{
		"10.0.64.0/20", "10.0.5.20/32", "10.0.64.5/20", " 10.0.64.0/20 ", "10.0.0.0/8",
		"fd00:5::/64", "fd00:5::20/128", "::ffff:10.0.5.20/128", "10.0.64.0/", "/20",
	} {
		if a, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %s, want a refusal", in, a)
		}
	}
}

// ComparePrefix is decision 6's order, and EntryString the stored form:
// the one definition Normalize, apppolicy.Validate and root share.
func TestComparePrefixAndEntryString(t *testing.T) {
	in := []string{"fd00:5::/64", "10.0.64.0", "fd00:5::", "10.0.64.0/20", "10.0.5.20", "10.0.64.0/24"}
	var ps []netip.Prefix
	for _, s := range in {
		p, err := ParseEntry(s)
		if err != nil {
			t.Fatal(err)
		}
		ps = append(ps, p)
	}
	slices.SortFunc(ps, ComparePrefix)
	var got []string
	for _, p := range ps {
		got = append(got, EntryString(p))
	}
	want := []string{"10.0.5.20", "10.0.64.0/20", "10.0.64.0/24", "10.0.64.0", "fd00:5::/64", "fd00:5::"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sorted = %q, want %q", got, want)
	}
	norm, err := Normalize(in)
	if err != nil || !reflect.DeepEqual(norm, want) {
		t.Errorf("Normalize = %q, %v; want %q", norm, err, want)
	}
}
