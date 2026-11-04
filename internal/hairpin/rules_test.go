package hairpin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureConfig() Config {
	return Config{V: 1, Region: "ie", PublicIPs: []string{"8.8.8.8", "9.9.9.9"}, PublicIPv4: "1.1.1.1", PrivateCIDR: "172.31.0.0/16", PrimaryIPv4: "172.31.7.19", BootID: "12345678-1234-1234-1234-123456789abc", Account: "123456789012", InstanceID: "i-0123456789abcdef0"}
}

func TestHairpinRules(t *testing.T) {
	c := fixtureConfig()
	rules, err := c.Rules()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"table inet carlos_hairpin", "hook output", "hook input", "tcp dport { 80, 443 }", "ip daddr { 8.8.8.8, 9.9.9.9 } drop"} {
		if !strings.Contains(rules, s) {
			t.Errorf("missing %s in %s", s, rules)
		}
	}
	if strings.Count(rules, " accept\n") != 2 || strings.Count(rules, " drop\n") != 2 {
		t.Fatal("unexpected fence verdict", rules)
	}
	for _, s := range []string{"dnat", "redirect", "route_localnet", "18080", "18443", "carlos_group_imds", "ct state established"} {
		if strings.Contains(rules, s) {
			t.Errorf("unexpected %s", s)
		}
	}
	for _, ips := range [][]string{nil, {"8.8.8.8", "8.8.8.8"}, {"8.8.8.8; flush ruleset"}, {"example.com"}, {"10.0.0.1"}, {"224.0.0.1"}, {"192.0.2.1"}, {"100.64.0.1"}, {"240.0.0.1"}, {"::ffff:8.8.8.8"}} {
		bad := c
		bad.PublicIPs = ips
		if _, err := bad.Rules(); err == nil {
			t.Errorf("accepted %v", ips)
		}
	}
}

func TestHairpinPublicIdentity(t *testing.T) {
	c := fixtureConfig()
	raw, _ := json.Marshal(c)
	if _, err := Parse(raw, c.Region, c.BootID, c.Account, c.InstanceID); err != nil {
		t.Fatal(err)
	}
	for _, ip := range []string{"", "10.0.0.1", "127.0.0.1", "192.0.2.1", "198.18.0.1", "100.64.0.1", "0.1.2.3", "224.0.0.1", "255.255.255.255", "192.0.0.9", "192.88.99.1", "::ffff:1.1.1.1", "8.8.8.8"} {
		bad := c
		bad.PublicIPv4 = ip
		b, _ := json.Marshal(bad)
		if _, err := Parse(b, c.Region, c.BootID, c.Account, c.InstanceID); err == nil {
			t.Errorf("accepted source %q", ip)
		}
	}
	for _, raw := range [][]byte{append(raw, []byte("{}")...), []byte(strings.Replace(string(raw), `"v":1`, `"v":1,"v":1`, 1)), []byte(strings.Replace(string(raw), `"v":1`, `"v":2`, 1)), []byte(strings.Replace(string(raw), `"v":1`, `"v":1,"unknown":true`, 1))} {
		if _, err := Parse(raw, c.Region, c.BootID, c.Account, c.InstanceID); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, mismatch := range []struct{ region, boot, account, iid string }{{"us", c.BootID, c.Account, c.InstanceID}, {c.Region, "other", c.Account, c.InstanceID}, {c.Region, c.BootID, "other", c.InstanceID}, {c.Region, c.BootID, c.Account, "other"}} {
		if _, err := Parse(raw, mismatch.region, mismatch.boot, mismatch.account, mismatch.iid); err == nil {
			t.Fatal("accepted mismatched binding")
		}
	}
}

func TestHairpinFixedSelection(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "missing", "group.json")
	if groupPresentAt(missing, "") {
		t.Fatal("fixed box selected")
	}
	if !groupPresentAt(missing, "group") {
		t.Fatal("group flag did not refuse missing marker")
	}
	marker := filepath.Join(root, "group.json")
	if err := os.Symlink("missing", marker); err != nil {
		t.Fatal(err)
	}
	if !groupPresentAt(marker, "") {
		t.Fatal("dangling marker fell back to fixed")
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if groupPresentAt(filepath.Join(file, "group.json"), "") {
		t.Fatal("unrelated invalid fixed directory selected group")
	}
}
