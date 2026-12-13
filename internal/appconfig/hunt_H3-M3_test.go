package appconfig

import (
	"context"
	"crypto/ecdh"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// hunt H3-M3 (Opus verifier). Tenant aaa's secret is sealed the way the
// console and the CLI seal it. Someone who can READ the bucket copies that
// envelope into an app they control (bbb/blog), either straight into the
// bucket or through the config door, which can only run the keyless
// CheckEnvelope (console/apiconfig.go). The box's real Sync renders bbb's
// config under bbb's binding (sync.go). SECURE: aaa's plaintext never
// reaches bbb's env file.
//
// When the hunt ran, Seal wrote v1 unless a deployment switch said
// otherwise, and this test failed at its last line. Seal writes v2 now, so
// the copy is stored and does not open under bbb's binding.
func TestHunt_H3_M3_V1EnvelopeOpensInAnotherTenantsRender(t *testing.T) {
	ctx := context.Background()
	priv, pub := bindKeys(t)

	s := release.NewDirStore(t.TempDir())
	victim, err := Seal(pub, Binding{Account: "aaa", App: "shop"}, []byte("aaa-stripe-live-key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := SetSecret(ctx, s, "aaa", "shop", map[string]Var{"STRIPE_KEY": {Envelope: victim}}); err != nil {
		t.Fatal(err)
	}
	// The read: the envelope as it sits in aaa's config.
	m, err := Get(ctx, s, "aaa", "shop")
	if err != nil {
		t.Fatal(err)
	}
	stolen := m.Vars["STRIPE_KEY"].Envelope
	if err := CheckEnvelope(stolen); err != nil {
		t.Fatalf("the config door would refuse it: %v", err)
	}
	// The write, into the attacker's own app.
	if err := SetSecret(ctx, s, "bbb", "blog", map[string]Var{"LOOT": {Envelope: stolen}}); err != nil {
		t.Fatal(err)
	}
	got := huntH3M3RenderBlog(t, s, priv)
	if strings.Contains(got, "aaa-stripe-live-key") {
		t.Fatalf("H3-M3: aaa/shop's secret rendered into bbb/blog's env file:\n%s", got)
	}
}

// The same theft with an envelope written before every seal was v2: a v1
// envelope already stored in aaa's config, which opens under any binding.
// The config store accepts a v1 envelope only as the value already stored
// in that slot, so the copy into bbb/blog is refused at the write, by name,
// and nothing of it reaches bbb's env file. aaa's own render still opens
// it: no stored secret is lost.
//
// Mutation-mindedness: drop checkUnboundSets from applyAtExpecting and the
// copy is stored and rendered into bbb's env file.
func TestHunt_H3_M3_LegacyV1EnvelopeCopyIsRefused(t *testing.T) {
	ctx := context.Background()
	priv, pub := bindKeys(t)
	s := release.NewDirStore(t.TempDir())

	legacy, err := SealUnbound(pub, []byte("aaa-stripe-live-key"))
	if err != nil {
		t.Fatal(err)
	}
	// As the bucket holds it today: written before the store refused v1.
	if _, _, err := putManifestAt(ctx, s, Key("aaa", "shop"), "shop",
		&Manifest{Vars: map[string]Var{"STRIPE_KEY": {Kind: "secret", Envelope: legacy}}}, ""); err != nil {
		t.Fatal(err)
	}
	m, err := Get(ctx, s, "aaa", "shop")
	if err != nil {
		t.Fatal(err)
	}
	stolen := m.Vars["STRIPE_KEY"].Envelope
	if err := CheckEnvelope(stolen); err != nil {
		t.Fatalf("the config door would refuse it: %v", err)
	}

	err = SetSecret(ctx, s, "bbb", "blog", map[string]Var{"LOOT": {Envelope: stolen}})
	var unbound *UnboundEnvelopeError
	if !errors.As(err, &unbound) || unbound.Var != "LOOT" {
		t.Fatalf("copying aaa's v1 envelope into bbb/blog: err = %v, want UnboundEnvelopeError for LOOT", err)
	}
	if strings.Contains(err.Error(), stolen) {
		t.Fatal("the refusal echoes the envelope")
	}
	// Every other bundle of bbb's refuses it too: a named environment and
	// one an owner scope holds.
	if _, err := ApplyEnvironment(ctx, s, "bbb", "blog", "staging", map[string]Var{"LOOT": {Kind: "secret", Envelope: stolen}}, nil); !errors.As(err, &unbound) {
		t.Fatalf("copy into bbb/blog staging: err = %v, want UnboundEnvelopeError", err)
	}
	if _, err := ApplyEnvironmentOwned(ctx, s, "bbb", "blog", "preview", "team-1", map[string]Var{"LOOT": {Kind: "secret", Envelope: stolen}}, nil); !errors.As(err, &unbound) {
		t.Fatalf("copy into bbb/blog's owned preview: err = %v, want UnboundEnvelopeError", err)
	}
	if got := huntH3M3RenderBlog(t, s, priv); strings.Contains(got, "aaa-stripe-live-key") {
		t.Fatalf("H3-M3: aaa/shop's v1 secret rendered into bbb/blog's env file:\n%s", got)
	}

	// aaa's own route still renders its legacy secret.
	reg := testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "shop.example.com", Kind: "instance", App: "shop", Account: "aaa",
		Status: "ready", Backing: registry.BackingUnit}); err != nil {
		t.Fatal(err)
	}
	envDir := t.TempDir()
	if err := Sync(ctx, reg, s, testKeys(t, priv, nil), envDir, func(string) error { return nil }, nil); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	own, _ := os.ReadFile(filepath.Join(envDir, "shop.example.com.env"))
	if !strings.Contains(string(own), "STRIPE_KEY=aaa-stripe-live-key") {
		t.Fatalf("aaa/shop lost its own legacy secret:\n%s", own)
	}
}

// huntH3M3RenderBlog runs the box's real Sync for bbb/blog's route and
// returns the env file it wrote ("" when it wrote none).
func huntH3M3RenderBlog(t *testing.T, s release.Store, priv *ecdh.PrivateKey) string {
	t.Helper()
	reg := testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "blog.example.com", Kind: "instance", App: "blog", Account: "bbb",
		Status: "ready", Backing: registry.BackingUnit}); err != nil {
		t.Fatal(err)
	}
	envDir := t.TempDir()
	if err := Sync(context.Background(), reg, s, testKeys(t, priv, nil), envDir, func(string) error { return nil }, nil); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(envDir, "blog.example.com.env"))
	return string(got)
}
