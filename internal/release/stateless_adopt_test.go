package release

import (
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

func TestStatelessStagingClearsBeforeFirstWake(t *testing.T) {
	store := NewDirStore(t.TempDir())
	priv, pub := testKeys(t)
	reg := testRegistry(t)
	defer reg.Close()
	opt := t.TempDir()
	rt := registry.Route{Host: "shop.example.com", Kind: "instance", Account: "bab", App: "shop", Channel: "canary/shop", Socket: "/run/shop.sock"}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		version   string
		stateless bool
	}{{"v1", true}, {"v2", false}, {"v3", true}} {
		m := Manifest{App: "shop", Version: step.version, Kind: "binary", Stateless: step.stateless, Artifacts: map[string]Artifact{adoptPlatform: {File: "shop"}}}
		if err := Ship(t.Context(), store, "bab", m, map[string][]byte{adoptPlatform: []byte(step.version)}); err != nil {
			t.Fatal(err)
		}
		if err := Promote(t.Context(), store, priv, "bab", "shop", rt.Channel, step.version); err != nil {
			t.Fatal(err)
		}
		if err := Pass(t.Context(), reg, store, pub, opt, nil); err != nil {
			t.Fatal(err)
		}
		got, err := reg.Get(rt.Host)
		if err != nil || got == nil {
			t.Fatalf("route: %v %v", got, err)
		}
		if got.Stateless != step.stateless || got.Version != step.version || got.ServingVersion != "" || got.Resident() != step.stateless {
			t.Fatalf("%s staged mode: %+v", step.version, got)
		}
		if live, err := LiveVersion(opt, rt.Host); err != nil || live != step.version {
			t.Fatalf("live = %q, %v", live, err)
		}
	}
}
