// Package edgefence owns the nft table that lets nested instances reach
// the edge on the box's own addresses, and nothing else there (#990).
//
// #367 denies every address of the box on carlos-instances.slice, because
// traffic to a local address never leaves the box: through one, an
// instance reaches every listener bound to all addresses, past any
// inbound firewall. systemd's IPAddressDeny= has no ports, so that deny
// also closes the edge on 80 and 443, and an app cannot call another app
// on its own box by hostname, though it can call one on any other box.
//
// The fence restores the edge and only the edge. Its rules match sockets
// in carlos.slice/carlos-instances.slice and, for each fenced address,
// accept TCP 80 and 443, reset any other TCP port and drop everything
// else (UDP keeps the synchronous EPERM the box-addr probe line reads).
// The control service removes an address from the slice deny only while
// Verify passes for it; any failure puts the full deny back. That
// invariant is instancectl's to keep; this package renders, loads and
// reads back the table and decides nothing else.
//
// nft resolves the cgroup path to the cgroup's id when the rule loads. If
// the slice is later recreated, the rule keeps the old id and matches
// nothing, and the readback prints that id as a bare number where the
// quoted path should be. Verify refuses that readback (ErrStale), which
// is why the control service runs it before every start under the slice
// (plan 2026-11-13-same-box-calls-edge-fence, evidence 3 and 4).
package edgefence

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"regexp"
	"slices"
	"strings"
)

// Table is the nft table the fence owns, in the inet family.
const Table = "carlos_edge_fence"

// Cgroup is the slice every nested unit runs under, as nft names it: the
// cgroup v2 path at level 2 (carlos.slice is level 1). The per-host slices
// (carlos-instances-<host>.slice) sit below it and are matched with it.
const Cgroup = "carlos.slice/carlos-instances.slice"

// cgroupLevel is Cgroup's depth below the cgroup root.
const cgroupLevel = 2

var (
	// ErrNoAddress is Rules with nothing to fence: the box has no global
	// address of its own, so there is no table to load and nothing to
	// exempt.
	ErrNoAddress = errors.New("edge fence: no address to fence")
	// ErrAddress is an address the fence refuses to name.
	ErrAddress = errors.New("edge fence: address refused")
	// ErrMissing is a readback with no fence table.
	ErrMissing = errors.New("edge fence: table not loaded")
	// ErrStale is a readback whose rules name the slice by a bare cgroup
	// id: the slice was recreated after the table loaded, and the rules
	// match nothing.
	ErrStale = errors.New("edge fence: the instances slice was recreated after the fence loaded")
	// ErrMismatch is any other readback that differs from the render.
	ErrMismatch = errors.New("edge fence: table differs from what was loaded")
)

// Runner runs a command with input on stdin and returns its combined
// output. Exec is the real one; tests pass their own.
type Runner func(ctx context.Context, input string, args ...string) ([]byte, error)

