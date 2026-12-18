package appconfig

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The config store keeps a v1 (unbound) envelope only where it already sits
// (checkUnboundSets, hunt H3-M3). Each case writes through the real store
// doors over a bundle that already holds a legacy v1 under STRIPE_KEY.
func TestStoreAcceptsV1OnlyWhereItAlreadySits(t *testing.T) {
	ctx := context.Background()
	_, pub := bindKeys(t)
	legacy, err := SealUnbound(pub, []byte("old"))
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := SealUnbound(pub, []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	bound, err := Seal(pub, Binding{Account: "aaa", App: "shop"}, []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	world := func(t *testing.T) release.Store {
		t.Helper()
		s := release.NewDirStore(t.TempDir())
		m := &Manifest{Vars: map[string]Var{"STRIPE_KEY": {Kind: "secret", Envelope: legacy}}}
		if _, _, err := putManifestAt(ctx, s, Key("aaa", "shop"), "shop", m, ""); err != nil {
			t.Fatal(err)
		}
		if _, _, err := putManifestAt(ctx, s, EnvironmentKey("aaa", "shop", "staging"), "shop", m, ""); err != nil {
			t.Fatal(err)
		}
		return s
	}
	secret := func(env string) map[string]Var { return map[string]Var{"STRIPE_KEY": {Envelope: env}} }

	for _, c := range []struct {
		name    string
		write   func(release.Store) error
		refused string // the var named in the refusal, "" for accepted
	}{
		{"unchanged in its own slot", func(s release.Store) error { return SetSecret(ctx, s, "aaa", "shop", secret(legacy)) }, ""},
		{"unchanged in its own environment slot", func(s release.Store) error {
			_, err := ApplyEnvironment(ctx, s, "aaa", "shop", "staging", map[string]Var{"STRIPE_KEY": {Kind: "secret", Envelope: legacy}}, nil)
			return err
		}, ""},
		{"replaced by v2", func(s release.Store) error { return SetSecret(ctx, s, "aaa", "shop", secret(bound)) }, ""},
		{"replaced by a fresh v1", func(s release.Store) error { return SetSecret(ctx, s, "aaa", "shop", secret(fresh)) }, "STRIPE_KEY"},
		{"moved to another name", func(s release.Store) error {
			return SetSecret(ctx, s, "aaa", "shop", map[string]Var{"OTHER": {Envelope: legacy}})
		}, "OTHER"},
		{"copied to a bundle it is not in", func(s release.Store) error {
			_, err := ApplyEnvironment(ctx, s, "aaa", "shop", "prod", map[string]Var{"STRIPE_KEY": {Kind: "secret", Envelope: legacy}}, nil)
			return err
		}, "STRIPE_KEY"},
		{"as an instance layer", func(s release.Store) error {
			_, _, err := ApplyInstance(ctx, s, "aaa", "shop", "shop-1.example.com", map[string]Var{"STRIPE_KEY": {Kind: "secret", Envelope: legacy}}, nil)
			return err
		}, "STRIPE_KEY"},
		{"at a version", func(s release.Store) error {
			m, etag, found, err := getIfExistsAtETag(ctx, s, Key("aaa", "shop"))
			if err != nil || !found || m == nil {
				t.Fatalf("read: %v %v", found, err)
			}
			_, err = ApplyAtVersion(ctx, s, "aaa", "shop", "", BundleVersion{Found: true, ETag: etag}, map[string]Var{"NEW": {Kind: "secret", Envelope: fresh}}, nil)
			return err
		}, "NEW"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := world(t)
			before, _ := Get(ctx, s, "aaa", "shop")
			err := c.write(s)
			if c.refused == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			var unbound *UnboundEnvelopeError
			if !errors.As(err, &unbound) || unbound.Var != c.refused {
				t.Fatalf("err = %v, want UnboundEnvelopeError for %s", err, c.refused)
			}
			after, _ := Get(ctx, s, "aaa", "shop")
			if len(after.Vars) != len(before.Vars) || !after.Vars["STRIPE_KEY"].Equal(before.Vars["STRIPE_KEY"]) {
				t.Fatalf("a refused write changed the default bundle: %+v", after.Vars)
			}
		})
	}
}
