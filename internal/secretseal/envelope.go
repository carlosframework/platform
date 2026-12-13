package secretseal

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
)

// info is the HPKE info of every CSB3 envelope: "carlos-secrets-v3" and the
// KEM id, big-endian. It differs from v1's and v2's HKDF info, so no
// envelope of another version derives the same keys.
const info = "carlos-secrets-v3\x00\x51"

// aad is what a CSB3 envelope authenticates beside its plaintext: the
// prefix, the account, the app and the recipient's 32-byte KEM
// fingerprint, each with a big-endian uint32 length in front, the scheme of
// appconfig's v2 binding. The lengths keep any two bindings from encoding
// the same; the fingerprint ties the envelope to the key it was sealed to.
func aad(b Binding, fp [sha256.Size]byte) []byte {
	var out []byte
	for _, f := range [][]byte{[]byte(Prefix), []byte(b.Account), []byte(b.App), fp[:]} {
		out = binary.BigEndian.AppendUint32(out, uint32(len(f)))
		out = append(out, f...)
	}
	return out
}

// Seal seals plaintext to pub for b and returns the envelope in its wire
// form, base64 of Prefix || enc || ciphertext.
func Seal(pub *PublicKey, b Binding, plaintext []byte) (string, error) {
	if pub == nil || pub.k == nil {
		return "", ErrKey
	}
	if b.Account == "" || b.App == "" {
		return "", ErrBinding
	}
	enc, ct, err := SealSuite(pub, []byte(info), aad(b, pub.fingerprint()), plaintext)
	if err != nil {
		return "", err
	}
	raw := make([]byte, 0, len(Prefix)+len(enc)+len(ct))
	raw = append(append(append(raw, Prefix...), enc...), ct...)
	return base64.StdEncoding.EncodeToString(raw), nil
}

// Open opens a CSB3 envelope for b. raw is the decoded envelope, prefix
// included. Every failure after the prefix and length checks is ErrOpen:
// the envelope is refused, never read as another version.
func Open(priv *PrivateKey, b Binding, raw []byte) ([]byte, error) {
	if priv == nil || priv.k == nil {
		return nil, ErrKey
	}
	if b.Account == "" || b.App == "" {
		return nil, ErrBinding
	}
	if !bytes.HasPrefix(raw, []byte(Prefix)) {
		return nil, ErrNotCSB3
	}
	if len(raw) < MinLen {
		return nil, ErrShort
	}
	body := raw[len(Prefix):]
	return OpenSuite(priv, []byte(info), aad(b, priv.pub.fingerprint()), body[:EncSize], body[EncSize:])
}

// Check is the structure a CSB3 envelope must have, without a key: the
// prefix, the length, a valid P-384 point in the encapsulated key and a
// non-empty value. An envelope that passes may still not open.
func Check(raw []byte) error {
	if !bytes.HasPrefix(raw, []byte(Prefix)) {
		return ErrNotCSB3
	}
	if len(raw) < MinLen {
		return ErrShort
	}
	point := raw[len(Prefix)+mlkemCiphertextSize : len(Prefix)+EncSize]
	if _, err := ecdh.P384().NewPublicKey(point); err != nil {
		return ErrNoEncapsulatedKey
	}
	if len(raw) == MinLen {
		return ErrEmptyValue
	}
	return nil
}

// SealSuite seals plaintext to pub with the CSB3 suite under the caller's
// info and aad, with a fresh HPKE context, and returns the encapsulated key
// and the ciphertext. Seal and CME2 are built on it; it is guarded like
// every sealing function (internal/console's seal guard).
func SealSuite(pub *PublicKey, info, aad, plaintext []byte) (enc, ct []byte, err error) {
	if pub == nil || pub.k == nil {
		return nil, nil, ErrKey
	}
	enc, s, err := hpke.NewSender(pub.k, kdf, aead, info)
	if err != nil {
		return nil, nil, err
	}
	ct, err = s.Seal(aad, plaintext)
	if err != nil {
		return nil, nil, err
	}
	return enc, ct, nil
}

// OpenSuite opens what SealSuite sealed. Any refusal by HPKE or the AEAD is
// ErrOpen, with no detail: HPKE cannot say which input was wrong.
func OpenSuite(priv *PrivateKey, info, aad, enc, ct []byte) ([]byte, error) {
	if priv == nil || priv.k == nil {
		return nil, ErrKey
	}
	r, err := hpke.NewRecipient(enc, priv.k, kdf, aead, info)
	if err != nil {
		return nil, ErrOpen
	}
	pt, err := r.Open(aad, ct)
	if err != nil {
		return nil, ErrOpen
	}
	return pt, nil
}
