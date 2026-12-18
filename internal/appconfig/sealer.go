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
	also    []alsoKey
}

// alsoKey is one further key a Sealer seals a copy to (Var.SealedAlso).
type alsoKey struct {
	pub *ecdh.PublicKey
	fp  string
}

// NewSealer returns a Sealer for pub and b. bound selects a v2 envelope bound
// to b (true) or a v1 envelope (false).
//
// also names further keys every secret is sealed to as well, one bound copy
// each (Var.SealedAlso; region secrets key spec §4): the keys of the regions
// the app names. A key equal to pub, or given twice, gets one envelope, not
// two. An unbound sealer takes no further keys and ignores them: a v1 copy
// would open under any app's config on that region's boxes.
func NewSealer(pub *ecdh.PublicKey, b Binding, bound bool, also ...*ecdh.PublicKey) Sealer {
	s := Sealer{pub: pub, fp: KeyFingerprint(pub), binding: b, bound: bound}
	if !bound {
		return s
	}
	seen := map[string]bool{s.fp: true}
	for _, k := range also {
		if k == nil {
			continue
		}
		fp := KeyFingerprint(k)
		if seen[fp] {
			continue
		}
		seen[fp] = true
		s.also = append(s.also, alsoKey{pub: k, fp: fp})
	}
	return s
}

// Also is the fingerprints of the further keys the sealer seals a copy to,
// in the order given to NewSealer.
func (s Sealer) Also() []string {
	out := make([]string, 0, len(s.also))
	for _, k := range s.also {
		out = append(out, k.fp)
	}
	return out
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
// sealer's own binding. The Var carries the key's fingerprint in SealedTo,
// and one more envelope per further key in SealedAlso.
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
	v := Var{Kind: "secret", Envelope: env, SealedTo: s.fp}
	for _, k := range s.also {
		// Each copy is its own bound envelope, with its own ephemeral key:
		// nothing ties the copies together but the var they sit in.
		c, err := SealBound(k.pub, b, plaintext)
		if err != nil {
			return Var{}, err
		}
		if v.SealedAlso == nil {
			v.SealedAlso = make(map[string]string, len(s.also))
		}
		v.SealedAlso[k.fp] = c
	}
	return v, nil
}
