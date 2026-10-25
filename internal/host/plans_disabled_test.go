package host

// Serial: these write the package-level plans cache.

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registry"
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
	plansPass(context.Background(), s, reg, func(k string) string {
		if k == "CARLOS_PLAN_LIMITS" {
			return "off"
		}
		return ""
	})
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
