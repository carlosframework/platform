//go:build linux

package host

// Nested (isolated exec) instances in the metrics sweep, end to end on one
// box: a real registry, a real activator waking and stopping through a
// stand-in backend, the nested layout's cgroup tree as instance-control
// lays it out (carlos-instances-<id>.slice/<unit>, written here into a temp
// root), the sampler's tick and flush, and the chunk the console reads.
// The real tree under systemd is TestRootRunnerNestedUnitsAreSampled.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// nestedBackend starts nothing real: the wake's process is a plannedProc,
// and its units are whatever the test writes into the cgroup tree.
type nestedBackend struct{}

func (nestedBackend) Acquire(context.Context, registry.Route) (activator.Lease, error) {
	return plannedLease{}, nil
}
func (nestedBackend) Restore(context.Context, registry.Route) (bool, error) { return false, nil }
func (nestedBackend) Seed(context.Context, registry.Route) error            { return nil }
func (nestedBackend) Start(context.Context, registry.Route) (activator.Proc, string, error) {
	return &plannedProc{}, "v1", nil
}
func (nestedBackend) NextDue(context.Context, registry.Route) (int64, error) { return 0, nil }
func (nestedBackend) HasSidecar(registry.Route) bool                         { return false }
func (nestedBackend) StartSidecar(context.Context, registry.Route) (activator.Proc, error) {
	return nil, errors.New("no sidecar")
}
func (nestedBackend) StartWorker(context.Context, registry.Route, map[string]string) (activator.Proc, string, error) {
	return nil, "", errors.New("no worker")
}

const nestedHost = "eu.shop.example.com"

// nestedBox is one box: its registry, its activator and its nested root.
type nestedBox struct {
	reg    *registry.Registry
	svc    *activator.Service
	root   string
	socket string
	start  nestedStart
	sm     *sampler
	at     time.Time
}

func newNestedBox(t *testing.T) *nestedBox {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	b := &nestedBox{reg: reg, root: t.TempDir(), socket: healthySocket(t), sm: &sampler{},
		at: time.Date(2026, 10, 26, 20, 0, 0, 0, time.UTC)}
	b.restartAgent(t)
	return b
}

// restartAgent is a new agent on the box: a fresh activator, and the
// nested layout snapshotted before it can start anything (runAgent's
// order).
func (b *nestedBox) restartAgent(t *testing.T) {
	t.Helper()
	b.start = snapshotNestedUnits(b.root)
	b.svc = activator.New(activator.Config{Bucket: "hib", Idle: time.Hour}, nestedBackend{}, b.reg)
	b.svc.Routes = b.reg
	svc := b.svc
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	b.sm = &sampler{}
}

