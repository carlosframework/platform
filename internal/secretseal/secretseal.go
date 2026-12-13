// Package secretseal is the CSB3 secrets envelope: HPKE (RFC 9180, Go's
// crypto/hpke) with the hybrid KEM MLKEM1024-P384 from draft-ietf-hpke-pq,
// HKDF-SHA384 and AES-256-GCM, in base mode (PQ secrets envelope spec,
// docs/superpowers/specs/2026-12-06-pq-secrets-envelope-design.md,
// decisions 1-4). The suite is described as "CNSA-grade components" and as
// nothing stronger.
//
//	wire = base64(StdEncoding)("CSB3" || enc(1665) || ciphertext)
//
// One suite per envelope version and no suite id on the wire: a reader
// dispatches on the exact prefix, and a CSB3 envelope that fails its
// length rule or its AEAD is a terminal error, never retried as another
// version. Each envelope has its own HPKE context (sequence 0), with info
// "carlos-secrets-v3" || KEM id and an AAD that binds the account, the app
// and the recipient's KEM fingerprint.
//
// The package imports only the standard library so that every writer can
// build it: the box, the CLI, the console and the console's browser form
// (js/wasm, which .amadan/checks/wasm builds). It checks only that a
// binding is non-empty; callers validate account and app names before they
// get here. A private key is a 32-byte seed (CARLOS_SECRETS_KEM_KEY, base64);
// the public key is 1665 bytes (CARLOS_SECRETS_KEM_PUBKEY, base64).
package secretseal

import (
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const (
	// Prefix starts every CSB3 envelope.
	Prefix = "CSB3"
	// KEMID is MLKEM1024-P384's HPKE KEM identifier.
	KEMID uint16 = 0x0051
	// SeedSize is a private key's length: the seed both halves derive from.
	SeedSize = 32
	// PublicKeySize is an ML-KEM-1024 encapsulation key (1568) and an
	// uncompressed P-384 point (97).
	PublicKeySize = 1665
	// EncSize is the encapsulated key: an ML-KEM-1024 ciphertext (1568)
	// and an uncompressed ephemeral P-384 point (97).
	EncSize = 1665
	// TagSize is AES-256-GCM's tag.
	TagSize = 16
	// MinLen is the envelope of an empty plaintext.
	MinLen = len(Prefix) + EncSize + TagSize // 1685
)

// The parts of enc, for Check's look at the P-384 point.
const (
	mlkemCiphertextSize = 1568
	p384PointSize       = EncSize - mlkemCiphertextSize // 97
)

// fingerprintLabel domain-separates the KEM fingerprint from any other
// hash of the same public key (the P-256 key's fingerprint is a bare
// sha256 of its bytes).
const fingerprintLabel = "carlos-secrets-kem-v3"

// The suite, in one place; the draft-ietf-hpke-pq vector test reads these.
var (
	kem  = hpke.MLKEM1024P384()
	kdf  = hpke.HKDFSHA384()
	aead = hpke.AES256GCM()
)

var (
	// ErrKey is a key that does not parse, or a nil key. Its text never
	// carries the key.
	ErrKey = errors.New("secretseal: invalid KEM key")
	// ErrNotCSB3 is bytes that do not start with Prefix.
	ErrNotCSB3 = errors.New("secretseal: not a CSB3 envelope")
	// ErrShort is a CSB3 envelope shorter than MinLen.
	ErrShort = errors.New("secretseal: CSB3 envelope too short")
	// ErrEmptyValue is a CSB3 envelope of exactly MinLen: it seals an
	// empty value.
	ErrEmptyValue = errors.New("secretseal: CSB3 envelope seals an empty value")
	// ErrNoEncapsulatedKey is a CSB3 envelope whose encapsulated key's
	// P-384 part is not a valid point.
	ErrNoEncapsulatedKey = errors.New("secretseal: CSB3 envelope has no valid encapsulated key")
	// ErrOpen is HPKE or AEAD refusing an envelope. HPKE cannot say
	// whether the key, the binding or the bytes were wrong, so neither
	// does this.
	ErrOpen = errors.New("secretseal: CSB3 envelope does not open with this key and binding")
	// ErrBinding is a binding with an empty account or app.
	ErrBinding = errors.New("secretseal: binding needs an account and an app")
)

// PublicKey is a deployment's KEM public key: it seals, never opens.
type PublicKey struct {
	k   hpke.PublicKey
	raw []byte
	fp  [sha256.Size]byte
}

// PrivateKey is a deployment's KEM private key, kept as its seed.
type PrivateKey struct {
	k    hpke.PrivateKey
	seed []byte
	pub  *PublicKey
}

// Binding names the config an envelope belongs to: the account and the app,
// as appconfig's v2 binding does.
type Binding struct {
	Account string
	App     string
}

// GenerateKey mints a fresh private key from crypto/rand.
func GenerateKey() (*PrivateKey, error) {
	k, err := kem.GenerateKey()
	if err != nil {
		return nil, err
	}
	seed, err := k.Bytes()
	if err != nil {
		return nil, err
	}
	return NewPrivateKey(seed)
}

// NewPrivateKey is the private key a 32-byte seed derives.
func NewPrivateKey(seed []byte) (*PrivateKey, error) {
	if len(seed) != SeedSize {
		return nil, fmt.Errorf("%w: a private key is a %d-byte seed, got %d bytes", ErrKey, SeedSize, len(seed))
	}
	k, err := kem.NewPrivateKey(seed)
	if err != nil {
		return nil, fmt.Errorf("%w: the seed does not derive a key", ErrKey)
	}
	pub, err := newPublicKey(k.PublicKey())
	if err != nil {
		return nil, err
	}
	return &PrivateKey{k: k, seed: append([]byte(nil), seed...), pub: pub}, nil
}

// ParsePrivateKey is NewPrivateKey of a base64 (StdEncoding) seed, as
// CARLOS_SECRETS_KEM_KEY holds it; surrounding space is ignored.
func ParsePrivateKey(b64 string) (*PrivateKey, error) {
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("%w: the private key is not standard base64", ErrKey)
	}
	return NewPrivateKey(seed)
}

