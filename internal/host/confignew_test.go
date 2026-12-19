package host

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func nestedLayout(context.Context, release.Store) (string, error) {
	return release.LayoutModeNested, nil
}

// newConfigWorld is newCIWorld's two apps, shop and cafe, on a nested box
// whose serial pass set has a config key: the pass set a new instance's
// record reaches on annie.
func newConfigWorld(t *testing.T) (*ciWorld, *passLegs) {
	t.Helper()
	configDirsPending = pendingDirs{}
	configSettled = settledHosts{}
	t.Cleanup(func() { configDirsPending = pendingDirs{}; configSettled = settledHosts{} })
	w := newCIWorld(t)
	disarmView(t)
	t.Cleanup(func() { disarmView(t) })
	rcfg := ciReconcileConfig(t)
	dd := t.TempDir()
	rcfg.DataDir, rcfg.Layout = dd, nestedLayout
	raw, _, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pk, err := appconfig.ParsePrivateKey(raw, "test")
	if err != nil {
		t.Fatal(err)
	}
	legs := &passLegs{store: w.live, reg: restartTestRegistry(t), optDir: t.TempDir(), keys: appconfigtest.Keys(t, pk, nil), dd: dd,
		cfg: func() provision.ReconcileConfig { return rcfg }}
	return w, legs
}

// configFileOf is the bundle file of a nested instance host, read without
// the registry (the check runs inside a store call of the pass).
func configFileOf(dd, host string) string {
	return filepath.Join(provision.InstanceDir(dd, host), host+".config.env")
}

// #1653: on annie a new instance's config was written 3.9 s after its route
// was minted, behind every other leg of the pass set and a config pass over
// every route on the box; its first wake waited for that pass's lock. The
// pass set now writes it straight after the reconcile that minted it, before
// any other leg reads anything, and the config leg still delivers every
// other route's change.
func TestNewRoutesConfigIsWrittenBeforeTheRestOfThePass(t *testing.T) {
	w, legs := newConfigWorld(t)
	ctx := context.Background()
	legs.full(ctx) // mints shop and cafe and delivers them
	for _, h := range []string{"shop.example.com", "cafe.example.com"} {
		if b, err := os.ReadFile(configFileOf(legs.dd, h)); err != nil || !strings.HasPrefix(string(b), "APP=") {
			t.Fatalf("fixture: %s's config after the first pass = %q, %v", h, b, err)
		}
	}

	// A change the box-wide config leg has to deliver, and a new instance of
	// a new app for the next pass's reconcile to mint.
	if err := appconfig.SetEnv(ctx, w.live, w.acct, "cafe", map[string]string{"APP": "cafe2"}); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, w.live, w.acct, "deli", provision.Manifest{Schema: 1, App: "deli", Domain: "example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := appconfig.SetEnv(ctx, w.live, w.acct, "deli", map[string]string{"APP": "deli"}); err != nil {
		t.Fatal(err)
	}
	w.record(t, "deli", "deli.example.com")
	newFile := configFileOf(legs.dd, "deli.example.com")

	// What was on disk when the pass first read anything for another leg:
	// the alias leg's domain claims, and the config leg's other bundles.
	var mu sync.Mutex
	seen := map[string]bool{}
	there := map[string]bool{}
	firstOf := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		if seen[name] {
			return
		}
		seen[name] = true
		_, err := os.Lstat(newFile)
		there[name] = err == nil
	}
	others := []string{appconfig.Key(w.acct, "shop"), appconfig.Key(w.acct, "cafe")}
	w.live.mu.Lock()
	w.live.onCall = func(call string) {
		_, key, _ := strings.Cut(call, " ")
		switch {
		case strings.HasPrefix(key, "domains/") || strings.HasPrefix(key, "control/edges"):
			firstOf("aliases")
		case key == others[0] || key == others[1]:
			firstOf("config leg")
		}
	}
	w.live.mu.Unlock()
	t.Cleanup(func() { w.live.mu.Lock(); w.live.onCall = nil; w.live.mu.Unlock() })

	legs.full(ctx)

	mu.Lock()
	defer mu.Unlock()
	for _, leg := range []string{"aliases", "config leg"} {
		if !seen[leg] {
			t.Fatalf("fixture: the pass's %s read nothing", leg)
		}
		if !there[leg] {
			t.Fatalf("deli's config was not written when the %s first read: a new route waits behind the rest of the pass", leg)
		}
	}
	if b, err := os.ReadFile(newFile); err != nil || string(b) != "APP=deli\n" {
		t.Fatalf("deli's config = %q, %v", b, err)
	}
	if fi, err := os.Stat(filepath.Dir(newFile)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("deli's instance directory = %v, %v, want 0700 as prepare makes it", fi, err)
	}
	// The rest still get their delivery from the config leg.
	if b, _ := os.ReadFile(configFileOf(legs.dd, "cafe.example.com")); string(b) != "APP=cafe2\n" {
		t.Fatalf("cafe's config after the pass = %q, want its change delivered", b)
	}
	if b, _ := os.ReadFile(configFileOf(legs.dd, "shop.example.com")); string(b) != "APP=shop\n" {
		t.Fatalf("shop's config after the pass = %q", b)
	}
	if !configSettled.has("deli.example.com", configFileOf(legs.dd, "deli.example.com")) {
		t.Fatal("deli is not settled: its first wake would run a pass of its own")
	}
}

