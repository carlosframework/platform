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
// is never fenced, and one it stops denying may need to be.
func TestStaticDenyMatchesTemplates(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "host", "units", "carlos-instance*.service"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("templates: %v %v", paths, err)
	}
	expand := map[string][]string{
		"localhost": {"127.0.0.0/8", "::1/128"},
		"multicast": {"224.0.0.0/4", "ff00::/8"},
	}
	var want []string
	for _, p := range staticDeny {
		want = append(want, p.String())
	}
	slices.Sort(want)
	seen := 0
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			v, ok := strings.CutPrefix(line, "IPAddressDeny=")
			if !ok || v == "" {
				continue
			}
			seen++
			var got []string
			for _, f := range strings.Fields(v) {
				if e, ok := expand[f]; ok {
					got = append(got, e...)
					continue
				}
				got = append(got, netip.MustParsePrefix(f).String())
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s: IPAddressDeny=%s\n differs from staticDeny %v", filepath.Base(path), v, want)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no IPAddressDeny= line in any template")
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
