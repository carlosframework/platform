package maintenance

import (
	"bytes"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/cryptotest"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/secretseal"
)

// Two kinds of fixture live in testdata, as in internal/secretseal.
//
// The opening fixture (cme2-open-v1.json) is an envelope a released build
// may have written, so every later build must open it. It is immutable: no
// flag rewrites it, and a release that needs another adds a new file.
//
// The sealing expectation (cme2-seal.json) pins what Seal writes under a
// fixed randomness source. -update-cme2-seal regenerates it, because Go
// does not promise how crypto consumes randomness from one release to the
// next (testing/cryptotest.SetGlobalRandom's own caveat).
//
// Nothing in this toolchain implements MLKEM1024-P384 HPKE independently of
// Go, so the HPKE layer is checked by secretseal's draft-ietf-hpke-pq
// vector, and the opening fixture pins CME2's own parts: the AAD bytes, the
// info and the framing (TestEnvelopeOpeningFixtureLiteral).
var updateCME2Seal = flag.Bool("update-cme2-seal", false,
	"rewrite testdata/cme2-seal.json from the current sealer (never the opening fixture)")

// openFixture is testdata/cme2-open-v1.json.
type openFixture struct {
	Provenance string  `json:"provenance"`
	IKMHex     string  `json:"ikm_hex"`
	Binding    Binding `json:"binding"`
	AADHex     string  `json:"aad_hex"`
	Plaintext  string  `json:"plaintext"`
	Envelope   string  `json:"envelope"`
}

// sealFixture is testdata/cme2-seal.json.
type sealFixture struct {
	RandSeed  uint64  `json:"rand_seed"`
	IKMHex    string  `json:"ikm_hex"`
	Binding   Binding `json:"binding"`
	Plaintext string  `json:"plaintext"`
	Envelope  string  `json:"envelope"`
}

func readJSON(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("hex %q: %v", s, err)
	}
	return b
}

