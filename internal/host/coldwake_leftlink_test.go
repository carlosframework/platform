package host

import (
	"context"
	"runtime"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// DR-1 (2026-11-07 dev rehearsal), through the install the edge runs before
// it plans a wake (coldWakeInstall, materializeHook's closure, with its real
// options). An HA host left this box, which removed its row and kept its
// live link, and came back: the row was minted again with no Version and
// every later wake was refused as "no build is installed for this instance
// yet". The install must stamp the returning row from the link it left.
func TestColdWakeInstallStampsAReturningHostFromItsLeftLink(t *testing.T) {
	env := newFastFixture(t)
	ctx := context.Background()
	plat := runtime.GOOS + "-" + runtime.GOARCH
	host := "hapair.test"
	m := release.Manifest{App: "hapair", Version: "hc1", Kind: "binary", Artifacts: map[string]release.Artifact{plat: {}}}
	if err := release.Ship(ctx, env.store, "bab", m, map[string][]byte{plat: []byte("build hc1")}); err != nil {
		t.Fatalf("Ship: %v", err)
	}
	if err := release.Promote(ctx, env.store, env.priv, "bab", "hapair", "edge", "hc1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	row := registry.Route{Host: host, Kind: "instance", App: "hapair", Account: "bab", Channel: "edge",
		Status: "ready", Hibernate: true, Pool: "hapair"}
	if err := env.reg.Upsert(row); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	install := coldWakeInstall(env.reg, env.store, env.pub, env.optDir, env.dataDir)
	if err := install(ctx, host); err != nil {
		t.Fatalf("first install: %v", err)
	}
	if rt, _ := env.reg.Get(host); rt == nil || rt.Version != "hc1" {
		t.Fatalf("first install: row = %+v; want Version hc1", rt)
	}

	if err := env.reg.Delete(host); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// minted again, its link left in place
	if err := env.reg.Upsert(row); err != nil {
		t.Fatalf("Upsert again: %v", err)
	}
	if err := install(ctx, host); err != nil {
		t.Fatalf("install on return: %v", err)
	}
	rt, err := env.reg.Get(host)
	if err != nil || rt == nil || rt.Version != "hc1" {
		t.Fatalf("on return: row = %+v, %v; want Version hc1, the build its left link names", rt, err)
	}
}
