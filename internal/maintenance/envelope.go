// Package maintenance holds the private parts of a maintenance operation:
// the CMI1 input frame, result capture, and the CME2 envelope that seals
// private input, output or an environment snapshot for one recipient and
// one operation binding.
//
//	wire = base64(StdEncoding)("CME2" || enc(1665) || ciphertext)
//
// CME2 is HPKE base mode with the suite internal/secretseal uses for CSB3:
// MLKEM1024-P384 (KEM 0x0051), HKDF-SHA384 and AES-256-GCM, through
// secretseal.SealSuite and secretseal.OpenSuite (PQ secrets envelope spec,
// decision 5). Its own info and AAD keep it from opening as a secret.
package maintenance

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"

	"github.com/carlosframework/platform/internal/secretseal"
)

const (
	EnvelopeVersion uint32 = 2
	// MaxEnvelopePlaintext bounds the crypto allocation. Request/result parsers
	// impose their smaller operation-specific limits before execution.
	MaxEnvelopePlaintext = 1 << 20
	envelopePrefix       = "CME2"
	// envelopeOverhead is what CME2 adds to a plaintext: the prefix, the
	// encapsulated key and the AEAD tag (4 + 1665 + 16 = 1685). Open's length
	// rule and OpenResult's encoded ceiling both use it, and nothing else
	// states it.
	envelopeOverhead = len(envelopePrefix) + secretseal.EncSize + secretseal.TagSize
)

// envelopeInfo is every CME2 envelope's HPKE info: "carlos-maintenance-v2"
// and MLKEM1024-P384's KEM id, big-endian. It is not CSB3's info, so the two
// envelopes never derive the same keys.
var envelopeInfo = append([]byte("carlos-maintenance-v2"), 0x00, 0x51)

type Direction string

const (
	DirectionInput       Direction = "input"
	DirectionResult      Direction = "result"
	DirectionEnvironment Direction = "environment"
)

var ErrEnvelope = errors.New("maintenance: invalid private envelope")

// Binding authenticates identifiers already validated by the request handler.
// It does not establish ownership or authorize an operation.
type Binding struct {
	Version   uint32
	Direction Direction
	Account   string
	App       string
	Host      string
	RequestID string
	AttemptID string
	Recipient string
}

// RecipientFingerprint names the KEM public key that can open the envelope:
// the lowercase hex of sha256 over the key's 1665 bytes, CME1's rule on the
// new key. It is not secretseal's labelled Fingerprint.
func RecipientFingerprint(pub *secretseal.PublicKey) (string, error) {
	if pub == nil {
		return "", ErrEnvelope
	}
	raw := pub.Bytes()
	if len(raw) != secretseal.PublicKeySize {
		return "", ErrEnvelope
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func appendField(dst []byte, field []byte) []byte {
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(field)))
	return append(dst, field...)
}
func bindingAAD(b Binding, pub *secretseal.PublicKey) ([]byte, error) {
	fingerprint, err := RecipientFingerprint(pub)
	if err != nil || b.Version != EnvelopeVersion || b.Recipient != fingerprint {
		return nil, ErrEnvelope
	}
	if b.Direction != DirectionInput && b.Direction != DirectionResult && b.Direction != DirectionEnvironment {
		return nil, ErrEnvelope
	}
	fields := []struct {
		s   string
		max int
	}{{b.Account, 64}, {b.App, 64}, {b.Host, 253}, {b.RequestID, 64}, {b.AttemptID, 64}}
	for _, f := range fields {
		if len(f.s) == 0 || len(f.s) > f.max {
			return nil, ErrEnvelope
		}
		for i := range len(f.s) {
			if f.s[i] < 0x21 || f.s[i] > 0x7e {
				return nil, ErrEnvelope
			}
		}
	}
	aad := appendField(nil, []byte(envelopePrefix))
	aad = appendField(aad, binary.BigEndian.AppendUint32(nil, b.Version))
	aad = appendField(aad, []byte(b.Direction))
	for _, f := range fields {
		aad = appendField(aad, []byte(f.s))
	}
	return appendField(aad, []byte(b.Recipient)), nil
}

// Seal encrypts private input, output or an environment snapshot for one
// recipient and one immutable operation binding.
func Seal(pub *secretseal.PublicKey, b Binding, plaintext []byte) (string, error) {
	if len(plaintext) > MaxEnvelopePlaintext {
		return "", ErrEnvelope
	}
	aad, err := bindingAAD(b, pub)
	if err != nil {
		return "", ErrEnvelope
	}
	enc, ct, err := secretseal.SealSuite(pub, envelopeInfo, aad, plaintext)
	if err != nil {
		return "", ErrEnvelope
	}
	raw := make([]byte, 0, len(envelopePrefix)+len(enc)+len(ct))
	raw = append(append(append(raw, envelopePrefix...), enc...), ct...)
	return base64.StdEncoding.EncodeToString(raw), nil
}

// Open refuses changed bindings and noncanonical or oversized envelopes before
// returning plaintext. No error includes caller input or decrypted material.
func Open(priv *secretseal.PrivateKey, b Binding, envelope string) ([]byte, error) {
	if priv == nil || len(envelope) > base64.StdEncoding.EncodedLen(envelopeOverhead+MaxEnvelopePlaintext) {
		return nil, ErrEnvelope
	}
	aad, err := bindingAAD(b, priv.PublicKey())
	if err != nil {
		return nil, ErrEnvelope
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(envelope)
	if err != nil || len(raw) < envelopeOverhead || len(raw) > envelopeOverhead+MaxEnvelopePlaintext || base64.StdEncoding.EncodeToString(raw) != envelope {
		return nil, ErrEnvelope
	}
	if string(raw[:len(envelopePrefix)]) != envelopePrefix {
		return nil, ErrEnvelope
	}
	body := raw[len(envelopePrefix):]
	plaintext, err := secretseal.OpenSuite(priv, envelopeInfo, aad, body[:secretseal.EncSize], body[secretseal.EncSize:])
	if err != nil {
		return nil, ErrEnvelope
	}
	return plaintext, nil
}
