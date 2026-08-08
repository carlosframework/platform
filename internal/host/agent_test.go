package host

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// genKit is the shared setup for the generation-poll tests: a directory
// store standing in for the deployment bucket, and a context. No registry
// — genPollPass takes routes, not a *registry.Registry, precisely so these
// tests need no bolt database (the loop does its own reg.List()).
func genKit(t *testing.T) (context.Context, release.Store) {
	t.Helper()
	return context.Background(), release.NewDirStore(t.TempDir())
}

// execRoute is the socket-exec instance shape appconfig.ExecConfigApps
// accepts (execSyncable): a non-platform, ready instance with a socket
// upstream. Field-for-field the fixture shape syncexec_test.go uses, so a
// change to the predicates fails these tests for the same reason it fails
// appconfig's.
func execRoute(host, acct, app string) registry.Route {
	return registry.Route{
		Host: host, Kind: "instance", App: app, Account: acct,
		Status: "ready", Socket: "/run/carlos/" + host + ".sock",
	}
}

// unitRoute is the carlos-app@ shape appconfig.UnitConfigApps accepts: the
// same syncable instance, backed by a systemd unit whose env file only the
// root adopt pass can write. The agent's half of a change to one of these
// is the marker file, never a render.
func unitRoute(host, acct, app string) registry.Route {
	rt := execRoute(host, acct, app)
	rt.Backing = registry.BackingUnit
	return rt
}

// countingStore records how many times each key was read, so a test can
// pin that an app carrying BOTH route shapes still costs ONE generation
// read per tick — the whole economy of the poll set being a union.
type countingStore struct {
	release.Store
	gets map[string]int
}

func (c *countingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if c.gets == nil {
		c.gets = map[string]int{}
	}
	c.gets[key]++
	return c.Store.Get(ctx, key)
}

// genEtag reads the app's generation etag straight from the store, so a
// test can assert the cache holds what the bucket actually reports rather
// than a value the test made up.
func genEtag(t *testing.T, ctx context.Context, s release.Store, acct, app string) string {
	t.Helper()
	_, etag, err := s.Get(ctx, appconfig.GenKey(acct, app))
	if err != nil {
		t.Fatalf("read generation %s/%s: %v", acct, app, err)
	}
	return etag
}

func touch(t *testing.T, ctx context.Context, s release.Store, acct, app string) {
	t.Helper()
	if err := appconfig.TouchGeneration(ctx, s, acct, app); err != nil {
		t.Fatalf("TouchGeneration %s/%s: %v", acct, app, err)
	}
}

// failingKeyStore fails Get for exactly one key — a transient bucket blip
// against a single app's generation object while every other key in the
// same pass resolves normally (the shape an S3 503 against one object
// takes). Same wrapper appconfig's syncexec_test.go uses, for the same
// reason.
type failingKeyStore struct {
	release.Store
	failKey string
	err     error
}

func (f *failingKeyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == f.failKey {
		return nil, "", f.err
	}
	return f.Store.Get(ctx, key)
}

func TestGenPollPassFirstSightIsSilent(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "eleven")
	routes := []registry.Route{execRoute("a.example.com", "bab", "eleven")}
	cache := map[[2]string]string{}

	execChanged, unitChanged, errs := genPollPass(ctx, routes, s, cache)
	if execChanged || unitChanged {
		t.Fatal("first sight of an app must not trigger a sync (boot would re-bounce the world)")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	want := genEtag(t, ctx, s, "bab", "eleven")
	if got := cache[[2]string{"bab", "eleven"}]; got != want {
		t.Fatalf("cache etag = %q, want the store's %q", got, want)
	}
}

func TestGenPollPassUnchangedIsSilent(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "eleven")
	routes := []registry.Route{execRoute("a.example.com", "bab", "eleven")}
	cache := map[[2]string]string{}

	genPollPass(ctx, routes, s, cache)
	execChanged, unitChanged, errs := genPollPass(ctx, routes, s, cache)
	if execChanged || unitChanged {
		t.Fatal("an unmoved generation etag must not trigger a sync")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
}

