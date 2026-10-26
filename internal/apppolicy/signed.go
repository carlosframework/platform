// Signing follows the door-key precedent (internal/doorkey, spec §3). Under
// claims the agent is treated as compromised, yet it holds the box's cloud
// role and can write control/app-policy/, so an unsigned policy would let it
// forge an egress allow. The console signs each policy with the release key,
// with a monotonic revision and a 72-hour lifetime, and re-signs it well
// inside that lifetime; every reader verifies it before acting on it.
//
// The release key signs other records (release pointers, pipelines, system
// pointers, grants) over the bare base64 payload, and door-key records over
// "carlos door-keys v1\n" plus the payload. A policy is signed over its own
// domain line plus the payload, so no signature the key has made for any of
// those records verifies as a policy, and a policy's signature verifies as
// none of them.
//
// Account and App are inside the signed payload, so a record names the key
// it was signed for: a record copied to another app's key is refused
// (VerifyKey, OpenKey), as the edge refuses a door-key record filed under
// another app (internal/edge/doorkeys.go).
package apppolicy

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

const (
	// Lifetime is how long a signed policy is honoured after signing. The
	// console re-signs well inside it; a console down for longer closes the
	// granted addresses rather than leaving a revoked allow working, the
	// door keys' trade.
	Lifetime = 72 * time.Hour

	// MaxClockSkew is how far ahead of a verifier's clock a policy's
	// SignedAt may be before Verify refuses it.
	MaxClockSkew = 5 * time.Minute

	// domain separates a policy signature from every other record the
	// release key signs.
	domain = "carlos app-policy v1\n"
)

var (
	// ErrInvalid is a policy that may not be signed or stored: its shape
	// (Validate) or its signing fields are wrong.
	ErrInvalid = errors.New("apppolicy: invalid policy")
	// ErrUnverifiable is a stored object that is not a policy validly
	// signed for its key: a bad or missing signature, a malformed body, a
	// record for another app, or one signed in the future.
	ErrUnverifiable = errors.New("apppolicy: policy unverifiable")
	// ErrExpired is a validly signed policy past its Lifetime.
	ErrExpired = errors.New("apppolicy: policy expired")
)

type signedWrapper struct {
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

// signingFields checks what Validate does not: the fields that bind a
// record to its key and order it.
func (p Policy) signingFields() error {
	switch {
	case !release.ValidAccount(p.Account):
		return fmt.Errorf("account %q", p.Account)
	case !release.ValidApp(p.App):
		return fmt.Errorf("app %q", p.App)
	case p.Revision == 0:
		return errors.New("revision 0")
	case p.SignedAt.IsZero():
		return errors.New("no signed_at")
	}
	return nil
}

// Expired reports whether now is at or past the end of p's lifetime.
func (p Policy) Expired(now time.Time) bool { return !now.Before(p.SignedAt.Add(Lifetime)) }

// Sign produces the bucket object for p.
func Sign(priv ed25519.PrivateKey, p Policy) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%w: no signing key", ErrInvalid)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if err := p.signingFields(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	b64 := base64.StdEncoding.EncodeToString(payload)
	return json.MarshalIndent(signedWrapper{Payload: b64,
		Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(domain+b64)))}, "", "  ")
}

// open checks the signature and the shape, not the expiry or the key.
func open(pub ed25519.PublicKey, wire []byte) (Policy, error) {
	if len(pub) != ed25519.PublicKeySize {
		return Policy{}, fmt.Errorf("%w: no public key", ErrUnverifiable)
	}
	var w signedWrapper
	if err := json.Unmarshal(wire, &w); err != nil {
		return Policy{}, fmt.Errorf("%w: %v", ErrUnverifiable, err)
	}
	sig, err := base64.StdEncoding.DecodeString(w.Sig)
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, []byte(domain+w.Payload), sig) {
		return Policy{}, fmt.Errorf("%w: bad signature", ErrUnverifiable)
	}
	payload, err := base64.StdEncoding.DecodeString(w.Payload)
	if err != nil {
		return Policy{}, fmt.Errorf("%w: %v", ErrUnverifiable, err)
	}
	var p Policy
	if err := json.Unmarshal(payload, &p); err != nil {
		return Policy{}, fmt.Errorf("%w: %v", ErrUnverifiable, err)
	}
	if err := p.Validate(); err != nil {
		return Policy{}, fmt.Errorf("%w: %v", ErrUnverifiable, err)
	}
	if err := p.signingFields(); err != nil {
		return Policy{}, fmt.Errorf("%w: %v", ErrUnverifiable, err)
	}
	return p, nil
}

// Verify is a reader's check: signature, shape, unexpired, and not signed
// in the future.
func Verify(pub ed25519.PublicKey, wire []byte, now time.Time) (Policy, error) {
	p, err := open(pub, wire)
	if err != nil {
		return Policy{}, err
	}
	if p.Expired(now) {
		return Policy{}, fmt.Errorf("%w: signed %s", ErrExpired, p.SignedAt.UTC().Format(time.RFC3339))
	}
	// A record dated in the future would otherwise stay valid for Lifetime
	// from that date.
	if p.SignedAt.After(now.Add(MaxClockSkew)) {
		return Policy{}, fmt.Errorf("%w: signed in the future", ErrUnverifiable)
	}
	return p, nil
}

// VerifyRevision is the publisher's read: the revision a validly signed
// record carries, expired or not, so the next write stays above it.
func VerifyRevision(pub ed25519.PublicKey, wire []byte) (uint64, error) {
	p, err := open(pub, wire)
	if err != nil {
		return 0, err
	}
	return p.Revision, nil
}

// VerifyKey is Verify for the record stored at Key(sqid, app): the record
// must name that account and app.
func VerifyKey(pub ed25519.PublicKey, wire []byte, now time.Time, sqid, app string) (Policy, error) {
	p, err := Verify(pub, wire, now)
	if err != nil {
		return Policy{}, err
	}
	return bound(p, sqid, app)
}

// OpenKey is VerifyKey without the expiry: the console's read of a record it
// will re-sign.
func OpenKey(pub ed25519.PublicKey, wire []byte, sqid, app string) (Policy, error) {
	p, err := open(pub, wire)
	if err != nil {
		return Policy{}, err
	}
	return bound(p, sqid, app)
}

func bound(p Policy, sqid, app string) (Policy, error) {
	if p.Account != sqid || p.App != app {
		return Policy{}, fmt.Errorf("%w: the record names %s/%s", ErrUnverifiable, p.Account, p.App)
	}
	return p, nil
}
