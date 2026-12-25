package host

// Serial: these write the package-level plans cache.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// putDisabledLimits writes sqid's record listing turned-off hosts.
func putDisabledLimits(t *testing.T, s *plansCountingStore, sqid string, hosts ...string) {
	t.Helper()
	ctx := context.Background()
	_, etag, err := plans.GetLimits(ctx, s, sqid)
	if err != nil {
		t.Fatal(err)
	}
	r := &plans.Record{Account: sqid, CatalogID: "v1@0123456789ab", Plan: "free", Revision: 1, Disabled: hosts}
	if _, err := plans.PutLimits(ctx, s, r, etag); err != nil {
		t.Fatal(err)
	}
}

func TestPlansPassKeepsDisabled(t *testing.T) {
	s, reg := plansWorld(t)
	putMarker(t, s, true)
	putDisabledLimits(t, s, "bab", "a.example")
	putDisabledLimits(t, s, "bdk")
	plansPass(context.Background(), s, reg, plansNoEnv)
	if !planDisabledFor(throttledRoute, "a.example") || !planDisabledRoute(throttledRoute) {
		t.Fatal("a listed route is not disabled")
	}
	if planDisabledFor(otherRoute, "b.example") {
		t.Fatal("another account's route is disabled")
	}
	// Another account cannot list a host it does not own.
	putDisabledLimits(t, s, "bdk", "a.example")
	putDisabledLimits(t, s, "bab")
	plansPass(context.Background(), s, reg, plansNoEnv)
	if planDisabledFor(throttledRoute, "a.example") {
		t.Fatal("another account's record disabled bab's route")
	}
}

