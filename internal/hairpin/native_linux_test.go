//go:build linux

package hairpin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHairpinFenceReadback(t *testing.T) {
	c := fixtureConfig()
	rules, err := c.Rules()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"verified", rules, true},
		{"missing", "", false},
		{"extra-port", strings.Replace(rules, "{ 80, 443 }", "{ 80, 443, 3333 }", 1), false},
		{"missing-input", strings.Replace(rules, "hook input", "hook forward", 1), false},
		{"foreign-address", strings.ReplaceAll(rules, "9.9.9.9", "8.8.4.4"), false},
		{"established-bypass", strings.Replace(rules, "  ip daddr", "  ct state established accept\n  ip daddr", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := "#!/bin/sh\n/bin/cat <<'RULES'\n" + tc.body + "\nRULES\n"
			if err := os.WriteFile(filepath.Join(dir, "nft"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			l := &Lease{Config: c}
			err := l.Verify(context.Background())
			if (err == nil) != tc.ok {
				t.Fatalf("readback %s: %v", tc.name, err)
			}
			if !tc.ok && (!errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), "nft readback differs") || !strings.Contains(err.Error(), "got=")) {
				t.Fatalf("readback refusal lost cause or evidence: %v", err)
			}
		})
	}
}

func TestHairpinAddressReadback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, tc := range []struct {
		body   string
		on, ok bool
	}{
		{"[]\n", false, true},
		{"[]\n", true, false},
		{"null", false, false},
		{"[", false, false},
		{`[{"addr_info":[{"local":"8.8.8.8","prefixlen":32},{"local":"9.9.9.9","prefixlen":32}]}]`, true, true},
		{`[{"addr_info":[{"local":"8.8.8.8","prefixlen":32},{"local":"9.9.9.9","prefixlen":32},{"local":"8.8.4.4","prefixlen":32}]}]`, true, false},
		{`[{"addr_info":[{"local":"8.8.8.8","prefixlen":24},{"local":"9.9.9.9","prefixlen":32}]}]`, true, false},
		{`[{"addr_info":[]}]`, false, true},
		{`[{"addr_info":[{"local":"8.8.8.8","prefixlen":32}]}]`, false, false},
	} {
		if err := os.WriteFile(filepath.Join(dir, "ip"), []byte("#!/bin/sh\n/bin/cat <<'JSON'\n"+tc.body+"\nJSON\n"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := (&Lease{Config: fixtureConfig()}).CheckAddresses(context.Background(), tc.on); (err == nil) != tc.ok {
			t.Fatalf("%s: %v", tc.body, err)
		}
	}
}

func TestHairpinRemovalChecksLocalRoutes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, tc := range []struct {
		name, routes string
		ok           bool
	}{
		{"empty", "[]", true},
		{"surviving", `[{"type":"local","dst":"8.8.8.8","dev":"carlos-hairpin"}]`, false},
		{"null", "null", false},
		{"malformed", "[", false},
		{"unreadable", "ERROR", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := `#!/bin/sh
case "$*" in
 '-j -d link show') echo '[{"ifname":"carlos-hairpin","linkinfo":{"info_kind":"dummy"}}]' ;;
 '-4 addr flush dev carlos-hairpin') ;;
 '-j -4 addr show dev carlos-hairpin') echo '[]' ;;
 '-j -4 route show table local dev carlos-hairpin')
` + "[ '" + tc.routes + "' != ERROR ] || exit 1\necho '" + tc.routes + "'\n;;\n*) exit 2 ;;\nesac\n"
			if err := os.WriteFile(filepath.Join(dir, "ip"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			err := (&Lease{Config: fixtureConfig()}).Addresses(t.Context(), false)
			if (err == nil) != tc.ok {
				t.Fatalf("removal with %s routes: %v", tc.name, err)
			}
		})
	}
}
