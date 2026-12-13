package appconfig

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/secretseal"
)

// kemKeys is a fixed post-quantum pair, so every run seals to the same key.
func kemKeys(t *testing.T) (*secretseal.PrivateKey, *secretseal.PublicKey) {
	t.Helper()
	priv, err := secretseal.NewPrivateKey(bytes.Repeat([]byte{0x22}, secretseal.SeedSize))
	if err != nil {
		t.Fatal(err)
	}
	return priv, priv.PublicKey()
}

// otherKEMKeys is a second pair, for "sealed to another key".
func otherKEMKeys(t *testing.T) (*secretseal.PrivateKey, *secretseal.PublicKey) {
	t.Helper()
	priv, err := secretseal.NewPrivateKey(bytes.Repeat([]byte{0x33}, secretseal.SeedSize))
	if err != nil {
		t.Fatal(err)
	}
	return priv, priv.PublicKey()
}

// sealCSB3 seals plain to pub for b, as a CSB3 envelope in base64.
func sealCSB3(t *testing.T, pub *secretseal.PublicKey, b Binding, plain string) string {
	t.Helper()
	env, err := secretseal.Seal(pub, secretseal.Binding{Account: b.Account, App: b.App}, []byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func b64(raw []byte) string { return base64.StdEncoding.EncodeToString(raw) }

// relabel swaps the 4-byte version prefix of a base64 envelope.
func relabel(t *testing.T, env, prefix string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(env)
	if err != nil {
		t.Fatal(err)
	}
	out := append([]byte(prefix), raw[4:]...)
	return b64(out)
}

// threeEnvelopes seals "plain" in each version this binary reads.
func threeEnvelopes(t *testing.T) (v1, csb2, csb3 string) {
	t.Helper()
	_, pub := bindKeys(t)
	_, kpub := kemKeys(t)
	var err error
	if v1, err = SealUnbound(pub, []byte("plain")); err != nil {
		t.Fatal(err)
	}
	if csb2, err = SealBound(pub, testBinding, []byte("plain")); err != nil {
		t.Fatal(err)
	}
	return v1, csb2, sealCSB3(t, kpub, testBinding, "plain")
}

func TestEnvelopeVersionOf(t *testing.T) {
	v1, csb2, csb3 := threeEnvelopes(t)
	for _, c := range []struct {
		name string
		env  string
		want EnvelopeVersion
	}{
		{"SealUnbound", v1, EnvelopeV1},
		{"SealBound", csb2, EnvelopeCSB2},
		{"secretseal.Seal", csb3, EnvelopeCSB3},
		{"not base64", "not base64!", EnvelopeInvalid},
		{"CSB9", b64(append([]byte("CSB9"), make([]byte, 65)...)), EnvelopeUnknown},
		{"CSB alone", b64([]byte("CSB")), EnvelopeUnknown},
	} {
		if got := EnvelopeVersionOf(c.env); got != c.want {
			t.Errorf("%s: EnvelopeVersionOf = %v, want %v", c.name, got, c.want)
		}
	}
	for v, want := range map[EnvelopeVersion]string{
		EnvelopeInvalid: "invalid", EnvelopeV1: "v1", EnvelopeCSB2: "CSB2", EnvelopeCSB3: "CSB3",
		EnvelopeUnknown: "unknown", EnvelopeMalformed: "malformed",
	} {
		if v.String() != want {
			t.Errorf("EnvelopeVersion(%d).String() = %q, want %q", int(v), v.String(), want)
		}
	}
}

// ClassifyEnvelope is what status counts: a recognised version that fails
// that version's structure is malformed, never counted as the version.
// Empty values are well-formed envelopes; only the write door refuses them.
func TestClassifyEnvelopeIsStructural(t *testing.T) {
	_, pub := bindKeys(t)
	_, kpub := kemKeys(t)
	v1, csb2, csb3 := threeEnvelopes(t)
	emptyV1, err := SealUnbound(pub, nil)
	if err != nil {
		t.Fatal(err)
	}
	emptyCSB2, err := SealBound(pub, testBinding, nil)
	if err != nil {
		t.Fatal(err)
	}
	emptyCSB3 := sealCSB3(t, kpub, testBinding, "")
	zeroedEnc := append([]byte("CSB3"), make([]byte, secretseal.EncSize+16)...)
	for _, c := range []struct {
		name string
		env  string
		want EnvelopeVersion
	}{
		{"v1", v1, EnvelopeV1},
		{"CSB2", csb2, EnvelopeCSB2},
		{"CSB3", csb3, EnvelopeCSB3},
		{"empty v1", emptyV1, EnvelopeV1},
		{"empty CSB2", emptyCSB2, EnvelopeCSB2},
		{"empty CSB3", emptyCSB3, EnvelopeCSB3},
		{"hello world", b64([]byte("hello world")), EnvelopeMalformed},
		{"CSB2 alone", b64([]byte("CSB2")), EnvelopeMalformed},
		{"CSB3 with a zeroed encapsulated key", b64(zeroedEnc), EnvelopeMalformed},
		{"CSB9", b64(append([]byte("CSB9"), make([]byte, 200)...)), EnvelopeUnknown},
		{"not base64", "not base64!", EnvelopeInvalid},
	} {
		if got := ClassifyEnvelope(c.env); got != c.want {
			t.Errorf("%s: ClassifyEnvelope = %v, want %v", c.name, got, c.want)
		}
	}
	if got := ClassifyEnvelope(""); got != EnvelopeMalformed && got != EnvelopeInvalid {
		t.Errorf(`ClassifyEnvelope("") = %v, want malformed or invalid, not v1`, got)
	}
}

func TestEnvelopeBoundCoversBothBoundVersions(t *testing.T) {
	v1, csb2, csb3 := threeEnvelopes(t)
	if !EnvelopeBound(csb2) || !EnvelopeBound(csb3) || EnvelopeBound(v1) || EnvelopeBound("not base64!") {
		t.Fatalf("EnvelopeBound(CSB2, CSB3, v1, junk) = %v, %v, %v, %v; want true, true, false, false",
			EnvelopeBound(csb2), EnvelopeBound(csb3), EnvelopeBound(v1), EnvelopeBound("not base64!"))
	}
}

func TestOpenKeysDispatch(t *testing.T) {
	priv, _ := bindKeys(t)
	kpriv, _ := kemKeys(t)
	k := testKeys(t, priv, kpriv)
	v1, csb2, csb3 := threeEnvelopes(t)
	for name, env := range map[string]string{"v1": v1, "CSB2": csb2, "CSB3": csb3} {
		got, err := OpenKeys(k, testBinding, env, "")
		if err != nil || string(got) != "plain" {
			t.Errorf("%s: OpenKeys = %q, %v; want plain", name, got, err)
		}
	}
	if got, err := openP256ForTest(t, priv, testBinding, csb2); err != nil || string(got) != "plain" {
		t.Errorf("openP256ForTest(CSB2) = %q, %v; want plain", got, err)
	}
}

// Each version needs its own key. A box holding one key opens that key's
// envelopes and names the missing key for the others, without a panic.
func TestOpenKeysSingleKeyConfigurations(t *testing.T) {
	priv, _ := bindKeys(t)
	kpriv, _ := kemKeys(t)
	v1, csb2, csb3 := threeEnvelopes(t)
	envs := map[string]string{"v1": v1, "CSB2": csb2, "CSB3": csb3}
	for _, c := range []struct {
		name string
		keys Keys
		want map[string]error // nil: opens
	}{
		{"P-256 only", testKeys(t, priv, nil), map[string]error{"v1": nil, "CSB2": nil, "CSB3": ErrNoKEMKey}},
		{"KEM only", testKeys(t, nil, kpriv), map[string]error{"v1": ErrNoSecretsKey, "CSB2": ErrNoSecretsKey, "CSB3": nil}},
		{"zero Keys", Keys{}, map[string]error{"v1": ErrNoSecretsKey, "CSB2": ErrNoSecretsKey, "CSB3": ErrNoKEMKey}},
	} {
		for name, env := range envs {
			got, err := OpenKeys(c.keys, testBinding, env, "")
			want := c.want[name]
			switch {
			case want == nil && (err != nil || string(got) != "plain"):
				t.Errorf("%s, %s: OpenKeys = %q, %v; want plain", c.name, name, got, err)
			case want != nil && (!errors.Is(err, want) || got != nil):
				t.Errorf("%s, %s: OpenKeys = %q, %v; want %v", c.name, name, got, err, want)
			}
		}
	}
}

// A recognised prefix that fails is terminal: never retried as another
// version (spec decision 2).
func TestOpenKeysTerminalAcrossVersions(t *testing.T) {
	priv, _ := bindKeys(t)
	kpriv, _ := kemKeys(t)
	k := testKeys(t, priv, kpriv)
	_, csb2, csb3 := threeEnvelopes(t)
	raw3, err := base64.StdEncoding.DecodeString(csb3)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		env  string
		b    Binding
	}{
		{"CSB3 relabelled CSB2", relabel(t, csb3, "CSB2"), testBinding},
		{"CSB2 relabelled CSB3", relabel(t, csb2, "CSB3"), testBinding},
		{"CSB3 with its prefix stripped", b64(raw3[len(secretseal.Prefix):]), testBinding},
		{"CSB3 for another binding", csb3, Binding{Account: "bab", App: "other"}},
	} {
		got, err := OpenKeys(k, c.b, c.env, "")
		if err == nil || got != nil {
			t.Errorf("%s: OpenKeys = %q, %v; want a refusal and no plaintext", c.name, got, err)
		}
	}
	if _, err := OpenKeys(k, testBinding, b64(append([]byte("CSB9"), make([]byte, 200)...)), ""); err == nil {
		t.Error("OpenKeys opened an unknown version")
	}
	if _, err := OpenKeys(k, testBinding, "not base64!", ""); err == nil || !strings.Contains(err.Error(), "base64") {
		t.Errorf("OpenKeys(not base64) = %v, want the base64 error", err)
	}
}

// Spec decision 3: where the caller knows the expected recipient
// (sealed_to), a mismatch is reported before opening. The key is checked
// before the claim, so a box with no KEM key says that, not "mismatch".
func TestOpenKeysClaimOrder(t *testing.T) {
	priv, _ := bindKeys(t)
	kpriv, kpub := kemKeys(t)
	_, otherPub := otherKEMKeys(t)
	ours, theirs := kpub.Fingerprint(), otherPub.Fingerprint()
	_, csb2, csb3 := threeEnvelopes(t)
	both := testKeys(t, priv, kpriv)

	if _, err := OpenKeys(testKeys(t, priv, nil), testBinding, csb3, theirs); !errors.Is(err, ErrNoKEMKey) {
		t.Errorf("P-256-only Keys, claim set: %v, want ErrNoKEMKey", err)
	}

	got, err := OpenKeys(both, testBinding, csb3, theirs)
	var mm *RecipientMismatchError
	if !errors.As(err, &mm) || mm.Claimed != theirs || mm.Held != ours || got != nil {
		t.Errorf("claim another key: %q, %v; want *RecipientMismatchError{%s, %s}", got, err, theirs, ours)
	}

	junk := "junk\x1b[31m"
	_, err = OpenKeys(both, testBinding, csb3, junk)
	mm = nil
	if !errors.As(err, &mm) || mm.Claimed != "" || mm.Held != ours {
		t.Errorf("junk claim: %v, want *RecipientMismatchError{Claimed: \"\"}", err)
	} else if strings.Contains(err.Error(), "junk") || strings.Contains(err.Error(), "\x1b") {
		t.Errorf("junk claim echoed in %q", err)
	}

	for name, claim := range map[string]string{"unclaimed": "", "matching claim": ours} {
		if got, err := OpenKeys(both, testBinding, csb3, claim); err != nil || string(got) != "plain" {
			t.Errorf("%s: %q, %v; want plain", name, got, err)
		}
	}
	if got, err := OpenKeys(both, testBinding, csb2, theirs); err != nil || string(got) != "plain" {
		t.Errorf("CSB2 with a stale claim: %q, %v; want plain (claims are not compared for CSB2)", got, err)
	}
}

func TestCheckEnvelopeCSB3(t *testing.T) {
	_, pub := bindKeys(t)
	_, kpub := kemKeys(t)
	_, _, csb3 := threeEnvelopes(t)
	if err := CheckEnvelope(csb3); err != nil {
		t.Fatalf("CheckEnvelope(CSB3) = %v", err)
	}
	emptyCSB2, err := SealBound(pub, testBinding, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := CheckEnvelope(emptyCSB2)
	if got := CheckEnvelope(sealCSB3(t, kpub, testBinding, "")); got == nil || want == nil || got.Error() != want.Error() {
		t.Fatalf("CheckEnvelope(empty CSB3) = %v, want the CSB2 sentence %v", got, want)
	}
	raw, err := base64.StdEncoding.DecodeString(csb3)
	if err != nil {
		t.Fatal(err)
	}
	badPoint := append([]byte(nil), raw...)
	for i := len(secretseal.Prefix); i < len(secretseal.Prefix)+secretseal.EncSize; i++ {
		badPoint[i] = 0
	}
	for _, c := range []struct {
		name, env, want string
	}{
		{"short", b64(raw[:secretseal.MinLen-1]), "too short"},
		{"bad point", b64(badPoint), "encapsulated key"},
		{"CSB9", b64(append([]byte("CSB9"), raw[4:]...)), "version"},
	} {
		err := CheckEnvelope(c.env)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: CheckEnvelope = %v, want it to mention %q", c.name, err, c.want)
			continue
		}
		if strings.Contains(err.Error(), c.env) {
			t.Errorf("%s: error echoes the envelope", c.name)
		}
	}
}

// A CSB3 envelope carries its binding, so the config store's v1 rule
// (checkUnboundSets) does not apply to it.
func TestCheckUnboundSetsIgnoresCSB3(t *testing.T) {
	ctx := context.Background()
	_, kpub := kemKeys(t)
	s := release.NewDirStore(t.TempDir())
	env := sealCSB3(t, kpub, Binding{Account: "aaa", App: "shop"}, "new")
	err := SetSecret(ctx, s, "aaa", "shop", map[string]Var{"PQ_TOKEN": {Envelope: env}})
	var unbound *UnboundEnvelopeError
	if errors.As(err, &unbound) || err != nil {
		t.Fatalf("SetSecret(new CSB3) = %v, want it accepted", err)
	}
}