func TestGenPollPassTouchedGenerationTriggersSync(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "eleven")
	routes := []registry.Route{execRoute("a.example.com", "bab", "eleven")}
	cache := map[[2]string]string{}
	genPollPass(ctx, routes, s, cache)

	touch(t, ctx, s, "bab", "eleven")
	execChanged, unitChanged, errs := genPollPass(ctx, routes, s, cache)
	if !execChanged {
		t.Fatal("a moved generation etag must trigger a sync")
	}
	if unitChanged {
		t.Fatal("an exec-only app must never ask for a root adopt pass")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	want := genEtag(t, ctx, s, "bab", "eleven")
	if got := cache[[2]string{"bab", "eleven"}]; got != want {
		t.Fatalf("cache etag = %q, want the new %q (a stale cache would re-sync forever)", got, want)
	}
	if execChanged, unitChanged, _ := genPollPass(ctx, routes, s, cache); execChanged || unitChanged {
		t.Fatal("the pass after a change must be silent again")
	}
}

func TestGenPollPassAbsentGenerationStaysSilent(t *testing.T) {
	ctx, s := genKit(t)
	// No touch at all: an app last written by a pre-generation CLI. Legal
	// forever — the hourly configSyncLoop is its floor.
	routes := []registry.Route{execRoute("a.example.com", "bab", "eleven")}
	cache := map[[2]string]string{}

	for i := range 2 {
		execChanged, unitChanged, errs := genPollPass(ctx, routes, s, cache)
		if execChanged || unitChanged {
			t.Fatalf("pass %d: an app with no generation object must never trigger a sync", i)
		}
		if len(errs) != 0 {
			t.Fatalf("pass %d: absent is not a read error: %v", i, errs)
		}
	}
	if got := cache[[2]string{"bab", "eleven"}]; got != genAbsent {
		t.Fatalf("cache = %q, want the known-absent sentinel %q", got, genAbsent)
	}
}

