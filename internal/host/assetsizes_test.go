package host

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The box's own image sizes and key opener (edge image resize plan 1, Task
// 7). Not acceptance: the clocks are fed reports directly; the writer and
// the store are the production ones.

// shipSizes ships abc/shop version, declaring /media/ and sizes.
func (w *assetWorld) shipSizes(version string, sizes ...int) {
	w.t.Helper()
	m := release.Manifest{App: "shop", Version: version, Kind: "binary",
		Artifacts: map[string]release.Artifact{"linux-arm64": {}},
		Assets:    &release.Assets{Paths: []string{"/media/"}, Sizes: sizes}}
	if err := release.Ship(context.Background(), w.store.Store, "abc", m, map[string][]byte{"linux-arm64": []byte("build " + version)}); err != nil {
		w.t.Fatalf("ship %s: %v", version, err)
	}
}

func wantSizes(t *testing.T, w *assetWorld, host string, want ...int) {
	t.Helper()
	got, ok := w.policy.For(host)
	if !ok || !slices.Equal(got.Sizes, want) {
		t.Fatalf("For(%s).Sizes = %v %v, want %v", host, got.Sizes, ok, want)
	}
}

func TestPolicySizesAreTheUnionOfInstalledAndServing(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.shipSizes("v1", 112, 48)
	w.shipSizes("v2", 80, 48, 64)
	w.shipSizes("v3")
	w.instance("shop.example.com", assetGen1, "v2")
	w.setServing("shop.example.com", "v1")
	w.confirm()
	w.pass()
	wantSizes(t, w, "shop.example.com", 48, 64, 80, 112)
	// The answer is the caller's own: changing it changes no later one.
	a, _ := w.policy.For("shop.example.com")
	a.Sizes[0] = 4096
	wantSizes(t, w, "shop.example.com", 48, 64, 80, 112)
	// The old build gone, its sizes go with it.
	w.setServing("shop.example.com", "v2")
	w.pass()
	wantSizes(t, w, "shop.example.com", 48, 64, 80)
	// A build that declares none allows none.
	w.instance("shop.example.com", assetGen1, "v3")
	w.setServing("shop.example.com", "")
	w.pass()
	wantSizes(t, w, "shop.example.com")

	// A build that cannot be read adds nothing; the other's sizes stand.
	w2 := newAssetWorld(t)
	w2.shipSizes("v1", 112)
	w2.shipSizes("v2", 80)
	w2.instance("shop.example.com", assetGen1, "v2")
	w2.setServing("shop.example.com", "v1")
	w2.store.failGet(release.ManifestKey("abc", "shop", "v1"), true)
	w2.confirm()
	w2.pass()
	wantSizes(t, w2, "shop.example.com", 80)
}

