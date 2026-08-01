package console

import (
	"context"
	"crypto/ed25519"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// buildFixtures makes a little platform: a registry with routes for apps
// kass (ready instance on stable) and otherapp, and a deployment bucket with
// kass v1 promoted to stable and v2 to canary/x. Shared with server_test.go.
func buildFixtures(t *testing.T) (regPath string, store release.Store, pub ed25519.PublicKey) {
	t.Helper()
	dir := t.TempDir()
	regPath = filepath.Join(dir, "registry.db")
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range []registry.Route{
		{Host: "kass.carlosapp.dev", Kind: "instance", Status: "ready",
			Version: "v1", App: "kass", Channel: "stable", Addr: "127.0.0.1:9001"},
		{Host: "docs.kass.carlosapp.dev", Kind: "static", Status: "ready",
			Version: "v1", App: "kass", Hibernate: true},
		{Host: "otherapp.carlosapp.dev", Kind: "instance", Status: "ready",
			Version: "z9", App: "otherapp", Channel: "stable"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}

	store = release.NewDirStore(filepath.Join(dir, "bucket"))
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "test")
	if err != nil {
		t.Fatal(err)
	}
	pub, err = release.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, v := range []string{"v1", "v2"} {
		m := release.Manifest{
			Schema: 1, App: "kass", Version: v, Kind: "binary",
			Artifacts: map[string]release.Artifact{"linux-amd64": {File: "kass"}},
		}
		if err := release.Ship(ctx, store, m, map[string][]byte{"linux-amd64": []byte("binary " + v)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := release.Promote(ctx, store, priv, "kass", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, store, priv, "kass", "canary/x", "v2"); err != nil {
		t.Fatal(err)
	}
	return regPath, store, pub
}

func findChannel(t *testing.T, chans []ChannelView, name string) ChannelView {
	t.Helper()
	for _, c := range chans {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("channel %s not in %+v", name, chans)
	return ChannelView{}
}

func TestAssemble(t *testing.T) {
	regPath, store, pub := buildFixtures(t)
	views, err := Assemble(regPath, store, pub, []string{"kass"})
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].App != "kass" {
		t.Fatalf("views = %+v, want exactly kass", views)
	}
	v := views[0]
	if len(v.Routes) != 2 {
		t.Fatalf("kass routes = %+v, want 2", v.Routes)
	}
	// List orders by host: docs.kass... before kass...
	inst := v.Routes[1]
	if inst.Host != "kass.carlosapp.dev" || inst.Kind != "instance" || inst.Status != "ready" ||
		inst.Version != "v1" || inst.Channel != "stable" || inst.Hibernate {
		t.Fatalf("instance route = %+v", inst)
	}
	if st := v.Routes[0]; !st.Hibernate || st.Channel != "stable" {
		t.Fatalf("static route = %+v (empty registry channel must display as stable)", st)
	}

	stable := findChannel(t, v.Channels, "stable")
	if stable.Version != "v1" || stable.Err != "" {
		t.Fatalf("stable = %+v", stable)
	}
	// Promoted moments ago with a 72h default hold: still baking, and the
	// approximation is PromotedAt + hold.
	if stable.BakedUntil.IsZero() {
		t.Fatal("freshly promoted stable should be baking")
	}
	if want := stable.PromotedAt.Add(release.DefaultHolds["stable"]); !stable.BakedUntil.Equal(want) {
		t.Fatalf("BakedUntil = %v, want %v", stable.BakedUntil, want)
	}
	canary := findChannel(t, v.Channels, "canary/x")
	if canary.Version != "v2" || canary.Err != "" {
		t.Fatalf("canary/x = %+v", canary)
	}
	if !canary.BakedUntil.IsZero() {
		t.Fatalf("canary hold is 0 — BakedUntil should be zero (live), got %v", canary.BakedUntil)
	}
	if canary.PromotedAt.IsZero() || time.Since(canary.PromotedAt) > time.Hour {
		t.Fatalf("PromotedAt = %v", canary.PromotedAt)
	}
}

func TestAssembleFiltersToGivenApps(t *testing.T) {
	regPath, store, pub := buildFixtures(t)
	views, err := Assemble(regPath, store, pub, []string{"kass"})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range views {
		if v.App == "otherapp" {
			t.Fatal("otherapp leaked into a kass-only view")
		}
		for _, rt := range v.Routes {
			if rt.Host == "otherapp.carlosapp.dev" {
				t.Fatal("otherapp route leaked")
			}
		}
	}
}

func TestAssembleEmptyAppStillListed(t *testing.T) {
	regPath, store, pub := buildFixtures(t)
	views, err := Assemble(regPath, store, pub, []string{"ghost", "kass"})
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 2 || views[0].App != "ghost" {
		t.Fatalf("views = %+v, want ghost then kass", views)
	}
	if len(views[0].Routes) != 0 || len(views[0].Channels) != 0 {
		t.Fatalf("ghost should be empty: %+v", views[0])
	}
}

func TestAssembleDegradesBadChannel(t *testing.T) {
	regPath, store, pub := buildFixtures(t)
	// A garbage pointer must become one row's error, never a failed page.
	if _, err := store.Put(context.Background(), "apps/kass/channels/beta.json", []byte("not a signed pointer"), ""); err != nil {
		t.Fatal(err)
	}
	views, err := Assemble(regPath, store, pub, []string{"kass"})
	if err != nil {
		t.Fatalf("Assemble must not fail on a bad channel: %v", err)
	}
	beta := findChannel(t, views[0].Channels, "beta")
	if beta.Err == "" {
		t.Fatalf("beta = %+v, want an Err", beta)
	}
	if stable := findChannel(t, views[0].Channels, "stable"); stable.Err != "" {
		t.Fatalf("healthy channel degraded too: %+v", stable)
	}
}
