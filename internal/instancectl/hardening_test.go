package instancectl

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// ensureExe lays out exactly the two links the templates bind (#214 item
// 2): app at the host's live link, live/<host> at ../app, nothing else in
// live/, and a second call repoints rather than failing.
func TestEnsureExeLaysOutOneBuild(t *testing.T) {
	root := filepath.Join(t.TempDir(), "exe")
	if err := ensureExe(root, "h.example.com", "/opt/carlos/live/h.example.com", "h.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "h.example.com", "live", "stray"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensureExe(root, "h.example.com", "/opt/carlos/live/h.example.com", "h.example.com"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(filepath.Join(root, "h.example.com", "app")); got != "/opt/carlos/live/h.example.com" {
		t.Errorf("app -> %q", got)
	}
	if got, _ := os.Readlink(filepath.Join(root, "h.example.com", "live", "h.example.com")); got != "../app" {
		t.Errorf("live/h.example.com -> %q", got)
	}
	entries, _ := os.ReadDir(filepath.Join(root, "h.example.com", "live"))
	if len(entries) != 1 {
		t.Errorf("live/ holds %d entries, want 1", len(entries))
	}
	for _, bad := range [][2]string{{"..", "h"}, {"a/b", "h"}, {"x", "../h"}, {"", "h"}} {
		if err := ensureExe(root, bad[0], "/t", bad[1]); err == nil {
			t.Errorf("ensureExe(%q, %q) accepted", bad[0], bad[1])
		}
	}
}

// A long host's hashed identifier keys the directory; the link inside is
// still named for the host, the path the trampoline execs.
func TestStartWritesTheHostsExeBeforeStarting(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "exe")
	ctl := &fakeCtl{}
	_, c := newServer(t, ctl, func(s *Server) { s.ExeRoot = exe })
	host := "a-very-long-hostname-that-gets-hashed.bdm.oncarlos.com"
	resp := post(t, c, "/start?host="+host+"&role=run&memory_max=536870912")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	iid := provision.InstanceID(host)
	if iid == host {
		t.Fatal("fixture host is not long enough to be hashed")
	}
	if got, _ := os.Readlink(filepath.Join(exe, iid, "live", host)); got != "../app" {
		t.Errorf("live/%s -> %q (dir %s)", host, got, iid)
	}
}

func TestResolverAllowPolicy(t *testing.T) {
	conf := []byte("nameserver 172.31.0.2\nnameserver 127.0.0.53\nnameserver 127.0.0.54\nnameserver 127.0.0.1\nnameserver ::1\n" +
		"nameserver 169.254.169.254\nnameserver 169.254.169.253\nnameserver 169.254.1.1\nnameserver fd00:ec2::253\n" +
		"nameserver fe80::1%eth0\nnameserver 0.0.0.0\nnameserver 172.31.0.2\noptions edns0\n")
	got := strings.Join(resolverAllow(conf), " ")
	if want := "169.254.169.253/32 172.31.0.2/32 fd00:ec2::253/128"; got != want {
		t.Errorf("allow = %q, want %q", got, want)
	}
	// review F1: resolved's stubs are loopback, and an allow on them is
	// an allow on every wildcard listener of the box.
	for _, stub := range []string{"127.0.0.53", "127.0.0.54"} {
		if ok, why := ResolverAllowed(netip.MustParseAddr(stub)); ok || !strings.Contains(why, "upstreams") {
			t.Errorf("%s allowed=%v %q", stub, ok, why)
		}
	}
}