func TestGenPollPassAbsentToPresentTriggersSync(t *testing.T) {
	ctx, s := genKit(t)
	routes := []registry.Route{execRoute("a.example.com", "bab", "eleven")}
	cache := map[[2]string]string{}
	genPollPass(ctx, routes, s, cache) // records known-absent

	touch(t, ctx, s, "bab", "eleven") // the app's first ever config write
	execChanged, _, errs := genPollPass(ctx, routes, s, cache)
	if !execChanged {
		t.Fatal("absent -> present is the first write to an old app: it must sync")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
}

func TestGenPollPassOneChangedAppSyncsOnce(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "eleven")
	touch(t, ctx, s, "bab", "titogo")
	routes := []registry.Route{
		execRoute("a.example.com", "bab", "eleven"),
		execRoute("b.example.com", "bab", "titogo"),
	}
	cache := map[[2]string]string{}
	genPollPass(ctx, routes, s, cache)

	touch(t, ctx, s, "bab", "titogo")
	execChanged, _, errs := genPollPass(ctx, routes, s, cache)
	if !execChanged {
		t.Fatal("one moved app in the set must report the pass as changed")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	// One flag for the whole pass: the caller runs ONE SyncExec, which
	// resolves every app itself. The unchanged app's cache entry must be
	// carried forward untouched so it doesn't re-fire next tick.
	if got, want := cache[[2]string{"bab", "eleven"}], genEtag(t, ctx, s, "bab", "eleven"); got != want {
		t.Fatalf("unchanged app's cache = %q, want %q", got, want)
	}
	if execChanged, _, _ := genPollPass(ctx, routes, s, cache); execChanged {
		t.Fatal("the next pass must be silent for both apps")
	}
}

func TestGenPollPassDropsVanishedApps(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "eleven")
	touch(t, ctx, s, "bab", "titogo")
	both := []registry.Route{
		execRoute("a.example.com", "bab", "eleven"),
		execRoute("b.example.com", "bab", "titogo"),
	}
	one := both[:1]
	cache := map[[2]string]string{}
	genPollPass(ctx, both, s, cache)

	genPollPass(ctx, one, s, cache) // titogo's route is gone
	if _, ok := cache[[2]string{"bab", "titogo"}]; ok {
		t.Fatal("a route that left the registry must leave no cache entry behind")
	}
	// The proof that dropping matters: while the app was unrouted its
	// config moved. Re-adding the route must record silently (first sight
	// again), not fire a sync off a remembered etag — a route being
	// re-added already gets fresh config from the spawn path.
	touch(t, ctx, s, "bab", "titogo")
	execChanged, unitChanged, errs := genPollPass(ctx, both, s, cache)
	if execChanged || unitChanged {
		t.Fatal("a re-added app is a first sight, not a change")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
}

func TestGenPollPassReadErrorLeavesCacheAndKeepsGoing(t *testing.T) {
	ctx, dir := genKit(t)
	touch(t, ctx, dir, "bab", "eleven")
	touch(t, ctx, dir, "bab", "titogo")
	routes := []registry.Route{
		execRoute("a.example.com", "bab", "eleven"),
		execRoute("b.example.com", "bab", "titogo"),
	}
	cache := map[[2]string]string{}
	genPollPass(ctx, routes, dir, cache)
	elevenEtag := cache[[2]string{"bab", "eleven"}]

	// eleven's generation object goes unreadable; titogo's moves.
	boom := errors.New("bucket said no")
	s := &failingKeyStore{Store: dir, failKey: appconfig.GenKey("bab", "eleven"), err: boom}
	touch(t, ctx, dir, "bab", "titogo")

	execChanged, _, errs := genPollPass(ctx, routes, s, cache)
	if !execChanged {
		t.Fatal("one app failing must not stop the others being evaluated")
	}
	if len(errs) != 1 {
		t.Fatalf("read errors = %v, want exactly one (aggregated into one log line per pass)", errs)
	}
	if !errors.Is(errs[0], boom) {
		t.Fatalf("read error = %v, want it to wrap %v", errs[0], boom)
	}
	if got := cache[[2]string{"bab", "eleven"}]; got != elevenEtag {
		t.Fatalf("unreadable app's cache = %q, want it untouched at %q (a cleared entry would re-fire on recovery)", got, elevenEtag)
	}
}

func TestGenPollPassUnitFirstSightIsSilent(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "unitapp")
	routes := []registry.Route{unitRoute("u.example.com", "bab", "unitapp")}
	cache := map[[2]string]string{}

	execChanged, unitChanged, errs := genPollPass(ctx, routes, s, cache)
	if execChanged || unitChanged {
		t.Fatal("first sight of a unit-backed app must not request a root pass (boot would restart every tenant)")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	want := genEtag(t, ctx, s, "bab", "unitapp")
	if got := cache[[2]string{"bab", "unitapp"}]; got != want {
		t.Fatalf("cache etag = %q, want the store's %q", got, want)
	}
}

func TestGenPollPassUnitMovementRequestsRootPassOnly(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "unitapp")
	touch(t, ctx, s, "bab", "eleven")
	routes := []registry.Route{
		unitRoute("u.example.com", "bab", "unitapp"),
		execRoute("a.example.com", "bab", "eleven"),
	}
	cache := map[[2]string]string{}
	genPollPass(ctx, routes, s, cache)

	touch(t, ctx, s, "bab", "unitapp")
	execChanged, unitChanged, errs := genPollPass(ctx, routes, s, cache)
	if !unitChanged {
		t.Fatal("a moved generation for a unit-backed app must request the root adopt pass")
	}
	if execChanged {
		t.Fatal("the exec half must stay quiet: no exec-config app moved, so SyncExec would find nothing to write")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	if execChanged, unitChanged, _ := genPollPass(ctx, routes, s, cache); execChanged || unitChanged {
		t.Fatal("the pass after a change must be silent again (a stale cache would re-touch the marker forever)")
	}
}

func TestGenPollPassBothShapesSetBothHalvesOnOneRead(t *testing.T) {
	ctx, dir := genKit(t)
	touch(t, ctx, dir, "zed", "mixed")
	// One app, two routes: the activator spawns one, systemd owns the other.
	// Its config lives in ONE generation object, so the union must read that
	// object once per tick and report both halves off it.
	routes := []registry.Route{
		execRoute("mixed-exec.example.com", "zed", "mixed"),
		unitRoute("mixed-unit.example.com", "zed", "mixed"),
	}
	s := &countingStore{Store: dir}
	cache := map[[2]string]string{}
	genPollPass(ctx, routes, s, cache)

	touch(t, ctx, dir, "zed", "mixed")
	execChanged, unitChanged, errs := genPollPass(ctx, routes, s, cache)
	if !execChanged || !unitChanged {
		t.Fatalf("execChanged=%v unitChanged=%v, want both — the app has both route shapes", execChanged, unitChanged)
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	if got := s.gets[appconfig.GenKey("zed", "mixed")]; got != 2 {
		t.Fatalf("generation object read %d times over 2 ticks, want 2 — an app in both sets must cost one read per tick", got)
	}
}

func TestGenPollPassPrunesUnitAppsToo(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "unitapp")
	both := []registry.Route{
		execRoute("a.example.com", "bab", "eleven"),
		unitRoute("u.example.com", "bab", "unitapp"),
	}
	one := both[:1]
	cache := map[[2]string]string{}
	genPollPass(ctx, both, s, cache)

	// The live set the cache is pruned against is the UNION: a unit app whose
	// last route left must lose its entry exactly as an exec app does, or its
	// remembered etag would fire a bogus root-pass request when the route
	// comes back (adoption already delivers fresh config on the way in).
	genPollPass(ctx, one, s, cache)
	if _, ok := cache[[2]string{"bab", "unitapp"}]; ok {
		t.Fatal("a unit-backed route that left the registry must leave no cache entry behind")
	}
	touch(t, ctx, s, "bab", "unitapp")
	execChanged, unitChanged, errs := genPollPass(ctx, both, s, cache)
	if execChanged || unitChanged {
		t.Fatal("a re-added unit-backed app is a first sight, not a change")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
}

// ---- cold-wake materialize hook (carlos-deploy spec §5) ---------------------

// TestMaterializeHookDegradesToNil pins the safe degrade: a box with no
// release store, or no (or a broken) release pubkey, gets a NIL hook — which
// is today's behavior exactly, the ExecBackend's "no live binary" wake
// failure. A non-nil hook built from a half-configured box would turn every
// cold wake into a staging error that names the wrong problem.
func TestMaterializeHookDegradesToNil(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	for _, c := range []struct{ name, dir, pub string }{
		{"no store, no key", "", ""},
		{"store but no key", t.TempDir(), ""},
		{"store but unparseable key", t.TempDir(), "not-base64!!"},
		{"key but no store", "", pubB64},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
			t.Setenv("CARLOS_DEPLOYMENT_DIR", c.dir)
			t.Setenv("CARLOS_RELEASE_PUBKEY", c.pub)
			if hook := materializeHook(reg, t.TempDir()); hook != nil {
				t.Fatal("hook must be nil on a box that cannot adopt — nil is today's behavior")
			}
		})
	}
}

