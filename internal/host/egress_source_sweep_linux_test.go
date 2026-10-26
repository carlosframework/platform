//go:build linux

package host

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// sliceCtl is a systemctl that keeps each slice's IPAddressAllow as
// set-property --runtime leaves it, and answers show from it.
type sliceCtl struct {
	mu    sync.Mutex
	allow map[string]string
	// pause, when set, holds the next show of that slice: it says so on
	// paused and waits for resume.
	pause          string
	paused, resume chan struct{}
}

func (c *sliceCtl) run(_ context.Context, args ...string) (string, error) {
	c.mu.Lock()
	if len(args) == 5 && args[0] == "show" && c.pause != "" && args[4] == c.pause {
		c.pause = ""
		c.mu.Unlock()
		c.paused <- struct{}{}
		<-c.resume
		c.mu.Lock()
	}
	defer c.mu.Unlock()
	switch {
	case len(args) == 5 && args[0] == "show":
		return c.allow[args[4]] + "\n", nil
	case len(args) >= 4 && args[0] == "set-property":
		v := ""
		for _, a := range args[3:] {
			v = strings.TrimPrefix(a, "IPAddressAllow=")
		}
		c.allow[args[2]] = v
		return "", nil
	}
	return "", nil
}

// populatedHostCgroup lays out, under a fixture cgroup root, host's slice
// running its run unit, as cgroupfs shows it: processes live in the unit's
// cgroup, so both read "populated 1".
func populatedHostCgroup(t *testing.T, root, host string) {
	t.Helper()
	slice := filepath.Join(root, "carlos.slice", "carlos-instances.slice", instancectl.SliceName(host))
	for _, dir := range []string{slice, filepath.Join(slice, instancectl.UnitName(instancectl.RoleRun, host))} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// held is what host's slice holds.
func (c *sliceCtl) held(host string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.allow[instancectl.SliceName(host)]
}

// TestRegistryEgressSourceReadsOncePerSweep is the batching ruling: the
// asserter's real Sweep over several populated slices reads the registry
// once and answers every host, and the rail, from that read; the next
// sweep reads once more; an Assert outside a sweep (a start path, POST
// /egress) reads afresh.
func TestRegistryEgressSourceReadsOncePerSweep(t *testing.T) {
	t.Parallel()
	reg, dd := egressRegistry(t)
	clock := &testClock{now: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	hosts := []string{"shop-a.example.com", "shop-b.example.com", "shop-c.example.com"}
	cgroup := t.TempDir()
	for _, h := range hosts {
		upsertRows(t, reg, nestedRow(dd, h))
		setAllow(t, reg, h, "10.0.5.20", unixText(clock.Now().Add(time.Hour)))
		populatedHostCgroup(t, cgroup, h)
	}
	upsertRows(t, reg, registry.Route{Host: "console.example.com", Kind: "instance", App: "console", Addr: "127.0.0.1:8090",
		Backing: registry.BackingUnit, Unit: "console.service"})
	units := &fakeUnitShow{units: map[string]string{"console.service": "User=console\nDynamicUser=no\n"}}
	var reads atomic.Int32
	path := reg.Path()
	rs := newRegistrySource(dd, clock.Now, func() ([]registry.Route, error) {
		reads.Add(1)
		return listRegistryReadOnly(path)
	}, units.run)
	rs.lookupUID = fakeUsers
	rs.cgroupRoot = t.TempDir()
	src := rs.read
	ctl := &sliceCtl{allow: map[string]string{}}
	e := &instancectl.EgressAsserter{
		Systemctl:  ctl.run,
		Source:     src,
		LocalAddrs: func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, nil },
		CgroupRoot: cgroup,
		Hosts:      registryEgressHosts(dd),
		Logf:       func(string, ...any) {},
	}

	e.Sweep(context.Background())
	if n := reads.Load(); n != 1 {
		t.Fatalf("one sweep over %d hosts read the registry %d times, want 1", len(hosts), n)
	}
	// One read of the named unit's user and one batched read of the
	// box's services (the rail's evidence, final review F2) per sweep.
	if n := len(units.calls); n != 2 || units.calls[1] != strings.Join(railShowArgs, " ") {
		t.Fatalf("one sweep asked systemctl %q, want the console unit's user, then the box's services, once each", units.calls)
	}
	reps := e.Reports()
	for _, h := range hosts {
		if r := reps[h]; r.State != "" || len(r.Allowed) != 1 || r.Allowed[0] != "10.0.5.20" {
			t.Fatalf("%s after the sweep: %+v, want 10.0.5.20 allowed", h, r)
		}
	}

	e.Sweep(context.Background())
	if n := reads.Load(); n != 2 {
		t.Fatalf("two sweeps read the registry %d times, want 2", n)
	}
	// A start path's Assert reads afresh: a revoke written just now lands.
	setAllow(t, reg, "shop-b.example.com", "", "")
	if err := e.Assert(context.Background(), "shop-b.example.com"); err != nil {
		t.Fatal(err)
	}
	if n := reads.Load(); n != 3 {
		t.Fatalf("an Assert outside a sweep: %d registry reads in all, want 3", n)
	}
	if r := e.Reports()["shop-b.example.com"]; len(r.Allowed) != 0 {
		t.Fatalf("shop-b after its revoke: %+v, want nothing allowed", r)
	}
}

// TestRegistryEgressSweepCannotReopenARevoke is review finding 2: a sweep
// reads the registry once, while shop-a and shop-b both hold an allow;
// it is held at shop-a; shop-b's allow is revoked in the registry and a
// start path's Assert closes it; the sweep resumes and asserts shop-b.
// It must answer from the newer read, so shop-b stays closed.
func TestRegistryEgressSweepCannotReopenARevoke(t *testing.T) {
	t.Parallel()
	reg, dd := egressRegistry(t)
	clock := &testClock{now: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	cgroup := t.TempDir()
	const a, b = "shop-a.example.com", "shop-b.example.com"
	for _, h := range []string{a, b} {
		upsertRows(t, reg, nestedRow(dd, h))
		setAllow(t, reg, h, "10.0.5.20", unixText(clock.Now().Add(time.Hour)))
		populatedHostCgroup(t, cgroup, h)
	}
	src := testEgressSource(t, dd, clock.Now)
	ctl := &sliceCtl{allow: map[string]string{}, paused: make(chan struct{}), resume: make(chan struct{})}
	e := &instancectl.EgressAsserter{
		Systemctl:  ctl.run,
		Source:     src,
		LocalAddrs: func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, nil },
		CgroupRoot: cgroup,
		Logf:       func(string, ...any) {},
	}
	e.Sweep(context.Background())
	if got := ctl.held(b); got != "10.0.5.20/32" {
		t.Fatalf("shop-b after the first sweep holds %q, want 10.0.5.20/32", got)
	}

	// The second sweep reads the registry at shop-a, then is held there.
	ctl.mu.Lock()
	ctl.pause = instancectl.SliceName(a)
	ctl.mu.Unlock()
	done := make(chan struct{})
	go func() { defer close(done); e.Sweep(context.Background()) }()
	<-ctl.paused

	setAllow(t, reg, b, "", "")
	if err := e.Assert(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if got := ctl.held(b); got != "" {
		t.Fatalf("shop-b after its revoke holds %q, want nothing", got)
	}

	close(ctl.resume)
	<-done
	if got := ctl.held(b); got != "" {
		t.Fatalf("the held sweep re-opened shop-b's revoked allow: it holds %q", got)
	}
	if r := e.Reports()[b]; len(r.Allowed) != 0 {
		t.Fatalf("shop-b's report after the sweep: %+v, want nothing allowed", r)
	}
}
