package egressaddr

import (
	"fmt"
	"net/netip"
	"reflect"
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
	if _, err := Normalize(nine); err == nil || !strings.Contains(err.Error(), "at most 8 addresses per app (9 given)") {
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
