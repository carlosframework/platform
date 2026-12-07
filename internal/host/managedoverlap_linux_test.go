//go:build linux

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rollout"
	"github.com/carlosframework/platform/internal/status"
)

// #1761: the v0.51.0 dev drill's managed box passed every readiness check
// but rootfs_ready, and its heartbeat said rootfs_blocked=overlap-swaps:
// managed boot's host.env never set CARLOS_SWAP=overlap, RootfsBoxReady
// requires overlap swaps, and managed readiness requires rootfs_ready.
// Every console test faked RootfsReady in the heartbeat, so nothing caught
// it. These tests start from the host.env a managed box's first boot
// really installs (the enrolment, the commit and the fleet secrets key
// step, all real) and drive the agent's own decisions from it.
//
// What stays faked, because it needs a real box: the arm-time placement
// check (cgroup.Manager.VerifyPlacement needs systemd's delegated subtree
// under carlos-edge.service; stubbed to pass, with its call checked), the
// delegated subtree itself (cgroup.SetupAt over a temp root, as
// armableBackend), the nested gate (instancefs.SelfCheck, the nosymfollow
// mounts and root's /ready), root's /ready/rootfs answer, and the startup
// sweep's success (Service.MarkRootfsSwept, called as the sweep would;
// it needs root's units). The scheduler's arming is real: rootfs_ready
// reads the same Service armRollout armed or refused. The dev
// drill's box reported overlap-swaps, which firstBoxRule names only after
// claim control, the nested gate and the rootfs probe have all passed, so
// those two held on a real managed box.

// managedHeartbeatDir holds the heartbeats these tests produce, for the
// console's readiness test (internal/console, managedready_real_test.go)
// to read. UPDATE_MANAGED_HEARTBEAT=1 rewrites them.
const managedHeartbeatDir = "testdata/managed-heartbeat"

// managedHeartbeatAt is the GeneratedAt every stored heartbeat carries: the
// tick's own clock is the one field normalized.
var managedHeartbeatAt = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// managedBootedEnv is the host.env a managed box's first boot installs:
// enrolment, commit, install and the fleet secrets key step, through the
// real managed boot.
func managedBootedEnv(t *testing.T) (*mbFixture, map[string]string) {
	t.Helper()
	noKeyPause(t)
	f := keyFixture(t, "box-1", newKeyBucket(t), &mbKeyDoor{})
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	env := f.hostEnv()
	if env["CARLOS_SECRETS_KEY"] == "" {
		t.Fatal("the boot's key step did not run: this is not the host.env a box ends with")
	}
	return f, env
}

// fixedRootfsReady is root's /ready/rootfs answer, which needs a real box.
type fixedRootfsReady struct{ err error }

func (r fixedRootfsReady) ReadyRootfs(context.Context) error { return r.err }

// managedAgent is what runAgent decides from getenv, in its order, with
// the seams above: swapArming's answer, the scheduler armRollout arms, and
// the status tick's heartbeat as the console reads it.
type managedAgent struct {
	swapOn    bool
	declined  string
	placement int
	armed     bool
	down      string
	probes    status.Probes
	beat      []byte
}

// lockedData makes the agent's data directory read-only before armRollout,
// so the failure book's save on open fails: placement passes and the
// scheduler's arming is refused (failure-book-unreadable).
type lockedData bool

