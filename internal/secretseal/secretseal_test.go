package secretseal

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

var bdsShop = Binding{Account: "bds", App: "shop"}

func testKey(t *testing.T) *PrivateKey {
	t.Helper()
	priv, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

// sealRaw seals plaintext for b and returns the decoded envelope.
func sealRaw(t *testing.T, pub *PublicKey, b Binding, plaintext []byte) []byte {
	t.Helper()
	wire, err := Seal(pub, b, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(wire)
	if err != nil {
		t.Fatalf("Seal's output is not standard base64: %v", err)
	}
	return raw
}

func TestSealOpenRoundTrip(t *testing.T) {
	priv := testKey(t)
	for _, p := range [][]byte{{}, []byte("x"), bytes.Repeat([]byte{0xa5}, 64<<10)} {
		raw := sealRaw(t, priv.PublicKey(), bdsShop, p)
		if len(raw) != MinLen+len(p) {
			t.Errorf("a %d-byte plaintext sealed to %d bytes, want %d", len(p), len(raw), MinLen+len(p))
		}
		if !bytes.HasPrefix(raw, []byte(Prefix)) {
			t.Errorf("the envelope starts %q, want %q", raw[:4], Prefix)
		}
		got, err := Open(priv, bdsShop, raw)
		if err != nil {
			t.Fatalf("Open of a %d-byte plaintext: %v", len(p), err)
		}
		if !bytes.Equal(got, p) {
			t.Errorf("Open of a %d-byte plaintext returned %d different bytes", len(p), len(got))
		}
	}
}

func TestOpenRefusesAnotherBinding(t *testing.T) {
	priv := testKey(t)
	raw := sealRaw(t, priv.PublicKey(), bdsShop, []byte("secret"))
	for _, b := range []Binding{{Account: "bds", App: "other"}, {Account: "bdx", App: "shop"}} {
		got, err := Open(priv, b, raw)
		if !errors.Is(err, ErrOpen) {
			t.Errorf("Open of bds/shop's envelope as %s/%s: err = %v, want ErrOpen", b.Account, b.App, err)
		}
		if got != nil {
			t.Errorf("Open as %s/%s returned a plaintext beside its error", b.Account, b.App)
		}
	}
}

func TestOpenRefusesAnotherKey(t *testing.T) {
	priv := testKey(t)
	raw := sealRaw(t, priv.PublicKey(), bdsShop, []byte("secret"))
	if _, err := Open(testKey(t), bdsShop, raw); !errors.Is(err, ErrOpen) {
		t.Errorf("Open with another key: err = %v, want ErrOpen", err)
	}
	if _, err := Open(nil, bdsShop, raw); !errors.Is(err, ErrKey) {
		t.Errorf("Open with a nil key: err = %v, want ErrKey", err)
	}
	if _, err := Open(&PrivateKey{}, bdsShop, raw); !errors.Is(err, ErrKey) {
		t.Errorf("Open with a zero key: err = %v, want ErrKey", err)
	}
	if _, err := OpenSuite(nil, nil, nil, raw[4:4+EncSize], raw[4+EncSize:]); !errors.Is(err, ErrKey) {
		t.Errorf("OpenSuite with a nil key: err = %v, want ErrKey", err)
	}
	if _, err := Seal(nil, bdsShop, []byte("x")); !errors.Is(err, ErrKey) {
		t.Errorf("Seal to a nil key: err = %v, want ErrKey", err)
	}
	if _, _, err := SealSuite(&PublicKey{}, nil, nil, []byte("x")); !errors.Is(err, ErrKey) {
		t.Errorf("SealSuite to a zero key: err = %v, want ErrKey", err)
	}
}

func TestOpenTerminalOnDamage(t *testing.T) {
	priv := testKey(t)
	raw := sealRaw(t, priv.PublicKey(), bdsShop, []byte("secret"))
	flips := map[string]int{
		"the ML-KEM part of enc": 4 + 100,
		"the P-384 part of enc":  4 + mlkemCiphertextSize + 10,
		"the ciphertext":         4 + EncSize,
		"the tag":                len(raw) - 1,
	}
	for name, at := range flips {
		damaged := bytes.Clone(raw)
		damaged[at] ^= 0x01
		got, err := Open(priv, bdsShop, damaged)
		if err == nil || got != nil {
			t.Errorf("one flipped byte in %s: Open = (%d bytes, %v), want an error and no plaintext", name, len(got), err)
		}
	}
	relabelled := append([]byte("CSB2"), raw[4:]...)
	if _, err := Open(priv, bdsShop, relabelled); !errors.Is(err, ErrNotCSB3) {
		t.Errorf("a CSB2 prefix: err = %v, want ErrNotCSB3", err)
	}
	if _, err := Open(priv, bdsShop, raw[:MinLen-1]); !errors.Is(err, ErrShort) {
		t.Errorf("MinLen-1 bytes: err = %v, want ErrShort", err)
	}
	for _, short := range [][]byte{nil, []byte("CS"), []byte(Prefix)} {
		if _, err := Open(priv, bdsShop, short); err == nil {
			t.Errorf("Open(%q) succeeded", short)
		}
	}
}

func TestCheck(t *testing.T) {
	pub := testKey(t).PublicKey()
	x := sealRaw(t, pub, bdsShop, []byte("x"))
	if err := Check(x); err != nil {
		t.Errorf("Check of a sealed \"x\": %v", err)
	}
	if err := Check(sealRaw(t, pub, bdsShop, nil)); !errors.Is(err, ErrEmptyValue) {
		t.Errorf("Check of a sealed empty value: err = %v, want ErrEmptyValue", err)
	}
	if err := Check(x[:MinLen-1]); !errors.Is(err, ErrShort) {
		t.Errorf("Check of MinLen-1 bytes: err = %v, want ErrShort", err)
	}
	zeroed := bytes.Clone(x)
	clear(zeroed[4+mlkemCiphertextSize : 4+EncSize])
	if err := Check(zeroed); !errors.Is(err, ErrNoEncapsulatedKey) {
		t.Errorf("Check with a zeroed P-384 point: err = %v, want ErrNoEncapsulatedKey", err)
	}
	if err := Check(append([]byte("CSB2"), x[4:]...)); !errors.Is(err, ErrNotCSB3) {
		t.Errorf("Check of a CSB2 prefix: err = %v, want ErrNotCSB3", err)
	}
}

func TestKeyEncoding(t *testing.T) {
	priv := testKey(t)
	seed := priv.Seed()
	if len(seed) != SeedSize {
		t.Fatalf("Seed() is %d bytes, want %d", len(seed), SeedSize)
	}
	b64 := base64.StdEncoding.EncodeToString(seed)
	again, err := ParsePrivateKey(" " + b64 + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again.Seed(), seed) {
		t.Error("ParsePrivateKey did not round-trip Seed()")
	}
	if !bytes.Equal(again.PublicKey().Bytes(), priv.PublicKey().Bytes()) {
		t.Error("the same seed gave another public key")
	}
	for name, in := range map[string]string{
		"31-byte seed": base64.StdEncoding.EncodeToString(seed[:31]),
		"33-byte seed": base64.StdEncoding.EncodeToString(append(bytes.Clone(seed), 0)),
		"bad base64":   "not!base64?" + b64,
	} {
		_, err := ParsePrivateKey(in)
		if !errors.Is(err, ErrKey) {
			t.Errorf("ParsePrivateKey of a %s: err = %v, want ErrKey", name, err)
			continue
		}
		if strings.Contains(err.Error(), strings.TrimSpace(in)) || strings.Contains(err.Error(), b64) {
			t.Errorf("ParsePrivateKey of a %s: the error %q carries the input", name, err)
		}
	}
	if _, err := NewPrivateKey(make([]byte, 31)); !errors.Is(err, ErrKey) {
		t.Errorf("NewPrivateKey of 31 bytes: err = %v, want ErrKey", err)
	}

	pub := priv.PublicKey()
	if n := len(pub.Bytes()); n != PublicKeySize {
		t.Fatalf("PublicKey().Bytes() is %d bytes, want %d", n, PublicKeySize)
	}
	parsed, err := ParsePublicKey("\t" + pub.Base64() + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(parsed.Bytes(), pub.Bytes()) || parsed.Fingerprint() != pub.Fingerprint() {
		t.Error("ParsePublicKey did not round-trip Base64()")
	}
	for _, raw := range [][]byte{pub.Bytes()[:PublicKeySize-1], append(pub.Bytes(), 0)} {
		if _, err := ParsePublicKey(base64.StdEncoding.EncodeToString(raw)); !errors.Is(err, ErrKey) {
			t.Errorf("ParsePublicKey of %d bytes: err = %v, want ErrKey", len(raw), err)
		}
	}
	if _, err := ParsePublicKey("not!base64?"); !errors.Is(err, ErrKey) {
		t.Errorf("ParsePublicKey of bad base64: err = %v, want ErrKey", err)
	}
	// Bytes hands out a copy: changing it changes neither the key nor its
	// fingerprint.
	b := pub.Bytes()
	b[0] ^= 0xff
	if bytes.Equal(b, pub.Bytes()) {
		t.Error("PublicKey.Bytes returned the key's own slice")
	}
	s := priv.Seed()
	s[0] ^= 0xff
	if bytes.Equal(s, priv.Seed()) {
		t.Error("PrivateKey.Seed returned the key's own slice")
	}
}

func TestFingerprint(t *testing.T) {
	pub := testKey(t).PublicKey()
	sum := sha256.Sum256(append([]byte("carlos-secrets-kem-v3"), pub.Bytes()...))
	want := "sha256:" + hex.EncodeToString(sum[:])
	if got := pub.Fingerprint(); got != want {
		t.Errorf("Fingerprint() = %s, want %s", got, want)
	}
	bare := sha256.Sum256(pub.Bytes())
	if pub.Fingerprint() == "sha256:"+hex.EncodeToString(bare[:]) {
		t.Error("Fingerprint() is the bare sha256 of the key, without its label")
	}
	if !ValidFingerprint(want) {
		t.Errorf("ValidFingerprint(%s) = false", want)
	}
	hexpart := strings.TrimPrefix(want, "sha256:")
	for _, bad := range []string{
		"",
		"sha256:",
		"sha256:" + strings.ToUpper(hexpart),
		"SHA256:" + hexpart,
		"sha256:" + hexpart[:63],
		"sha256:" + hexpart + "0",
		"sha256:" + strings.Repeat("g", 64),
		"sha256: " + hexpart[1:],
		"md5:" + hexpart,
		hexpart,
	} {
		if ValidFingerprint(bad) {
			t.Errorf("ValidFingerprint(%q) = true", bad)
		}
	}
}

func TestAADLayout(t *testing.T) {
	pub := testKey(t).PublicKey()
	fp := pub.fingerprint()
	want := "00000004" + "43534233" + "00000003" + "626473" + "00000004" + "73686f70" + "00000020" + hex.EncodeToString(fp[:])
	if got := hex.EncodeToString(aad(bdsShop, fp)); got != want {
		t.Errorf("aad(bds, shop, fp) =\n%s\nwant\n%s", got, want)
	}
	if got, want := hex.EncodeToString([]byte(info)), "6361726c6f732d736563726574732d76330051"; got != want {
		t.Errorf("info = %s, want %s", got, want)
	}
}

func TestSealRefusesEmptyBinding(t *testing.T) {
	priv := testKey(t)
	raw := sealRaw(t, priv.PublicKey(), bdsShop, []byte("x"))
	for _, b := range []Binding{{Account: "", App: "shop"}, {Account: "bds", App: ""}, {}} {
		if _, err := Seal(priv.PublicKey(), b, []byte("x")); !errors.Is(err, ErrBinding) {
			t.Errorf("Seal for %q/%q: err = %v, want ErrBinding", b.Account, b.App, err)
		}
		if _, err := Open(priv, b, raw); !errors.Is(err, ErrBinding) {
			t.Errorf("Open for %q/%q: err = %v, want ErrBinding", b.Account, b.App, err)
		}
	}
}
