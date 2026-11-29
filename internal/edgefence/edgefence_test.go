package edgefence

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var (
	v4 = netip.MustParseAddr("198.51.100.7")
	v6 = netip.MustParseAddr("2001:db8::7")
)

// readback is what nft printed for this table on a real kernel (6.8,
// nftables 1.0.9), captured in the plan's run 2 with only the test
// slice and table names swapped for the real ones.
func readback(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "readback-v4-v6.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRulesIsTheReadback(t *testing.T) {
	got, err := Rules([]netip.Addr{v6, v4})
	if err != nil {
		t.Fatal(err)
	}
	if got != readback(t) {
		t.Fatalf("render differs from nft's own readback:\n got: %q\nwant: %q", got, readback(t))
	}
}

func TestRulesRefuses(t *testing.T) {
	if _, err := Rules(nil); !errors.Is(err, ErrNoAddress) {
		t.Fatalf("no address: %v", err)
	}
	for _, s := range []string{"10.0.0.5", "127.0.0.1", "100.64.1.1", "169.254.169.254", "fd00::1", "fe80::1", "::1", "224.0.0.1", "0.0.0.0", "::ffff:198.51.100.7"} {
		if _, err := Rules([]netip.Addr{netip.MustParseAddr(s)}); !errors.Is(err, ErrAddress) {
			t.Errorf("%s: %v, want ErrAddress", s, err)
		}
	}
	if _, err := Rules([]netip.Addr{v4, v4}); !errors.Is(err, ErrAddress) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := Rules([]netip.Addr{{}}); !errors.Is(err, ErrAddress) {
		t.Fatalf("zero address: %v", err)
	}
}

func TestAddresses(t *testing.T) {
	local := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"),     // wide local range: stays denied
		netip.MustParsePrefix("127.0.0.1/32"),    // loopback
		netip.MustParsePrefix("10.0.1.4/32"),     // private: the template denies it
		netip.MustParsePrefix("198.51.100.7/32"), // the public address
		netip.MustParsePrefix("198.51.100.7/32"), // listed twice
		netip.MustParsePrefix("203.0.113.0/24"),  // a routed local block, not an address
		netip.MustParsePrefix("2001:db8::7/128"),
		netip.MustParsePrefix("fe80::1/128"),
		netip.MustParsePrefix("::1/128"),
	}
	got := Addresses(local)
	want := []netip.Addr{v4, v6}
	if !slices.Equal(got, want) {
		t.Fatalf("Addresses = %v, want %v", got, want)
	}
	if got := Addresses([]netip.Prefix{netip.MustParsePrefix("10.0.1.4/32")}); len(got) != 0 {
		t.Fatalf("EC2 without IPv6 fences nothing, got %v", got)
	}
}

// fakeNFT records what it was asked and answers a list with out.
type fakeNFT struct {
	calls [][]string
	input []string
	out   string
	err   error
}

func (f *fakeNFT) run(_ context.Context, input string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, args)
	f.input = append(f.input, input)
	return []byte(f.out), f.err
}

func TestInstallReplacesOnlyItsTable(t *testing.T) {
	f := &fakeNFT{}
	if err := Install(context.Background(), f.run, []netip.Addr{v4, v6}); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 || strings.Join(f.calls[0], " ") != "nft -f -" {
		t.Fatalf("calls = %v", f.calls)
	}
	want := "add table inet carlos_edge_fence\ndelete table inet carlos_edge_fence\n" + readback(t)
	if f.input[0] != want {
		t.Fatalf("script:\n%s\nwant:\n%s", f.input[0], want)
	}
}

func TestInstallFailure(t *testing.T) {
	f := &fakeNFT{err: errors.New("exit status 1")}
	if err := Install(context.Background(), f.run, []netip.Addr{v4}); err == nil {
		t.Fatal("a failed load must be an error")
	}
	if err := Install(context.Background(), f.run, nil); !errors.Is(err, ErrNoAddress) {
		t.Fatalf("no address: %v", err)
	}
}