// TestMaterializeHookStagesAColdRoute exercises the wired path end to end
// through the very function the ExecBackend calls: a fully configured box, a
// route with nothing staged, and after one hook call the live symlink exists
// and names the channel head. This is what retires "no live binary" as a
// wake-failure class (issue #77).
func TestMaterializeHookStagesAColdRoute(t *testing.T) {
	dir := t.TempDir()
	optDir := t.TempDir()
	s := release.NewDirStore(dir)
	ctx := context.Background()
	plat := runtime.GOOS + "-" + runtime.GOARCH

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "cold.example.com", Kind: "instance", App: "coldapp",
		Channel: "canary/dev", Status: "ready",
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	m := release.Manifest{
		App: "coldapp", Version: "abc1234", Kind: "binary",
		Artifacts: map[string]release.Artifact{plat: {}},
	}
	if err := release.Ship(ctx, s, "bab", m, map[string][]byte{plat: []byte("cold build")}); err != nil {
		t.Fatalf("Ship: %v", err)
	}
	if err := release.Promote(ctx, s, priv, "bab", "coldapp", "canary/dev", "abc1234"); err != nil {
		t.Fatalf("Promote: %v", err)
	}

	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)
	t.Setenv("CARLOS_RELEASE_PUBKEY", base64.StdEncoding.EncodeToString(pub))
	t.Setenv("CARLOS_OPT_DIR", optDir)

	hook := materializeHook(reg, t.TempDir())
	if hook == nil {
		t.Fatal("a fully configured box must get a hook")
	}
	if err := hook(ctx, "cold.example.com"); err != nil {
		t.Fatalf("hook: %v", err)
	}
	if v, err := release.LiveVersion(optDir, "cold.example.com"); err != nil || v != "abc1234" {
		t.Fatalf("live = %q, %v; want abc1234", v, err)
	}
}

