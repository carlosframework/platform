package appconfig

import (
	"crypto/ecdh"
	"encoding/base64"
	"errors"
)

// ErrSealerBinding is what Sealer.Seal returns when asked to seal for a
// binding other than the one the sealer was built for.
var ErrSealerBinding = errors.New("sealer: binding does not match the sealer's own")

// Sealer seals secrets to one public key for one (account, app) binding, and
// records which key it used. Every seal in the platform goes through it, so a
// stored secret always names the key it was sealed to (Var.SealedTo). Whether
// it writes a bound (v2) or unbound (v1) envelope is fixed at construction.
// Every production caller builds a bound sealer; the unbound choice is left
// for tests and goes, with SealUnbound, in the release that refuses v1
// (docs/superpowers/notes/2026-11-29-secret-envelope-v1-sunset.md).
type Sealer struct {
	pub     *ecdh.PublicKey
	fp      string
	binding Binding
	bound   bool
}

// NewSealer returns a Sealer for pub and b. bound selects a v2 envelope bound
// to b (true) or a v1 envelope (false).
func NewSealer(pub *ecdh.PublicKey, b Binding, bound bool) Sealer {
	return Sealer{pub: pub, fp: KeyFingerprint(pub), binding: b, bound: bound}
}

// Fingerprint is KeyFingerprint of the sealer's public key.
func (s Sealer) Fingerprint() string { return s.fp }

// Binding is the (account, app) the sealer seals for.
func (s Sealer) Binding() Binding { return s.binding }

// Bound reports whether the sealer writes v2 (bound) envelopes.
func (s Sealer) Bound() bool { return s.bound }

// PublicKeyB64 is the base64 of the public point: what the config GET serves
// as secrets_pubkey.
func (s Sealer) PublicKeyB64() string {
	return base64.StdEncoding.EncodeToString(s.pub.Bytes())
}

// Seal encrypts plaintext as a secret Var for b, which must equal the
// sealer's own binding. The Var carries the key's fingerprint in SealedTo.
func (s Sealer) Seal(b Binding, plaintext []byte) (Var, error) {
	if b != s.binding {
		return Var{}, ErrSealerBinding
	}
	var (
		env string
		err error
	)
	if s.bound {
		env, err = SealBound(s.pub, b, plaintext)
	} else {
		if _, err = b.aad(); err == nil {
			env, err = SealUnbound(s.pub, plaintext)
		}
	}
	if err != nil {
		return Var{}, err
	}
	return Var{Kind: "secret", Envelope: env, SealedTo: s.fp}, nil
}