func TestVerify(t *testing.T) {
	ctx := context.Background()
	addrs := []netip.Addr{v4, v6}
	good := readback(t)
	for _, tc := range []struct {
		name string
		out  string
		err  error
		want error
	}{
		{name: "exact", out: good},
		{name: "spacing aside", out: strings.ReplaceAll(good, "\t", "  ")},
		// Evidence 4: after the slice was stopped and started, nft printed
		// the old cgroup id where the path had been.
		{name: "slice recreated", out: strings.ReplaceAll(good, `"carlos.slice/carlos-instances.slice"`, "803329"), want: ErrStale},
		{name: "missing table", out: "Error: No such file or directory\nlist table inet carlos_edge_fence\n", err: errors.New("exit status 1"), want: ErrMissing},
		{name: "extra port", out: strings.Replace(good, "{ 80, 443 }", "{ 22, 80, 443 }", 1), want: ErrMismatch},
		{name: "rule removed", out: strings.Replace(good, "\t\tsocket cgroupv2 level 2 \"carlos.slice/carlos-instances.slice\" ip daddr 198.51.100.7 drop\n", "", 1), want: ErrMismatch},
		{name: "another address", out: strings.ReplaceAll(good, "198.51.100.7", "198.51.100.8"), want: ErrMismatch},
		{name: "accept policy rule appended", out: strings.Replace(good, "\t}\n}", "\t\taccept\n\t}\n}", 1), want: ErrMismatch},
		{name: "another level", out: strings.ReplaceAll(good, "level 2", "level 1"), want: ErrMismatch},
		{name: "empty", out: "", want: ErrMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeNFT{out: tc.out, err: tc.err}
			err := Verify(ctx, f.run, addrs)
			switch {
			case tc.want == nil && err != nil:
				t.Fatalf("Verify = %v, want nil", err)
			case tc.want != nil && !errors.Is(err, tc.want):
				t.Fatalf("Verify = %v, want %v", err, tc.want)
			}
			if got := strings.Join(f.calls[0], " "); got != "nft -s -nn -y list table inet carlos_edge_fence" {
				t.Fatalf("read back with %q", got)
			}
		})
	}
}

func TestVerifyOtherFailure(t *testing.T) {
	f := &fakeNFT{out: "", err: errors.New("exec: \"nft\": executable file not found in $PATH")}
	err := Verify(context.Background(), f.run, []netip.Addr{v4})
	if err == nil || errors.Is(err, ErrMissing) {
		t.Fatalf("Verify = %v, want a read-back failure that is not ErrMissing", err)
	}
}

// TestStaticDenyMatchesTemplates keeps staticDeny equal to the
// IPAddressDeny= every nested template carries. If a template's list
// changes, Fenceable must change with it: an address the template denies
// is never fenced, and one it stops denying may need to be. A template
// that denies "any" (the gVisor units) denies every staticDeny prefix and
// more, so it needs no fence change; it still may not re-open any of them
// with IPAddressAllow=.
func TestStaticDenyMatchesTemplates(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "host", "units", "carlos-instance*.service"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("templates: %v %v", paths, err)
	}
	seen, sawAny := 0, false
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		denies, all, problems := templateDenyProblems(string(b))
		if denies {
			seen++
		}
		sawAny = sawAny || all
		for _, p := range problems {
			t.Errorf("%s: %s", filepath.Base(path), p)
		}
	}
	if seen == 0 {
		t.Fatal("no IPAddressDeny= line in any template")
	}
	if !sawAny {
		t.Fatal("no template denies any: the any branch of the guard is not exercised")
	}
}

// templateDenyProblems reads one unit's IPAddressDeny= and IPAddressAllow=
// as systemd does (lines accumulate; an empty assignment resets) and says
// what in them lets staticDeny drift from the template. A list without
// "any" must equal staticDeny exactly. A list with "any" must cover every
// staticDeny prefix (it does: any is 0.0.0.0/0 and ::/0). Either way, an
// IPAddressAllow= that overlaps a staticDeny prefix re-opens it (an allow
// wins) and is refused. A token that is neither a keyword nor a prefix is
// refused, never guessed at.
func templateDenyProblems(unit string) (denies, all bool, problems []string) {
	expand := map[string][]string{
		"any":        {"0.0.0.0/0", "::/0"},
		"localhost":  {"127.0.0.0/8", "::1/128"},
		"link-local": {"169.254.0.0/16", "fe80::/64"},
		"multicast":  {"224.0.0.0/4", "ff00::/8"},
	}
	parse := func(key, v string) []netip.Prefix {
		var out []netip.Prefix
		for _, f := range strings.Fields(v) {
			words, ok := expand[f]
			if !ok {
				words = []string{f}
			}
			for _, w := range words {
				p, err := netip.ParsePrefix(w)
				if err != nil {
					problems = append(problems, key+": "+f+" is neither a keyword nor a prefix")
					continue
				}
				out = append(out, p.Masked())
			}
		}
		return out
	}
	var deny, allow []netip.Prefix
	var denyWords []string
	for _, line := range strings.Split(unit, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "IPAddressDeny="); ok {
			denies = true
			if strings.TrimSpace(v) == "" {
				deny, denyWords = nil, nil
				continue
			}
			deny = append(deny, parse("IPAddressDeny", v)...)
			denyWords = append(denyWords, strings.Fields(v)...)
		}
		if v, ok := strings.CutPrefix(line, "IPAddressAllow="); ok {
			if strings.TrimSpace(v) == "" {
				allow = nil
				continue
			}
			allow = append(allow, parse("IPAddressAllow", v)...)
		}
	}
	if !denies {
		return false, false, problems
	}
	all = slices.Contains(denyWords, "any")
	covered := func(p netip.Prefix, by []netip.Prefix) bool {
		for _, q := range by {
			if q.Addr().Is4() == p.Addr().Is4() && q.Bits() <= p.Bits() && q.Contains(p.Addr()) {
				return true
			}
		}
		return false
	}
	for _, p := range staticDeny {
		if !covered(p, deny) {
			problems = append(problems, "IPAddressDeny= does not deny "+p.String()+", which staticDeny never fences")
		}
		for _, a := range allow {
			if a.Overlaps(p) {
				problems = append(problems, "IPAddressAllow= "+a.String()+" re-opens "+p.String()+", which staticDeny never fences")
			}
		}
	}
	if !all {
		var got, want []string
		for _, p := range deny {
			got = append(got, p.String())
		}
		for _, p := range staticDeny {
			want = append(want, p.String())
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			problems = append(problems, "IPAddressDeny="+strings.Join(denyWords, " ")+"\n differs from staticDeny "+strings.Join(want, " "))
		}
	}
	return true, all, problems
}

