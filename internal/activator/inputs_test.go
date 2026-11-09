package activator

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Page cache Task 6: the current inputs of an exec-backed instance (its
// installed build and its two web env layers, read from box-local state)
// and each process's launch inputs (the build it runs and the env it was
// handed), published to the edge's cache only when that process becomes
// current.

// publishLaunchInputs maps the activator's row onto the real backend's,
// as StartStaged does: the Service's publish at noteCurrent reaches the
// real backend's cache under the real backend's host.
func (b *launchBackend) publishLaunchInputs(_ registry.Route, p Proc) {
	b.eb.publishLaunchInputs(b.rt, p)
}

// inputsKit is a flat backend, its route (account acme, app shop, at
// version v1) in a registry, and the bucket config sync delivers from.
type inputsKit struct {
	b   *ExecBackend
	rt  registry.Route
	reg *registry.Registry
	s   release.Store
}

func newInputsKit(t *testing.T) *inputsKit {
	t.Helper()
	b := testExecBackend(t)
	b.RunDirOverride = shortRunDir(t)
	host := "shop.example.com"
	rt := flatGenRoute(b, host)
	rt.Account, rt.App, rt.Status, rt.Version = "acme", "shop", "ready", "v1"
	if l, _ := b.Layout(rt); l != LayoutFlat {
		t.Fatalf("fixture classifies %q, want flat", l)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	return &inputsKit{b: b, rt: rt, reg: reg, s: release.NewDirStore(t.TempDir())}
}

// deliver sets kv in the app's config and runs the real config delivery,
// which writes paths.configEnv.
func (k *inputsKit) deliver(t *testing.T, kv map[string]string) {
	t.Helper()
	ctx := context.Background()
	if err := appconfig.SetEnv(ctx, k.s, k.rt.Account, k.rt.App, kv); err != nil {
		t.Fatal(err)
	}
	k.sync(t)
	raw, err := os.ReadFile(k.b.pathsFor(k.rt).configEnv)
	if err != nil {
		t.Fatalf("config sync wrote no %s: %v", k.b.pathsFor(k.rt).configEnv, err)
	}
	for name, v := range kv {
		if !strings.Contains(string(raw), name+"="+v) {
			t.Fatalf("delivered config %q lacks %s=%s", raw, name, v)
		}
	}
}

// undeliver removes the app's config from the bucket and runs the real
// config delivery, which removes paths.configEnv.
func (k *inputsKit) undeliver(t *testing.T) {
	t.Helper()
	if err := k.s.Delete(context.Background(), appconfig.Key(k.rt.Account, k.rt.App)); err != nil {
		t.Fatal(err)
	}
	k.sync(t)
	if _, err := os.Stat(k.b.pathsFor(k.rt).configEnv); !os.IsNotExist(err) {
		t.Fatalf("config sync left %s: %v", k.b.pathsFor(k.rt).configEnv, err)
	}
}

func (k *inputsKit) sync(t *testing.T) {
	t.Helper()
	if err := appconfig.SyncExec(context.Background(), k.reg, k.s, nil, k.b.DataDir, func(string) error { return nil }, "", nil); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
}

// writeOwnEnv replaces the instance's own <host>.env by rename.
func writeOwnEnv(t *testing.T, b *ExecBackend, rt registry.Route, body string) {
	t.Helper()
	writeByRename(t, b.pathsFor(rt).envFile, body)
}

// writeConfigEnv replaces the delivered <host>.config.env by rename, at the
// exact path pathsFor names (for a layout config sync's test kit cannot
// reach: a nested or rootfs row under the test's run directory).
func writeConfigEnv(t *testing.T, b *ExecBackend, rt registry.Route, body string) {
	t.Helper()
	writeByRename(t, b.pathsFor(rt).configEnv, body)
}

func writeByRename(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func mustCurrent(t *testing.T, b *ExecBackend, rt registry.Route) string {
	t.Helper()
	got, ok := b.CurrentInputs(rt)
	if !ok || got == "" {
		t.Fatalf("CurrentInputs(%s at %s) = %q, %v; want known", rt.Host, rt.Version, got, ok)
	}
	return got
}

// stageServingLiveAt is stageServingLive with the live link through
// <OptDir>/versions/<ver>/app, so the spawn resolves ver as its build.
func stageServingLiveAt(t *testing.T, b *ExecBackend, host, ver string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACTIVATOR_FAKE_APP", "1")
	vdir := filepath.Join(b.OptDir, "versions", ver)
	if err := os.MkdirAll(vdir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(vdir, "app")
	os.Remove(bin)
	if err := os.Symlink(self, bin); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(b.OptDir, "live"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.Remove(b.liveLink(host))
	if err := os.Symlink(bin, b.liveLink(host)); err != nil {
		t.Fatal(err)
	}
}

func TestCurrentInputsStable(t *testing.T) {
	k := newInputsKit(t)
	k.deliver(t, map[string]string{"LOG_LEVEL": "debug"})
	writeOwnEnv(t, k.b, k.rt, "OWN=1\n")
	first := mustCurrent(t, k.b, k.rt)
	if second := mustCurrent(t, k.b, k.rt); second != first {
		t.Fatalf("the same version and files gave %q then %q", first, second)
	}
	// A missing file is a valid, empty layer.
	bare := newInputsKit(t)
	a, b := mustCurrent(t, bare.b, bare.rt), mustCurrent(t, bare.b, bare.rt)
	if a != b {
		t.Fatalf("no files: %q then %q", a, b)
	}
	// One encoding: the fingerprint is the build and the merged env.
	if want := inputsFingerprint("v1", map[string]string{"LOG_LEVEL": "debug", "OWN": "1"}); first != want {
		t.Fatalf("CurrentInputs = %q, want inputsFingerprint over v1 and the merged layers %q", first, want)
	}
	// A stateless row's spawn is handed its env without CARLOS_DB
	// (statelessLaunchEnv), so its current inputs leave it out too.
	writeOwnEnv(t, k.b, k.rt, "OWN=1\nCARLOS_DB=/data/app.db\n")
	stateless := k.rt
	stateless.Stateless = true
	if got, want := mustCurrent(t, k.b, stateless), inputsFingerprint("v1", map[string]string{"LOG_LEVEL": "debug", "OWN": "1"}); got != want {
		t.Fatalf("stateless CurrentInputs = %q, want the fingerprint without CARLOS_DB %q", got, want)
	}
}

func TestCurrentInputsChanges(t *testing.T) {
	k := newInputsKit(t)
	k.deliver(t, map[string]string{"LOG_LEVEL": "debug"})
	writeOwnEnv(t, k.b, k.rt, "OWN=1\n")
	seen := map[string]string{}
	step := func(name string) {
		t.Helper()
		got := mustCurrent(t, k.b, k.rt)
		for prev, v := range seen {
			if v == got {
				t.Fatalf("%s: CurrentInputs %q equals the value after %s", name, got, prev)
			}
		}
		seen[name] = got
	}
	step("start")

	v2 := k.rt
	v2.Version = "v2"
	if a, b := mustCurrent(t, k.b, k.rt), mustCurrent(t, k.b, v2); a == b {
		t.Fatalf("a version change kept the inputs %q", a)
	}

	k.deliver(t, map[string]string{"LOG_LEVEL": "info"})
	step("a config edit")
	k.undeliver(t)
	step("a config removal")
	writeOwnEnv(t, k.b, k.rt, "OWN=2\n")
	step("an own env edit")

	// An unreadable layer is false, never a fingerprint of what could be
	// read.
	if err := os.Mkdir(k.b.pathsFor(k.rt).configEnv, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, ok := k.b.CurrentInputs(k.rt); ok {
		t.Fatalf("an unreadable config layer gave %q, true", got)
	}
	// An unknown build is unknown inputs.
	noVer := k.rt
	noVer.Version = ""
	if got, ok := k.b.CurrentInputs(noVer); ok {
		t.Fatalf("a route with no version gave %q, true", got)
	}
}

func TestCurrentInputsStatCache(t *testing.T) {
	defer func(d time.Duration) { inputsStampRacy = d }(inputsStampRacy)
	inputsStampRacy = 0 // every stamp old enough to keep
	k := newInputsKit(t)
	k.deliver(t, map[string]string{"LOG_LEVEL": "debug"})
	writeOwnEnv(t, k.b, k.rt, "OWN=1\n")
	var reads atomic.Int32
	k.b.currentInputsRead = func(rt registry.Route) (map[string]string, map[string]string, error) {
		reads.Add(1)
		return k.b.instanceEnvParts(rt)
	}
	first := mustCurrent(t, k.b, k.rt)
	for range 5 {
		if got := mustCurrent(t, k.b, k.rt); got != first {
			t.Fatalf("unchanged files: %q, want %q", got, first)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("%d reads for six lookups over unchanged files, want 1", n)
	}
	// A version change re-fingerprints, but reads nothing.
	v2 := k.rt
	v2.Version = "v2"
	if got := mustCurrent(t, k.b, v2); got == first {
		t.Fatal("a version change kept the inputs")
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("a version change read the files again (%d reads)", n)
	}
	// A changed stamp reads again.
	k.deliver(t, map[string]string{"LOG_LEVEL": "info"})
	if got := mustCurrent(t, k.b, k.rt); got == first {
		t.Fatal("a config edit kept the inputs")
	}
	if n := reads.Load(); n != 2 {
		t.Fatalf("%d reads after a config edit, want 2", n)
	}
	// A stamp too recent to trust is never kept: it is read every time.
	inputsStampRacy = time.Hour
	writeOwnEnv(t, k.b, k.rt, "OWN=2\n")
	mustCurrent(t, k.b, k.rt)
	mustCurrent(t, k.b, k.rt)
	if n := reads.Load(); n != 4 {
		t.Fatalf("%d reads over a just-written file, want 4 (no stamp kept)", n)
	}
}

// R3-2: the published inputs are the fingerprint of the env the spawn
// captured, never a re-read. The config file is replaced after the
// capture and before the exec. The wake is the Service's own path for an
// exec row: the live link resolved once (LiveIdentity) and that file run
// by path (StartGenExe), published as noteCurrent publishes it.
func TestLaunchInputsUseCapturedEnv(t *testing.T) {
	requireUnixSockets(t)
	k := newInputsKit(t)
	k.b.Cache = edge.NewCache(10, 1<<20)
	stageServingLiveAt(t, k.b, k.rt.Host, "v1")
	k.deliver(t, map[string]string{"LOG_LEVEL": "debug"})
	k.b.launchHook = onCall(1, func() { k.deliver(t, map[string]string{"LOG_LEVEL": "info"}) })
	proc := pinnedWake(t, k.b, k.rt)
	defer proc.Stop(context.Background())
	published, ok := k.b.Cache.ProcessInputs(k.rt.Host)
	if !ok {
		t.Fatal("the wake published no inputs")
	}
	if cur := mustCurrent(t, k.b, k.rt); published == cur {
		t.Fatalf("the published inputs %q equal the config delivered after the capture", published)
	}
	// Delivering the captured bytes again makes the current inputs the
	// published ones: what was published is the capture's fingerprint.
	k.deliver(t, map[string]string{"LOG_LEVEL": "debug"})
	if cur := mustCurrent(t, k.b, k.rt); published != cur {
		t.Fatalf("published %q, current over the captured config %q", published, cur)
	}
}

// pinnedWake is the Service's wake of an exec row on the real backend: the
// identity step resolves the live link once (LiveIdentity), StartGenExe
// runs that file by path and waits for health, and the install publishes
// the process's inputs (noteCurrent's publishLaunchInputs).
func pinnedWake(t *testing.T, b *ExecBackend, rt registry.Route) Proc {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	id, err := b.LiveIdentity(ctx, rt)
	if err != nil {
		t.Fatalf("LiveIdentity: %v", err)
	}
	proc, _, err := b.StartGenExe(ctx, rt, nextGen(), true, id)
	if err != nil {
		t.Fatalf("StartGenExe: %v", err)
	}
	b.publishLaunchInputs(rt, proc)
	return proc
}

// R3-2: a generation whose build is not the installed one publishes inputs
// that never equal the current ones.
func TestRetainedBuildNeverMatches(t *testing.T) {
	requireUnixSockets(t)
	lb := newLaunchBackend(t, "flat", &fakeSwapBackend{fakeBackend: &fakeBackend{}})
	eb := lb.eb
	eb.Cache = edge.NewCache(10, 1<<20)
	rt := lb.rt
	rt.Version = "v2" // installed
	writeConfigEnv(t, eb, rt, "LOG_LEVEL=debug\n")
	id := markerScript(t, t.TempDir(), "v1", filepath.Join(t.TempDir(), "v1.ran"))
	g, p, err := eb.StartStaged(context.Background(), rt, Gen{N: nextGen(), Build: id.Version, StagedPath: id.StagedPath, Digest: id.Digest})
	if err != nil {
		t.Fatalf("StartStaged: %v", err)
	}
	lb.procs[g.N] = p
	got := procLaunchInputs(p)
	if got == "" {
		t.Fatal("the staged generation carries no launch inputs")
	}
	if cur := mustCurrent(t, eb, rt); got == cur {
		t.Fatalf("a v1 generation's inputs %q equal the current inputs of installed v2", got)
	}
	ran := rt
	ran.Version = "v1"
	if cur := mustCurrent(t, eb, ran); got != cur {
		t.Fatalf("launch inputs %q, want the build it ran over the same files %q", got, cur)
	}
	if _, ok := eb.Cache.ProcessInputs(rt.Host); ok {
		t.Fatal("a staged spawn published its inputs before becoming current")
	}
	eb.publishLaunchInputs(rt, p)
	if pub, _ := eb.Cache.ProcessInputs(rt.Host); pub != got || pub == mustCurrent(t, eb, rt) {
		t.Fatalf("published %q, want the generation's %q, unequal to the current", pub, got)
	}
}

// A fresh spawn publishes inputs equal to CurrentInputs: the current side
// reads and fingerprints the same two layers the same way. Both pinned
// paths: the Service's wake (the live link resolved once and run by path,
// published at noteCurrent), and a gated live-link spawn (LiveExecGate
// set: it resolves the link once and execs that file), which publishes at
// the spawn.
func TestNonStagedSpawnPublishesInputs(t *testing.T) {
	requireUnixSockets(t)
	k := newInputsKit(t)
	k.b.Cache = edge.NewCache(10, 1<<20)
	stageServingLiveAt(t, k.b, k.rt.Host, "v1")
	k.deliver(t, map[string]string{"LOG_LEVEL": "debug"})
	writeOwnEnv(t, k.b, k.rt, "OWN=1\n")

	t.Run("wake", func(t *testing.T) {
		k.b.Cache.NoteProcessInputs(k.rt.Host, "")
		proc := pinnedWake(t, k.b, k.rt)
		defer proc.Stop(context.Background())
		published, ok := k.b.Cache.ProcessInputs(k.rt.Host)
		if cur := mustCurrent(t, k.b, k.rt); !ok || published != cur {
			t.Fatalf("published %q, %v; current %q: a fresh wake with nothing changed must match", published, ok, cur)
		}
	})
	t.Run("gated live link", func(t *testing.T) {
		k.b.Cache.NoteProcessInputs(k.rt.Host, "")
		k.b.LiveExecGate = func(registry.Route, string) error { return nil }
		defer func() { k.b.LiveExecGate = nil }()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		proc, ver, err := k.b.Start(ctx, k.rt)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer proc.Stop(context.Background())
		if ver != "v1" {
			t.Fatalf("spawn version %q, want v1", ver)
		}
		published, ok := k.b.Cache.ProcessInputs(k.rt.Host)
		if !ok {
			t.Fatal("a gated live-link spawn published no inputs at the spawn")
		}
		if cur := mustCurrent(t, k.b, k.rt); published != cur {
			t.Fatalf("published %q, current %q: a fresh spawn with nothing changed must match", published, cur)
		}
		if procLaunchInputs(proc) != published {
			t.Fatalf("the process carries %q, published %q", procLaunchInputs(proc), published)
		}
	})
}

// Task 6 review (Important): launch inputs must name the build that runs.
// With no LiveExecGate a live-link spawn reads the link's version, then
// execs the mutable link, so root repointing it between the two would run
// v2 under v1's fingerprint, which the edge would accept while rt.Version
// is still v1. Such a spawn publishes unknown inputs, withdrawing the
// host's. A gated spawn resolves the link once and execs that file: the
// repoint changes neither what runs nor what is published.
func TestLiveLinkRepointBeforeExecPublishesNoInputs(t *testing.T) {
	requireUnixSockets(t)
	t.Run("flat unpinned", func(t *testing.T) {
		b, rt, _, v2, out := flatLiveFixture(t)
		rt.Version = "v1"
		b.Cache = edge.NewCache(10, 1<<20)
		b.Cache.NoteProcessInputs(rt.Host, "an earlier process")
		b.launchHook = onCall(1, func() { repointLive(t, b, rt.Host, v2) })
		p, ver, err := b.spawnChildFrom(context.Background(), rt, rt.Socket, 0, "", "", cgroup.Limit{})
		if err != nil {
			t.Fatalf("spawn = %v", err)
		}
		defer p.Stop(context.Background())
		if got := strings.TrimSpace(waitForFileContent(t, out, 5*time.Second)); got != b.liveLink(rt.Host) || ver != "v1" {
			t.Fatalf("$0 = %q, version %q; want the live link exec'd, recorded as v1", got, ver)
		}
		if got := procLaunchInputs(p); got != "" {
			t.Fatalf("an unpinned live-link spawn carries %q, want unknown", got)
		}
		if got, ok := b.Cache.ProcessInputs(rt.Host); ok {
			t.Fatalf("ProcessInputs = %q after an unpinned spawn, want the host's withdrawn", got)
		}
	})
	t.Run("flat gated", func(t *testing.T) {
		b, rt, v1, v2, out := flatLiveFixture(t)
		rt.Version = "v1"
		b.Cache = edge.NewCache(10, 1<<20)
		b.LiveExecGate = func(registry.Route, string) error { return nil }
		b.launchHook = onCall(1, func() { repointLive(t, b, rt.Host, v2) })
		p, _, err := b.spawnChildFrom(context.Background(), rt, rt.Socket, 0, "", "", cgroup.Limit{})
		if err != nil {
			t.Fatalf("spawn = %v", err)
		}
		defer p.Stop(context.Background())
		if got := strings.TrimSpace(waitForFileContent(t, out, 5*time.Second)); got != v1 {
			t.Fatalf("$0 = %q, want the resolved v1 %s", got, v1)
		}
		got, ok := b.Cache.ProcessInputs(rt.Host)
		if want := mustCurrent(t, b, rt); !ok || got != want {
			t.Fatalf("published %q, %v; want v1's inputs %q", got, ok, want)
		}
		moved := rt
		moved.Version = "v2"
		if got == mustCurrent(t, b, moved) {
			t.Fatal("the gated spawn published the repointed build's inputs")
		}
	})
	t.Run("nested unpinned", func(t *testing.T) {
		ctl := &fakeControl{inv: "inv1"}
		b, rt := nestedBackend(t, ctl, &fakeUnit{})
		rt.Version = "v1"
		p, ver, err := b.spawnUnitFrom(context.Background(), rt, rt.Socket, 0, nil, cgroup.Limit{})
		if err != nil {
			t.Fatalf("spawnUnitFrom = %v", err)
		}
		defer p.Stop(context.Background())
		if ver != "v1" {
			t.Fatalf("spawn version %q, want v1", ver)
		}
		if got := procLaunchInputs(p); got != "" {
			t.Fatalf("a nested start of the unpinned live link carries %q, want unknown", got)
		}
	})
}

// Sleep, then wake with nothing changed: the second process publishes the
// inputs the first did (the admin token and instance key minted at the
// first spawn are read by both). Each wake is the Service's own pinned
// path (pinnedWake).
func TestWakeSameInputsSameValue(t *testing.T) {
	requireUnixSockets(t)
	k := newInputsKit(t)
	k.b.Cache = edge.NewCache(10, 1<<20)
	stageServingLiveAt(t, k.b, k.rt.Host, "v1")
	k.deliver(t, map[string]string{"LOG_LEVEL": "debug"})
	wake := func() (Proc, string) {
		t.Helper()
		proc := pinnedWake(t, k.b, k.rt)
		got, ok := k.b.Cache.ProcessInputs(k.rt.Host)
		if !ok {
			t.Fatal("the wake published no inputs")
		}
		return proc, got
	}
	p1, first := wake()
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := p1.Stop(sctx); err != nil {
		t.Fatalf("sleep: %v", err)
	}
	cancel()
	k.b.Cache.NoteProcessInputs(k.rt.Host, "") // the second wake must publish its own
	p2, second := wake()
	defer p2.Stop(context.Background())
	if first != second {
		t.Fatalf("published %q at the first wake and %q at the second, nothing changed", first, second)
	}
	if cur := mustCurrent(t, k.b, k.rt); second != cur {
		t.Fatalf("published %q, current %q", second, cur)
	}
}

// A staged successor's inputs are captured at its launch and published at
// the switch, not before: until then the incumbent's stand. After the
// switch they are its launch-time inputs, even though the config changed
// again after it launched.
func TestStagedSuccessorPublishesAtSwitch(t *testing.T) {
	type rig struct {
		f  *swapFixture
		lb *launchBackend
		at Attempt
	}
	rigs := map[string]func(t *testing.T) rig{
		"flat": func(t *testing.T) rig {
			f := newSwapFixture(t)
			lb := newLaunchBackend(t, "flat", f.b)
			f.a.backend = lb
			id := markerScript(t, t.TempDir(), "v2", filepath.Join(t.TempDir(), "v2.ran"))
			at := f.attempt(ModeOverlap)
			at.StagedPath, at.Digest = id.StagedPath, id.Digest
			return rig{f, lb, at}
		},
		"native nested": func(t *testing.T) rig {
			f := newSwapFixture(t)
			lb := newLaunchBackend(t, "nested", f.b)
			f.a.backend = lb
			id := markerScript(t, t.TempDir(), "v2", filepath.Join(t.TempDir(), "v2.ran"))
			at := f.attempt(ModeOverlap)
			at.StagedPath, at.Digest = id.StagedPath, id.Digest
			return rig{f, lb, at}
		},
		"rootfs": func(t *testing.T) rig {
			f, lb, ctl, at := rootfsSwapFixture(t, ModeOverlap)
			ctl.setServe(serveVersions(t, lb.eb, lb.rt, 0, "v2"))
			return rig{f, lb.launchBackend, at}
		},
	}
	for name, mk := range rigs {
		t.Run(name, func(t *testing.T) {
			requireUnixSockets(t)
			r := mk(t)
			eb := r.lb.eb
			eb.Cache = edge.NewCache(10, 1<<20)
			host := r.lb.rt.Host
			installed := r.lb.rt
			installed.Version = "v2"
			writeConfigEnv(t, eb, installed, "LOG_LEVEL=debug\n")
			eb.Cache.NoteProcessInputs(host, "incumbent")
			var atLaunch string
			checked := false
			r.f.a.genHealth = func(context.Context, Gen) error {
				// The successor runs; the switch has not happened.
				if got, _ := eb.Cache.ProcessInputs(host); got != "incumbent" {
					t.Errorf("before the switch ProcessInputs = %q, want the incumbent's", got)
				}
				atLaunch = mustCurrent(t, eb, installed)
				writeConfigEnv(t, eb, installed, "LOG_LEVEL=info\n")
				checked = true
				return nil
			}
			res := r.f.a.Swap(context.Background(), r.at, r.f.newest)
			if res.Outcome != SwapDone {
				t.Fatalf("Swap = %+v, want done", res)
			}
			if !checked {
				t.Fatal("the successor's health was never asked")
			}
			got, ok := eb.Cache.ProcessInputs(host)
			if !ok || got != atLaunch {
				t.Fatalf("after the switch ProcessInputs = %q, %v; want the successor's launch-time %q", got, ok, atLaunch)
			}
			if cur := mustCurrent(t, eb, installed); got == cur {
				t.Fatalf("published %q equals the current inputs after the later config change", got)
			}
		})
	}
}

// A planned wake's staged spawn publishes nothing at the spawn; the wake
// publishes its inputs when it becomes current (noteCurrent).
func TestStagedWakePublishesInputsWhenCurrent(t *testing.T) {
	requireUnixSockets(t)
	b := newLaunchBackend(t, "flat", &fakeSwapBackend{fakeBackend: &fakeBackend{}})
	b.eb.Cache = edge.NewCache(10, 1<<20)
	dir := t.TempDir()
	next := markerScript(t, dir, "v2", filepath.Join(t.TempDir(), "v2.ran"))
	good := markerScript(t, dir, "v1", filepath.Join(t.TempDir(), "v1.ran"))
	installed := b.rt
	installed.Version = "v2"
	writeConfigEnv(t, b.eb, installed, "LOG_LEVEL=debug\n")
	b.eb.Cache.NoteProcessInputs(b.rt.Host, "a process before this wake")
	a, _ := launchActivator(t, b, WakePlan{Boot: next, Mode: ModeOverlap, FirstWake: true, Fallback: &good})
	done, err := a.beginRequest(context.Background(), testRoute("one.example.com"))
	if err != nil {
		t.Fatalf("wake: %v", err)
	}
	done()
	got, ok := b.eb.Cache.ProcessInputs(b.rt.Host)
	if !ok || got != mustCurrent(t, b.eb, installed) {
		t.Fatalf("after the wake ProcessInputs = %q, %v; want v2's current inputs", got, ok)
	}
}

// SplitBackend forwards the publish to its exec half for an exec row, and
// publishes nothing for a unit-backed one.
func TestSplitBackendPublishesInputsForExecRowsOnly(t *testing.T) {
	eb := testExecBackend(t)
	eb.Cache = edge.NewCache(10, 1<<20)
	split := &SplitBackend{Exec: eb, Unit: &UnitBackend{}}
	p := &childProc{inputs: "in-1"}
	split.publishLaunchInputs(registry.Route{Host: "a.example.com"}, p)
	if got, ok := eb.Cache.ProcessInputs("a.example.com"); !ok || got != "in-1" {
		t.Fatalf("exec row: ProcessInputs = %q, %v; want in-1", got, ok)
	}
	split.publishLaunchInputs(registry.Route{Host: "u.example.com", Backing: registry.BackingUnit}, p)
	if got, ok := eb.Cache.ProcessInputs("u.example.com"); ok {
		t.Fatalf("unit-backed row: ProcessInputs = %q, true; want nothing published", got)
	}
	// A process whose inputs are unknown withdraws the host's.
	split.publishLaunchInputs(registry.Route{Host: "a.example.com"}, &fakeProc{})
	if got, ok := eb.Cache.ProcessInputs("a.example.com"); ok {
		t.Fatalf("a process with unknown inputs left %q published", got)
	}
}

// TestRetainInputsBoundsChurn (final review finding 6): instances come and
// go on a long-running box, each asked for its current inputs while it is
// there. After each departure the backend is told which hosts remain
// (RetainInputs, from the edge's reload), and its cached reads stay bounded
// by the instances on the box. A host that stays keeps its read.
func TestRetainInputsBoundsChurn(t *testing.T) {
	defer func(d time.Duration) { inputsStampRacy = d }(inputsStampRacy)
	inputsStampRacy = 0 // every stamp old enough to keep
	k := newInputsKit(t)
	writeOwnEnv(t, k.b, k.rt, "OWN=1\n")
	stay := mustCurrent(t, k.b, k.rt)
	for i := 0; i < 50; i++ {
		rt := k.rt
		rt.Host = "i" + strconv.Itoa(i) + ".example.com"
		writeOwnEnv(t, k.b, rt, "OWN="+strconv.Itoa(i)+"\n")
		mustCurrent(t, k.b, rt)
		k.b.RetainInputs(func(h string) bool { return h == k.rt.Host })
		k.b.inputsMu.Lock()
		n := len(k.b.inputsCache)
		_, kept := k.b.inputsCache[k.rt.Host]
		k.b.inputsMu.Unlock()
		if n != 1 || !kept {
			t.Fatalf("after %d departures the backend holds %d reads (the staying host's kept: %v)", i+1, n, kept)
		}
	}
	if got := mustCurrent(t, k.b, k.rt); got != stay {
		t.Fatalf("the staying host's inputs changed: %q, want %q", got, stay)
	}
}