// restartTestRegistry is the bolt-backed registry the restart-dispatch tests
// reason over — makeRestartRoute's whole job is to ask the registry what
// backs a host, so a real registry (not a fake) is what the test needs.
func restartTestRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	return reg
}

// TestMakeRestartRouteDispatchesOnBacking pins the correction this split
// exists for: a unit tenant is try-restarted, an exec-backed instance is
// Bounced. Before the split both took the systemctl path — and systemctl
// cannot reach a child of the agent process, so a warm exec instance kept
// serving its old binary until it happened to hibernate.
func TestMakeRestartRouteDispatchesOnBacking(t *testing.T) {
	reg := restartTestRegistry(t)
	if err := reg.Upsert(registry.Route{
		Host: "unit.test", Kind: "instance", App: "a", Status: "ready",
		Backing: registry.BackingUnit,
	}); err != nil {
		t.Fatalf("upsert unit route: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "exec.test", Kind: "instance", App: "a", Status: "ready",
	}); err != nil {
		t.Fatalf("upsert exec route: %v", err)
	}
	var restarted, bounced []string
	restart := makeRestartRoute(reg,
		func(h string) { restarted = append(restarted, h) },
		func(h string) bool { bounced = append(bounced, h); return true })
	if err := restart("unit.test"); err != nil {
		t.Fatalf("restart unit.test: %v", err)
	}
	if err := restart("exec.test"); err != nil {
		t.Fatalf("restart exec.test: %v", err)
	}
	if len(restarted) != 1 || restarted[0] != "unit.test" {
		t.Fatalf("unit path: %v", restarted)
	}
	if len(bounced) != 1 || bounced[0] != "exec.test" {
		t.Fatalf("exec path: %v", bounced)
	}
}

// TestMakeRestartRouteUnknownHostFallsBackToUnit: a host the registry cannot
// answer for gets the OLD behavior (try-restart, a safe no-op for a
// nonexistent unit) — never a bounce of a process we might not own.
func TestMakeRestartRouteUnknownHostFallsBackToUnit(t *testing.T) {
	reg := restartTestRegistry(t)
	var restarted []string
	restart := makeRestartRoute(reg, func(h string) { restarted = append(restarted, h) }, nil)
	if err := restart("ghost.test"); err != nil {
		t.Fatalf("restart ghost.test: %v", err)
	}
	if len(restarted) != 1 || restarted[0] != "ghost.test" {
		t.Fatalf("fallback: %v", restarted)
	}
}