func runManagedAgent(t *testing.T, f *mbFixture, getenv func(string) string, lock lockedData) managedAgent {
	t.Helper()
	var got managedAgent
	resetRollout(t)
	// The exec sandbox (agent.go execSandboxConfig): gVisor declines first.
	_, sandbox, err := execSandboxConfig(getenv)
	if err != nil {
		t.Fatalf("exec sandbox config: %v", err)
	}
	// Host claims (newClaimWiring then configureWakeClaims), from the same env.
	claims, err := newClaimWiring(context.Background(), getenv, nil)
	if err != nil {
		t.Fatalf("claim wiring: %v", err)
	}
	var cfg activator.Config
	if err := configureWakeClaims(claims, &cfg); err != nil {
		t.Fatal(err)
	}
	eb := armableBackend(t)
	eb.Cfg, eb.SandboxEffective = cfg, sandbox
	eb.NestedOK = func() error { return nil }
	orig := placementCheck
	placementCheck = func(m *cgroup.Manager) error {
		got.placement++
		if m != eb.Cgroups {
			t.Error("the placement check ran on another cgroup manager")
		}
		return nil
	}
	t.Cleanup(func() { placementCheck = orig })

	got.swapOn = swapArming(getenv, eb)
	got.declined = rolloutUnarmed()

	// runAgent: SetGenerations(swapOn), New, then armRollout over the
	// deploy store this env opens (openDeployStoreEnv: the fleet door).
	svc, reg, dd := rolloutFixture(t, got.swapOn)
	if got.declined != "" {
		declineRollout(got.declined) // rolloutFixture reset it; runAgent would not
	}
	svc.GenerationsFile = release.GenerationsPath(dd)
	if lock {
		if os.Geteuid() == 0 {
			t.Skip("running as root: a read-only directory does not fail a save")
		}
		if err := os.Chmod(dd, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dd, 0o700) })
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m := armRollout(ctx, getenv, svc, reg, dd, nil, func(ctx context.Context) (release.Store, error) {
		return openDeployStoreEnv(ctx, getenv)
	})
	got.armed, got.down = m != nil, rolloutUnavailable()
	// The startup sweep's own success is faked: it needs root's units.
	svc.MarkRootfsSwept()

	identity, err := resolveFleetIdentity(getenv)
	if err != nil {
		t.Fatalf("fleet identity: %v", err)
	}
	rf := newAgentRootfs(getenv, eb, got.swapOn)
	if _, ok := rf.control.(rootfsReadiness); !ok {
		t.Fatal("the agent's rootfs wiring has no readiness channel from the backend's control client")
	}
	rf.control = fixedRootfsReady{}
	rf.fleet = identity.Fleet
	// As runAgent: the admission is the same Service armRollout armed, or
	// refused, so the heartbeat and the activator can never disagree.
	rf.admission = svc.RootfsGates
	got.probes = status.Probes{MachineID: "m"}
	rf.probe(&got.probes)

	// One status tick through the prefix the agent's status store uses,
	// reading the key step's status from the booted root.
	root, owner := managedKeyStatusRoot, managedKeyStatusOwner
	managedKeyStatusRoot, managedKeyStatusOwner = f.root, os.Getuid()
	t.Cleanup(func() { managedKeyStatusRoot, managedKeyStatusOwner = root, owner })
	reg2, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg2.Close() })
	door := release.NewDirStore(t.TempDir())
	if err := statusTick(context.Background(), release.NewPrefixStore(door, resolveStatusPrefix(getenv)), reg2, got.probes, false, identity.Label); err != nil {
		t.Fatal(err)
	}
	raw, _, err := door.Get(context.Background(), "fleets/"+identity.Fleet+"/status/boxes/"+identity.Label+".json")
	if err != nil {
		t.Fatalf("the heartbeat is not where the console reads it: %v", err)
	}
	var b status.Box
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	b.GeneratedAt = managedHeartbeatAt
	if got.beat, err = json.MarshalIndent(b, "", "  "); err != nil {
		t.Fatal(err)
	}
	got.beat = append(got.beat, '\n')
	return got
}