// The guard itself: "any" passes, the native list passes, and anything
// that denies less than staticDeny, re-opens part of it, or cannot be
// read fails.
func TestTemplateDenyProblems(t *testing.T) {
	var native []string
	for _, p := range staticDeny {
		native = append(native, p.String())
	}
	list := strings.Join(native, " ")
	for _, tc := range []struct {
		name, unit string
		ok         bool
	}{
		{"any", "[Service]\nIPAddressDeny=any\n", true},
		{"native list", "[Service]\nIPAddressDeny=" + list + "\n", true},
		{"native list across two lines", "[Service]\nIPAddressDeny=" + strings.Join(native[:3], " ") + "\nIPAddressDeny=" + strings.Join(native[3:], " ") + "\n", true},
		{"any with an empty allow", "[Service]\nIPAddressDeny=any\nIPAddressAllow=\n", true},
		{"v4 only", "[Service]\nIPAddressDeny=0.0.0.0/0\n", false},
		{"v6 only", "[Service]\nIPAddressDeny=::/0\n", false},
		{"one prefix short", "[Service]\nIPAddressDeny=" + strings.Join(native[1:], " ") + "\n", false},
		{"native list plus an extra", "[Service]\nIPAddressDeny=" + list + " 203.0.113.0/24\n", false},
		{"any then reset", "[Service]\nIPAddressDeny=any\nIPAddressDeny=\n", false},
		{"any re-opened by an allow", "[Service]\nIPAddressDeny=any\nIPAddressAllow=10.0.0.0/8\n", false},
		{"any re-opened by allow any", "[Service]\nIPAddressDeny=any\nIPAddressAllow=any\n", false},
		{"unknown keyword", "[Service]\nIPAddressDeny=any everything\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			denies, _, problems := templateDenyProblems(tc.unit)
			if !denies {
				t.Fatal("no IPAddressDeny= read")
			}
			if tc.ok != (len(problems) == 0) {
				t.Fatalf("problems %q, want ok=%v", problems, tc.ok)
			}
		})
	}
}

// TestOnlyTheEdgeBindsAPrivilegedPort keeps true the three facts the plan
// (evidence 8) rests on to rule out the fence's one residual: a process
// outside the instances slice, bound to source port 80 or 443 on a box
// address, can talk to an instance's TCP listener through it. Binding
// below 1024 needs root or CAP_NET_BIND_SERVICE, so:
//
//  1. carlos-app@ (the legacy tenants outside the slice) has an empty
//     CapabilityBoundingSet=;
//  2. the only unit the platform installs that grants CAP_NET_BIND_SERVICE
//     is carlos-edge.service, which holds :80 and :443 itself; the
//     capability renderer (internal/caps) grants no capability at all;
//  3. nothing the tree installs lowers net.ipv4.ip_unprivileged_port_start.
//
// If one of these has to change, the residual has to be closed some other
// way first (conntrack, or a BPF filter on the slice).
func TestOnlyTheEdgeBindsAPrivilegedPort(t *testing.T) {
	units := filepath.Join("..", "host", "units")
	app, err := os.ReadFile(filepath.Join(units, "carlos-app@.service"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains("\n"+string(app), "\nCapabilityBoundingSet=\n") {
		t.Error("carlos-app@.service must keep an empty CapabilityBoundingSet=")
	}
	paths, _ := filepath.Glob(filepath.Join(units, "*"))
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "AmbientCapabilities=") && strings.Contains(line, "CAP_NET_BIND_SERVICE") && filepath.Base(p) != "carlos-edge.service" {
				t.Errorf("%s grants CAP_NET_BIND_SERVICE: %s", filepath.Base(p), line)
			}
		}
	}
	renderers, _ := filepath.Glob(filepath.Join("..", "caps", "*.go"))
	for _, p := range renderers {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), "AmbientCapabilities") || strings.Contains(string(b), "CAP_NET_BIND_SERVICE") {
			t.Errorf("%s renders a capability grant", p)
		}
	}
	for _, root := range []string{filepath.Join("..", "host"), filepath.Join("..", "provision"), filepath.Join("..", "..", "infra")} {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasSuffix(p, "_test.go") || strings.Contains(p, "testdata") {
				return nil
			}
			b, _ := os.ReadFile(p)
			if strings.Contains(string(b), "ip_unprivileged_port_start") {
				t.Errorf("%s sets ip_unprivileged_port_start", p)
			}
			return nil
		})
	}
}
