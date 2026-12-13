package secretseal

import (
	"bytes"
	"crypto/hpke"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/cryptotest"
)

// Two kinds of fixture live in testdata.
//
// An opening fixture (csb3-open-v1.json) is an envelope a released build
// may have written, so every later build must open it. It is immutable: no
// flag rewrites it, and a release that needs another adds a new file.
//
// A sealing expectation (csb3-seal.json) pins what our sealer writes under
// a fixed randomness source. -update-csb3-seal regenerates it, because Go
// does not promise how crypto consumes randomness from one release to the
// next (testing/cryptotest.SetGlobalRandom's own caveat); the opening
// fixture stays as it is.
var updateCSB3Seal = flag.Bool("update-csb3-seal", false,
	"rewrite testdata/csb3-seal.json from the current sealer (never the opening fixture)")

// openFixture is testdata/csb3-open-v1.json.
type openFixture struct {
	Provenance  string `json:"provenance"`
	IKMHex      string `json:"ikm_hex"`
	Account     string `json:"account"`
	App         string `json:"app"`
	Plaintext   string `json:"plaintext"`
	Fingerprint string `json:"fingerprint"`
	AADHex      string `json:"aad_hex"`
	Envelope    string `json:"envelope"`
}

// sealFixture is testdata/csb3-seal.json.
type sealFixture struct {
	RandSeed  uint64 `json:"rand_seed"`
	IKMHex    string `json:"ikm_hex"`
	Account   string `json:"account"`
	App       string `json:"app"`
	Plaintext string `json:"plaintext"`
	Envelope  string `json:"envelope"`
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

func unb64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("base64: %v", err)
	}
	return b
}