// matchHeartbeat compares beat with the stored heartbeat name, or rewrites
// it under UPDATE_MANAGED_HEARTBEAT=1.
func matchHeartbeat(t *testing.T, name string, beat []byte) {
	t.Helper()
	path := filepath.Join(managedHeartbeatDir, name)
	if os.Getenv("UPDATE_MANAGED_HEARTBEAT") == "1" {
		if err := os.MkdirAll(managedHeartbeatDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, beat, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (UPDATE_MANAGED_HEARTBEAT=1 writes it)", err)
	}
	if !bytes.Equal(want, beat) {
		t.Fatalf("the heartbeat the agent produces is not %s (the console's readiness test reads that file; UPDATE_MANAGED_HEARTBEAT=1 rewrites it):\n%s", path, beat)
	}
}

// The managed box's own host.env turns overlap swaps on, every gate of
// swapArming that env decides passes, the scheduler arms over the fleet
// door, and the status tick publishes rootfs_ready.
func TestManagedBoxArmsOverlapFromItsHostEnv(t *testing.T) {
	f, env := managedBootedEnv(t)
	getenv := envFunc(env)
	a := runManagedAgent(t, f, getenv, false)
	// Stored first, so the console's test sees what this env produces even
	// when an assertion below fails.
	matchHeartbeat(t, "overlap.json", a.beat)
	if env[rollout.SwapEnv] != "overlap" || !rollout.Enabled(getenv) {
		t.Fatalf("host.env %s=%q: overlap swaps are off", rollout.SwapEnv, env[rollout.SwapEnv])
	}
	if _, sandbox, _ := execSandboxConfig(getenv); sandbox == execsandbox.EffectiveGVisor {
		t.Fatal("the managed env selects gVisor, which declines overlap")
	}
	if !a.swapOn || a.declined != "" {
		t.Fatalf("swapArming declined the managed box: %q", a.declined)
	}
	if a.placement != 1 {
		t.Fatalf("the placement check ran %d times, want once", a.placement)
	}
	if !a.armed || a.down != "" {
		t.Fatalf("armRollout did not arm over the fleet door (down %q): every managed start would be refused", a.down)
	}
	if !a.probes.RootfsReady || a.probes.RootfsBlocked != "" {
		t.Fatalf("rootfs_ready %v, blocked %q", a.probes.RootfsReady, a.probes.RootfsBlocked)
	}
	var b status.Box
	if err := json.Unmarshal(a.beat, &b); err != nil || b.Metrics == nil || !b.Metrics.RootfsReady || b.Metrics.RootfsBlocked != "" {
		t.Fatalf("the published heartbeat is not rootfs ready: %s", a.beat)
	}
}

// The host.env managed boot wrote before #1761, CARLOS_SWAP absent: the box
// stays on today's paths and the heartbeat says overlap-swaps, the drill's
// word. The console's test reads this heartbeat for the pending reason.
func TestManagedBoxWithoutTheSwapFlagReportsOverlapSwaps(t *testing.T) {
	f, env := managedBootedEnv(t)
	delete(env, rollout.SwapEnv)
	a := runManagedAgent(t, f, envFunc(env), false)
	if a.swapOn || a.declined != "" || a.placement != 0 {
		t.Fatalf("flag off: swapOn %v declined %q placement %d", a.swapOn, a.declined, a.placement)
	}
	if a.probes.RootfsReady || a.probes.RootfsBlocked != blockedOverlapSwaps {
		t.Fatalf("rootfs_ready %v, blocked %q: want the drill's %q", a.probes.RootfsReady, a.probes.RootfsBlocked, blockedOverlapSwaps)
	}
	matchHeartbeat(t, "no-swap.json", a.beat)
}

// The gates a managed box's env cannot show, read from what managed boot
// installs. carlos-edge.service runs the agent with host.env as its
// environment and its own delegated cgroup subtree (swapDelegation), and
// managed boot gives it no drop-in: the admission gate leaves maintenance
// units alone, so no condition or environment is added to it. The control
// channel's half of swapDelegation is static: the agent's client is
// instancectl's, a GenControl by activator/control.go's assertion, and
// runManagedAgent's backend carries that same client.
func TestManagedBoxEdgeUnitDelegates(t *testing.T) {
	f, _ := managedBootedEnv(t)
	unit := readUnit(t, "carlos-edge.service")
	for _, line := range []string{"EnvironmentFile=-" + managedboot.HostEnvPath, "ExecStart=/opt/carlos/carlos agent", "Delegate=cpu memory io pids"} {
		if !slices.Contains(strings.Split(unit, "\n"), line) {
			t.Errorf("carlos-edge.service has no %q line", line)
		}
	}
	if !slices.Contains(managedboot.MaintenanceUnits, "carlos-edge.service") {
		t.Fatal("carlos-edge.service is gated on a managed box")
	}
	if f.exists("/etc/systemd/system/carlos-edge.service.d") {
		t.Fatal("managed boot wrote a drop-in for carlos-edge.service")
	}
	for _, d := range managedboot.DropInScope("carlos-edge.service") {
		if f.exists("/etc/systemd/system/" + d) {
			t.Errorf("managed boot wrote %s, which applies to carlos-edge.service", d)
		}
	}
}

// Astra #1761 R1 P1-1: placement passes, so swapArming says yes, but the
// failure book cannot be saved on open, so armRollout refuses and every
// managed start is refused. The heartbeat must not say rootfs_ready: it
// names the refusal, and the console keeps the box pending with it.
func TestManagedBoxWhoseArmingIsRefusedIsNotRootfsReady(t *testing.T) {
	f, env := managedBootedEnv(t)
	a := runManagedAgent(t, f, envFunc(env), true)
	matchHeartbeat(t, "book-unreadable.json", a.beat)
	if !a.swapOn || a.placement != 1 {
		t.Fatalf("swapArming: on %v, placement %d: want it to pass", a.swapOn, a.placement)
	}
	if a.armed || a.down != rolloutBookUnreadable {
		t.Fatalf("armRollout armed %v, down %q: want refused with %q", a.armed, a.down, rolloutBookUnreadable)
	}
	if a.probes.RootfsReady || a.probes.RootfsBlocked != rolloutBookUnreadable {
		t.Fatalf("rootfs_ready %v, blocked %q: want blocked %q", a.probes.RootfsReady, a.probes.RootfsBlocked, rolloutBookUnreadable)
	}
}