// mint is the provision pass minting host for acct's app on this box.
func (b *nestedBox) mint(t *testing.T, acct string) {
	t.Helper()
	if err := b.reg.Upsert(registry.Route{Host: nestedHost, Kind: "instance", Account: acct, App: "shop",
		Socket: b.socket, Hibernate: true, Provisioned: true, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
}

// wake serves one request: the activator wakes the host for its row.
func (b *nestedBox) wake(t *testing.T) {
	t.Helper()
	rt, err := b.reg.Get(nestedHost)
	if err != nil || rt == nil {
		t.Fatalf("route: %+v %v", rt, err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://"+nestedHost+"/", nil)
	if !b.svc.ServeHTTP(rec, req, *rt, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})) || rec.Code != http.StatusOK {
		t.Fatalf("wake = %d %s", rec.Code, rec.Body)
	}
}

// stop puts every entry down, as a retirement or an idle sleep does.
func (b *nestedBox) stop(t *testing.T) {
	t.Helper()
	b.svc.RetireExcept(map[string]bool{})
	deadline := time.Now().Add(5 * time.Second)
	for !b.svc.Quiesced(nestedHost) {
		if time.Now().After(deadline) {
			t.Fatal("the entry did not stop")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// unit writes (or rewrites) one unit cgroup of host's slice, as systemd
// does for a unit instance-control starts.
func (b *nestedBox) unit(t *testing.T, unit string, usec, mem int64) string {
	t.Helper()
	dir := filepath.Join(b.root, instancectl.SliceName(nestedHost), unit)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"cpu.stat":       "usage_usec " + strconv.FormatInt(usec, 10) + "\n",
		"memory.current": strconv.FormatInt(mem, 10) + "\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// tick is one sampler tick and flush through production code; it returns
// the host's reading as the chunk carries it.
func (b *nestedBox) tick(t *testing.T) metrics.UnitSample {
	t.Helper()
	b.at = b.at.Add(time.Minute)
	f := 0.4
	src := unitSources{nestedHosts: func() []string { return routeHostNames(b.reg) }, nestedRoot: b.root, nestedAtStart: b.start}
	p := realSampleProbes("", src, func() map[string]metrics.Vouch { return metricsOwners(b.reg, b.svc, nil) })
	p.procStat = func() *metrics.CPUCounters { return nil }
	p.loadavg = func() (*float64, *float64, *float64) { return nil, nil, nil }
	p.memFrac = func() *float64 { return &f }
	p.diskFrac = func() *float64 { return &f }
	at := b.at
	p.now = func() time.Time { return at }
	// The real probe also scans the box's own system.slice; only the
	// nested tree under test is read here.
	units := p.units
	p.units = func() map[string]unitRaw {
		out := map[string]unitRaw{}
		for k, v := range units() {
			if k == cgroup.ExecName(nestedHost) {
				out[k] = v
			}
		}
		return out
	}
	b.sm.tick(p)
	store := release.NewDirStore(t.TempDir())
	if err := metricsFlush(context.Background(), store, "box-b", b.sm, at); err != nil {
		t.Fatal(err)
	}
	body, _, err := store.Get(context.Background(), metrics.RawKey("box-b", metrics.HourOf(at)))
	if err != nil {
		t.Fatal(err)
	}
	var chunk metrics.RawChunk
	if err := json.Unmarshal(body, &chunk); err != nil {
		t.Fatal(err)
	}
	return chunk.Samples[len(chunk.Samples)-1].Units[cgroup.ExecName(nestedHost)]
}

func owner(u metrics.UnitSample) string {
	if u.Owner == nil {
		return ""
	}
	return u.Owner.Account + "/" + u.Owner.App
}

// TestNestedInstanceIsSampledAndTagged: a nested instance's units are
// read from its slice, summed into one reading under carlos-exec@<host>,
// and tagged with its tenant once two ticks of the same entry agree.
func TestNestedInstanceIsSampledAndTagged(t *testing.T) {
	b := newNestedBox(t)
	b.mint(t, "bdn")
	b.wake(t)
	b.unit(t, instancectl.UnitName(instancectl.RoleRun, nestedHost), 1_000_000, 3<<20)
	b.unit(t, instancectl.UnitName(instancectl.RoleSidecar, nestedHost), 500_000, 1<<20)
	first := b.tick(t)
	if first.MemBytes == nil || *first.MemBytes != 4<<20 {
		t.Fatalf("nested reading = %+v, want the two units' memory summed (4 MB)", first)
	}
	if owner(first) != "bdn/shop" {
		t.Fatalf("first reading owner = %q, want bdn/shop", owner(first))
	}
	b.unit(t, instancectl.UnitName(instancectl.RoleRun, nestedHost), 4_000_000, 3<<20)
	second := b.tick(t)
	if second.CPUFrac == nil || owner(second) != "bdn/shop" {
		t.Fatalf("second reading = cpu %v owner %q, want a CPU fraction tagged bdn/shop", second.CPUFrac, owner(second))
	}
}

// TestNestedReusedHostname: the hostname was the rival's on this box, then
// this account's. Its units are new cgroups, but the host has had two
// tenants in this agent's life, so nothing is vouched until the agent
// restarts; after a restart, a unit still there from before the restart is
// a leftover, and only a reading wholly of units this agent started is
// tagged.
func TestNestedReusedHostname(t *testing.T) {
	b := newNestedBox(t)
	b.mint(t, "rival")
	b.wake(t)
	old := b.unit(t, instancectl.UnitName(instancectl.RoleRun, nestedHost), 9_000_000, 11<<20)
	if u := b.tick(t); owner(u) != "rival/shop" {
		t.Fatalf("predecessor's reading owner = %q, want rival/shop", owner(u))
	}
	b.stop(t)
	if err := os.RemoveAll(old); err != nil {
		t.Fatal(err)
	}
	if err := b.reg.Delete(nestedHost); err != nil {
		t.Fatal(err)
	}
	b.mint(t, "bdn")
	b.wake(t)
	b.unit(t, instancectl.UnitName(instancectl.RoleRun, nestedHost), 200_000, 2<<20)
	for i := 0; i < 2; i++ {
		if u := b.tick(t); u.Owner != nil {
			t.Fatalf("tick %d after the hostname changed tenant: owner %q, want none", i, owner(u))
		}
	}

	// The agent restarts while the unit is still there (its stop in
	// flight): a leftover until it goes.
	b.restartAgent(t)
	b.wake(t)
	if u := b.tick(t); u.Owner != nil || u.MemBytes == nil {
		t.Fatalf("reading with a unit from before the restart = owner %q mem %v, want a reading, untagged", owner(u), u.MemBytes)
	}
	// The new generation's unit starts, then the old one goes. (Created
	// first because a temp filesystem may hand a removed dir's inode to the
	// next one; cgroupfs never reuses a cgroup id.)
	b.unit(t, instancectl.GenUnitName(nestedHost, 1), 100_000, 2<<20)
	if err := os.RemoveAll(filepath.Join(b.root, instancectl.SliceName(nestedHost), instancectl.UnitName(instancectl.RoleRun, nestedHost))); err != nil {
		t.Fatal(err)
	}
	// Its first reading's CPU delta starts from the leftover's counter
	// (CarryTags); the next is wholly this agent's units.
	if u := b.tick(t); u.Owner != nil {
		t.Fatalf("first reading after the leftover went = owner %q, want none", owner(u))
	}
	if u := b.tick(t); owner(u) != "bdn/shop" {
		t.Fatalf("reading of a unit this agent started = owner %q, want bdn/shop", owner(u))
	}
}

// TestNestedSnapshotUnreadable: when the nested layout cannot be listed at
// agent start, nothing in it is known to be this agent's.
func TestNestedSnapshotUnreadable(t *testing.T) {
	if st := snapshotNestedUnits(filepath.Join(t.TempDir(), "absent")); st.unswept || len(st.ids) != 0 {
		t.Fatalf("a box with no nested layout = %+v, want clean", st)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "carlos-instances-x.slice"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o300); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(root, 0o755) //nolint:errcheck
	if _, err := os.ReadDir(root); err == nil {
		t.Skip("listable without read permission (running as root?)")
	}
	if st := snapshotNestedUnits(root); !st.unswept {
		t.Fatal("an unlistable nested layout counted as swept")
	}
	b := &nestedBox{root: t.TempDir()}
	b.unit(t, instancectl.UnitName(instancectl.RoleRun, nestedHost), 1, 1)
	got := nestedUnitReadings(b.root, []string{nestedHost}, nestedStart{unswept: true})
	if r, ok := got[cgroup.ExecName(nestedHost)]; !ok || !r.leftover {
		t.Fatalf("a reading after an unswept start = %+v, want a leftover", got)
	}
	if r := nestedUnitReadings(b.root, []string{nestedHost}, nestedStart{})[cgroup.ExecName(nestedHost)]; r.leftover {
		t.Fatal("a reading after a clean start is a leftover")
	}
}

// TestNestedCPUDeltaOverTheSameUnits (Astra, nested branch round 1, P2):
// a nested reading is a sum over the host's unit cgroups, so a delta
// between two sums is right only when both read the same cgroups. Tick 1
// reads the run unit at 100 s and a command unit at 20 s; by tick 2 the
// command's cgroup is gone and the run unit reads 130 s. (130-120)/60 would
// say 17%; the run unit alone used 50%. No delta is taken across the
// change, and the next tick's is the run unit's own.
func TestNestedCPUDeltaOverTheSameUnits(t *testing.T) {
	b := newNestedBox(t)
	b.mint(t, "bdn")
	b.wake(t)
	run := instancectl.UnitName(instancectl.RoleRun, nestedHost)
	b.unit(t, run, 100_000_000, 1<<20)
	cmd := b.unit(t, instancectl.UnitName(instancectl.RoleCmd, nestedHost), 20_000_000, 1<<20)
	b.tick(t)
	if err := os.RemoveAll(cmd); err != nil {
		t.Fatal(err)
	}
	b.unit(t, run, 130_000_000, 1<<20)
	if u := b.tick(t); u.CPUFrac != nil {
		t.Fatalf("CPU across a unit that went = %v, want none", *u.CPUFrac)
	}
	b.unit(t, run, 160_000_000, 1<<20)
	u := b.tick(t)
	if u.CPUFrac == nil || *u.CPUFrac < 0.499 || *u.CPUFrac > 0.501 {
		t.Fatalf("CPU over the same unit = %v, want 0.5", u.CPUFrac)
	}
	if owner(u) != "bdn/shop" {
		t.Fatalf("owner = %q", owner(u))
	}
}
