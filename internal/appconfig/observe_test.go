package appconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestVersionAbsentIsNone(t *testing.T) {
	if got := Version(nil, false); got != "none" {
		t.Fatalf("Version(nil, false) = %q, want none", got)
	}
}

func TestVersionIsHashOfBytes(t *testing.T) {
	want := "cv1:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got := Version([]byte("abc"), true); got != want {
		t.Fatalf("Version(abc) = %q, want %q", got, want)
	}
}

func TestVersionEmptyObjectIsNotNone(t *testing.T) {
	got := Version([]byte{}, true)
	if got == VersionNone || !strings.HasPrefix(got, "cv1:") {
		t.Fatalf("Version(empty, true) = %q, want a cv1: version", got)
	}
}

func TestDigestPinned(t *testing.T) {
	sum := sha256.Sum256([]byte("carlos.config.var.v1\x00env\x00info\x00\x00"))
	want := "vd1:" + hex.EncodeToString(sum[:])
	if got := Digest(Var{Kind: "env", Value: "info"}); got != want {
		t.Fatalf("Digest = %q, want %q", got, want)
	}
}

func TestDigestSecretUsesEnvelope(t *testing.T) {
	_, pubB64, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pub, err := ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatalf("ParsePublicKey: %v", err)
	}
	b := Binding{Account: "acct", App: "shop"}
	e1, err := Seal(pub, b, []byte("hunter2"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	e2, err := Seal(pub, b, []byte("hunter2"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	d1 := Digest(Var{Kind: "secret", Envelope: e1})
	d2 := Digest(Var{Kind: "secret", Envelope: e2})
	if d1 == d2 {
		t.Fatalf("two seals of one plaintext share a digest %q", d1)
	}
	if plain := Digest(Var{Kind: "secret", Value: "hunter2"}); d1 == plain || d2 == plain {
		t.Fatalf("secret digest equals a digest built from the plaintext")
	}
}

func TestDigestKindMatters(t *testing.T) {
	if a, b := Digest(Var{Kind: "env", Value: "x"}), Digest(Var{Kind: "secret", Envelope: "x"}); a == b {
		t.Fatalf("env value and secret envelope with the same string share digest %q", a)
	}
}

func TestDigestsNilSafe(t *testing.T) {
	got := Digests(nil)
	if got == nil || len(got) != 0 {
		t.Fatalf("Digests(nil) = %#v, want empty non-nil map", got)
	}
	m := &Manifest{Vars: map[string]Var{"A": {Kind: "env", Value: "1"}}}
	if got := Digests(m); len(got) != 1 || got["A"] != Digest(m.Vars["A"]) {
		t.Fatalf("Digests = %#v", got)
	}
}

func TestBundleKey(t *testing.T) {
	if got := BundleKey("acct", "shop", ""); got != Key("acct", "shop") {
		t.Fatalf("default bundle key = %q", got)
	}
	if got := BundleKey("acct", "shop", "staging"); got != EnvironmentKey("acct", "shop", "staging") {
		t.Fatalf("named bundle key = %q", got)
	}
}

func TestLoadLayerStableAcrossReads(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := Apply(ctx, s, "acct", "shop", map[string]Var{"A": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	key := Key("acct", "shop")
	l1, err := LoadLayer(ctx, s, key, "shop")
	if err != nil {
		t.Fatalf("LoadLayer: %v", err)
	}
	l2, err := LoadLayer(ctx, s, key, "shop")
	if err != nil {
		t.Fatalf("LoadLayer: %v", err)
	}
	if !l1.Found || l1.Version == VersionNone || l1.Version != l2.Version {
		t.Fatalf("versions not stable: %+v vs %+v", l1, l2)
	}
	if l1.Manifest.Vars["A"].Value != "1" {
		t.Fatalf("manifest not loaded: %+v", l1.Manifest)
	}
	if _, err := Apply(ctx, s, "acct", "shop", map[string]Var{"B": {Kind: "env", Value: "2"}}, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	l3, err := LoadLayer(ctx, s, key, "shop")
	if err != nil {
		t.Fatalf("LoadLayer: %v", err)
	}
	if l3.Version == l1.Version {
		t.Fatalf("version did not move after a write: %q", l3.Version)
	}
}

func TestLoadLayerAbsent(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	l, err := LoadLayer(context.Background(), s, Key("acct", "shop"), "shop")
	if err != nil {
		t.Fatalf("LoadLayer: %v", err)
	}
	if l.Version != "none" || l.Found {
		t.Fatalf("absent layer = %+v", l)
	}
	if l.Manifest == nil || len(l.Manifest.Vars) != 0 {
		t.Fatalf("absent layer manifest = %+v, want empty non-nil", l.Manifest)
	}
}

func TestLoadLayerRefusesNewerSchema(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := Key("acct", "shop")
	if _, err := s.Put(ctx, key, []byte(`{"schema":99,"app":"shop","vars":{}}`), ""); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if _, err := LoadLayer(ctx, s, key, "shop"); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("LoadLayer on schema 99: err = %v, want newer-schema refusal", err)
	}
}

// hostLayersWorld is the three-layer fixture of the effective view's tests:
// the default bundle sets A and B, the environment prod sets B and C, and
// the overlay of hostLayersHost sets C.
const hostLayersHost = "shop.example.com"

func hostLayersWorld(t *testing.T) (context.Context, release.Store) {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := SetEnv(ctx, s, "acct", "shop", map[string]string{"A": "def-a", "B": "def-b"}); err != nil {
		t.Fatal(err)
	}
	if err := SaveEnvironment(ctx, s, "acct", "shop", "prod",
		map[string]Var{"B": {Kind: "env", Value: "env-b"}, "C": {Kind: "env", Value: "env-c"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ApplyInstance(ctx, s, "acct", "shop", hostLayersHost,
		map[string]Var{"C": {Kind: "env", Value: "inst-c"}}, nil); err != nil {
		t.Fatal(err)
	}
	return ctx, s
}

func effectiveByKey(hl *HostLayers) map[string]EffectiveVar {
	out := map[string]EffectiveVar{}
	for _, v := range hl.Vars {
		out[v.Key] = v
	}
	return out
}

func TestLoadHostLayersFromAndShadows(t *testing.T) {
	ctx, s := hostLayersWorld(t)
	hl, err := LoadHostLayers(ctx, s, "acct", "shop", "prod", hostLayersHost)
	if err != nil {
		t.Fatalf("LoadHostLayers: %v", err)
	}
	if hl.EnvName != "prod" || hl.Owned {
		t.Fatalf("EnvName/Owned = %q/%v, want prod/false", hl.EnvName, hl.Owned)
	}
	for _, c := range []struct {
		name  string
		key   string
		layer Layer
	}{
		{"default", Key("acct", "shop"), hl.Default},
		{"environment", EnvironmentKey("acct", "shop", "prod"), hl.Environment},
		{"overlay", InstanceConfigKey("acct", "shop", hostLayersHost), hl.Overlay},
	} {
		want, err := LoadLayer(ctx, s, c.key, "shop")
		if err != nil {
			t.Fatal(err)
		}
		if c.layer.Version != want.Version || !c.layer.Found || c.layer.Version == VersionNone {
			t.Errorf("%s version = %q (found %v), want %q", c.name, c.layer.Version, c.layer.Found, want.Version)
		}
	}
	by := effectiveByKey(hl)
	if len(by) != 3 {
		t.Fatalf("vars = %+v, want A, B, C", hl.Vars)
	}
	want := map[string]struct {
		from, value string
		shadows     []string
	}{
		"A": {"default", "def-a", []string{}},
		"B": {"environment", "env-b", []string{"default"}},
		"C": {"overlay", "", []string{"environment"}},
	}
	for k, w := range want {
		v := by[k]
		if v.From != w.from || v.Value != w.value || strings.Join(v.Shadows, ",") != strings.Join(w.shadows, ",") || v.Shadows == nil {
			t.Errorf("%s = %+v, want from %s value %q shadows %v", k, v, w.from, w.value, w.shadows)
		}
		if v.Kind != "env" {
			t.Errorf("%s kind = %q, want env", k, v.Kind)
		}
	}
	if by["C"].Digest != Digest(Var{Kind: "env", Value: "inst-c"}) {
		t.Errorf("C digest = %q, want the overlay var's digest", by["C"].Digest)
	}
	if hl.Vars[0].Key != "A" || hl.Vars[1].Key != "B" || hl.Vars[2].Key != "C" {
		t.Errorf("vars not sorted by key: %+v", hl.Vars)
	}
}

// An overlay shadowing both lower layers lists them nearest first, and a
// route with no overlay object reads the overlay as absent.
func TestLoadHostLayersShadowOrderAndAbsentOverlay(t *testing.T) {
	ctx, s := hostLayersWorld(t)
	if _, _, err := ApplyInstance(ctx, s, "acct", "shop", hostLayersHost,
		map[string]Var{"B": {Kind: "env", Value: "inst-b"}}, nil); err != nil {
		t.Fatal(err)
	}
	hl, err := LoadHostLayers(ctx, s, "acct", "shop", "prod", hostLayersHost)
	if err != nil {
		t.Fatal(err)
	}
	if b := effectiveByKey(hl)["B"]; b.From != "overlay" || strings.Join(b.Shadows, ",") != "environment,default" {
		t.Errorf("B = %+v, want from overlay shadowing environment then default", b)
	}
	hl, err = LoadHostLayers(ctx, s, "acct", "shop", "prod", "other.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if hl.Overlay.Version != VersionNone || hl.Overlay.Found {
		t.Errorf("absent overlay = %+v, want none", hl.Overlay)
	}
	if c := effectiveByKey(hl)["C"]; c.From != "environment" || c.Value != "env-c" {
		t.Errorf("C without an overlay = %+v, want the environment's", c)
	}
}

func TestLoadHostLayersOwned(t *testing.T) {
	ctx, s, _ := ownedWorld(t)
	// The default bundle sets SHARED; the owned environment sets it too, so
	// a standalone merge must not report the default as shadowed either.
	if _, err := ApplyEnvironmentOwned(ctx, s, "bab", "docs", "team", "alta",
		map[string]Var{"SHARED": {Kind: "env", Value: "team"}}, nil); err != nil {
		t.Fatal(err)
	}
	hl, err := LoadHostLayers(ctx, s, "bab", "docs", "team", "one.docs.example")
	if err != nil {
		t.Fatal(err)
	}
	if !hl.Owned {
		t.Fatal("Owned = false for an owned environment")
	}
	if hl.Default.Version != "" || hl.Default.Found || hl.Default.Manifest != nil {
		t.Errorf("Default = %+v, want the zero Layer", hl.Default)
	}
	for _, v := range hl.Vars {
		if v.From == "default" {
			t.Errorf("%s from default in an owned environment", v.Key)
		}
		for _, sh := range v.Shadows {
			if sh == "default" {
				t.Errorf("%s shadows default in an owned environment", v.Key)
			}
		}
	}
	by := effectiveByKey(hl)
	if _, ok := by["OWNER_CANARY"]; ok {
		t.Errorf("owned view carries the default's OWNER_CANARY: %+v", hl.Vars)
	}
	if by["SHARED"].Value != "team" || by["TEAM_ONLY"].From != "environment" {
		t.Errorf("owned vars = %+v", hl.Vars)
	}
}

// The effective view is the box's merge: for the same layers, the merged
// key, kind and value set equals LoadMergedHost's, for a bound route, an
// unbound one and an owned one. Drift between the two is what this guards.
func TestLoadHostLayersMatchesBoxMerge(t *testing.T) {
	ctx, s := hostLayersWorld(t)
	if _, err := ApplyEnvironmentOwned(ctx, s, "acct", "shop", "team", "alta",
		map[string]Var{"B": {Kind: "env", Value: "team-b"}}, nil); err != nil {
		t.Fatal(err)
	}
	for _, envName := range []string{"prod", "", "team"} {
		box, _, err := LoadMergedHost(ctx, s, "acct", "shop", envName, hostLayersHost)
		if err != nil {
			t.Fatal(err)
		}
		hl, err := LoadHostLayers(ctx, s, "acct", "shop", envName, hostLayersHost)
		if err != nil {
			t.Fatal(err)
		}
		if len(hl.Vars) != len(box.Vars) {
			t.Fatalf("env %q: %d vars, box merge has %d", envName, len(hl.Vars), len(box.Vars))
		}
		for _, v := range hl.Vars {
			bv, ok := box.Vars[v.Key]
			if !ok || bv.Kind != v.Kind || Digest(bv) != v.Digest {
				t.Errorf("env %q: %s = %+v, box merge has %+v", envName, v.Key, v, bv)
			}
			if v.From != "overlay" && v.Value != bv.Value {
				t.Errorf("env %q: %s value %q, box merge %q", envName, v.Key, v.Value, bv.Value)
			}
		}
	}
	// A bound environment that was never created is the box merge's error.
	if _, _, err := LoadMergedHost(ctx, s, "acct", "shop", "gone", hostLayersHost); err == nil {
		t.Fatal("box merge accepted a missing environment")
	}
	if _, err := LoadHostLayers(ctx, s, "acct", "shop", "gone", hostLayersHost); err == nil {
		t.Fatal("LoadHostLayers accepted a missing environment the box refuses")
	}
}

// A layer stored without a "vars" key parses with a nil map; the view
// ranges it as empty rather than failing.
func TestLoadHostLayersNilVars(t *testing.T) {
	ctx, s := hostLayersWorld(t)
	if _, err := s.Put(ctx, InstanceConfigKey("acct", "shop", "bare.example.com"), []byte(`{"schema":1,"app":"shop"}`), ""); err != nil {
		t.Fatal(err)
	}
	hl, err := LoadHostLayers(ctx, s, "acct", "shop", "prod", "bare.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !hl.Overlay.Found || len(hl.Vars) != 3 {
		t.Fatalf("bare overlay view = %+v", hl)
	}
}