// Where resolved runs, its upstream list is what instances see (the
// template binds it over /etc/resolv.conf), so it is what gets opened;
// without it, the box's own file.
func TestAllowFollowsTheFileInstancesSee(t *testing.T) {
	dir := t.TempDir()
	etc := filepath.Join(dir, "resolv.conf")
	up := filepath.Join(dir, "upstream.conf")
	if err := os.WriteFile(etc, []byte("nameserver 127.0.0.53\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctl := &fakeCtl{}
	s := &Server{Systemctl: ctl.run, Logf: t.Logf, ResolvConf: etc, ResolvedConf: up}
	if err := s.allowResolvers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := ctl.joined(); got != "set-property --runtime carlos-instances.slice IPAddressAllow=" {
		t.Errorf("stub only: %q", got)
	}
	if err := os.WriteFile(up, []byte("nameserver 10.0.0.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctl2 := &fakeCtl{}
	s.Systemctl = ctl2.run
	if err := s.allowResolvers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := ctl2.joined(); got != "set-property --runtime carlos-instances.slice IPAddressAllow= IPAddressAllow=10.0.0.2/32" {
		t.Errorf("upstreams: %q", got)
	}
}

// The allow is reset and re-written on carlos-instances.slice before the
// probe unit runs (#214 item 3).
func TestProbeRunReopensTheResolversFirst(t *testing.T) {
	dir := t.TempDir()
	resolv := filepath.Join(dir, "resolv.conf")
	if err := os.WriteFile(resolv, []byte("nameserver 10.0.0.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctl := &fakeCtl{}
	s, _ := newServer(t, ctl, func(s *Server) { s.ResolvConf = resolv; s.ExeRoot = filepath.Join(dir, "exe") })
	s.RunProbe(context.Background())
	calls := ctl.joined()
	want := "set-property --runtime carlos-instances.slice IPAddressAllow= IPAddressAllow=10.0.0.2/32\nstart carlos-instance-probe.service"
	if !strings.Contains(calls, want) {
		t.Errorf("calls:\n%s\nwant in order:\n%s", calls, want)
	}
	if got, _ := os.Readlink(filepath.Join(dir, "exe", "_probe", "app")); got != SystemBinary {
		t.Errorf("probe app -> %q", got)
	}
}

func TestDiskFloor(t *testing.T) {
	if f := DiskFloor(8 << 30); f != 1<<30 {
		t.Errorf("8 GiB: %d", f)
	}
	if f := DiskFloor(100 << 30); f != 10<<30 {
		t.Errorf("100 GiB: %d", f)
	}
}

// Below the floor a start and a seed are refused with 507 and no unit is
// touched (#214 item 1).
func TestStartAndSeedRefuseBelowTheDiskFloor(t *testing.T) {
	ctl := &fakeCtl{}
	_, c := newServer(t, ctl, func(s *Server) {
		s.Statfs = func(string) (uint64, uint64, error) { return 900 << 20, 8 << 30, nil }
	})
	for _, path := range []string{"/start?host=h.example.com&role=run&memory_max=536870912", "/seed?host=h.example.com&memory_max=536870912"} {
		resp := post(t, c, path)
		if resp.StatusCode != http.StatusInsufficientStorage {
			t.Errorf("%s: status %d", path, resp.StatusCode)
		}
	}
	if calls := ctl.joined(); calls != "" {
		t.Errorf("systemctl called: %s", calls)
	}
}

// The guard warns and never stops (review F2): usage cannot be attributed
// reliably from here, and a stop from here would bypass the activator's
// fence, so a full disk refuses new starts and leaves awake instances be.
func TestFullDiskWarnsAndStopsNothing(t *testing.T) {
	ctl := &fakeCtl{}
	var logged []string
	s := &Server{Systemctl: ctl.run, DataRoot: t.TempDir(),
		Logf:   func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) },
		Statfs: func(string) (uint64, uint64, error) { return 100 << 20, 8 << 30, nil }}
	if !s.warnIfFull() {
		t.Fatal("no warning below the floor")
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "refusing every instance start") {
		t.Errorf("logged %q", logged)
	}
	if calls := ctl.joined(); calls != "" {
		t.Errorf("systemctl called: %s", calls)
	}
	s.Statfs = func(string) (uint64, uint64, error) { return 4 << 30, 8 << 30, nil }
	if s.warnIfFull() {
		t.Error("warned with room")
	}
}