func TestPlanDisabledForMatchesAliasAndCatchall(t *testing.T) {
	t.Cleanup(func() { planLimits.Store(nil) })
	planLimits.Store(&planLimitsSnapshot{
		byAccount: map[string]plans.Limits{"bab": {}},
		throttle:  map[string]plans.Throttle{},
		disabled:  map[string]map[string]bool{"bab": {"shop.example.com": true, "*.example.com": true}},
	})
	rt := registry.Route{Host: "primary.example", Kind: "instance", Account: "bab", App: "web"}
	for host, want := range map[string]bool{
		"Shop.Example.com":  true,
		"a.example.com":     true,
		"b.a.example.com":   false,
		"primary.example":   false,
		"example.com":       false,
		"other.example.org": false,
	} {
		if got := planDisabledFor(rt, host); got != want {
			t.Errorf("planDisabledFor(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestDisabledKeptOnReadError(t *testing.T) {
	s, reg := plansWorld(t)
	putMarker(t, s, true)
	putDisabledLimits(t, s, "bab", "a.example")
	plansPass(context.Background(), s, reg, plansNoEnv)
	s.fail[plans.LimitsKey("bab")] = true
	plansPass(context.Background(), s, reg, plansNoEnv)
	if !planDisabledFor(throttledRoute, "a.example") {
		t.Fatal("a read error dropped the disabled list")
	}
}

func TestDisabledOffWithPlanLimitsOff(t *testing.T) {
	s, reg := plansWorld(t)
	putMarker(t, s, true)
	putDisabledLimits(t, s, "bab", "a.example")
	plansPass(context.Background(), s, reg, plansOffEnv)
	if planDisabledFor(throttledRoute, "a.example") {
		t.Fatal("disabled with CARLOS_PLAN_LIMITS=off")
	}
	// No marker: nothing disabled either.
	putMarker(t, s, false)
	plansPass(context.Background(), s, reg, plansNoEnv)
	if planDisabledFor(throttledRoute, "a.example") {
		t.Fatal("disabled without the marker")
	}
}

// Final review F2, F3 (controller ruling): far edges hold no plan state of
// their own, so the home publishes no assets block for a host while the
// host's account has a plan throttle in force, or while a lapse has turned
// off the host or the primary it is served with; far edges then forward
// ordinary hops and the home throttles them or answers the disabled page.
// The home's own catch (For) answers false for it too.
//
// Production wiring: the real plansPass over the account's limits record in a
// bucket fills the snapshot, and the real policy, the real writer pass
// (edgesFileWriteClaims) and the production reader (internal/edgesfile) do
// the rest. No hook is faked. When the record lifts, the next pass publishes
// again.
//
// Serial: writes the package-level plans cache.
func TestAssetBlocksWithheldWhileThrottledOrLapsed(t *testing.T) {
	const (
		primary = "shop.example.com"
		alias   = "www.shop.example.com"
		other   = "blog.example.com"
	)
	all := []string{primary, alias, other}
	for _, tc := range []struct {
		name     string
		record   func(t *testing.T, s *plansCountingStore)
		withheld []string
	}{
		{"throttled account", func(t *testing.T, s *plansCountingStore) {
			putThrottledLimits(t, s, "abc", &plans.Throttle{Bandwidth: true, Until: time.Now().Add(24 * time.Hour)})
		}, []string{primary, alias, other}},
		{"lapsed primary", func(t *testing.T, s *plansCountingStore) {
			putDisabledLimits(t, s, "abc", primary)
		}, []string{primary, alias}},
		{"lapsed alias", func(t *testing.T, s *plansCountingStore) {
			putDisabledLimits(t, s, "abc", alias)
		}, []string{alias}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() { planLimits.Store(nil); planReads = nil })
			t.Setenv("CARLOS_DATA_DIR", t.TempDir()) // the pass writes its plan-copies file there
			ctx := context.Background()
			w := newAssetWorld(t)
			w.ship("v1", "/assets/")
			w.instance(primary, assetGen1, "v1")
			w.instance(other, assetGen1, "v1")
			if err := w.reg.UpsertAlias(registry.RouteAlias{Alias: alias, Host: primary, Account: "abc", App: "shop"}); err != nil {
				t.Fatal(err)
			}
			if err := w.reg.SetAliasDNSStatus(alias, "pointing", assetT0.Unix()); err != nil {
				t.Fatal(err)
			}
			w.confirm()
			ps := &plansCountingStore{Store: release.NewDirStore(t.TempDir()), fail: map[string]bool{}}
			putMarker(t, ps, true)
			putDisabledLimits(t, ps, "abc") // plans on, the account read, nothing in force
			plansPass(ctx, ps, w.reg, plansNoEnv)
			hosts := w.hosts()
			for _, h := range all {
				wantAssets(t, hosts, h, []string{"/assets/"}, assetGen1, assetT0)
			}

			tc.record(t, ps)
			plansPass(ctx, ps, w.reg, plansNoEnv)
			hosts = w.hosts()
			for _, h := range all {
				if slices.Contains(tc.withheld, h) {
					wantNoAssets(t, hosts, h)
					if a, ok := w.policy.For(h); ok {
						t.Fatalf("the home's own catch still answers %s: %+v", h, a)
					}
					continue
				}
				wantAssets(t, hosts, h, []string{"/assets/"}, assetGen1, assetT0)
				if _, ok := w.policy.For(h); !ok {
					t.Fatalf("the home's own catch dropped %s", h)
				}
			}

			putDisabledLimits(t, ps, "abc") // the record lifts: no throttle, nothing turned off
			plansPass(ctx, ps, w.reg, plansNoEnv)
			hosts = w.hosts()
			for _, h := range all {
				wantAssets(t, hosts, h, []string{"/assets/"}, assetGen1, assetT0)
			}
		})
	}
}

// TestPlanDisabledAccountWildcard: a suspended account's wildcard turns off
// an app created after it, for requests and for wakes, and no other
// account's.
func TestPlanDisabledAccountWildcard(t *testing.T) {
	t.Cleanup(func() { planLimits.Store(nil) })
	planLimits.Store(&planLimitsSnapshot{
		byAccount: map[string]plans.Limits{"bah": {}, "bdk": {}},
		throttle:  map[string]plans.Throttle{},
		disabled:  map[string]map[string]bool{"bah": {"*.bah.apps.example.test": true}},
	})
	late := registry.Route{Host: "late.bah.apps.example.test", Kind: "instance", Account: "bah", App: "late"}
	static := registry.Route{Host: "site.bah.apps.example.test", Kind: "static", Account: "bah", App: "site"}
	fwd := registry.Route{Host: "far.bah.apps.example.test", Kind: registry.KindForward, Account: "bah", App: "far"}
	for _, rt := range []registry.Route{late, static, fwd} {
		if !planDisabledFor(rt, rt.Host) || !planDisabledRoute(rt) {
			t.Errorf("%s (%s) is still on", rt.Host, rt.Kind)
		}
	}
	other := registry.Route{Host: "shop.bdk.apps.example.test", Kind: "instance", Account: "bdk", App: "shop"}
	if planDisabledFor(other, other.Host) || planDisabledRoute(other) {
		t.Error("another account's app is off")
	}
}
