package signin

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"

	"golang.org/x/crypto/hkdf"
)

// gcmFor below is internal/appconfig's gcmFor (crypto.go) restated, ten
// lines of stdlib glue; TestSigninSealDerivationMatchesAppconfig pins that
// the two derive the same cipher for the same info.

// sealInfo is the HKDF info string of the callback box: its own, apart
// from appconfig's secret envelopes ("carlos-secrets-v1" and its bound v2).
const sealInfo = "carlos-signin-v1"

const (
	ephLen   = 65 // uncompressed P-256 point
	nonceLen = 12
	// maxSealedLen bounds the s parameter, written or read; a real box is
	// under 6 KB of base64url (a pass of at most 2 KB and a next of at most
	// MaxNext encoded).
	maxSealedLen = 8192
)

// randReader is the randomness source, a seam for tests.
var randReader io.Reader = rand.Reader

// sealedBody is the plaintext of the box (spec §3.5 step 11).
type sealedBody struct {
	P    string `json:"p"`
	Next string `json:"next"`
}

func sealAAD(attempt, state, host string) ([]byte, error) {
	if !ValidAttemptID(attempt) || !ValidState(state) || !validHost(host) {
		return nil, errors.New("signin: seal binding")
	}
	return []byte(attempt + "\n" + state + "\n" + host), nil
}

// Seal boxes {"p":pass,"next":next} to pk (the key leg's public key):
// ephemeral ECDH P-256, HKDF-SHA256 with sealInfo, AES-256-GCM, AAD =
// attempt "\n" state "\n" host. The result is base64url of
// ephemeral point || nonce || ciphertext, the layout of appconfig's
// sealWith.
func Seal(pk, attempt, state, host, pass, next string) (string, error) {
	pub, err := ParsePublicKey(pk)
	if err != nil {
		return "", err
	}
	aad, err := sealAAD(attempt, state, host)
	if err != nil {
		return "", err
	}
	if pass == "" || len(pass) > maxPassLen || next != Next(next) {
		return "", errors.New("signin: seal body")
	}
	pt, err := json.Marshal(sealedBody{P: pass, Next: next})
	if err != nil {
		return "", err
	}
	eph, err := ecdh.P256().GenerateKey(randReader)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, nonceLen)
	if _, err := io.ReadFull(randReader, nonce); err != nil {
		return "", err
	}
	s, err := sealWith(eph, nonce, pub, sealInfo, aad, pt)
	if err != nil {
		return "", err
	}
	if len(s) > maxSealedLen {
		return "", errors.New("signin: sealed box too long")
	}
	return s, nil
}

// sealWith is the sealing core with the ephemeral key, nonce and info
// supplied, the seam tests use.
func sealWith(eph *ecdh.PrivateKey, nonce []byte, pub *ecdh.PublicKey, info string, aad, plaintext []byte) (string, error) {
	shared, err := eph.ECDH(pub)
	if err != nil {
		return "", err
	}
	gcm, err := gcmFor(shared, info)
	if err != nil {
		return "", err
	}
	out := make([]byte, 0, ephLen+nonceLen+len(plaintext)+gcm.Overhead())
	out = append(out, eph.PublicKey().Bytes()...)
	out = append(out, nonce...)
	out = gcm.Seal(out, nonce, plaintext, aad)
	return base64.RawURLEncoding.EncodeToString(out), nil
}

func gcmFor(shared []byte, info string) (cipher.AEAD, error) {
	key := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, shared, nil, []byte(info)), key); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Open is the callback's read (spec §3.6): open sealed with sk and the
// binding from the tx cookie and the request host. It returns the pass
// (still to be verified) and next (already Next-clean; the caller runs
// Next again before redirecting).
func Open(sk *ecdh.PrivateKey, sealed, attempt, state, host string) (pass, next string, err error) {
	if sk == nil || sealed == "" || len(sealed) > maxSealedLen {
		return "", "", errors.New("signin: sealed length")
	}
	aad, err := sealAAD(attempt, state, host)
	if err != nil {
		return "", "", err
	}
	raw, err := b64url.DecodeString(sealed)
	if err != nil || len(raw) < ephLen+nonceLen {
		return "", "", errors.New("signin: sealed shape")
	}
	eph, err := ecdh.P256().NewPublicKey(raw[:ephLen])
	if err != nil {
		return "", "", errors.New("signin: sealed shape")
	}
	shared, err := sk.ECDH(eph)
	if err != nil {
		return "", "", errors.New("signin: sealed shape")
	}
	gcm, err := gcmFor(shared, sealInfo)
	if err != nil {
		return "", "", err
	}
	pt, err := gcm.Open(nil, raw[ephLen:ephLen+nonceLen], raw[ephLen+nonceLen:], aad)
	if err != nil {
		return "", "", errors.New("signin: sealed box does not open")
	}
	var b sealedBody
	if err := decodeCanonical(pt, &b); err != nil {
		return "", "", err
	}
	if b.P == "" || b.Next != Next(b.Next) {
		return "", "", errors.New("signin: sealed body")
	}
	return b.P, b.Next, nil
}
