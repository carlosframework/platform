package signin

import (
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
)

// voucherLabel separates the voucher from the mesh key's other MACs (the
// forwarded-for proof, "carlos-forwarded-for\n", and the hop MAC).
const voucherLabel = "carlos-signin-voucher v1\n"

// NewKeyPair makes the key leg's P-256 pair: sk stays in the tx cookie, pk
// (base64url of the uncompressed point) goes to the console.
func NewKeyPair() (*ecdh.PrivateKey, string, error) {
	sk, err := ecdh.P256().GenerateKey(randReader)
	if err != nil {
		return nil, "", err
	}
	return sk, base64.RawURLEncoding.EncodeToString(sk.PublicKey().Bytes()), nil
}

// ParsePublicKey reads pk: canonical base64url of an uncompressed P-256
// point on the curve.
func ParsePublicKey(pk string) (*ecdh.PublicKey, error) {
	b, err := b64url.DecodeString(pk)
	if err != nil || len(b) != 65 {
		return nil, errors.New("signin: pk shape")
	}
	pub, err := ecdh.P256().NewPublicKey(b)
	if err != nil {
		return nil, errors.New("signin: pk is not a P-256 point")
	}
	return pub, nil
}

// NewState returns 16 random bytes, hex.
func NewState() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// ValidState reports whether s is 16 bytes, lower-case hex.
func ValidState(s string) bool { return hex32Re.MatchString(s) }

func voucherFields(attempt, host, pk, state string) error {
	if !ValidAttemptID(attempt) || !validHost(host) || !ValidState(state) {
		return errors.New("signin: voucher fields")
	}
	if _, err := ParsePublicKey(pk); err != nil {
		return err
	}
	return nil
}

func voucherMAC(key []byte, attempt, host, pk, state string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(voucherLabel + attempt + "\n" + host + "\n" + pk + "\n" + state))
	return m.Sum(nil)
}

// MakeVoucher is V (spec §3.4) under the edge's mesh signing key. host is
// the normalised request host. No field can hold "\n": each is checked
// against its shape first.
func MakeVoucher(meshKey []byte, attempt, host, pk, state string) (string, error) {
	if !UsableKey(meshKey) {
		return "", errors.New("signin: no mesh key")
	}
	if err := voucherFields(attempt, host, pk, state); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(voucherMAC(meshKey, attempt, host, pk, state)), nil
}

// VerifyVoucher checks v under the mesh key, current or next (a rotation
// needs no cutover), in constant time. A key shorter than 32 bytes is
// skipped.
func VerifyVoucher(current, next []byte, attempt, host, pk, state, v string) bool {
	if voucherFields(attempt, host, pk, state) != nil {
		return false
	}
	got, err := b64url.DecodeString(v)
	if err != nil || len(got) != sha256.Size {
		return false
	}
	ok := false
	for _, k := range [][]byte{current, next} {
		if UsableKey(k) && hmac.Equal(got, voucherMAC(k, attempt, host, pk, state)) {
			ok = true
		}
	}
	return ok
}
