// Envelope format and key handling for per-app secrets: ECDH-P256 ephemeral
// -> HKDF-SHA256 -> AES-256-GCM, wire shape ephPub(65) || nonce(12) ||
// ciphertext, base64-encoded for storage in a Manifest Var's Envelope
// field. Mirrors the shape the framework's crypto core plans for its own
// Seal/Open (docs/superpowers/specs/2026-08-01-carlos-framework-design.md
// §6), reimplemented natively here since platform cannot import the
// framework repo (platform is the substrate the framework builds on).
//
// Key sensitivity is the MIRROR IMAGE of CARLOS_RELEASE_KEY's: there, the
// private half stays off every host and only the public half is
// fleet-wide; here, the private half (CARLOS_SECRETS_KEY) must reach every
// host that decrypts, and the public half (CARLOS_SECRETS_PUBKEY) is the
// one safe to hold widely — it can only encrypt, never decrypt.
package appconfig

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/hkdf"
)

// randReader is a var so tests can inject determinism for golden vectors.
var randReader io.Reader = rand.Reader

// hkdfInfo domain-separates this derivation from any other use of the same
// shared secret, the same convention the framework crypto core's Sign
// context strings use for its own purposes.
const hkdfInfo = "carlos-secrets-v1"

const (
	ephLen   = 65 // uncompressed P-256 point
	nonceLen = 12
)

// GenerateKey mints a fresh P-256 ECDH pair: the base64 private key (the
// operator's secret — must reach every host's host.env as
// CARLOS_SECRETS_KEY) and the base64 public key (CARLOS_SECRETS_PUBKEY,
// safe to hold widely).
func GenerateKey() (privB64, pubB64 string, err error) {
	priv, err := ecdh.P256().GenerateKey(randReader)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(priv.Bytes()),
		base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()), nil
}

// ParsePrivateKey turns a base64 P-256 scalar — from CARLOS_SECRETS_KEY —
// into the decryption key. src only names the origin in the error.
func ParsePrivateKey(b64, src string) (*ecdh.PrivateKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("%s: invalid base64: %w", src, err)
	}
	k, err := ecdh.P256().NewPrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src, err)
	}
	return k, nil
}

// ParsePublicKey turns a base64 P-256 point — from CARLOS_SECRETS_PUBKEY —
// into the encryption key.
func ParsePublicKey(b64, src string) (*ecdh.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("%s: invalid base64: %w", src, err)
	}
	k, err := ecdh.P256().NewPublicKey(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src, err)
	}
	return k, nil
}

// Seal encrypts plaintext for pub with a fresh ephemeral key and nonce.
func Seal(pub *ecdh.PublicKey, plaintext []byte) (string, error) {
	eph, err := ecdh.P256().GenerateKey(randReader)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, nonceLen)
	if _, err := io.ReadFull(randReader, nonce); err != nil {
		return "", err
	}
	return sealWith(eph, nonce, pub, plaintext)
}

// sealWith is Seal with the ephemeral key and nonce supplied — the seam the
// golden-vector test uses for a deterministic envelope.
func sealWith(eph *ecdh.PrivateKey, nonce []byte, pub *ecdh.PublicKey, plaintext []byte) (string, error) {
	shared, err := eph.ECDH(pub)
	if err != nil {
		return "", err
	}
	gcm, err := gcmFor(shared)
	if err != nil {
		return "", err
	}
	ciphertext := gcm.Seal(nil, nonce, plaintext, nil)
	out := make([]byte, 0, ephLen+nonceLen+len(ciphertext))
	out = append(out, eph.PublicKey().Bytes()...)
	out = append(out, nonce...)
	out = append(out, ciphertext...)
	return base64.StdEncoding.EncodeToString(out), nil
}

// Open decrypts an envelope Seal produced, using priv.
func Open(priv *ecdh.PrivateKey, envelopeB64 string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(envelopeB64)
	if err != nil {
		return nil, fmt.Errorf("envelope: invalid base64: %w", err)
	}
	if len(raw) < ephLen+nonceLen {
		return nil, errors.New("envelope: too short")
	}
	ephPub, err := ecdh.P256().NewPublicKey(raw[:ephLen])
	if err != nil {
		return nil, fmt.Errorf("envelope: %w", err)
	}
	nonce := raw[ephLen : ephLen+nonceLen]
	ciphertext := raw[ephLen+nonceLen:]
	shared, err := priv.ECDH(ephPub)
	if err != nil {
		return nil, fmt.Errorf("envelope: %w", err)
	}
	gcm, err := gcmFor(shared)
	if err != nil {
		return nil, err
	}
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("envelope: decryption failed: %w", err)
	}
	return plaintext, nil
}

// CheckEnvelope structurally validates a sealed envelope WITHOUT any key
// material: it base64 decodes, the ephemeral point parses, and there is room
// for a nonce and a GCM tag. The console door runs this at SET time for the
// same reason applyAt runs ValidVarValue then — a garbage envelope accepted
// now would stall the app's WHOLE config at render time, hours later, on
// every host, and out of sight of whoever pasted it.
//
// It cannot prove decryptability: only the box holding CARLOS_SECRETS_KEY
// can do that, and by design the console never holds it. What it proves is
// the shape Open would not reject outright — the cheap half of Open's own
// preamble, minus the ECDH. Errors name the defect and NEVER echo the
// envelope: it is someone's ciphertext, and this function's callers put its
// error text into HTTP responses and logs.
func CheckEnvelope(envelopeB64 string) error {
	raw, err := base64.StdEncoding.DecodeString(envelopeB64)
	if err != nil {
		return errors.New("envelope is not valid base64")
	}
	// 16: the GCM tag, which is present even for empty plaintext — so this
	// is the length of the shortest envelope Seal can produce, not an
	// arbitrary floor.
	const minLen = ephLen + nonceLen + 16
	if len(raw) < minLen {
		return fmt.Errorf("envelope too short (%d bytes, want at least %d)", len(raw), minLen)
	}
	if _, err := ecdh.P256().NewPublicKey(raw[:ephLen]); err != nil {
		return errors.New("envelope has no valid ephemeral key")
	}
	return nil
}

// gcmFor derives the AES-256-GCM cipher an ECDH shared secret drives.
func gcmFor(shared []byte) (cipher.AEAD, error) {
	r := hkdf.New(sha256.New, shared, nil, []byte(hkdfInfo))
	key := make([]byte, 32)
	if _, err := io.ReadFull(r, key); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
