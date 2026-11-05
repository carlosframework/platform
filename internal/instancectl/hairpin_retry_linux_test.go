//go:build linux

package instancectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hairpin"
)

type hairpinHandlerFixture struct {
	s                   *Server
	l                   *hairpin.Lease
	p                   hairpin.Process
	dir                 string
	ctx                 context.Context
	addresses           bool
	failAdd, failRemove bool
	watches             int
	saved               hairpin.State
}

func newHairpinHandlerFixture(t *testing.T) *hairpinHandlerFixture {
	t.Helper()
	f := &hairpinHandlerFixture{dir: t.TempDir()}
	var err error
	f.p, err = hairpin.Identity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	f.l = &hairpin.Lease{Config: hairpin.Config{V: 1, Region: "ie", PublicIPs: []string{"8.8.8.8", "9.9.9.9"}, PublicIPv4: "1.1.1.1", PrimaryIPv4: "172.31.7.19", PrivateCIDR: "172.31.0.0/16", BootID: f.p.Boot, Account: "123456789012", InstanceID: "i-0123456789abcdef0"}}
	f.ctx = context.WithValue(t.Context(), hairpinLeaseKey{}, f.l)
	auth, watch, save, addresses, euid := hairpinAuthenticate, hairpinWatchExit, hairpinSave, hairpinAddresses, hairpinEUID
	t.Cleanup(func() {
		hairpinAuthenticate, hairpinWatchExit, hairpinSave, hairpinAddresses, hairpinEUID = auth, watch, save, addresses, euid
	})
	hairpinAuthenticate = func(_ context.Context, _ net.Conn, p hairpin.Process) error {
		if p != f.p {
			return errors.New("stale process")
		}
		return nil
	}
	hairpinWatchExit = func(hairpin.Process, func()) (func(), error) { f.watches++; return func() {}, nil }
	hairpinSave = func(l *hairpin.Lease, state hairpin.State) error { l.State = state; f.saved = state; return nil }
	hairpinAddresses = func(_ *hairpin.Lease, _ context.Context, on bool) error {
		if on && f.failAdd {
			f.failAdd = false
			return errors.New("address add failed")
		}
		if !on && f.failRemove {
			return errors.New("address removal failed")
		}
		f.addresses = on
		body := `[]`
		if on {
			body = `[{"addr_info":[{"local":"8.8.8.8","prefixlen":32},{"local":"9.9.9.9","prefixlen":32}]}]`
		}
		return os.WriteFile(filepath.Join(f.dir, "addresses"), []byte(body), 0600)
	}
	hairpinEUID = func() int { return 0 }
	t.Setenv("PATH", f.dir)
	rules, err := f.l.Config.Rules()
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, "rules", rules)
	f.write(t, "addresses", "[]")
	f.write(t, "nft", "#!/bin/sh\ncase \"$*\" in\n '-f -') /bin/cat >/dev/null; echo installed >> '"+f.dir+"/installs';;\n *) /bin/cat '"+f.dir+"/rules';;\nesac\n")
	f.write(t, "ip", "#!/bin/sh\ncase \"$*\" in\n '-j -4 addr show dev carlos-hairpin') /bin/cat '"+f.dir+"/addresses';;\n '-j -d link show') echo '[{\"ifname\":\"carlos-hairpin\",\"linkinfo\":{\"info_kind\":\"dummy\"}}]';;\n 'link set dev carlos-hairpin up') ;;\n *) exit 2;;\nesac\n")
	f.write(t, "systemctl", fmt.Sprintf("#!/bin/sh\necho MainPID=%d\necho LoadState=loaded\n", f.p.PID))
	f.s = &Server{Logf: t.Logf, LocalAddrs: func() ([]netip.Prefix, error) {
		return parsePrefixes("172.31.7.19/32", "8.8.8.8/32", "9.9.9.9/32"), nil
	}, Systemctl: func(context.Context, ...string) (string, error) { return "", nil }}
	return f
}

func (f *hairpinHandlerFixture) write(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
}
func (f *hairpinHandlerFixture) request(t *testing.T, on bool, p hairpin.Process) int {
	t.Helper()
	raw, err := json.Marshal(hairpinRequest{Enable: &on, Process: p})
	if err != nil {
		t.Fatal(err)
	}
	local, remote := net.Pipe()
	defer local.Close()
	defer remote.Close()
	r := httptest.NewRequest("POST", "/group-hairpin", strings.NewReader(string(raw)))
	r = r.WithContext(requestConnContext(f.ctx, local))
	w := httptest.NewRecorder()
	f.s.handleHairpin(w, r)
	return w.Code
}
func (f *hairpinHandlerFixture) state(t *testing.T, active, closed bool) {
	t.Helper()
	want := hairpin.State{Process: f.p, Active: active, Closed: closed}
	if f.l.State != want || f.saved != want {
		t.Fatalf("state=%+v saved=%+v want=%+v", f.l.State, f.saved, want)
	}
}
func (f *hairpinHandlerFixture) fullDeny(t *testing.T) {
	t.Helper()
	for _, ip := range f.l.Config.PublicIPs {
		if !strings.Contains(fmt.Sprint(f.s.lastDeny), ip+"/32") {
			t.Fatalf("missing deny for %s: %v", ip, f.s.lastDeny)
		}
	}
}

