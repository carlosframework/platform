package console

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// deletableStore adds the retirement primitive the console needs (Delete) on
// top of a DirStore — the shape release.Store is expected to grow. Console
// tests exercise canary retirement through it today.
type deletableStore struct {
	release.Store
	root string
}

func (d *deletableStore) Delete(_ context.Context, key string) error {
	if key == "" || strings.HasPrefix(key, "/") {
		return fmt.Errorf("deletablestore: invalid key %q", key)
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("deletablestore: invalid key %q", key)
		}
	}
	// Idempotent, like every real Store's Delete (release.Store's contract,
	// store.go: "deleting a missing key is not an error"). A double that is
	// stricter than the interface it stands in for makes callers look
	// broken for relying on the contract — the instance delete verb, whose
	// whole promise is that a second delete still answers 200, found this
	// the hard way.
	if err := os.Remove(filepath.Join(d.root, filepath.FromSlash(key))); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// buildFixtures makes a little platform: a registry with routes for apps
// kass (ready instance on stable) and otherapp, and a deployment bucket with
// kass v1 promoted to stable and v2 to canary/x. Shared with server_test.go.
func buildFixtures(t *testing.T) (regPath string, store release.Store, priv ed25519.PrivateKey, pub ed25519.PublicKey) {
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

	bucketDir := filepath.Join(dir, "bucket")
	store = &deletableStore{Store: release.NewDirStore(bucketDir), root: bucketDir}
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err = release.ParseSigningKey(seed, "test")
	if err != nil {
		t.Fatal(err)
	}
	pub, err = release.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	builtAt := map[string]string{
		"v1": "2026-07-01T10:00:00Z",
		"v2": "2026-07-02T10:00:00Z",
	}
	for _, v := range []string{"v1", "v2"} {
		m := release.Manifest{
			Schema: 1, App: "kass", Version: v, Kind: "binary", BuiltAt: builtAt[v],
			Artifacts: map[string]release.Artifact{"linux-amd64": {File: "kass"}},
		}
		if err := release.Ship(ctx, store, release.OpsAccount, m, map[string][]byte{"linux-amd64": []byte("binary " + v)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "kass", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "kass", "canary/x", "v2"); err != nil {
		t.Fatal(err)
	}
	return regPath, store, priv, pub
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
	regPath, store, priv, pub := buildFixtures(t)
	// Bake estimates only render for an app the flag marks as production
	// (2026-08-04 console bake controls spec §7) — seed it so the
	// BakedUntil assertions below still exercise the "still baking" path
	// rather than the new "nothing bakes without the flag" zeroing.
	if err := release.SetProduction(context.Background(), store, priv, release.OpsAccount, "kass", true, "test"); err != nil {
		t.Fatal(err)
	}
	views, err := Assemble(regPath, store, pub, release.OpsAccount, []string{"kass"}, nil)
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

func TestAssembleCanaries(t *testing.T) {
	regPath, store, _, pub := buildFixtures(t)
	// Attach a route that follows the fixture's canary channel.
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "x.kass.carlosapp.dev", Kind: "instance",
		Status: "ready", App: "kass", Channel: "canary/x", Canary: true}); err != nil {
		t.Fatal(err)
	}
	views, err := Assemble(regPath, store, pub, release.OpsAccount, []string{"kass"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	canaries := views[0].Canaries
	if len(canaries) != 1 {
		t.Fatalf("canaries = %+v, want exactly canary/x", canaries)
	}
	c := canaries[0]
	if c.Name != "x" || c.Channel != "canary/x" || c.Version != "v2" || c.Err != "" {
		t.Fatalf("canary = %+v", c)
	}
	if len(c.Hosts) != 1 || c.Hosts[0] != "x.kass.carlosapp.dev" {
		t.Fatalf("canary hosts = %v, want the subscribed route", c.Hosts)
	}
	if c.PromotedAt.IsZero() {
		t.Fatal("canary has no PromotedAt")
	}
}

func TestAssembleFiltersToGivenApps(t *testing.T) {
	regPath, store, _, pub := buildFixtures(t)
	views, err := Assemble(regPath, store, pub, release.OpsAccount, []string{"kass"}, nil)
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
	regPath, store, _, pub := buildFixtures(t)
	views, err := Assemble(regPath, store, pub, release.OpsAccount, []string{"ghost", "kass"}, nil)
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
	regPath, store, _, pub := buildFixtures(t)
	// A garbage pointer must become one row's error, never a failed page.
	if _, err := store.Put(context.Background(), release.ChannelKey(release.OpsAccount, "kass", "beta"), []byte("not a signed pointer"), ""); err != nil {
		t.Fatal(err)
	}
	views, err := Assemble(regPath, store, pub, release.OpsAccount, []string{"kass"}, nil)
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

func TestVersionsNewestFirst(t *testing.T) {
	_, store, _, _ := buildFixtures(t)
	vs, err := Versions(store, release.OpsAccount, "kass")
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 2 {
		t.Fatalf("versions = %+v, want 2", vs)
	}
	if vs[0].Version != "v2" || vs[1].Version != "v1" {
		t.Fatalf("order = %s, %s — want v2 (newer built_at) first", vs[0].Version, vs[1].Version)
	}
	if vs[0].Kind != "binary" || vs[0].BuiltAt != "2026-07-02T10:00:00Z" || vs[0].Err != "" {
		t.Fatalf("v2 = %+v", vs[0])
	}
}

func TestVersionsDegradesBadManifest(t *testing.T) {
	_, store, _, _ := buildFixtures(t)
	if _, err := store.Put(context.Background(), release.ManifestKey(release.OpsAccount, "kass", "v3"), []byte("junk"), ""); err != nil {
		t.Fatal(err)
	}
	vs, err := Versions(store, release.OpsAccount, "kass")
	if err != nil {
		t.Fatalf("Versions must not fail on one bad manifest: %v", err)
	}
	var v3 *VersionView
	for i := range vs {
		if vs[i].Version == "v3" {
			v3 = &vs[i]
		}
	}
	if v3 == nil || v3.Err == "" {
		t.Fatalf("versions = %+v, want a degraded v3 row", vs)
	}
}

func TestVersionsEmptyApp(t *testing.T) {
	_, store, _, _ := buildFixtures(t)
	vs, err := Versions(store, release.OpsAccount, "ghost")
	if err != nil || len(vs) != 0 {
		t.Fatalf("Versions(ghost) = %+v %v, want empty nil", vs, err)
	}
}