// Only a route the reconcile just minted is new: a row the box already had,
// one config sync writes no file for, and one whose file is there are not.
func TestConfigNewIsOnlyAFreshExecRouteWithNoFile(t *testing.T) {
	t.Parallel()
	dd := t.TempDir()
	nested := func(host string) registry.Route {
		return registry.Route{Host: host, Kind: "instance", App: "shop", Account: "bab", Hibernate: true,
			Status: "ready", DBPath: provision.NestedDBPath(dd, host), Socket: provision.NestedSocket(host)}
	}
	there := nested("there.example.com")
	if err := os.MkdirAll(provision.InstanceDir(dd, there.Host), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configFileOf(dd, there.Host), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	unit := nested("unit.example.com")
	unit.Backing = registry.BackingUnit
	static := registry.Route{Host: "static.example.com", Kind: "static", Status: "ready"}
	before := map[string]bool{"old.example.com": true}
	for _, tc := range []struct {
		rt   registry.Route
		want bool
	}{
		{nested("new.example.com"), true},
		{nested("old.example.com"), false},
		{there, false},
		{unit, false},
		{static, false},
	} {
		if got := configNew(dd, before, tc.rt); got != tc.want {
			t.Errorf("configNew(%s) = %v, want %v", tc.rt.Host, got, tc.want)
		}
	}
}

// The step never makes the pass wait for long: a config pass that holds the
// lock past the wait leaves the new route to the config leg, as before.
func TestNewConfigFirstGivesWayToAPassHoldingTheLock(t *testing.T) {
	w, legs := newConfigWorld(t)
	host := "shop.example.com"
	rt := registry.Route{Host: host, Kind: "instance", App: "shop", Account: w.acct, Hibernate: true,
		Status: "ready", DBPath: provision.NestedDBPath(legs.dd, host), Socket: provision.NestedSocket(host)}
	if err := legs.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	configSyncMu.Lock()
	defer configSyncMu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the wait is over before it starts
	if legs.newConfigFirst(ctx, legs.store, map[string]bool{}) {
		t.Fatal("ran a pass without the config lock")
	}
	if _, err := os.Lstat(provision.InstanceDir(legs.dd, host)); !os.IsNotExist(err) {
		t.Fatalf("the instance directory was made without the lock (err %v)", err)
	}
}

// A box with no config key has no config leg, and no new routes' step:
// nothing is listed for it.
func TestNewConfigFirstNeedsTheConfigKey(t *testing.T) {
	t.Parallel()
	legs := &passLegs{reg: restartTestRegistry(t), dd: t.TempDir()}
	if legs.hostsBefore() != nil {
		t.Fatal("listed the registry on a box with no config key")
	}
	if legs.newConfigFirst(context.Background(), nil, map[string]bool{}) {
		t.Fatal("ran a pass on a box with no config key")
	}
}