func TestGroupHairpinHandlerFailedEnableRetry(t *testing.T) {
	f := newHairpinHandlerFixture(t)
	f.failAdd = true
	if got := f.request(t, true, f.p); got != 503 {
		t.Fatalf("failed enable=%d", got)
	}
	f.state(t, false, false)
	stale := f.p
	stale.Start += "0"
	if got := f.request(t, true, stale); got != 403 {
		t.Fatalf("stale retry=%d", got)
	}
	f.state(t, false, false)
	f.fullDeny(t)
	if f.addresses {
		t.Fatal("rollback retained addresses")
	}
	if got := f.request(t, true, f.p); got != 204 {
		t.Fatalf("retry=%d, want 204; state=%+v", got, f.l.State)
	}
	f.state(t, true, false)
}

func TestGroupHairpinHandlerVerifyFailureRetry(t *testing.T) {
	f := newHairpinHandlerFixture(t)
	if got := f.request(t, true, f.p); got != 204 {
		t.Fatal(got)
	}
	f.write(t, "rules", "invalid")
	if got := f.request(t, true, f.p); got != 503 {
		t.Fatal(got)
	}
	f.state(t, false, false)
	f.fullDeny(t)
	if f.addresses {
		t.Fatal("verify rollback retained addresses")
	}
	rules, _ := f.l.Config.Rules()
	f.write(t, "rules", rules)
	if got := f.request(t, true, f.p); got != 204 {
		t.Fatalf("retry=%d", got)
	}
	f.state(t, true, false)
}

func TestGroupHairpinHandlerTombstones(t *testing.T) {
	for _, mode := range []string{"disable", "clear", "deny", "resume"} {
		t.Run(mode, func(t *testing.T) {
			f := newHairpinHandlerFixture(t)
			if got := f.request(t, true, f.p); got != 204 {
				t.Fatal(got)
			}
			switch mode {
			case "disable":
				if got := f.request(t, false, f.p); got != 204 {
					t.Fatal(got)
				}
			case "clear":
				if err := ClearGroupHairpin(f.ctx); err != nil {
					t.Fatal(err)
				}
			case "deny":
				f.write(t, "rules", "invalid")
				if err := f.s.denyLocalAddrs(f.ctx); err == nil {
					t.Fatal("revocation accepted")
				}
			case "resume":
				f.write(t, "rules", "invalid")
				if err := f.s.resumeGroupHairpin(f.ctx); err != nil {
					t.Fatal(err)
				}
			}
			f.state(t, false, true)
			before, _ := os.ReadFile(filepath.Join(f.dir, "installs"))
			watches := f.watches
			if got := f.request(t, true, f.p); got != 409 {
				t.Fatalf("retry=%d", got)
			}
			after, _ := os.ReadFile(filepath.Join(f.dir, "installs"))
			if string(after) != string(before) || f.watches != watches {
				t.Fatal("tombstone checked after enable")
			}
			stale := f.p
			stale.Start += "0"
			if got := f.request(t, true, stale); got != 403 {
				t.Fatalf("stale identity=%d", got)
			}
			f.state(t, false, true)
		})
	}
}

func TestGroupHairpinHandlerRollbackFailedRemovalRestoresDeny(t *testing.T) {
	f := newHairpinHandlerFixture(t)
	if got := f.request(t, true, f.p); got != 204 {
		t.Fatal(got)
	}
	f.write(t, "rules", "invalid")
	f.failRemove = true
	if got := f.request(t, true, f.p); got != 503 {
		t.Fatal(got)
	}
	f.state(t, false, false)
	if !f.addresses {
		t.Fatal("fixture did not retain addresses on failed removal")
	}
	f.fullDeny(t)
	f.failRemove = false
	rules, _ := f.l.Config.Rules()
	f.write(t, "rules", rules)
	if got := f.request(t, true, f.p); got != 204 {
		t.Fatalf("retry=%d", got)
	}
	f.state(t, true, false)
}

func TestGroupHairpinHandlerEnableReadbackFailureRetries(t *testing.T) {
	f := newHairpinHandlerFixture(t)
	// Exemption refresh verifies again before the first exemption is applied.
	local := f.s.LocalAddrs
	f.s.LocalAddrs = func() ([]netip.Prefix, error) {
		if f.addresses {
			f.write(t, "rules", "invalid")
		}
		return local()
	}
	if got := f.request(t, true, f.p); got != 503 {
		t.Fatal(got)
	}
	f.state(t, false, false)
	f.fullDeny(t)
	f.s.LocalAddrs = local
	rules, _ := f.l.Config.Rules()
	f.write(t, "rules", rules)
	if got := f.request(t, true, f.p); got != 204 {
		t.Fatalf("readback retry=%d", got)
	}
	f.state(t, true, false)
}

func TestGroupHairpinHandlerSuccessorFailedEnableRetry(t *testing.T) {
	f := newHairpinHandlerFixture(t)
	f.l.State = hairpin.State{Process: hairpin.Process{PID: 123, Start: "old", Boot: f.p.Boot}, Active: true}
	f.failAdd = true
	if got := f.request(t, true, f.p); got != 503 {
		t.Fatal(got)
	}
	f.state(t, false, false)
	if got := f.request(t, true, f.p); got != 204 {
		t.Fatalf("successor retry=%d", got)
	}
	f.state(t, true, false)
}
