//go:build linux

package instancectl

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hairpin"
)

func TestHairpinDenyRefreshOnlyChanges(t *testing.T) {
	if _, err := os.Lstat(hairpin.RuntimeDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unit fixture refuses an existing hairpin runtime directory", err)
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	c := hairpin.Config{V: 1, Region: "ie", PublicIPs: []string{"8.8.8.8", "9.9.9.9"}, PublicIPv4: "1.1.1.1", PrimaryIPv4: "172.31.7.19", PrivateCIDR: "172.31.0.0/16", BootID: "12345678-1234-1234-1234-123456789abc", Account: "123456789012", InstanceID: "i-0123456789abcdef0"}
	rules, err := c.Rules()
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("nft", "#!/bin/sh\necho checked >> '"+filepath.Join(dir, "checks")+"'\n/bin/cat <<'RULES'\n"+rules+"\nRULES\n")
	write("ip", `#!/bin/sh
case "$*" in
 '-j -4 addr show dev carlos-hairpin') echo '[{"addr_info":[{"local":"8.8.8.8","prefixlen":32},{"local":"9.9.9.9","prefixlen":32}]}]' ;;
 '-j -d link show') echo '[{"ifname":"carlos-hairpin","linkinfo":{"info_kind":"dummy"}}]' ;;
 '-4 addr flush dev carlos-hairpin') ;;
 '-j -4 route show table local dev carlos-hairpin') echo '[]' ;;
 *) exit 2 ;;
esac
`)
	local := parsePrefixes("172.31.7.19/32", "8.8.8.8/32", "9.9.9.9/32")
	ctl := &fakeCtl{}
	s := &Server{Systemctl: ctl.run, Logf: t.Logf, LocalAddrs: func() ([]netip.Prefix, error) { return local, nil }}
	l := &hairpin.Lease{Config: c, State: hairpin.State{Active: true}}
	ctx := context.WithValue(t.Context(), hairpinLeaseKey{}, l)
	// The loop must still verify active state when the effective deny is unchanged.
	ticks := make(chan time.Time, 3)
	for range 3 {
		ticks <- time.Time{}
	}
	loopCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	n := 0
	s.denyLoopWith(loopCtx, ticks, func() {
		n++
		if n == 3 {
			cancel()
		}
	})
	if got := ctl.count("set-property"); got != 1 {
		t.Errorf("unchanged active deny applied %d times, want 1", got)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "checks")); err != nil || string(b) != "checked\nchecked\nchecked\n" {
		t.Errorf("active readbacks: %q %v", b, err)
	}
	// Even if the last applied deny already equals the full local set, a failed
	// readback must reapply it and return the refusal.
	s.lastDeny = denySet(local)
	write("nft", "#!/bin/sh\nexit 1\n")
	before := ctl.count("set-property")
	if err := s.denyLocalAddrs(ctx); err == nil {
		t.Fatal("failed verification accepted")
	}
	if ctl.count("set-property") != before+1 {
		t.Fatal("failed verification did not restore full deny")
	}
	if l.State.Active {
		t.Fatal("failed verification retained active state")
	}
	// Inactive and unchanged: no systemctl or command readback work on a tick.
	before = ctl.count("set-property")
	if err := s.denyLocalAddrs(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.denyLocalAddrs(ctx); err != nil {
		t.Fatal(err)
	}
	if ctl.count("set-property") != before {
		t.Error("unchanged inactive deny was applied")
	}
	local = append(local, netip.MustParsePrefix("2001:db8::1/128"))
	if err := s.denyLocalAddrs(ctx); err != nil {
		t.Fatal(err)
	}
	if ctl.count("set-property") != before+1 {
		t.Error("changed deny was not applied")
	}
}