// Exec runs the command. A failure carries the command's own words.
func Exec(ctx context.Context, input string, args ...string) ([]byte, error) {
	c := exec.CommandContext(ctx, args[0], args[1:]...)
	if input != "" {
		c.Stdin = strings.NewReader(input)
	}
	out, err := c.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// staticDeny is the IPAddressDeny= every carlos-instance*.service
// template carries ("localhost" and "multicast" spelled out). An address
// inside it is closed by the template whatever the slice says, so it is
// never fenced: exempting it from the slice deny would open nothing, and
// naming it in the fence would suggest otherwise. TestStaticDenyMatchesTemplates
// keeps this list and the templates in step.
var staticDeny = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("224.0.0.0/4"), netip.MustParsePrefix("ff00::/8"),
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("169.254.169.254/32"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fd00:ec2::254/128"), netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("fec0::/10"),
}

// Fenceable reports whether a may be named by the fence: one global
// unicast address, IPv4 or IPv6 (never IPv4-mapped), outside the
// templates' static deny.
func Fenceable(a netip.Addr) bool {
	if !a.IsValid() || a.Is4In6() || a.Zone() != "" || !a.IsGlobalUnicast() {
		return false
	}
	for _, p := range staticDeny {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// Addresses is the fence's address set for the box's local prefixes: the
// address of every single-address prefix (/32, /128) that is Fenceable,
// each once, sorted. A wider local range (127.0.0.0/8, a whole routed
// block) is never fenced and stays in the deny.
func Addresses(local []netip.Prefix) []netip.Addr {
	var out []netip.Addr
	for _, p := range local {
		if !p.IsSingleIP() {
			continue
		}
		a := p.Addr()
		if Fenceable(a) && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return out
}

// Rules is the table for addrs, written exactly as `nft -s -nn -y list
// table inet carlos_edge_fence` prints it back (evidence 7), so the one
// text is both what Install loads and what Verify compares against.
//
// One output chain, nothing on input: an instance originates the traffic,
// and the edge's replies come from a socket outside the slice, which the
// rules do not match. Inbound traffic from outside the box is untouched.
func Rules(addrs []netip.Addr) (string, error) {
	if len(addrs) == 0 {
		return "", ErrNoAddress
	}
	sorted := slices.Clone(addrs)
	slices.SortFunc(sorted, netip.Addr.Compare)
	var b strings.Builder
	fmt.Fprintf(&b, "table inet %s {\n", Table)
	b.WriteString("\tchain output {\n")
	b.WriteString("\t\ttype filter hook output priority -300; policy accept;\n")
	for i, a := range sorted {
		if !Fenceable(a) {
			return "", fmt.Errorf("%w: %s is not a global address of this box", ErrAddress, a)
		}
		if i > 0 && a == sorted[i-1] {
			return "", fmt.Errorf("%w: %s named twice", ErrAddress, a)
		}
		family := "ip"
		if a.Is6() {
			family = "ip6"
		}
		match := fmt.Sprintf("\t\tsocket cgroupv2 level %d %q %s daddr %s", cgroupLevel, Cgroup, family, a)
		b.WriteString(match + " tcp dport { 80, 443 } accept\n")
		b.WriteString(match + " meta l4proto 6 reject with tcp reset\n")
		b.WriteString(match + " drop\n")
	}
	b.WriteString("\t}\n}\n")
	return b.String(), nil
}

// Install loads the table for addrs, replacing any earlier one in the
// same transaction. `add table` makes the delete safe when there is none;
// nothing outside this table is touched.
func Install(ctx context.Context, run Runner, addrs []netip.Addr) error {
	rules, err := Rules(addrs)
	if err != nil {
		return err
	}
	script := fmt.Sprintf("add table inet %s\ndelete table inet %s\n%s", Table, Table, rules)
	if _, err := run(ctx, script, "nft", "-f", "-"); err != nil {
		return fmt.Errorf("edge fence: load: %w", err)
	}
	return nil
}

// staleCgroup is a rule naming the slice by a bare cgroup id.
var staleCgroup = regexp.MustCompile(`socket cgroupv2 level \d+ \d+ `)

// Verify reads the table back and compares it, whitespace aside, with
// Rules(addrs). Anything else, an extra rule, a missing one, another
// address, a port, a bare cgroup id, is refused.
func Verify(ctx context.Context, run Runner, addrs []netip.Addr) error {
	want, err := Rules(addrs)
	if err != nil {
		return err
	}
	got, err := run(ctx, "", "nft", "-s", "-nn", "-y", "list", "table", "inet", Table)
	if err != nil {
		if strings.Contains(string(got), "No such file or directory") {
			return ErrMissing
		}
		return fmt.Errorf("edge fence: read back: %w", err)
	}
	return compare(string(got), want)
}

func compare(got, want string) error {
	if compact(got) == compact(want) {
		return nil
	}
	if staleCgroup.MatchString(got) {
		return ErrStale
	}
	return fmt.Errorf("%w: got %q", ErrMismatch, got[:min(len(got), 4096)])
}

func compact(s string) string { return strings.Join(strings.Fields(s), "") }
