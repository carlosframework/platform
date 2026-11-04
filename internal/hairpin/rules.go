// Package hairpin owns the group-only local ingress configuration and fence.
package hairpin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

const ConfigPath = "/etc/carlos/group-ingress.json"
const Interface = "carlos-hairpin"
const Table = "carlos_hairpin"

var ErrConfig = errors.New("group_hairpin_configuration")
var ErrUnsupported = errors.New("group_hairpin_unsupported")

// Config extends Task 3's sole root-owned ingress snapshot. PublicIPv4 comes
// from protected IMDSv2, not the signed document's private address or an EIP.
type Config struct {
	V           int      `json:"v"`
	Region      string   `json:"region"`
	PublicIPs   []string `json:"public_ips"`
	PublicIPv4  string   `json:"public_ipv4"`
	PrivateCIDR string   `json:"private_cidr"`
	PrimaryIPv4 string   `json:"primary_ipv4"`
	BootID      string   `json:"boot_id"`
	Account     string   `json:"account"`
	InstanceID  string   `json:"iid"`
}

var bootID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var accountID = regexp.MustCompile(`^[0-9]{12}$`)
var instanceID = regexp.MustCompile(`^i-[0-9a-f]{8,17}$`)
var regionCode = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
var nonpublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("224.0.0.0/4"), netip.MustParsePrefix("240.0.0.0/4"),
}

func PublicIPv4(s string) bool {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() || a.String() != s || !a.IsGlobalUnicast() {
		return false
	}
	for _, p := range nonpublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

func (c Config) Validate() error {
	if c.V != 1 || !regionCode.MatchString(c.Region) || !bootID.MatchString(c.BootID) || !accountID.MatchString(c.Account) || !instanceID.MatchString(c.InstanceID) || !PublicIPv4(c.PublicIPv4) || len(c.PublicIPs) < 1 || len(c.PublicIPs) > 16 {
		return fmt.Errorf("%w: snapshot identity, version, public source or ingress count invalid", ErrConfig)
	}
	primary, err := netip.ParseAddr(c.PrimaryIPv4)
	if err != nil || !primary.Is4() || !primary.IsPrivate() || primary.String() != c.PrimaryIPv4 {
		return fmt.Errorf("%w: primary IPv4 invalid", ErrConfig)
	}
	cidr, err := netip.ParsePrefix(c.PrivateCIDR)
	if err != nil || !cidr.Addr().Is4() || !cidr.Addr().IsPrivate() || cidr.Masked().String() != c.PrivateCIDR || !cidr.Contains(primary) {
		return fmt.Errorf("%w: private CIDR invalid", ErrConfig)
	}
	seen := map[string]bool{}
	for _, ip := range c.PublicIPs {
		if !PublicIPv4(ip) || seen[ip] || ip == c.PublicIPv4 {
			return fmt.Errorf("%w: ingress IPv4 invalid, duplicate or equal to source", ErrConfig)
		}
		seen[ip] = true
	}
	return nil
}

// Exact keys, no duplicates, no nulls, and one object only. Go's ordinary
// decoder alone accepts duplicate and case-insensitive field names.
func Parse(raw []byte, region, boot, account, iid string) (Config, error) {
	var c Config
	if len(raw) > 65536 {
		return c, fmt.Errorf("%w: snapshot exceeds size limit", ErrConfig)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return c, fmt.Errorf("%w: snapshot is not a JSON object", ErrConfig)
	}
	keys := map[string]bool{}
	for d.More() {
		tok, err := d.Token()
		if err != nil {
			return c, fmt.Errorf("%w: snapshot key cannot be decoded", ErrConfig)
		}
		key, ok := tok.(string)
		if !ok || keys[key] || !slices.Contains([]string{"v", "region", "public_ips", "public_ipv4", "primary_ipv4", "private_cidr", "boot_id", "account", "iid"}, key) {
			return c, fmt.Errorf("%w: snapshot key invalid or repeated", ErrConfig)
		}
		keys[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(value, []byte("null")) {
			return c, fmt.Errorf("%w: snapshot value invalid or null", ErrConfig)
		}
	}
	if _, err := d.Token(); err != nil || len(keys) != 9 {
		return c, fmt.Errorf("%w: snapshot closing token or key count invalid", ErrConfig)
	}
	if d.Decode(new(any)) != io.EOF || json.Unmarshal(raw, &c) != nil {
		return c, fmt.Errorf("%w: snapshot trailing data or field type invalid", ErrConfig)
	}
	if c.Region != region || c.BootID != boot || c.Account != account || c.InstanceID != iid {
		return c, fmt.Errorf("%w: snapshot does not match group identity", ErrConfig)
	}
	return c, c.Validate()
}

// From any tenant, sidecar or rootfs process, the only box-local endpoints reachable on an ingress EIP are TCP 80 and 443; every other port and protocol to those addresses is dropped.
//
// Both hooks enforce this one fence. OUTPUT also preserves the existing UDP
// probe's synchronous EPERM contract. INPUT covers local delivery, including
// any routed namespace traffic. There is deliberately no established-flow
// exception: an earlier connection cannot retain access to another port.
func (c Config) Rules() (string, error) {
	if err := c.Validate(); err != nil {
		return "", err
	}
	ips := append([]string{}, c.PublicIPs...)
	slices.Sort(ips)
	dst := strings.Join(ips, ", ")
	var out strings.Builder
	fmt.Fprintf(&out, "table inet %s {\n", Table)
	for _, hook := range []string{"output", "input"} {
		fmt.Fprintf(&out, " chain %s { type filter hook %s priority -300; policy accept;\n", hook, hook)
		fmt.Fprintf(&out, "  ip daddr { %s } tcp dport { 80, 443 } accept\n", dst)
		fmt.Fprintf(&out, "  ip daddr { %s } drop\n }\n", dst)
	}
	out.WriteString("}\n")
	return out.String(), nil
}
