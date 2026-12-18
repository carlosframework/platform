package appconfig

import (
	"context"
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// Region secrets key spec §4: a secret sealed to the deployment key and,
// as further envelopes, to the key of each region the app names. These
// tests pin what each key holder can and cannot read.

// regionKeys is three fixed keypairs: the deployment's, and two regions'.
type regionKeys struct {
	dep, uk, de *ecdh.PrivateKey
}

func newRegionKeys(t *testing.T) regionKeys {
	t.Helper()
	mk := func(b byte) *ecdh.PrivateKey {
		k, err := ecdh.P256().NewPrivateKey(fixedScalar(b))
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	return regionKeys{dep: mk(0x11), uk: mk(0x22), de: mk(0x33)}
}

var regionBinding = Binding{Account: "bab", App: "shop"}

func TestSealerSealsACopyForEachFurtherKey(t *testing.T) {
	k := newRegionKeys(t)
	s := NewSealer(k.dep.PublicKey(), regionBinding, true, k.uk.PublicKey(), k.de.PublicKey())
	v, err := s.Seal(regionBinding, []byte("s3kr1t"))
	if err != nil {
		t.Fatal(err)
	}
	ukFP, deFP := KeyFingerprint(k.uk.PublicKey()), KeyFingerprint(k.de.PublicKey())
	if v.SealedTo != KeyFingerprint(k.dep.PublicKey()) || len(v.SealedAlso) != 2 || v.SealedAlso[ukFP] == "" || v.SealedAlso[deFP] == "" {
		t.Fatalf("var = %+v", v)
	}
	if got := s.Also(); len(got) != 2 || got[0] != ukFP || got[1] != deFP {
		t.Fatalf("Also = %v", got)
	}
	if v.Envelope == v.SealedAlso[ukFP] || v.SealedAlso[ukFP] == v.SealedAlso[deFP] {
		t.Fatal("two recipients share one envelope")
	}
	for _, env := range v.SealedAlso {
		if EnvelopeVersionOf(env) != EnvelopeCSB2 {
			t.Fatalf("a further envelope is %v, want CSB2", EnvelopeVersionOf(env))
		}
	}
	if err := CheckSealedAlso(v); err != nil {
		t.Fatalf("CheckSealedAlso on a sealer's own var: %v", err)
	}
	// Every holder opens it to the same value, each through its own envelope.
	for name, priv := range map[string]*ecdh.PrivateKey{"deployment": k.dep, "uk": k.uk, "de": k.de} {
		got, err := OpenVar(testKeys(t, priv, nil), regionBinding, v)
		if err != nil || string(got) != "s3kr1t" {
			t.Fatalf("%s: OpenVar = %q, %v", name, got, err)
		}
	}
}

// The requirement itself: region A's box cannot read what was sealed for
// region B, nor what was sealed for the deployment alone.
func TestRegionKeyOpensOnlyWhatWasSealedForIt(t *testing.T) {
	k := newRegionKeys(t)
	ukKeys, deKeys := testKeys(t, k.uk, nil), testKeys(t, k.de, nil)
	held := func(p *ecdh.PrivateKey) string { return KeyFingerprint(p.PublicKey()) }

	ukOnly, err := NewSealer(k.dep.PublicKey(), regionBinding, true, k.uk.PublicKey()).Seal(regionBinding, []byte("for-uk"))
	if err != nil {
		t.Fatal(err)
	}
	depOnly, err := NewSealer(k.dep.PublicKey(), regionBinding, true).Seal(regionBinding, []byte("deployment-wide"))
	if err != nil {
		t.Fatal(err)
	}

	if got, err := OpenVar(ukKeys, regionBinding, ukOnly); err != nil || string(got) != "for-uk" {
		t.Fatalf("uk box, uk secret: %q, %v", got, err)
	}
	for name, tc := range map[string]struct {
		keys Keys
		v    Var
		held string
	}{
		"de box, a secret sealed for uk":        {deKeys, ukOnly, held(k.de)},
		"uk box, a deployment-only secret":      {ukKeys, depOnly, held(k.uk)},
		"de box, a deployment-only secret":      {deKeys, depOnly, held(k.de)},
		"uk box, the uk copy filed under de's ": {ukKeys, Var{Kind: "secret", Envelope: depOnly.Envelope, SealedTo: depOnly.SealedTo, SealedAlso: map[string]string{held(k.de): ukOnly.SealedAlso[held(k.uk)]}}, held(k.uk)},
	} {
		got, err := OpenVar(tc.keys, regionBinding, tc.v)
		if err == nil {
			t.Fatalf("%s: opened to %q", name, got)
		}
		var mismatch *RecipientMismatchError
		if !errors.As(err, &mismatch) || mismatch.Held != tc.held || mismatch.Claimed != tc.v.SealedTo {
			t.Fatalf("%s: err = %v, want a recipient mismatch naming the held key %s", name, err, tc.held)
		}
		if strings.Contains(err.Error(), "for-uk") || strings.Contains(err.Error(), "deployment-wide") {
			t.Fatalf("%s: the error carries a plaintext: %v", name, err)
		}
	}
	// A copy filed under a box's own fingerprint but sealed to another key
	// (a lying writer) fails as the held key's own envelope: no fallback to
	// the primary, and no other key tried.
	lying := Var{Kind: "secret", Envelope: depOnly.Envelope, SealedTo: depOnly.SealedTo,
		SealedAlso: map[string]string{held(k.uk): mustSealBound(t, k.de.PublicKey(), "for-de")}}
	if got, err := OpenVar(ukKeys, regionBinding, lying); err == nil {
		t.Fatalf("a copy sealed to another key opened: %q", got)
	}
}

func mustSealBound(t *testing.T, pub *ecdh.PublicKey, plain string) string {
	t.Helper()
	env, err := SealBound(pub, regionBinding, []byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// A region copy is bound to the app like the primary: region A's box does
// not open app X's copy while rendering app Y.
func TestRegionCopyKeepsTheAppBinding(t *testing.T) {
	k := newRegionKeys(t)
	v, err := NewSealer(k.dep.PublicKey(), regionBinding, true, k.uk.PublicKey()).Seal(regionBinding, []byte("s3kr1t"))
	if err != nil {
		t.Fatal(err)
	}
	other := Binding{Account: "bab", App: "other"}
	if got, err := OpenVar(testKeys(t, k.uk, nil), other, v); err == nil {
		t.Fatalf("opened under another app's binding: %q", got)
	}
}

// Backwards compatibility: a var with no further envelopes, and a var
// written before sealed_to existed, open with the deployment key exactly as
// before; and the deployment key never reads a region's copy in place of
// its own envelope.
func TestDeploymentKeyReadsVarsAsBefore(t *testing.T) {
	k := newRegionKeys(t)
	dep := testKeys(t, k.dep, nil)
	plain := NewSealer(k.dep.PublicKey(), regionBinding, true)
	v, err := plain.Seal(regionBinding, []byte("old"))
	if err != nil {
		t.Fatal(err)
	}
	if v.SealedAlso != nil {
		t.Fatalf("a sealer with no further keys wrote SealedAlso: %v", v.SealedAlso)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "sealed_also") {
		t.Fatalf("a var with no further envelopes marshals the field: %s", raw)
	}
	for name, tc := range map[string]Var{
		"with sealed_to":          v,
		"before sealed_to":        {Kind: "secret", Envelope: v.Envelope},
		"a wrong sealed_to claim": {Kind: "secret", Envelope: v.Envelope, SealedTo: KeyFingerprint(k.de.PublicKey())},
	} {
		if got, err := OpenVar(dep, regionBinding, tc); err != nil || string(got) != "old" {
			t.Fatalf("%s: %q, %v", name, got, err)
		}
	}
	// v1, unbound, still opens (the stored-v1 residual, unchanged).
	v1, err := NewSealer(k.dep.PublicKey(), regionBinding, false, k.uk.PublicKey()).Seal(regionBinding, []byte("v1"))
	if err != nil {
		t.Fatal(err)
	}
	if v1.SealedAlso != nil {
		t.Fatal("an unbound sealer wrote a further envelope")
	}
	if got, err := OpenVar(dep, regionBinding, v1); err != nil || string(got) != "v1" {
		t.Fatalf("v1: %q, %v", got, err)
	}
	// An old reader decodes a new var by ignoring the field it does not
	// know, and reads Envelope.
	withCopy, err := NewSealer(k.dep.PublicKey(), regionBinding, true, k.uk.PublicKey()).Seal(regionBinding, []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(withCopy)
	var old struct {
		Kind, Envelope string
		SealedTo       string `json:"sealed_to"`
	}
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	if got, err := OpenKeys(dep, regionBinding, old.Envelope, old.SealedTo); err != nil || string(got) != "new" {
		t.Fatalf("an old reader: %q, %v", got, err)
	}
}

func TestNewSealerDropsRepeatedAndOwnKeys(t *testing.T) {
	k := newRegionKeys(t)
	s := NewSealer(k.dep.PublicKey(), regionBinding, true, k.uk.PublicKey(), k.dep.PublicKey(), nil, k.uk.PublicKey())
	if got := s.Also(); len(got) != 1 || got[0] != KeyFingerprint(k.uk.PublicKey()) {
		t.Fatalf("Also = %v, want the uk key once", got)
	}
}

func TestCheckSealedAlsoRefusals(t *testing.T) {
	k := newRegionKeys(t)
	ukFP := KeyFingerprint(k.uk.PublicKey())
	good := mustSealBound(t, k.uk.PublicKey(), "x")
	v1, err := SealUnbound(k.uk.PublicKey(), []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	empty := mustSealBound(t, k.uk.PublicKey(), "")
	primary := mustSealBound(t, k.dep.PublicKey(), "x")
	depFP := KeyFingerprint(k.dep.PublicKey())
	many := map[string]string{}
	for i := 0; i <= MaxSealedAlso; i++ {
		p, err := ecdh.P256().NewPrivateKey(fixedScalar(byte(0x40 + i)))
		if err != nil {
			t.Fatal(err)
		}
		many[KeyFingerprint(p.PublicKey())] = good
	}
	for name, tc := range map[string]struct {
		v    Var
		want string
	}{
		"an env var":          {Var{Kind: "env", Value: "1", SealedAlso: map[string]string{ukFP: good}}, "only a secret"},
		"not a fingerprint":   {Var{Kind: "secret", Envelope: primary, SealedAlso: map[string]string{"uk": good}}, "not a key fingerprint"},
		"the primary's key":   {Var{Kind: "secret", Envelope: primary, SealedTo: depFP, SealedAlso: map[string]string{depFP: good}}, "already sealed to"},
		"a v1 copy":           {Var{Kind: "secret", Envelope: primary, SealedAlso: map[string]string{ukFP: v1}}, "CSB2"},
		"garbage":             {Var{Kind: "secret", Envelope: primary, SealedAlso: map[string]string{ukFP: "!!"}}, "CSB2"},
		"a truncated copy":    {Var{Kind: "secret", Envelope: primary, SealedAlso: map[string]string{ukFP: good[:8]}}, "too short"},
		"an empty-value copy": {Var{Kind: "secret", Envelope: primary, SealedAlso: map[string]string{ukFP: empty}}, "empty value"},
		"too many":            {Var{Kind: "secret", Envelope: primary, SealedAlso: many}, "more than"},
	} {
		err := CheckSealedAlso(tc.v)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want one naming %q", name, err, tc.want)
		}
		for _, env := range tc.v.SealedAlso {
			if len(env) > 16 && strings.Contains(err.Error(), env) {
				t.Fatalf("%s: the refusal echoes an envelope", name)
			}
		}
	}
	if err := CheckSealedAlso(Var{Kind: "secret", Envelope: primary, SealedTo: depFP, SealedAlso: map[string]string{ukFP: good}}); err != nil {
		t.Fatalf("a well-formed var: %v", err)
	}
	if err := CheckSealedAlso(Var{Kind: "env", Value: "1"}); err != nil {
		t.Fatalf("a var with none: %v", err)
	}
}

// The store refuses a malformed further envelope at its one write, whoever
// built the manifest.
func TestStoreRefusesAMalformedFurtherEnvelope(t *testing.T) {
	k := newRegionKeys(t)
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	primary := mustSealBound(t, k.dep.PublicKey(), "x")
	v1, err := SealUnbound(k.uk.PublicKey(), []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	bad := Var{Kind: "secret", Envelope: primary, SealedAlso: map[string]string{KeyFingerprint(k.uk.PublicKey()): v1}}
	_, err = Apply(ctx, s, "bab", "shop", map[string]Var{"API_KEY": bad}, nil)
	var refusal *SealedAlsoError
	if !errors.As(err, &refusal) || refusal.Var != "API_KEY" {
		t.Fatalf("Apply = %v, want a SealedAlsoError naming API_KEY", err)
	}
	if m, err := LoadMerged(ctx, s, "bab", "shop", ""); err != nil || len(m.Vars) != 0 {
		t.Fatalf("the refused write stored something: %+v, %v", m, err)
	}
	good, err := NewSealer(k.dep.PublicKey(), regionBinding, true, k.uk.PublicKey()).Seal(regionBinding, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(ctx, s, "bab", "shop", map[string]Var{"API_KEY": good}, nil); err != nil {
		t.Fatal(err)
	}
	m, err := LoadMerged(ctx, s, "bab", "shop", "")
	if err != nil || !m.Vars["API_KEY"].Equal(good) {
		t.Fatalf("stored var = %+v, %v; want the sealed one with its copy", m.Vars["API_KEY"], err)
	}
}

// The box's admission question (CanProvideConfig) and its render, per key
// holder: a uk box provides an app sealed for uk, and refuses, cannot_open,
// one sealed for de or for the deployment alone.
func TestCanProvideConfigByRegionKey(t *testing.T) {
	k := newRegionKeys(t)
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	put := func(app string, also ...*ecdh.PublicKey) {
		t.Helper()
		b := Binding{Account: "bab", App: app}
		v, err := NewSealer(k.dep.PublicKey(), b, true, also...).Seal(b, []byte("v-"+app))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Apply(ctx, s, "bab", app, map[string]Var{"API_KEY": v, "PLAIN": {Kind: "env", Value: "1"}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	put("ukapp", k.uk.PublicKey())
	put("deapp", k.de.PublicKey())
	put("both", k.uk.PublicKey(), k.de.PublicKey())
	put("homeapp")

	for _, tc := range []struct {
		box  string
		priv *ecdh.PrivateKey
		ok   map[string]bool
	}{
		{"uk", k.uk, map[string]bool{"ukapp": true, "both": true}},
		{"de", k.de, map[string]bool{"deapp": true, "both": true}},
		{"home", k.dep, map[string]bool{"ukapp": true, "deapp": true, "both": true, "homeapp": true}},
	} {
		keys := testKeys(t, tc.priv, nil)
		for _, app := range []string{"ukapp", "deapp", "both", "homeapp"} {
			err := CanProvideConfig(ctx, s, keys, KeyOK, "bab", app, "", "")
			if tc.ok[app] {
				if err != nil {
					t.Fatalf("%s box, %s: refused: %v", tc.box, app, err)
				}
				m, err := LoadMerged(ctx, s, "bab", app, "")
				if err != nil {
					t.Fatal(err)
				}
				out, err := RenderEnv(m, keys, Binding{Account: "bab", App: app})
				if err != nil || string(out) != "API_KEY=v-"+app+"\nPLAIN=1\n" {
					t.Fatalf("%s box, %s: render = %q, %v", tc.box, app, out, err)
				}
				continue
			}
			var refusal *ConfigRefusal
			if !errors.As(err, &refusal) || refusal.Reason != ReasonCannotOpen {
				t.Fatalf("%s box, %s: err = %v, want a cannot_open refusal", tc.box, app, err)
			}
			var mismatch *RecipientMismatchError
			if !errors.As(err, &mismatch) || mismatch.Held != KeyFingerprint(tc.priv.PublicKey()) {
				t.Fatalf("%s box, %s: the refusal does not name the held key: %v", tc.box, app, err)
			}
		}
	}
}

func TestVarEqualAndSealedFor(t *testing.T) {
	a := Var{Kind: "secret", Envelope: "e", SealedTo: "sha256:b", SealedAlso: map[string]string{"sha256:a": "x"}}
	b := Var{Kind: "secret", Envelope: "e", SealedTo: "sha256:b", SealedAlso: map[string]string{"sha256:a": "x"}}
	if !a.Equal(b) {
		t.Fatal("equal vars differ")
	}
	b.SealedAlso["sha256:a"] = "y"
	if a.Equal(b) {
		t.Fatal("a changed copy compares equal")
	}
	if !(Var{Kind: "env", Value: "1"}).Equal(Var{Kind: "env", Value: "1", SealedAlso: map[string]string{}}) {
		t.Fatal("nil and empty SealedAlso differ")
	}
	if got := a.SealedFor(); len(got) != 2 || got[0] != "sha256:a" || got[1] != "sha256:b" {
		t.Fatalf("SealedFor = %v", got)
	}
	if got := (Var{Kind: "secret", Envelope: "e"}).SealedFor(); len(got) != 0 {
		t.Fatalf("SealedFor with no claim = %v", got)
	}
}
