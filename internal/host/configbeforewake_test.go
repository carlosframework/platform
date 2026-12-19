package host

import (
	"context"
	"crypto/ecdh"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// wakeConfigKit is a box with one app that has settings, and a nested
// hibernating instance of it that has never woken: no instance directory.
type wakeConfigKit struct {
	ctx   context.Context
	store release.Store
	reg   *registry.Registry
	dd    string
	rt    registry.Route
	priv  *ecdh.PrivateKey
	opens int
	deliver
}

type deliver func(ctx context.Context, rt registry.Route)

func newWakeConfigKit(t *testing.T, vars map[string]string) *wakeConfigKit {
	t.Helper()
	configDirsPending = pendingDirs{}
	configSettled = settledHosts{}
	t.Cleanup(func() { configDirsPending = pendingDirs{}; configSettled = settledHosts{} })
	k := &wakeConfigKit{ctx: context.Background(), store: release.NewDirStore(t.TempDir()), reg: restartTestRegistry(t), dd: t.TempDir()}
	privText, _, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := appconfig.ParsePrivateKey(privText, "test")
	if err != nil {
		t.Fatal(err)
	}
	k.priv = priv
	if vars != nil {
		if err := appconfig.SetEnv(k.ctx, k.store, "bab", "shop", vars); err != nil {
			t.Fatal(err)
		}
	}
	host := "shop.example.com"
	k.rt = registry.Route{Host: host, Kind: "instance", App: "shop", Account: "bab", Hibernate: true,
		Status: "ready", DBPath: provision.NestedDBPath(k.dd, host), Socket: provision.NestedSocket(host)}
	if err := k.reg.Upsert(k.rt); err != nil {
		t.Fatal(err)
	}
	open := func(context.Context) (release.Store, error) { k.opens++; return k.store, nil }
	k.deliver = func(ctx context.Context, rt registry.Route) {
		deliverConfigBeforeWake(ctx, rt, k.reg, open, appconfigtest.Keys(t, priv, nil), k.dd, hostwrite.Config{})
	}
	return k
}

func (k *wakeConfigKit) cfgPath() string {
	return filepath.Join(provision.InstanceDir(k.dd, k.rt.Host), k.rt.Host+".config.env")
}

// Production, 2026-11-24: a new instance's first generation ran without its
// app config and was restarted onto it twelve seconds later. Its config
// file lives in its instance directory, which only the first wake made, so
// the config pass before the wake had nowhere to write. Asked before the
// wake is planned, the agent makes the directory as prepare would and
// writes the bundle, so the spawn that follows reads it.
func TestConfigBeforeWakeWritesANewNestedInstancesConfig(t *testing.T) {
	k := newWakeConfigKit(t, map[string]string{"WOODSTAR_WORLD": "https://woodstar.app"})
	// The pass every loop runs leaves the directory to the activator and
	// writes nothing: the state the wake used to start from.
	if err := syncExecSerialized(k.ctx, k.reg, k.store, appconfigtest.Keys(t, k.priv, nil), k.dd, nil, hostwrite.Config{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(provision.InstanceDir(k.dd, k.rt.Host)); !os.IsNotExist(err) {
		t.Fatalf("an ordinary pass made the instance directory (err %v)", err)
	}

	k.deliver(k.ctx, k.rt)

	b, err := os.ReadFile(k.cfgPath())
	if err != nil || string(b) != "WOODSTAR_WORLD=https://woodstar.app\n" {
		t.Fatalf("before the wake, the bundle = %q, %v: the first process would start without its config", b, err)
	}
	if fi, err := os.Stat(provision.InstanceDir(k.dd, k.rt.Host)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the instance directory = %v, %v, want 0700 as prepare makes it", fi, err)
	}
	// Delivered, so the generation loop has nothing left to come back for:
	// no second pass, and so no restart onto a file the wake already read.
	if h, ok := configDirsPending.appeared(); ok {
		t.Fatalf("%s is still waited for after its config was delivered", h)
	}
	// The ack says what happened: delivered for the wake, nothing restarted.
	ack, err := appconfig.LatestConfigAck(k.ctx, k.store, k.rt.Host)
	if err != nil || ack == nil {
		t.Fatalf("config ack = %v, %v", ack, err)
	}
	if ack.Restarted || !ack.Hibernating || ack.RestartError != "" {
		t.Fatalf("config ack = %+v, want delivered on wake with no restart", *ack)
	}
}

// A file that is already there costs the wake one Lstat: no store, no lock,
// no pass. The config loops own every later change to it.
func TestConfigBeforeWakeLeavesAnExistingFileToTheLoops(t *testing.T) {
	k := newWakeConfigKit(t, map[string]string{"WOODSTAR_WORLD": "https://woodstar.app"})
	if err := os.MkdirAll(provision.InstanceDir(k.dd, k.rt.Host), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(k.cfgPath(), []byte("OLD=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configSyncMu.Lock() // a pass is running: the wake must not wait for it
	defer configSyncMu.Unlock()
	k.deliver(k.ctx, k.rt)
	if k.opens != 0 {
		t.Fatalf("the store was opened %d times for a file that exists", k.opens)
	}
	if b, _ := os.ReadFile(k.cfgPath()); string(b) != "OLD=1\n" {
		t.Fatalf("the existing file was rewritten: %q", b)
	}
}

// An app with no settings has nothing to deliver: no file, and no
// directory left behind for a wake that may yet be refused. Its file stays
// absent for good, so the pass that found that out is the last one a wake
// runs for it: later wakes read nothing from the bucket.
func TestConfigBeforeWakeAsksOnceForAnAppWithNoConfig(t *testing.T) {
	k := newWakeConfigKit(t, nil)
	k.deliver(k.ctx, k.rt)
	if _, err := os.Lstat(provision.InstanceDir(k.dd, k.rt.Host)); !os.IsNotExist(err) {
		t.Fatalf("a directory was made for an instance with no config (err %v)", err)
	}
	if k.opens != 1 {
		t.Fatalf("the first wake opened the store %d times, want 1", k.opens)
	}
	k.deliver(k.ctx, k.rt)
	k.deliver(k.ctx, k.rt)
	if k.opens != 1 {
		t.Fatalf("later wakes of a settled host opened the store (%d opens in all)", k.opens)
	}
}

// What the config loops' own passes find out counts too. A pass that left
// a host's file rightly absent settles it, so its wake asks nothing; a pass
// that could not write for want of the instance directory leaves it
// unsettled, and that wake is the one that asks. Once the app has settings
// the settled host is unsettled again by the pass that could not write them.
func TestConfigBeforeWakeFollowsWhatThePassesSettled(t *testing.T) {
	k := newWakeConfigKit(t, nil)
	pass := func() {
		t.Helper()
		if err := syncExecSerialized(k.ctx, k.reg, k.store, appconfigtest.Keys(t, k.priv, nil), k.dd, nil, hostwrite.Config{}); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	k.deliver(k.ctx, k.rt)
	if k.opens != 0 {
		t.Fatalf("a host the boot pass settled cost its wake %d store opens", k.opens)
	}
	if err := appconfig.SetEnv(k.ctx, k.store, "bab", "shop", map[string]string{"WOODSTAR_WORLD": "https://woodstar.app"}); err != nil {
		t.Fatal(err)
	}
	pass() // no instance directory: named, left undone
	k.deliver(k.ctx, k.rt)
	if b, err := os.ReadFile(k.cfgPath()); err != nil || string(b) != "WOODSTAR_WORLD=https://woodstar.app\n" {
		t.Fatalf("the bundle = %q, %v: a host a pass left undone was not asked about at its wake", b, err)
	}
}

// A complete pass that no longer names a host forgets it, so an instance
// deleted and created again under the same name is asked about afresh.
func TestConfigSettledForgetsAHostACompletePassDoesNotName(t *testing.T) {
	var s settledHosts
	s.record(map[string]pathOutcome{"a": {"/a", true}, "b": {"/b", true}}, true)
	s.record(map[string]pathOutcome{"c": {"/c", true}, "b": {"/b", false}}, false) // narrowed: only what it named
	if !s.has("a", "/a") || s.has("b", "/b") || !s.has("c", "/c") {
		t.Fatalf("after a narrowed pass: a %v, b %v, c %v; want a and c settled, b not", s.has("a", "/a"), s.has("b", "/b"), s.has("c", "/c"))
	}
	s.record(map[string]pathOutcome{"c": {"/c", true}}, true)
	if s.has("a", "/a") || !s.has("c", "/c") {
		t.Fatalf("after a complete pass without a: a %v, c %v", s.has("a", "/a"), s.has("c", "/c"))
	}
}

// A host is settled at the path the pass resolved for it. The same name at
// another path, as an import's swap makes an address-backed route nested,
// is not settled (#2040), and a host with no path is settled nowhere.
func TestConfigSettledIsAtThePathItWasDeliveredTo(t *testing.T) {
	var s settledHosts
	s.record(map[string]pathOutcome{"shop": {"/data/shop.config.env", true}, "lost": {"", true}}, true)
	if !s.has("shop", "/data/shop.config.env") {
		t.Fatal("shop is not settled at the path it was delivered to")
	}
	if s.has("shop", "/data/instances/shop/shop.config.env") {
		t.Fatal("shop is settled at its nested path, where nothing was delivered")
	}
	if s.has("lost", "") || s.has("lost", "/data/lost.config.env") {
		t.Fatal("a host with no recorded path is settled")
	}
}

// A route config sync delivers no file to is not looked at, on any wake: a
// unit-backed route's config is the root pass's, and a row that names its
// own unit, or is not ready, is one no pass would name, so a pass for it
// could never settle it.
func TestConfigBeforeWakeSkipsARouteConfigSyncDoesNotDeliverTo(t *testing.T) {
	k := newWakeConfigKit(t, map[string]string{"WOODSTAR_WORLD": "https://woodstar.app"})
	for name, change := range map[string]func(*registry.Route){
		"unit-backed":    func(rt *registry.Route) { rt.Backing = registry.BackingUnit },
		"names its unit": func(rt *registry.Route) { rt.Unit = "shop.service" },
		"not ready":      func(rt *registry.Route) { rt.Status = "moving" },
		"platform":       func(rt *registry.Route) { rt.Platform = true },
	} {
		rt := k.rt
		change(&rt)
		k.deliver(k.ctx, rt)
		if k.opens != 0 {
			t.Fatalf("%s: the store was opened %d times", name, k.opens)
		}
	}
}

// A host whose bundle will not read stays unsettled, and every retried
// request for it reaches the hook. One pass is run for it, then none until
// configBeforeWakeRetry has gone by: the bucket is not read once per
// request for a host that keeps failing.
func TestConfigBeforeWakeDoesNotAskAgainInsideItsRetryWindow(t *testing.T) {
	k := newWakeConfigKit(t, map[string]string{"WOODSTAR_WORLD": "https://woodstar.app"})
	blip := &blipStore{Store: k.store, key: appconfig.Key("bab", "shop"), fail: true}
	k.store = blip
	now := time.Unix(1_800_000_000, 0)
	configSettled.now = func() time.Time { return now }
	for range 3 {
		k.deliver(k.ctx, k.rt)
	}
	if k.opens != 1 {
		t.Fatalf("three wakes inside the window opened the store %d times, want 1", k.opens)
	}
	if _, err := os.Lstat(k.cfgPath()); !os.IsNotExist(err) {
		t.Fatalf("a bundle that did not read was written (err %v)", err)
	}
	// The window over and the bucket back: the next wake delivers.
	now = now.Add(configBeforeWakeRetry)
	blip.fail = false
	k.deliver(k.ctx, k.rt)
	if b, err := os.ReadFile(k.cfgPath()); err != nil || string(b) != "WOODSTAR_WORLD=https://woodstar.app\n" {
		t.Fatalf("after the window, the bundle = %q, %v", b, err)
	}
}

// ackCutStore ends the wake's context at the moment the pass first reads
// the config ack's key, which is after the file is written, and from then
// on answers every call the way a real store does for a context that is
// done.
type ackCutStore struct {
	release.Store
	ackKey string
	cut    context.CancelFunc
}

func (s *ackCutStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.ackKey {
		s.cut()
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	return s.Store.Get(ctx, key)
}

func (s *ackCutStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

// The ack is the pass's last step, and no later pass writes one for a file
// that is by then up to date. It is written under a budget of its own, so
// a wake whose request went away, or whose budget the lock wait spent,
// still leaves the ack for the file it wrote.
func TestConfigBeforeWakeAcksAFileItWroteThoughItsWakeEnded(t *testing.T) {
	k := newWakeConfigKit(t, map[string]string{"WOODSTAR_WORLD": "https://woodstar.app"})
	wake, cancel := context.WithCancel(k.ctx)
	defer cancel()
	plain := k.store
	k.store = &ackCutStore{Store: plain, ackKey: appconfig.ConfigAckKey(BoxLabel(), k.rt.Host), cut: cancel}
	k.deliver(wake, k.rt)
	if wake.Err() == nil {
		t.Fatal("the ack's key was never read: the test no longer cuts the wake where it means to")
	}
	if _, err := os.Lstat(k.cfgPath()); err != nil {
		t.Fatalf("the file was not written: %v", err)
	}
	ack, err := appconfig.LatestConfigAck(k.ctx, plain, k.rt.Host)
	if err != nil || ack == nil {
		t.Fatalf("config ack = %v, %v: the ack of a written file was lost with the wake's context", ack, err)
	}
}

// The hook never holds a wake behind a config pass past its budget: with
// the lock held and the wake's context done, it returns having written
// nothing, and the wake goes on as it did before the hook existed.
func TestConfigBeforeWakeGivesUpWhenAPassHoldsTheLock(t *testing.T) {
	k := newWakeConfigKit(t, map[string]string{"WOODSTAR_WORLD": "https://woodstar.app"})
	configSyncMu.Lock()
	defer configSyncMu.Unlock()
	ctx, cancel := context.WithCancel(k.ctx)
	cancel()
	k.deliver(ctx, k.rt)
	if _, err := os.Lstat(provision.InstanceDir(k.dd, k.rt.Host)); !os.IsNotExist(err) {
		t.Fatalf("the hook wrote without the config lock (err %v)", err)
	}
}

// Production, 2026-11-24: creating an instance starts a config pass at about
// the time of its first wake, and the wake that went on to start came
// eighteen seconds after the first one. A first wake that gives up waiting
// for that pass's lock has read nothing and found nothing out, so it does
// not start the retry window: the next wake asks again and delivers. Had
// the timed-out wait started the window, the later wake would have been
// kept from asking for thirty seconds, and the first generation would have
// started without its config after all.
func TestConfigBeforeWakeALockTimeoutDoesNotStartTheRetryWindow(t *testing.T) {
	k := newWakeConfigKit(t, map[string]string{"WOODSTAR_WORLD": "https://woodstar.app"})
	now := time.Unix(1_800_000_000, 0)
	configSettled.now = func() time.Time { return now }

	configSyncMu.Lock() // the config pass the instance's creation started
	gone, cancel := context.WithCancel(k.ctx)
	cancel() // the first wake's budget, spent
	k.deliver(gone, k.rt)
	configSyncMu.Unlock()
	if _, err := os.Lstat(k.cfgPath()); !os.IsNotExist(err) {
		t.Fatalf("the wake that never had the lock wrote the file (err %v)", err)
	}

	// The wake that follows, inside what would have been the window.
	now = now.Add(18 * time.Second)
	k.deliver(k.ctx, k.rt)
	if b, err := os.ReadFile(k.cfgPath()); err != nil || string(b) != "WOODSTAR_WORLD=https://woodstar.app\n" {
		t.Fatalf("after a wake that timed out on the config lock, the next wake's bundle = %q, %v: the timeout kept it from asking, and the first process would start without its config", b, err)
	}
}

// With no armed guard, or a guard with no usable key, the agent's hook does
// nothing: such a box has no config to deliver.
func TestConfigBeforeWakeNeedsTheArmedGuardsKey(t *testing.T) {
	k := newWakeConfigKit(t, map[string]string{"WOODSTAR_WORLD": "https://woodstar.app"})
	armConfigGuard(nil)
	t.Cleanup(func() { armConfigGuard(nil) })
	hook := configBeforeWake(k.reg, k.dd, hostwrite.Config{})
	hook(k.ctx, k.rt)
	armConfigGuard(newConfigGuard(func(string) string { return "" }, func(context.Context) (release.Store, error) { return k.store, nil }))
	hook(k.ctx, k.rt)
	if _, err := os.Lstat(provision.InstanceDir(k.dd, k.rt.Host)); !os.IsNotExist(err) {
		t.Fatalf("a keyless box delivered config (err %v)", err)
	}
}

// Armed, the agent's SyncExec passes share the one overlay index RunAgent
// builds with the watch: a second idle pass lists no instances-config/.
// Disarmed, every pass lists as before (S3 polling 5 design §3.2).
func TestSyncExecSerializedArmedServesOverlayListingFromIndex(t *testing.T) {
	ctx := context.Background()
	s := newCICountingStore(t)
	t.Cleanup(clearChangeIndex)
	getenv := func(k string) string {
		if k == "CARLOS_CHANGE_INDEX" {
			return "read"
		}
		return ""
	}
	if armChangeIndex(ctx, getenv, func(context.Context) (release.Store, error) { return s, nil }) == nil || armedOverlayIndex.Load() == nil {
		t.Fatal("arming built no overlay index")
	}
	if _, err := armedChangeWatch.Load().Poll(ctx); err != nil {
		t.Fatal(err)
	}
	privText, _, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := appconfig.ParsePrivateKey(privText, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := appconfig.SetEnv(ctx, s, "bab", "eleven", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatal(err)
	}
	if _, err := armedChangeWatch.Load().Poll(ctx); err != nil {
		t.Fatal(err)
	}
	reg := restartTestRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "one.example.com", Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", Socket: "/run/carlos/one.sock"}); err != nil {
		t.Fatal(err)
	}
	dd := t.TempDir()
	prefix := appconfig.InstancesConfigPrefix("bab", "eleven")
	for i := 0; i < 2; i++ {
		if err := syncExecSerialized(ctx, reg, s, appconfigtest.Keys(t, priv, nil), dd, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.count("List", prefix); got != 1 {
		t.Fatalf("armed: two passes listed %s %d times, want 1", prefix, got)
	}
	armedOverlayIndex.Store(nil)
	for i := 0; i < 2; i++ {
		if err := syncExecSerialized(ctx, reg, s, appconfigtest.Keys(t, priv, nil), dd, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.count("List", prefix); got != 3 {
		t.Fatalf("disarmed: lists = %d, want 3", got)
	}
}

// #2040: an import swaps an address-backed route, which a pass settled at
// its flat file, into a nested one under the same name. Its first wake, the
// import's verification, must still get the bundle: settled at the flat path
// is not settled at the nested one.
func TestConfigBeforeWakeAfterAnImportSwap(t *testing.T) {
	k := newWakeConfigKit(t, map[string]string{"WOODSTAR_WORLD": "https://woodstar.app"})
	flat := filepath.Join(k.dd, k.rt.Host+".config.env")
	configSettled.record(map[string]pathOutcome{k.rt.Host: {flat, true}}, true)

	k.deliver(k.ctx, k.rt)

	if b, err := os.ReadFile(k.cfgPath()); err != nil || string(b) != "WOODSTAR_WORLD=https://woodstar.app\n" {
		t.Fatalf("after the swap, the bundle = %q, %v: the imported instance would wake without its config", b, err)
	}
}