// deriveKey is a fixture's private key, from its ikm, through the suite's
// own DeriveKeyPair.
func deriveKey(t *testing.T, ikmHex string) *secretseal.PrivateKey {
	t.Helper()
	k, err := hpke.MLKEM1024P384().DeriveKeyPair(unhex(t, ikmHex))
	if err != nil {
		t.Fatal(err)
	}
	seed, err := k.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := secretseal.NewPrivateKey(seed)
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

// fixture is the opening fixture and its key: the binding, key and
// envelope the other tests start from.
func fixture(t *testing.T) (openFixture, *secretseal.PrivateKey) {
	t.Helper()
	var f openFixture
	readJSON(t, "cme2-open-v1.json", &f)
	return f, deriveKey(t, f.IKMHex)
}

func newKey(t *testing.T) *secretseal.PrivateKey {
	t.Helper()
	k, err := secretseal.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func refused(t *testing.T, k *secretseal.PrivateKey, b Binding, envelope string) {
	t.Helper()
	got, err := Open(k, b, envelope)
	if !errors.Is(err, ErrEnvelope) || got != nil {
		t.Fatalf("invalid envelope returned plaintext or another error: %v", err)
	}
}

func TestEnvelopeOpeningFixture(t *testing.T) {
	f, k := fixture(t)
	fp, err := RecipientFingerprint(k.PublicKey())
	if err != nil || fp != f.Binding.Recipient {
		t.Fatalf("the fixture key's fingerprint is %s (%v), the fixture's binding says %s", fp, err, f.Binding.Recipient)
	}
	aad, err := bindingAAD(f.Binding, k.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(aad); got != f.AADHex {
		t.Fatalf("bindingAAD = %s, the fixture says %s", got, f.AADHex)
	}
	plain, err := Open(k, f.Binding, f.Envelope)
	if err != nil {
		t.Fatalf("Open of the opening fixture: %v", err)
	}
	if string(plain) != f.Plaintext {
		t.Fatalf("the opening fixture opened to %q, want %q", plain, f.Plaintext)
	}
}

// TestEnvelopeOpeningFixtureLiteral opens the fixture without maintenance's
// or secretseal's code: the info from literal bytes, the AAD rebuilt by hand
// from the binding, the envelope split by hand and crypto/hpke called
// directly. A sealer and opener that agreed with each other on a wrong
// info, AAD or framing would pass every round trip; they fail here.
func TestEnvelopeOpeningFixtureLiteral(t *testing.T) {
	var f openFixture
	readJSON(t, "cme2-open-v1.json", &f)

	// "carlos-maintenance-v2" || 0x00 0x51 (MLKEM1024-P384's KEM id)
	literalInfo := unhex(t, "6361726c6f732d6d61696e74656e616e63652d76320051")

	k, err := hpke.MLKEM1024P384().DeriveKeyPair(unhex(t, f.IKMHex))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(k.PublicKey().Bytes())
	if got := hex.EncodeToString(sum[:]); got != f.Binding.Recipient {
		t.Fatalf("hex(sha256(public key)) = %s, the binding's recipient is %s", got, f.Binding.Recipient)
	}

	// Each field is a big-endian uint32 length and the bytes; the version
	// field is the 4-byte big-endian 2.
	b := f.Binding
	var want []byte
	for _, field := range [][]byte{
		[]byte("CME2"), {0, 0, 0, 2}, []byte(b.Direction), []byte(b.Account), []byte(b.App),
		[]byte(b.Host), []byte(b.RequestID), []byte(b.AttemptID), []byte(b.Recipient),
	} {
		want = binary.BigEndian.AppendUint32(want, uint32(len(field)))
		want = append(want, field...)
	}
	if b.Version != 2 {
		t.Fatalf("the fixture's binding is version %d, want 2", b.Version)
	}
	aad := unhex(t, f.AADHex)
	if !bytes.Equal(aad, want) {
		t.Fatalf("the fixture's aad_hex is not the layout of its binding:\n got %x\nwant %x", aad, want)
	}

	raw, err := base64.StdEncoding.DecodeString(f.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 4+1665+16 || string(raw[:4]) != "CME2" {
		t.Fatal("the fixture's envelope is not CME2 || enc(1665) || ciphertext")
	}
	r, err := hpke.NewRecipient(raw[4:4+1665], k, hpke.HKDFSHA384(), hpke.AES256GCM(), literalInfo)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Open(aad, raw[4+1665:])
	if err != nil {
		t.Fatalf("crypto/hpke with the literal info and AAD could not open the fixture: %v", err)
	}
	if string(got) != f.Plaintext {
		t.Fatalf("opened to %q, want %q", got, f.Plaintext)
	}
}

func TestEnvelopeSealingExpectation(t *testing.T) {
	var f sealFixture
	readJSON(t, "cme2-seal.json", &f)
	pub := deriveKey(t, f.IKMHex).PublicKey()
	cryptotest.SetGlobalRandom(t, f.RandSeed)
	got, err := Seal(pub, f.Binding, []byte(f.Plaintext))
	if err != nil {
		t.Fatal(err)
	}
	if *updateCME2Seal {
		f.Envelope = got
		b, err := json.MarshalIndent(f, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join("testdata", "cme2-seal.json"), append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Log("rewrote testdata/cme2-seal.json")
		return
	}
	if got != f.Envelope {
		t.Errorf("Seal under rand_seed %d no longer writes the expected envelope. If a Go release changed how crypto "+
			"consumes randomness, regenerate with -update-cme2-seal (cme2-open-v1.json must still open)", f.RandSeed)
	}
}

func TestEnvelopeEveryBindingField(t *testing.T) {
	f, k := fixture(t)
	mutations := map[string]func(*Binding){
		"version":   func(b *Binding) { b.Version++ },
		"direction": func(b *Binding) { b.Direction = DirectionResult },
		"account":   func(b *Binding) { b.Account = "other" },
		"app":       func(b *Binding) { b.App = "docs" },
		"host":      func(b *Binding) { b.Host = "other.home.example" },
		"request":   func(b *Binding) { b.RequestID = "request-0002" },
		"attempt":   func(b *Binding) { b.AttemptID = "attempt-0002" },
		"recipient": func(b *Binding) { b.Recipient = strings.Repeat("0", 64) },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) { b := f.Binding; mutate(&b); refused(t, k, b, f.Envelope) })
	}
	other := newKey(t)
	b := f.Binding
	b.Recipient, _ = RecipientFingerprint(other.PublicKey())
	refused(t, other, b, f.Envelope)
}

func TestEnvelopeLengthPrefixesPreventFieldConcatenation(t *testing.T) {
	f, k := fixture(t)
	b := f.Binding
	b.Account = "ab"
	b.App = "c"
	sealed, err := Seal(k.PublicKey(), b, []byte(f.Plaintext))
	if err != nil {
		t.Fatal(err)
	}
	b.Account = "a"
	b.App = "bc"
	refused(t, k, b, sealed)
}

func TestEnvelopeDirectionsAndFreshness(t *testing.T) {
	f, k := fixture(t)
	for _, direction := range []Direction{DirectionInput, DirectionResult, DirectionEnvironment} {
		t.Run(string(direction), func(t *testing.T) {
			b := f.Binding
			b.Direction = direction
			first, err := Seal(k.PublicKey(), b, []byte(f.Plaintext))
			if err != nil {
				t.Fatal(err)
			}
			second, err := Seal(k.PublicKey(), b, []byte(f.Plaintext))
			if err != nil {
				t.Fatal(err)
			}
			if first == second {
				t.Fatal("production sealing reused its random envelope")
			}
			plain, err := Open(k, b, first)
			if err != nil || string(plain) != f.Plaintext {
				t.Fatal("round trip failed")
			}
			for _, other := range []Direction{DirectionInput, DirectionResult, DirectionEnvironment} {
				if other != direction {
					changed := b
					changed.Direction = other
					refused(t, k, changed, first)
				}
			}
		})
	}
}

func TestEnvelopeRejectsEveryTamperedByteAndNoncanonicalInput(t *testing.T) {
	f, k := fixture(t)
	raw, err := base64.StdEncoding.DecodeString(f.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	// Every 97th byte samples the prefix, enc and ciphertext; every byte
	// of the last 32 covers the end of the ciphertext and the whole tag.
	for i := range raw {
		if i%97 != 0 && i < len(raw)-32 {
			continue
		}
		changed := bytes.Clone(raw)
		changed[i] ^= 1
		refused(t, k, f.Binding, base64.StdEncoding.EncodeToString(changed))
	}
	oversized := strings.Repeat("A", base64.StdEncoding.EncodedLen(envelopeOverhead+MaxEnvelopePlaintext)+4)
	for _, bad := range []string{"", f.Envelope + "\n", " " + f.Envelope, f.Envelope[:len(f.Envelope)-1], f.Envelope + "A", oversized} {
		refused(t, k, f.Binding, bad)
	}
	for i := 0; i < len(raw); i++ {
		refused(t, k, f.Binding, base64.StdEncoding.EncodeToString(raw[:i]))
	}
}

// TestEnvelopeRefusesMissingPadding needs its own envelope: the fixture's
// raw length (1,710 bytes) is a multiple of three, so its unpadded spelling
// is its canonical one. A 26-byte plaintext gives 1,711 raw bytes, whose
// canonical spelling ends in padding.
func TestEnvelopeRefusesMissingPadding(t *testing.T) {
	f, k := fixture(t)
	canonical, err := Seal(k.PublicKey(), f.Binding, bytes.Repeat([]byte{'p'}, 26))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(canonical, "=") {
		t.Fatal("precondition: the canonical spelling of a 1,711-byte envelope should end in padding")
	}
	if _, err := Open(k, f.Binding, canonical); err != nil {
		t.Fatalf("the padded envelope does not open: %v", err)
	}
	refused(t, k, f.Binding, strings.TrimRight(canonical, "="))
}

func TestEnvelopeLimitsAndInvalidConfiguration(t *testing.T) {
	f, k := fixture(t)
	for _, size := range []int{0, MaxEnvelopePlaintext} {
		plain := bytes.Repeat([]byte{0x42}, size)
		sealed, err := Seal(k.PublicKey(), f.Binding, plain)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Open(k, f.Binding, sealed)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatal("boundary payload failed")
		}
	}
	if got, err := Seal(k.PublicKey(), f.Binding, make([]byte, MaxEnvelopePlaintext+1)); !errors.Is(err, ErrEnvelope) || got != "" {
		t.Fatal("oversized plaintext accepted")
	}
	invalid := []Binding{f.Binding, f.Binding, f.Binding, f.Binding, f.Binding, f.Binding, f.Binding, f.Binding, f.Binding}
	invalid[0].Account = ""
	invalid[1].App = "space app"
	invalid[2].Host = strings.Repeat("a", 254)
	invalid[3].RequestID = "request\x00suffix"
	invalid[4].AttemptID = strings.Repeat("a", 65)
	invalid[5].Direction = "unknown"
	invalid[6].Version = 0
	invalid[7].Recipient = ""
	invalid[8].Version = 1 // CME1's binding version
	for _, b := range invalid {
		if got, err := Seal(k.PublicKey(), b, []byte(f.Plaintext)); !errors.Is(err, ErrEnvelope) || got != "" {
			t.Fatal("invalid binding accepted")
		}
		refused(t, k, b, f.Envelope)
	}
	if _, err := Seal(nil, f.Binding, nil); !errors.Is(err, ErrEnvelope) {
		t.Fatal("nil recipient accepted")
	}
	if _, err := Seal(&secretseal.PublicKey{}, f.Binding, nil); !errors.Is(err, ErrEnvelope) {
		t.Fatal("zero recipient accepted")
	}
	refused(t, nil, f.Binding, f.Envelope)
	refused(t, &secretseal.PrivateKey{}, f.Binding, f.Envelope)
	for _, pub := range []*secretseal.PublicKey{nil, {}} {
		if _, err := RecipientFingerprint(pub); !errors.Is(err, ErrEnvelope) {
			t.Fatal("RecipientFingerprint of a nil or zero key succeeded")
		}
	}
}

// TestEnvelopeCannotCrossAppconfigPurpose holds the line between the two
// envelopes that share the suite: with one KEM key, a CSB3 secrets envelope
// does not open as CME2, relabelled or not, and a CME2 envelope relabelled
// CSB3 does not open as a secret through appconfig.OpenKeys.
func TestEnvelopeCannotCrossAppconfigPurpose(t *testing.T) {
	f, k := fixture(t)
	ssBinding := secretseal.Binding{Account: f.Binding.Account, App: f.Binding.App}
	csb3, err := secretseal.Seal(k.PublicKey(), ssBinding, []byte(f.Plaintext))
	if err != nil {
		t.Fatal(err)
	}
	refused(t, k, f.Binding, csb3)
	csb3Raw, err := base64.StdEncoding.DecodeString(csb3)
	if err != nil {
		t.Fatal(err)
	}
	relabelled := append([]byte(envelopePrefix), csb3Raw[len(secretseal.Prefix):]...)
	refused(t, k, f.Binding, base64.StdEncoding.EncodeToString(relabelled))

	cme2Raw, err := base64.StdEncoding.DecodeString(f.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	asCSB3 := base64.StdEncoding.EncodeToString(append([]byte(secretseal.Prefix), cme2Raw[len(envelopePrefix):]...))
	keys := appconfigtest.Keys(t, nil, k)
	appBinding := appconfig.Binding{Account: f.Binding.Account, App: f.Binding.App}
	if got, err := appconfig.OpenKeys(keys, appBinding, asCSB3, ""); err == nil || got != nil {
		t.Fatal("a maintenance envelope opened as an appconfig secret")
	}
	// The same Keys open a real CSB3 envelope: the refusal above is the
	// purpose, not a key that does not load.
	if got, err := appconfig.OpenKeys(keys, appBinding, csb3, ""); err != nil || string(got) != f.Plaintext {
		t.Fatalf("OpenKeys of a CSB3 envelope = (%q, %v)", got, err)
	}
}

// protocolDir holds the maintenance protocol proposal and its schemas.
const protocolDir = "../../implementation/maintenance-protocol"

// schemaStringLimits walks schemas.json and returns, for every property
// whose name selects it, the minLength and maxLength of its string form
// (the property itself, or the string branch of an anyOf).
func schemaStringLimits(t *testing.T, doc any, selects func(name string) bool) [][2]int {
	t.Helper()
	var out [][2]int
	limits := func(v any) {
		obj, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("schema property is %T, want an object", v)
		}
		branches := []map[string]any{obj}
		if anyOf, ok := obj["anyOf"].([]any); ok {
			branches = nil
			for _, b := range anyOf {
				if m, ok := b.(map[string]any); ok && m["type"] == "string" {
					branches = append(branches, m)
				}
			}
		}
		for _, b := range branches {
			if b["type"] != "string" {
				t.Fatalf("schema property's form is %v, want string", b["type"])
			}
			lo, _ := b["minLength"].(float64)
			hi, ok := b["maxLength"].(float64)
			if !ok {
				t.Fatal("schema string property has no maxLength")
			}
			out = append(out, [2]int{int(lo), int(hi)})
		}
	}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if props, ok := v["properties"].(map[string]any); ok {
				for name, p := range props {
					if selects(name) {
						limits(p)
					}
				}
			}
			for _, c := range v {
				walk(c)
			}
		case []any:
			for _, c := range v {
				walk(c)
			}
		}
	}
	walk(doc)
	return out
}

// TestProtocolSchemaFitsCME2 holds schemas.json to CME2's sizes: the
// recipient public key is exactly the base64 of a real key, and each
// envelope field admits the largest envelope of its kind, with no slack,
// as CME1's limits were derived.
func TestProtocolSchemaFitsCME2(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(protocolDir, "schemas.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	key := newKey(t)
	pub := key.PublicKey()
	fp, err := RecipientFingerprint(pub)
	if err != nil {
		t.Fatal(err)
	}
	binding := Binding{Version: EnvelopeVersion, Account: "account", App: "home", Host: "test.example", RequestID: "request", AttemptID: "attempt", Recipient: fp}

	keyLen := len(base64.StdEncoding.EncodeToString(pub.Bytes()))
	if keyLen != 2220 {
		t.Fatalf("a public key is %d base64 characters, want 2220", keyLen)
	}
	keys := schemaStringLimits(t, doc, func(n string) bool { return n == "public_key" })
	if len(keys) != 1 || keys[0] != [2]int{keyLen, keyLen} {
		t.Errorf("recipient.public_key min/max = %v, want exactly [%d %d]", keys, keyLen, keyLen)
	}

	args := make([]string, MaxArguments)
	args[0] = strings.Repeat("x", MaxArgumentBytes)
	maximal := Input{Arguments: args, Stdin: []byte(`"` + strings.Repeat("x", MaxInputBytes-2) + `"`)}
	inBinding := binding
	inBinding.Direction = DirectionInput
	input, err := SealInput(pub, inBinding, maximal)
	if err != nil {
		t.Fatal(err)
	}
	resBinding := binding
	resBinding.Direction = DirectionResult
	result, err := SealResult(pub, resBinding, make([]byte, MaxResultBytes))
	if err != nil {
		t.Fatal(err)
	}
	envBinding := binding
	envBinding.Direction = DirectionEnvironment
	environment, err := Seal(pub, envBinding, make([]byte, MaxEnvelopePlaintext))
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name    string
		selects func(string) bool
		count   int
		largest int
		ceiling int
		literal int
	}{
		{"input", func(n string) bool { return strings.HasSuffix(n, "input_envelope") }, 3,
			len(input), base64.StdEncoding.EncodedLen(envelopeOverhead + maxInputFrame), 100740},
		{"result", func(n string) bool { return n == "result_envelope" }, 2,
			len(result), base64.StdEncoding.EncodedLen(envelopeOverhead + MaxResultBytes), 89628},
		{"environment", func(n string) bool { return n == "environment_envelope" }, 1,
			len(environment), base64.StdEncoding.EncodedLen(envelopeOverhead + MaxEnvelopePlaintext), 1400348},
	} {
		if c.ceiling != c.literal {
			t.Errorf("%s: the computed ceiling is %d, the contract says %d", c.name, c.ceiling, c.literal)
		}
		got := schemaStringLimits(t, doc, c.selects)
		if len(got) != c.count {
			t.Errorf("%s: found %d envelope fields, want %d", c.name, len(got), c.count)
		}
		for _, l := range got {
			if l[1] < c.largest {
				t.Errorf("%s: maxLength %d refuses the largest envelope (%d characters)", c.name, l[1], c.largest)
			}
			if l[1] != c.ceiling {
				t.Errorf("%s: maxLength %d, want the computed ceiling %d", c.name, l[1], c.ceiling)
			}
		}
	}
}

// TestProposalNamesNoCME1: the proposal describes the envelope this package
// writes.
func TestProposalNamesNoCME1(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(protocolDir, "proposal.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(b) {
		t.Fatal("proposal.json does not parse")
	}
	for _, stale := range []string{"CME1", "binding Version1"} {
		if bytes.Contains(b, []byte(stale)) {
			t.Errorf("proposal.json still says %q", stale)
		}
	}
	for _, want := range []string{"CME2", "MLKEM1024-P384", "binding Version2/DirectionInput", "overhead1685 yields100740",
		// The recipient: SealInput takes a KEM key, so the deployment's
		// P-256 key (Config.SecretsPub) cannot be one, and without a KEM
		// key there is no maintenance.
		"authenticated MLKEM1024-P384 public key",
		"is not a CME2 recipient and is never a fallback",
		"maintenance is unavailable",
	} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("proposal.json does not say %q", want)
		}
	}
	if bytes.Contains(b, []byte("key comes from authenticated console Config.SecretsPub")) {
		t.Error("proposal.json still takes the CME2 recipient from Config.SecretsPub, a P-256 key SealInput cannot use")
	}
}