// TestMakeRestartRouteExecFallsThroughWhenNothingBounced covers the state
// issue #14 is about (adopt_advice.go's warning): a route claims exec backing
// but a carlos-app@<host> unit is ACTIVE — an unstamped unit tenant. The
// bounce finds nothing of its own to cycle and returns false, and try-restart
// must still run, exactly as it did before the dispatch split. Same for a box
// with no activator at all (nil bounce), which must not panic either.
//
// The cost when the route really is a sleeping exec child is one try-restart
// of a stopped or absent unit — a no-op, at most one log line per version
// change per host, since the callback only fires when the version moves.
func TestMakeRestartRouteExecFallsThroughWhenNothingBounced(t *testing.T) {
	for _, tc := range []struct {
		name   string
		bounce func(string) bool
	}{
		{"no activator armed", nil},
		{"activator armed but nothing awake", func(string) bool { return false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := restartTestRegistry(t)
			if err := reg.Upsert(registry.Route{
				Host: "exec.test", Kind: "instance", App: "a", Status: "ready",
			}); err != nil {
				t.Fatalf("upsert exec route: %v", err)
			}
			var restarted []string
			restart := makeRestartRoute(reg, func(h string) { restarted = append(restarted, h) }, tc.bounce)
			if err := restart("exec.test"); err != nil {
				t.Fatalf("restart exec.test: %v", err)
			}
			if len(restarted) != 1 || restarted[0] != "exec.test" {
				t.Fatalf("a bounce that cycled nothing must fall through to try-restart: %v", restarted)
			}
		})
	}
}

// TestAdoptPassBouncesAWarmHibernatingInstance is the end-to-end this task
// exists for, through the real release.Pass with the real closure: an exec
// instance minted the way provision does it (Hibernate: true, Backing "") is
// warm when a new version lands, and it BOUNCES onto that version instead of
// serving the old binary until it happens to hibernate.
//
// Before the RestartHibernating option this was dead code in production:
// release.Pass split on the Hibernate FLAG and handed every flagged route
// restart=nil, so the dispatch never ran for the routes it was written for.
func TestAdoptPassBouncesAWarmHibernatingInstance(t *testing.T) {
	dir := t.TempDir()
	optDir := t.TempDir()
	s := release.NewDirStore(dir)
	ctx := context.Background()
	plat := runtime.GOOS + "-" + runtime.GOARCH

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	reg := restartTestRegistry(t)
	// warm.test is awake; sleepy.test is not. Both are exec-backed hibernators
	// — the shape provision/reconcile.go mints.
	for _, h := range []string{"warm.test", "sleepy.test"} {
		if err := reg.Upsert(registry.Route{
			Host: h, Kind: "instance", App: "warmapp", Channel: "canary/dev",
			Status: "ready", Hibernate: true,
		}); err != nil {
			t.Fatalf("upsert %s: %v", h, err)
		}
	}
	m := release.Manifest{
		App: "warmapp", Version: "v1", Kind: "binary",
		Artifacts: map[string]release.Artifact{plat: {}},
	}
	if err := release.Ship(ctx, s, "bab", m, map[string][]byte{plat: []byte("build one")}); err != nil {
		t.Fatalf("Ship: %v", err)
	}
	if err := release.Promote(ctx, s, priv, "bab", "warmapp", "canary/dev", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}

	var tried, bounced []string
	// The activator's answer: only warm.test has a running child. This is
	// exactly Service.Bounce's contract — false when the host is not awake, and
	// it never starts anything.
	restart := makeRestartRoute(reg,
		func(h string) { tried = append(tried, h) },
		func(h string) bool {
			bounced = append(bounced, h)
			return h == "warm.test"
		})

	if err := release.Pass(ctx, reg, s, pub, optDir, restart, release.RestartHibernating(restart)); err != nil {
		t.Fatalf("Pass: %v", err)
	}

	// The warm instance was cycled onto the new binary.
	if len(bounced) != 2 {
		t.Fatalf("both hibernators must be offered to the callback, got %v", bounced)
	}
	if len(tried) != 1 || tried[0] != "sleepy.test" {
		t.Fatalf("only the host with nothing awake falls through to try-restart: %v", tried)
	}
	// And both adopted: the sleeper gets the repoint and execs the new binary
	// at its natural next wake — it is never started by the pass.
	for _, h := range []string{"warm.test", "sleepy.test"} {
		if v, err := release.LiveVersion(optDir, h); err != nil || v != "v1" {
			t.Fatalf("%s live = %q, %v; want v1", h, v, err)
		}
	}
}