func TestPolicySizesForAnAliasAreItsPrimarys(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.shipSizes("v1", 48, 80)
	w.instance("shop.example.com", assetGen1, "v1")
	if err := w.reg.UpsertAlias(registry.RouteAlias{Alias: "www.shop.example.com", Host: "shop.example.com", Account: "abc", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	w.confirm()
	w.pass()
	wantSizes(t, w, "www.shop.example.com", 48, 80)
}

var edgesGeneration = regexp.MustCompile(`"generation":"[^"]+"`)

// TestEdgesFileUnchangedBySizes (R3): nothing about image resizing is
// published. The whole edges file for a build that declares sizes, with a key
// on its row, is byte for byte the file for the same build without either.
func TestEdgesFileUnchangedBySizes(t *testing.T) {
	t.Parallel()
	file := func(keys string, sizes ...int) []byte {
		w := newAssetWorld(t)
		w.shipSizes("v1", sizes...)
		w.instance("shop.example.com", assetGen1, "v1")
		if keys != "" {
			if err := w.reg.SetImageKeys("shop.example.com", keys); err != nil {
				t.Fatal(err)
			}
		}
		w.confirm()
		w.pass()
		wantAssets(t, w.written(), "shop.example.com", []string{"/media/"}, assetGen1, assetT0)
		body, _, err := w.writes.Get(context.Background(), edgesFileKey("annie"))
		if err != nil {
			t.Fatal(err)
		}
		// The write's own wall-clock time is the one field that may differ.
		blanked := edgesGeneration.ReplaceAll(body, []byte(`"generation":""`))
		if bytes.Equal(blanked, body) {
			t.Fatalf("no generation in the edges file: %s", body)
		}
		return blanked
	}
	keys := provision.EncodeImageKeys([]provision.ImageKey{{Kid: "aaaaaaaa", Sealed: base64.StdEncoding.EncodeToString([]byte("CSB2 sealed"))}})
	plain, withBoth := file(""), file(keys, 48, 80)
	if !bytes.Equal(plain, withBoth) {
		t.Fatalf("edges file =\n%s\nwant it without sizes or keys:\n%s", withBoth, plain)
	}
}

// TestDeletedKeyStopsWithinTheFreshnessBound (spec §5, astra R3-2): the app's
// key is deleted while this box cannot read its records, so the row keeps
// the entry. The box goes on catching the host, and so verifying with the
// key, only until its authority time is an hour old; then the host is not
// caught at all. This pins the bound itself; that a request for an uncaught
// host is refused, with the key still on the row, is Task 10's test.
func TestDeletedKeyStopsWithinTheFreshnessBound(t *testing.T) {
	t.Parallel()
	w := newAssetWorld(t)
	w.shipSizes("v1", 48)
	w.instance("shop.example.com", assetGen1, "v1")
	keys := provision.EncodeImageKeys([]provision.ImageKey{{Kid: "aaaaaaaa", Sealed: base64.StdEncoding.EncodeToString([]byte("CSB2 sealed"))}})
	if err := w.reg.SetImageKeys("shop.example.com", keys); err != nil {
		t.Fatal(err)
	}
	w.confirm()
	w.pass()
	for minute := 1; minute <= 61; minute++ {
		w.clock.advance(time.Minute)
		// The records pass could not read the app; the alias pass is fine.
		w.auth.recordsPass(w.clock.now(), provision.ReconcileReport{Complete: map[string]bool{}})
		w.auth.aliasPass(w.clock.now(), domains.AliasReport{Complete: true})
		w.pass()
		if _, ok := w.policy.For("shop.example.com"); ok != (minute <= 60) {
			t.Fatalf("minute %d: For ok = %v", minute, ok)
		}
	}
	rt, err := w.reg.Get("shop.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if rt.ImageKeys != keys {
		t.Fatalf("the row's keys = %q; the test is about a row that keeps them", rt.ImageKeys)
	}
}

// TestImageKeyOpenerOpensOnlyTheOwnersEnvelope: the production opener over a
// real envelope.
func TestImageKeyOpenerOpensOnlyTheOwnersEnvelope(t *testing.T) {
	t.Parallel()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := imageurl.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := appconfig.SealBound(priv.PublicKey(), appconfig.Binding{Account: "abc", App: "shop"}, []byte(key.Value()))
	if err != nil {
		t.Fatal(err)
	}
	env := func(v string) func(string) string {
		return func(name string) string {
			if name == "CARLOS_SECRETS_KEY" {
				return v
			}
			return ""
		}
	}
	open, err := newImageKeyOpener(env(base64.StdEncoding.EncodeToString(priv.Bytes()) + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := open("abc", "shop", sealed); err != nil || string(got) != key.Value() {
		t.Fatalf("open = %v, want the key's value", err)
	}
	for _, o := range [][2]string{{"abc", "blog"}, {"xyz", "shop"}, {"", ""}} {
		if _, err := open(o[0], o[1], sealed); err == nil {
			t.Errorf("shop's envelope opened for %q", o)
		}
	}
	none, err := newImageKeyOpener(env(""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := none("abc", "shop", sealed); !errors.Is(err, appconfig.ErrNoSecretsKey) {
		t.Errorf("a box with no secrets key: %v, want ErrNoSecretsKey", err)
	}
	if _, err := newImageKeyOpener(env("not a key")); err == nil {
		t.Error("a secrets key that does not parse was accepted")
	}
}
