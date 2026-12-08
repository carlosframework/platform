package authority

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var (
	// ErrInvalid is an object Sign refuses: its shape breaks a rule, or
	// its signed form would be over MaxWireBytes, or there is no key.
	ErrInvalid = errors.New("authority: invalid object")
	// ErrUnverifiable is a wire object the gateway refuses outright: a bad
	// signature, another domain or key, a malformed or oversized body, an
	// unknown field, a shape Sign would refuse, or a SignedAt more than
	// MaxClockSkew ahead.
	ErrUnverifiable = errors.New("authority: object unverifiable")
	// ErrExpired is a validly signed object at or past its ExpiresAt.
	ErrExpired = errors.New("authority: object expired")
)

// Sign produces the bucket object for o: a {"payload", "sig"} wrapper, the
// signature over Domain + base64(payload). It refuses what Open would
// refuse, so the console cannot publish what the gateway would not read.
// A refusal returns no bytes.
func Sign(priv ed25519.PrivateKey, o Object) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%w: no signing key", ErrInvalid)
	}
	if err := valid(o); err != nil {
		return nil, err
	}
	payload, err := encodePayload(o)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	wire, err := seal(priv, payload)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	// The one gateway refusal valid() cannot see. Many apps or 90 days of
	// credits can reach it; the bytes measured are the bytes returned.
	if len(wire) > MaxWireBytes {
		return nil, fmt.Errorf("%w: signed object is %d bytes, over MaxWireBytes (%d)", ErrInvalid, len(wire), MaxWireBytes)
	}
	return wire, nil
}

func seal(priv ed25519.PrivateKey, payload []byte) ([]byte, error) {
	b64 := base64.StdEncoding.EncodeToString(payload)
	sig := ed25519.Sign(priv, []byte(Domain+b64))
	return json.Marshal(signedWrapper{Payload: b64, Sig: base64.StdEncoding.EncodeToString(sig)})
}

// Open checks the size, the signature under Domain and pub, and the
// shape, but not the expiry or the clock: the console's read of its own
// last object (plan 4's publish and recover). Every refusal wraps
// ErrUnverifiable.
func Open(pub ed25519.PublicKey, wire []byte) (Object, error) {
	if len(pub) != ed25519.PublicKeySize {
		return Object{}, fmt.Errorf("%w: no public key", ErrUnverifiable)
	}
	if len(wire) > MaxWireBytes {
		return Object{}, fmt.Errorf("%w: object is %d bytes, over MaxWireBytes (%d)", ErrUnverifiable, len(wire), MaxWireBytes)
	}
	var w signedWrapper
	if err := strictUnmarshal(wire, &w); err != nil {
		return Object{}, fmt.Errorf("%w: wrapper: %v", ErrUnverifiable, err)
	}
	sig, err := base64.StdEncoding.DecodeString(w.Sig)
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, []byte(Domain+w.Payload), sig) {
		return Object{}, fmt.Errorf("%w: bad signature", ErrUnverifiable)
	}
	payload, err := base64.StdEncoding.DecodeString(w.Payload)
	if err != nil {
		return Object{}, fmt.Errorf("%w: payload: %v", ErrUnverifiable, err)
	}
	o, err := decodePayload(payload)
	if err != nil {
		return Object{}, fmt.Errorf("%w: payload: %v", ErrUnverifiable, err)
	}
	// %v, not %w: a signed object that breaks a rule is unverifiable here,
	// not an ErrInvalid the caller could have avoided.
	if err := valid(o); err != nil {
		return Object{}, fmt.Errorf("%w: %v", ErrUnverifiable, err)
	}
	return o, nil
}

// Verify is the gateway's read: Open, then now before ExpiresAt, and
// SignedAt no more than MaxClockSkew ahead of now. A future-dated object
// would otherwise stay valid for Lifetime from that date.
func Verify(pub ed25519.PublicKey, wire []byte, now time.Time) (Object, error) {
	o, err := Open(pub, wire)
	if err != nil {
		return Object{}, err
	}
	if !now.Before(o.ExpiresAt) {
		return Object{}, fmt.Errorf("%w: revision %d expired at %s", ErrExpired, o.Revision, o.ExpiresAt.Format(time.RFC3339Nano))
	}
	if o.SignedAt.After(now.Add(MaxClockSkew)) {
		return Object{}, fmt.Errorf("%w: signed more than %v in the future", ErrUnverifiable, MaxClockSkew)
	}
	return o, nil
}
