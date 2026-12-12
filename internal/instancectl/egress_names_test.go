package instancectl

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// namesAsserter is an asserter whose box holds loopback and 10.0.3.17.
func namesAsserter() *EgressAsserter {
	e := newEgressAsserter(newEgressCtl(), nil)
	e.LocalAddrs = func() ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("10.0.3.17/32")}, nil
	}
	return e
}

func prefixes(ss ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range ss {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// A name token's addresses are written as sorted /32s beside the entries.
func TestEgressDesiredTakesNameTokenAddresses(t *testing.T) {
	want, refused, tooMany := namesAsserter().desired(egressHost, []string{"10.0.40.96", "cache.example.com=10.0.4.9,10.0.3.18"})
	if exp := prefixes("10.0.3.18/32", "10.0.4.9/32", "10.0.40.96/32"); !slices.Equal(want, exp) {
		t.Errorf("want = %v, want %v", want, exp)
	}
	if len(refused) != 0 || tooMany != "" {
		t.Errorf("refused = %q, tooMany = %q, want none", refused, tooMany)
	}
}

// A name token's address that repeats an entry is written once.
func TestEgressDesiredCollapsesANameAddressThatRepeatsAnEntry(t *testing.T) {
	want, refused, _ := namesAsserter().desired(egressHost, []string{"10.0.3.18", "cache.example.com=10.0.3.18"})
	if exp := prefixes("10.0.3.18/32"); !slices.Equal(want, exp) || len(refused) != 0 {
		t.Errorf("want = %v refused = %q, want one /32 and no refusal", want, refused)
	}
}

// A name token may carry only single addresses, never a range.
func TestEgressDesiredRefusesARangeInANameToken(t *testing.T) {
	want, refused, tooMany := namesAsserter().desired(egressHost, []string{"cache.example.com=10.0.3.0/24"})
	if len(want) != 0 || tooMany != "" {
		t.Errorf("want = %v tooMany = %q, want nothing", want, tooMany)
	}
	if len(refused) != 1 || !strings.HasPrefix(refused[0], "cache.example.com: ") || !strings.Contains(refused[0], "single addresses") {
		t.Errorf("refused = %q, want one for cache.example.com naming single addresses", refused)
	}
}

// A name token's address is held to the same rules, and the refusal is
// prefixed with the name; the good addresses beside it are still written.
func TestEgressDesiredRefusesBadNameAddressesWithTheNamePrefix(t *testing.T) {
	for _, c := range []struct{ addr, sub string }{
		{"8.8.8.8", "is a public address"},
		{"169.254.169.254", "cloud metadata service"},
		{"127.0.0.1", "is loopback"},
		{"fe80::1", "is link-local"},
		{"not-an-address", "is not an IP address"},
		{"10.0.3.17", "this box has an address in 10.0.3.17/32"}, // the box's own
	} {
		want, refused, tooMany := namesAsserter().desired(egressHost, []string{"cache.example.com=" + c.addr + ",10.0.4.9"})
		if exp := prefixes("10.0.4.9/32"); !slices.Equal(want, exp) || tooMany != "" {
			t.Errorf("%s: want = %v tooMany = %q, want only 10.0.4.9", c.addr, want, tooMany)
		}
		if len(refused) != 1 || !strings.HasPrefix(refused[0], "cache.example.com: ") || !strings.Contains(refused[0], c.sub) {
			t.Errorf("%s: refused = %q, want one prefixed with the name containing %q", c.addr, refused, c.sub)
		}
	}
}

// With the box's addresses unreadable, a name's addresses are closed like any.
func TestEgressDesiredClosesNameAddressesWhenLocalAddrsFail(t *testing.T) {
	e := namesAsserter()
	e.LocalAddrs = func() ([]netip.Prefix, error) { return nil, fmt.Errorf("denied") }
	want, refused, _ := e.desired(egressHost, []string{"cache.example.com=10.0.4.9"})
	if len(want) != 0 || len(refused) != 1 || !strings.Contains(refused[0], "cache.example.com: 10.0.4.9: this box's addresses could not be read") {
		t.Errorf("want = %v refused = %q, want it closed and refused", want, refused)
	}
}

// A token with more than MaxPerName addresses opens the first eight only.
func TestEgressDesiredCapsANameTokenAtEight(t *testing.T) {
	var addrs []string
	for i := 1; i <= 10; i++ {
		addrs = append(addrs, fmt.Sprintf("10.0.4.%d", i))
	}
	want, refused, tooMany := namesAsserter().desired(egressHost, []string{"cache.example.com=" + strings.Join(addrs, ",")})
	var exp []netip.Prefix
	for _, a := range addrs[:8] {
		exp = append(exp, netip.MustParsePrefix(a+"/32"))
	}
	if !slices.Equal(want, exp) || tooMany != "" {
		t.Errorf("want = %v tooMany = %q, want the first eight", want, tooMany)
	}
	if len(refused) != 1 || !strings.Contains(refused[0], "more than 8") || !strings.HasPrefix(refused[0], "cache.example.com: ") {
		t.Errorf("refused = %q, want one saying more than 8", refused)
	}
}

// A token whose name is not in stored form is refused whole.
func TestEgressDesiredRefusesAnInvalidNameWhole(t *testing.T) {
	for _, tok := range []string{"Bad_Name=10.0.4.9", "Cache.example.com=10.0.4.9", "cache.example.com.=10.0.4.9", "localhost=10.0.4.9", "=10.0.4.9"} {
		want, refused, tooMany := namesAsserter().desired(egressHost, []string{tok})
		if len(want) != 0 || tooMany != "" {
			t.Errorf("%q: want = %v tooMany = %q, want nothing", tok, want, tooMany)
		}
		if len(refused) != 1 || !strings.Contains(refused[0], "is not a valid host name") {
			t.Errorf("%q: refused = %q, want one saying not a valid host name", tok, refused)
		}
	}
}

// A name that has resolved nothing yet opens nothing and is not an error.
func TestEgressDesiredNameWithNoAddressesIsQuiet(t *testing.T) {
	want, refused, tooMany := namesAsserter().desired(egressHost, []string{"cache.example.com="})
	if len(want) != 0 || len(refused) != 0 || tooMany != "" {
		t.Errorf("want = %v refused = %q tooMany = %q, want all empty", want, refused, tooMany)
	}
}

// The eight-entry cap counts the operator's address entries only; names'
// addresses do not count toward it.
func TestEgressDesiredNameAddressesDoNotCountTowardTheEntryCap(t *testing.T) {
	var allow, exp []string
	for i := 1; i <= 8; i++ {
		allow = append(allow, fmt.Sprintf("10.0.5.%d", i))
		exp = append(exp, fmt.Sprintf("10.0.5.%d/32", i))
	}
	var tok []string
	for i := 1; i <= 8; i++ {
		tok = append(tok, fmt.Sprintf("10.0.4.%d", i))
		exp = append(exp, fmt.Sprintf("10.0.4.%d/32", i))
	}
	allow = append(allow, "cache.example.com="+strings.Join(tok, ","))
	want, refused, tooMany := namesAsserter().desired(egressHost, allow)
	if tooMany != "" || len(refused) != 0 || len(want) != 16 {
		t.Fatalf("len(want) = %d refused = %q tooMany = %q, want 16 accepted", len(want), refused, tooMany)
	}
	if !slices.IsSortedFunc(want, comparePrefix) {
		t.Errorf("want is not sorted: %v", want)
	}
	for _, p := range exp {
		if !slices.Contains(want, netip.MustParsePrefix(p)) {
			t.Errorf("want lacks %s", p)
		}
	}
}

// Nine address entries close every address, names' included, as before.
func TestEgressDesiredNineAddressEntriesCloseEverything(t *testing.T) {
	var allow []string
	for i := 1; i <= 9; i++ {
		allow = append(allow, fmt.Sprintf("10.0.5.%d", i))
	}
	allow = append(allow, "cache.example.com=10.0.4.9")
	want, _, tooMany := namesAsserter().desired(egressHost, allow)
	if len(want) != 0 || !strings.Contains(tooMany, "more than 8 addresses (9)") {
		t.Errorf("want = %v tooMany = %q, want everything closed, 9 entries", want, tooMany)
	}
}

// A refused address entry does not count toward the eight.
func TestEgressDesiredRefusedEntriesDoNotCountTowardTheCap(t *testing.T) {
	var allow []string
	for i := 1; i <= 8; i++ {
		allow = append(allow, fmt.Sprintf("10.0.5.%d", i))
	}
	allow = append(allow, "8.8.8.8")
	want, refused, tooMany := namesAsserter().desired(egressHost, allow)
	if len(want) != 8 || len(refused) != 1 || tooMany != "" {
		t.Errorf("len(want) = %d refused = %q tooMany = %q, want 8 accepted and one refusal", len(want), refused, tooMany)
	}
}

func nameTokens(n, per int) []string {
	var allow []string
	for i := 1; i <= n; i++ {
		var as []string
		for j := 1; j <= per; j++ {
			as = append(as, fmt.Sprintf("10.%d.0.%d", 100+i, j))
		}
		allow = append(allow, fmt.Sprintf("n%d.example.com=%s", i, strings.Join(as, ",")))
	}
	return allow
}

// Eight names of eight addresses each are 64, MaxHeld, and all accepted.
func TestEgressDesiredEightFullNamesAreAllAccepted(t *testing.T) {
	want, refused, tooMany := namesAsserter().desired(egressHost, nameTokens(8, 8))
	if len(want) != 64 || len(refused) != 0 || tooMany != "" {
		t.Fatalf("len(want) = %d refused = %q tooMany = %q, want 64 accepted", len(want), refused, tooMany)
	}
	if !slices.IsSortedFunc(want, comparePrefix) {
		t.Errorf("want is not sorted")
	}
}

// Past MaxHeld addresses in all, every one is closed.
func TestEgressDesiredMoreThanMaxHeldClosesEverything(t *testing.T) {
	// Nine full names: 72.
	want, _, tooMany := namesAsserter().desired(egressHost, nameTokens(9, 8))
	if len(want) != 0 || !strings.Contains(tooMany, "more than 64 addresses (72)") {
		t.Errorf("nine names: want = %v tooMany = %q, want everything closed", want, tooMany)
	}
	// Eight address entries plus eight full names: 72 too. The entry cap
	// is met, MaxHeld is not.
	allow := nameTokens(8, 8)
	for i := 1; i <= 8; i++ {
		allow = append(allow, fmt.Sprintf("10.0.5.%d", i))
	}
	want, _, tooMany = namesAsserter().desired(egressHost, allow)
	if len(want) != 0 || !strings.Contains(tooMany, "more than 64 addresses (72)") {
		t.Errorf("8 entries + 8 names: want = %v tooMany = %q, want everything closed", want, tooMany)
	}
	// Eight entries and seven full names are 64: fine.
	allow = nameTokens(7, 8)
	for i := 1; i <= 8; i++ {
		allow = append(allow, fmt.Sprintf("10.0.5.%d", i))
	}
	want, _, tooMany = namesAsserter().desired(egressHost, allow)
	if len(want) != 64 || tooMany != "" {
		t.Errorf("8 entries + 7 names: len(want) = %d tooMany = %q, want 64 accepted", len(want), tooMany)
	}
}

// The entry cap does not depend on where a name token sits (Astra R1 P1-1):
// a token holding 10.0.5.1 ahead of nine address entries 10.0.5.1..9 still
// closes everything, as the nine entries alone do.
func TestEgressDesiredEntryCapIgnoresTokenOrder(t *testing.T) {
	var nine []string
	for i := 1; i <= 9; i++ {
		nine = append(nine, fmt.Sprintf("10.0.5.%d", i))
	}
	for name, allow := range map[string][]string{
		"token first": append([]string{"cache.example.com=10.0.5.1"}, nine...),
		"token last":  append(slices.Clone(nine), "cache.example.com=10.0.5.1"),
	} {
		want, _, tooMany := namesAsserter().desired("shop-a.example.com", allow)
		if len(want) != 0 || tooMany == "" {
			t.Errorf("%s: want %v, tooMany %q; want everything closed", name, want, tooMany)
		}
	}
}

// A name written in two tokens is one name: its distinct addresses
// together are capped at MaxPerName (Astra R1 P1-1).
func TestEgressDesiredMergesARepeatedName(t *testing.T) {
	var a, b []string
	for i := 1; i <= 8; i++ {
		a = append(a, fmt.Sprintf("10.0.6.%d", i))
		b = append(b, fmt.Sprintf("10.0.7.%d", i))
	}
	allow := []string{"cache.example.com=" + strings.Join(a, ","), "cache.example.com=" + strings.Join(b, ",")}
	want, refused, tooMany := namesAsserter().desired("shop-a.example.com", allow)
	if tooMany != "" || len(want) != 8 || len(refused) != 1 || !strings.Contains(refused[0], "more than 8") {
		t.Fatalf("want %d %v, refused %q, tooMany %q; want 8 and one refusal", len(want), want, refused, tooMany)
	}
}