// deriveKey is the fixtures' private key, from their ikm, through the
// suite's own DeriveKeyPair.
func deriveKey(t *testing.T, ikmHex string) *PrivateKey {
	t.Helper()
	k, err := hpke.MLKEM1024P384().DeriveKeyPair(unhex(t, ikmHex))
	if err != nil {
		t.Fatal(err)
	}
	seed, err := k.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := NewPrivateKey(seed)
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

func TestOpeningFixtureOpens(t *testing.T) {
	var f openFixture
	readJSON(t, "csb3-open-v1.json", &f)
	priv := deriveKey(t, f.IKMHex)
	if got := priv.PublicKey().Fingerprint(); got != f.Fingerprint {
		t.Errorf("the fixture key's fingerprint is %s, the fixture says %s", got, f.Fingerprint)
	}
	b := Binding{Account: f.Account, App: f.App}
	if got := hex.EncodeToString(aad(b, priv.PublicKey().fingerprint())); got != f.AADHex {
		t.Errorf("aad = %s, the fixture says %s", got, f.AADHex)
	}
	raw := unb64(t, f.Envelope)
	if err := Check(raw); err != nil {
		t.Errorf("Check of the opening fixture: %v", err)
	}
	got, err := Open(priv, b, raw)
	if err != nil {
		t.Fatalf("Open of the opening fixture: %v", err)
	}
	if string(got) != f.Plaintext {
		t.Errorf("the opening fixture opened to %q, want %q", got, f.Plaintext)
	}
}

// TestOpeningFixtureLiteralSchedule opens the fixture without secretseal's
// own code: info from literal bytes, the AAD rebuilt by hand from the
// layout, and crypto/hpke called directly. A sealer and opener that agreed
// with each other on a wrong info or AAD would pass every round trip; they
// fail here.
func TestOpeningFixtureLiteralSchedule(t *testing.T) {
	var f openFixture
	readJSON(t, "csb3-open-v1.json", &f)

	// "carlos-secrets-v3" || 0x00 0x51
	literalInfo := unhex(t, "6361726c6f732d736563726574732d76330051")

	fp, ok := strings.CutPrefix(f.Fingerprint, "sha256:")
	if !ok {
		t.Fatalf("the fixture's fingerprint %q has no sha256: prefix", f.Fingerprint)
	}
	var want []byte
	for _, field := range [][]byte{[]byte("CSB3"), []byte(f.Account), []byte(f.App), unhex(t, fp)} {
		want = binary.BigEndian.AppendUint32(want, uint32(len(field)))
		want = append(want, field...)
	}
	fixtureAAD := unhex(t, f.AADHex)
	if !bytes.Equal(fixtureAAD, want) {
		t.Fatalf("the fixture's aad_hex is not the layout of its account, app and fingerprint:\n got %x\nwant %x", fixtureAAD, want)
	}

	k, err := hpke.MLKEM1024P384().DeriveKeyPair(unhex(t, f.IKMHex))
	if err != nil {
		t.Fatal(err)
	}
	raw := unb64(t, f.Envelope)
	if string(raw[:4]) != "CSB3" || len(raw) < 4+1665 {
		t.Fatalf("the fixture's envelope does not start CSB3 || enc(1665)")
	}
	r, err := hpke.NewRecipient(raw[4:4+1665], k, hpke.HKDFSHA384(), hpke.AES256GCM(), literalInfo)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Open(fixtureAAD, raw[4+1665:])
	if err != nil {
		t.Fatalf("crypto/hpke with the literal info and AAD could not open the fixture: %v", err)
	}
	if string(got) != f.Plaintext {
		t.Errorf("opened to %q, want %q", got, f.Plaintext)
	}
}

func TestSealingExpectation(t *testing.T) {
	var f sealFixture
	readJSON(t, "csb3-seal.json", &f)
	pub := deriveKey(t, f.IKMHex).PublicKey()
	cryptotest.SetGlobalRandom(t, f.RandSeed)
	got, err := Seal(pub, Binding{Account: f.Account, App: f.App}, []byte(f.Plaintext))
	if err != nil {
		t.Fatal(err)
	}
	if *updateCSB3Seal {
		f.Envelope = got
		b, err := json.MarshalIndent(f, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join("testdata", "csb3-seal.json"), append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Log("rewrote testdata/csb3-seal.json")
		return
	}
	if got != f.Envelope {
		t.Errorf("Seal under rand_seed %d no longer writes the expected envelope. If a Go release changed how crypto "+
			"consumes randomness, regenerate with -update-csb3-seal (csb3-open-v1.json must still open)", f.RandSeed)
	}
}

// draftVector is the MLKEM1024-P384 entry of draft-ietf-hpke-pq's test
// vectors, as Go's crypto/hpke carries them; the fields this test does not
// read are kept so the file stays a verbatim copy.
type draftVector struct {
	Provenance  string `json:"provenance"`
	Mode        int    `json:"mode"`
	KEMID       uint16 `json:"kem_id"`
	KDFID       uint16 `json:"kdf_id"`
	AEADID      uint16 `json:"aead_id"`
	Info        string `json:"info"`
	IKMR        string `json:"ikmR"`
	SKRm        string `json:"skRm"`
	PKRm        string `json:"pkRm"`
	Enc         string `json:"enc"`
	Encryptions []struct {
		AAD   string `json:"aad"`
		CT    string `json:"ct"`
		Nonce string `json:"nonce"`
		PT    string `json:"pt"`
	} `json:"encryptions"`
}

func TestDraftVectorMLKEM1024P384(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "hpke-pq-mlkem1024-p384.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v draftVector
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if v.Mode != 0 || v.KEMID != 0x0051 || v.KDFID != 0x0002 || v.AEADID != 0x0002 {
		t.Fatalf("the vector is mode %d, suite %#04x/%#04x/%#04x; want base mode, 0x0051/0x0002/0x0002", v.Mode, v.KEMID, v.KDFID, v.AEADID)
	}
	if kem.ID() != v.KEMID || kdf.ID() != v.KDFID || aead.ID() != v.AEADID {
		t.Fatalf("secretseal's suite is %#04x/%#04x/%#04x, the vector's %#04x/%#04x/%#04x",
			kem.ID(), kdf.ID(), aead.ID(), v.KEMID, v.KDFID, v.AEADID)
	}
	if kem.ID() != KEMID {
		t.Errorf("KEMID = %#04x, the suite's KEM is %#04x", KEMID, kem.ID())
	}
	sk, err := kem.DeriveKeyPair(unhex(t, v.IKMR))
	if err != nil {
		t.Fatal(err)
	}
	seed, err := sk.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(seed, unhex(t, v.SKRm)) {
		t.Error("DeriveKeyPair(ikmR) is not skRm")
	}
	if pk := sk.PublicKey().Bytes(); len(pk) != PublicKeySize || !bytes.Equal(pk, unhex(t, v.PKRm)) {
		t.Errorf("the derived public key (%d bytes) is not pkRm", len(pk))
	}
	enc := unhex(t, v.Enc)
	if len(enc) != EncSize {
		t.Fatalf("enc is %d bytes, want %d", len(enc), EncSize)
	}
	r, err := hpke.NewRecipient(enc, sk, kdf, aead, unhex(t, v.Info))
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Encryptions) != 10 {
		t.Fatalf("the vector has %d encryptions, want 10", len(v.Encryptions))
	}
	for i, e := range v.Encryptions {
		pt, err := r.Open(unhex(t, e.AAD), unhex(t, e.CT))
		if err != nil {
			t.Fatalf("encryption %d: %v", i, err)
		}
		if !bytes.Equal(pt, unhex(t, e.PT)) {
			t.Fatalf("encryption %d opened to %x, want %s", i, pt, e.PT)
		}
	}
	// OpenSuite, which Open and CME2 share, opens the first encryption
	// (sequence 0, the only one an envelope uses) with a key from skRm.
	priv, err := NewPrivateKey(unhex(t, v.SKRm))
	if err != nil {
		t.Fatal(err)
	}
	first := v.Encryptions[0]
	pt, err := OpenSuite(priv, unhex(t, v.Info), unhex(t, first.AAD), enc, unhex(t, first.CT))
	if err != nil || !bytes.Equal(pt, unhex(t, first.PT)) {
		t.Errorf("OpenSuite of encryption 0 = (%x, %v), want %s", pt, err, first.PT)
	}
}
