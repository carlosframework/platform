package egressaddr

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// IsName tells a host name from an address, prefix or address with a port.
func TestIsNameSeparatesNamesFromAddresses(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"10.0.0.1", false},
		{"10.0.0.0/16", false},
		{"fd00::1", false},
		{"[fd00::1]:80", false},
		{"10.0.0.1:80", false},
		{"fd00::zz", false}, // only hex before the last ':', so read as a bad address
		{"", false},
		{"   ", false},
		{"cache.example.com", true},
		{"Cache.Example.COM", true},
		{"abc.de", true}, // letters a-f count when there is no ':'
		{"*.example.com", true},
		{"redis.example.com:6379", true},
		{" cache.example.com ", true},
	} {
		if got := IsName(c.in); got != c.want {
			t.Errorf("IsName(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// ParseName lowercases, trims one trailing dot and accepts a plain host name.
func TestParseNameNormalizes(t *testing.T) {
	for in, want := range map[string]string{
		"cache.example.com":     "cache.example.com",
		"Cache.Example.COM":     "cache.example.com",
		"cache.example.com.":    "cache.example.com",
		"  cache.example.com  ": "cache.example.com",
		"a-b.c1.example.io":     "a-b.c1.example.io",
		"abc.de":                "abc.de",
	} {
		got, err := ParseName(in)
		if err != nil || got != want {
			t.Errorf("ParseName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

// ParseName refuses everything that is not a plain host name.
func TestParseNameRefuses(t *testing.T) {
	label63 := strings.Repeat("a", 63)
	label64 := strings.Repeat("a", 64)
	// 63+1+63+1+63+1+61 = 253 chars: the longest allowed.
	longOK := strings.Join([]string{label63, label63, label63, strings.Repeat("a", 61)}, ".")
	longBad := longOK + "a" // 254

	if got, err := ParseName(longOK); err != nil || got != longOK {
		t.Errorf("ParseName(253 chars) = %v, want accepted", err)
	}
	if got, err := ParseName(label63 + ".com"); err != nil || got == "" {
		t.Errorf("ParseName(63-char label) = %v, want accepted", err)
	}

	for _, c := range []struct {
		name, in, wantSub string
	}{
		{"port", "redis.example.com:6379", "never a port"},
		{"wildcard", "*.example.com", "wildcard"},
		{"single label", "localhost", "at least two labels"},
		{"label too long", label64 + ".com", "not a valid host name"},
		{"name too long", longBad, "not a valid host name"},
		{"leading hyphen", "-a.example.com", "not a valid host name"},
		{"trailing hyphen", "a-.example.com", "not a valid host name"},
		{"underscore", "a_b.example.com", "not a valid host name"},
		{"all-digit last label", "foo.123", "not a valid host name"},
		{"empty label", "a..example.com", "not a valid host name"},
		{"two trailing dots", "a.example.com..", "not a valid host name"},
		{"empty", "", "empty"},
		{"blank", "   ", "empty"},
		{"just a dot", ".", "not a valid host name"},
	} {
		got, err := ParseName(c.in)
		if err == nil {
			t.Errorf("%s: ParseName(%q) = %q, want an error", c.name, c.in, got)
			continue
		}
		if got != "" {
			t.Errorf("%s: ParseName(%q) returned %q beside an error", c.name, c.in, got)
		}
		if !strings.Contains(err.Error(), c.wantSub) {
			t.Errorf("%s: ParseName(%q) error = %q, want it to contain %q", c.name, c.in, err, c.wantSub)
		}
	}
}

// ValidStoredName accepts only the form ParseName returns unchanged.
func TestValidStoredNameIsParseNameFixedPoint(t *testing.T) {
	for in, want := range map[string]bool{
		"a.example.com":   true,
		"A.example.com":   false,
		"a.example.com.":  false,
		" a.example.com":  false,
		"a.example.com:1": false,
		"localhost":       false,
		"":                false,
	} {
		if got := ValidStoredName(in); got != want {
			t.Errorf("ValidStoredName(%q) = %v, want %v", in, got, want)
		}
	}
}

// NormalizeEntries splits addresses from names, each in its stored form.
func TestNormalizeEntriesSplitsAddressesAndNames(t *testing.T) {
	addrs, names, err := NormalizeEntries([]string{
		"10.0.4.0/24", " Cache.Example.com ", "10.0.40.96", "cache.example.com", "b.example.com", "", "  ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"10.0.4.0/24", "10.0.40.96"}; !slices.Equal(addrs, want) {
		t.Errorf("addrs = %q, want %q", addrs, want)
	}
	if want := []string{"b.example.com", "cache.example.com"}; !slices.Equal(names, want) {
		t.Errorf("names = %q, want %q", names, want)
	}
}

// NormalizeEntries sorts addresses as Normalize does, whatever the input order.
func TestNormalizeEntriesAddressOrderMatchesNormalize(t *testing.T) {
	in := []string{"10.0.64.0/20", "10.0.64.0", "fd00:5::/64", "10.0.5.21"}
	want, err := Normalize(in)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := NormalizeEntries(append([]string{"z.example.com"}, in...))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("addrs = %q, want Normalize's %q", got, want)
	}
}

// Names count toward MaxAllow together with addresses.
func TestNormalizeEntriesCountsNamesTowardTheCap(t *testing.T) {
	nine := []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4", "10.0.0.5",
		"a.example.com", "b.example.com", "c.example.com", "d.example.com"}
	_, _, err := NormalizeEntries(nine)
	if err == nil || !strings.Contains(err.Error(), "at most 8") {
		t.Fatalf("9 entries: err = %v, want one saying at most 8", err)
	}
	addrs, names, err := NormalizeEntries(nine[:8])
	if err != nil || len(addrs) != 5 || len(names) != 3 {
		t.Fatalf("8 entries: addrs=%q names=%q err=%v, want 5 addresses and 3 names", addrs, names, err)
	}
	// A repeated name is one entry.
	rep := append(slices.Clone(nine[:8]), "A.example.com")
	if _, _, err := NormalizeEntries(rep); err != nil {
		t.Errorf("a repeated name must collapse, got %v", err)
	}
}

// NormalizeEntries reports the first refused entry, address or name.
func TestNormalizeEntriesReportsRefusals(t *testing.T) {
	_, _, err := NormalizeEntries([]string{"a.example.com", "8.8.8.8"})
	if err == nil || !strings.Contains(err.Error(), "8.8.8.8") {
		t.Errorf("bad address: err = %v, want one naming 8.8.8.8", err)
	}
	_, _, err = NormalizeEntries([]string{"10.0.0.1", "redis.example.com:6379"})
	if err == nil || !strings.Contains(err.Error(), "never a port") {
		t.Errorf("name with a port: err = %v, want never a port", err)
	}
	_, _, err = NormalizeEntries([]string{"*.example.com"})
	if err == nil || !strings.Contains(err.Error(), "wildcard") {
		t.Errorf("wildcard: err = %v, want a wildcard refusal", err)
	}
	_, _, err = NormalizeEntries([]string{"localhost1x"})
	if err == nil {
		t.Errorf("a one-label name must be refused")
	}
}

// NormalizeEntries of nothing is nil, nil, nil.
func TestNormalizeEntriesEmpty(t *testing.T) {
	for _, in := range [][]string{nil, {}, {"", "  ", "\t"}} {
		a, n, err := NormalizeEntries(in)
		if a != nil || n != nil || err != nil {
			t.Errorf("NormalizeEntries(%q) = %v, %v, %v; want nil, nil, nil", in, a, n, err)
		}
	}
}

// A name token round-trips through NameToken and SplitNameToken.
func TestNameTokenRoundTrip(t *testing.T) {
	for _, c := range []struct {
		name  string
		addrs []string
		tok   string
	}{
		{"cache.example.com", []string{"10.0.3.17", "10.0.4.9"}, "cache.example.com=10.0.3.17,10.0.4.9"},
		{"n.example.com", []string{"fd00::1"}, "n.example.com=fd00::1"},
		{"n.example.com", nil, "n.example.com="},
	} {
		tok := NameToken(c.name, c.addrs)
		if tok != c.tok {
			t.Errorf("NameToken(%q, %q) = %q, want %q", c.name, c.addrs, tok, c.tok)
		}
		name, addrs, ok := SplitNameToken(tok)
		if !ok || name != c.name || !slices.Equal(addrs, c.addrs) {
			t.Errorf("SplitNameToken(%q) = %q, %q, %v", tok, name, addrs, ok)
		}
		if c.addrs == nil && addrs != nil {
			t.Errorf("SplitNameToken(%q) addrs = %#v, want a nil slice", tok, addrs)
		}
	}
}

// A token without '=' is an address entry, not a name token.
func TestSplitNameTokenRefusesAddresses(t *testing.T) {
	for _, tok := range []string{"10.0.0.1", "10.0.0.0/16", "fd00::1", ""} {
		if name, addrs, ok := SplitNameToken(tok); ok || name != "" || addrs != nil {
			t.Errorf("SplitNameToken(%q) = %q, %q, %v; want not ok", tok, name, addrs, ok)
		}
	}
}

// MergeNameAddrs carries held addresses into the wanted column.
func TestMergeNameAddrs(t *testing.T) {
	for _, c := range []struct {
		name, want, have, out string
	}{
		{
			"held addresses replace empty tokens, unlisted names are dropped",
			"10.0.0.1 a.example.com= b.example.com=",
			"10.0.0.9 a.example.com=10.0.3.1,10.0.3.2 c.example.com=10.0.9.9",
			"10.0.0.1 a.example.com=10.0.3.1,10.0.3.2 b.example.com=",
		},
		{"an empty have leaves want alone", "10.0.0.1 a.example.com=", "", "10.0.0.1 a.example.com="},
		{"have with no name tokens leaves want alone", "10.0.0.1 a.example.com=", "10.0.0.9", "10.0.0.1 a.example.com="},
		{"a removed name is gone from the result", "10.0.0.1", "a.example.com=10.0.3.1", "10.0.0.1"},
		{"address entries are never taken from have", "10.0.0.1", "10.0.0.9 a.example.com=10.0.3.1", "10.0.0.1"},
		{"an empty want stays empty", "", "a.example.com=10.0.3.1", ""},
	} {
		if got := MergeNameAddrs(c.want, c.have); got != c.out {
			t.Errorf("%s: MergeNameAddrs(%q, %q) = %q, want %q", c.name, c.want, c.have, got, c.out)
		}
	}
}

// InsideFence is true for the fence's private ranges, false for public space.
func TestInsideFence(t *testing.T) {
	for in, want := range map[string]bool{
		"10.1.2.3":        true,
		"172.16.0.1":      true,
		"192.168.1.1":     true,
		"fd00::1":         true,
		"127.0.0.1":       true,
		"169.254.169.254": true,
		"8.8.8.8":         false,
		"2001:4860::8888": false,
		"::ffff:10.0.0.1": true,
		"::ffff:8.8.8.8":  false,
		"172.32.0.1":      false,
	} {
		if got := InsideFence(netip.MustParseAddr(in)); got != want {
			t.Errorf("InsideFence(%s) = %v, want %v", in, got, want)
		}
	}
}

// MaxHeld is every entry at its per-name cap.
func TestMaxHeldIsMaxAllowTimesMaxPerName(t *testing.T) {
	held, product := MaxHeld, MaxAllow*MaxPerName
	if held != product {
		t.Errorf("MaxHeld = %d, want %d", held, product)
	}
	if held != 64 {
		t.Errorf("MaxHeld = %d, want 64", held)
	}
}