// Seed is a copy of the key's 32-byte seed.
func (k *PrivateKey) Seed() []byte {
	return append([]byte(nil), k.seed...)
}

// PublicKey is the key's public half.
func (k *PrivateKey) PublicKey() *PublicKey {
	return k.pub
}

// NewPublicKey parses a 1665-byte public key.
func NewPublicKey(raw []byte) (*PublicKey, error) {
	if len(raw) != PublicKeySize {
		return nil, fmt.Errorf("%w: a public key is %d bytes, got %d", ErrKey, PublicKeySize, len(raw))
	}
	k, err := kem.NewPublicKey(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: the public key does not parse", ErrKey)
	}
	return newPublicKey(k)
}

// ParsePublicKey is NewPublicKey of base64 (StdEncoding), as
// CARLOS_SECRETS_KEM_PUBKEY holds it; surrounding space is ignored.
func ParsePublicKey(b64 string) (*PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("%w: the public key is not standard base64", ErrKey)
	}
	return NewPublicKey(raw)
}

func newPublicKey(k hpke.PublicKey) (*PublicKey, error) {
	raw := k.Bytes()
	if len(raw) != PublicKeySize {
		return nil, fmt.Errorf("%w: a public key is %d bytes, got %d", ErrKey, PublicKeySize, len(raw))
	}
	h := sha256.New()
	h.Write([]byte(fingerprintLabel))
	h.Write(raw)
	p := &PublicKey{k: k, raw: raw}
	h.Sum(p.fp[:0])
	return p, nil
}

// Bytes is a copy of the key's 1665 bytes.
func (p *PublicKey) Bytes() []byte {
	return append([]byte(nil), p.raw...)
}

// Base64 is the key in standard base64, as CARLOS_SECRETS_KEM_PUBKEY holds
// it.
func (p *PublicKey) Base64() string {
	return base64.StdEncoding.EncodeToString(p.raw)
}

// Fingerprint names the key without revealing it: "sha256:" and the
// lowercase hex of sha256("carlos-secrets-kem-v3" || the key's bytes).
func (p *PublicKey) Fingerprint() string {
	return "sha256:" + hex.EncodeToString(p.fp[:])
}

// fingerprint is Fingerprint's 32 raw bytes, which the AAD carries.
func (p *PublicKey) fingerprint() [sha256.Size]byte {
	return p.fp
}

// ValidFingerprint reports whether s is "sha256:" and exactly 64 lowercase
// hex digits, the form Fingerprint writes.
func ValidFingerprint(s string) bool {
	h, ok := strings.CutPrefix(s, "sha256:")
	if !ok || len(h) != 2*sha256.Size {
		return false
	}
	for _, c := range h {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
