package appconfig

// A secret sealed to more than one key (region secrets key spec §4,
// docs/superpowers/specs/2026-12-17-region-secrets-key-design.md).
//
// Var.Envelope is sealed to the app's own key, as it always was: the
// deployment key for an app placed nowhere. Var.SealedAlso holds one more
// envelope of the same value for each region the app names that has a
// secrets key of its own, filed under that key's fingerprint. A box opens
// the envelope filed under the key it holds, and Envelope otherwise, so a
// box with the deployment key reads exactly what it read before, and a
// region's box reads a secret only when a copy was sealed for its key.
//
// The copies are ordinary CSB2 envelopes bound to the same (account, app).
// Nothing in the envelope says which region it is for: the key is the
// region.

import (
	"errors"
	"fmt"
	"maps"
	"sort"
)

// MaxSealedAlso is the most further envelopes one var may carry: more
// regions than any deployment has, and a bound on what one write can ask
// the store to hold per secret.
const MaxSealedAlso = 16

// Equal reports whether v and o are the same var: every field, and the same
// further envelopes. Var holds a map, so == does not compile.
func (v Var) Equal(o Var) bool {
	return v.Kind == o.Kind && v.Value == o.Value && v.Envelope == o.Envelope &&
		v.SealedTo == o.SealedTo && maps.Equal(v.SealedAlso, o.SealedAlso)
}

// SealedFor is the fingerprints v says it is sealed to, sorted: SealedTo
// (when recorded) and every key of SealedAlso. They are claims, written by
// whoever sealed the var; only a box holding a key can prove one.
func (v Var) SealedFor() []string {
	out := make([]string, 0, 1+len(v.SealedAlso))
	if v.SealedTo != "" {
		out = append(out, v.SealedTo)
	}
	for fp := range v.SealedAlso {
		out = append(out, fp)
	}
	sort.Strings(out)
	return out
}

// EnvelopeFor is the envelope of v a process holding k opens, and the
// fingerprint that envelope claims: the copy filed under k's P-256 key
// when there is one, else Envelope and SealedTo. It decides nothing about
// whether the envelope opens.
func (v Var) EnvelopeFor(k Keys) (envelope, sealedTo string) {
	if p := k.P256(); p != nil && len(v.SealedAlso) > 0 {
		fp := KeyFingerprint(p.PublicKey())
		if env, ok := v.SealedAlso[fp]; ok {
			return env, fp
		}
	}
	return v.Envelope, v.SealedTo
}

// OpenVar opens secret var v for the config named by b with k: OpenKeys on
// the envelope EnvelopeFor picks. Every reader of a config secret goes
// through it, so a region's box and a deployment box read the same var the
// same way.
//
// When a P-256 envelope does not open and its sealed_to names a key other
// than the one held, the error is a *RecipientMismatchError naming both:
// the box holds another key (a region's box reading a secret that was never
// sealed for its region, most often). The claim is only read after the
// open has failed, so a var with a wrong or missing sealed_to that does
// open still opens, as it always has.
func OpenVar(k Keys, b Binding, v Var) ([]byte, error) {
	env, claim := v.EnvelopeFor(k)
	plain, err := OpenKeys(k, b, env, claim)
	p := k.P256()
	if err == nil || p == nil || !IsKeyFingerprint(claim) {
		return plain, err
	}
	switch EnvelopeVersionOf(env) {
	case EnvelopeV1, EnvelopeCSB2:
		if held := KeyFingerprint(p.PublicKey()); claim != held {
			return nil, &RecipientMismatchError{Claimed: claim, Held: held}
		}
	}
	return nil, err
}

// CheckSealedAlso validates v's further envelopes without any key, for a
// write door: only a secret carries them, at most MaxSealedAlso, each filed
// under a well-formed fingerprint other than sealed_to, and each a
// well-formed CSB2 envelope. Exactly CSB2: a v1 copy would open under any
// app's config on that key's boxes, and no region key is a KEM key. Errors
// name the defect and never echo an envelope.
func CheckSealedAlso(v Var) error {
	if len(v.SealedAlso) == 0 {
		return nil
	}
	if v.Kind != "secret" {
		return errors.New("only a secret can be sealed to more than one key")
	}
	if len(v.SealedAlso) > MaxSealedAlso {
		return fmt.Errorf("sealed to %d further keys, more than the %d allowed", len(v.SealedAlso), MaxSealedAlso)
	}
	fps := make([]string, 0, len(v.SealedAlso))
	for fp := range v.SealedAlso {
		fps = append(fps, fp)
	}
	sort.Strings(fps)
	for _, fp := range fps {
		if !IsKeyFingerprint(fp) {
			return errors.New("a further envelope is filed under something that is not a key fingerprint")
		}
		if fp == v.SealedTo {
			return errors.New("a further envelope is filed under the key the secret is already sealed to")
		}
		env := v.SealedAlso[fp]
		if EnvelopeVersionOf(env) != EnvelopeCSB2 {
			return errors.New("a further envelope is not in the bound format (CSB2)")
		}
		if err := CheckEnvelope(env); err != nil {
			return fmt.Errorf("a further envelope: %w", err)
		}
	}
	return nil
}

// SealedAlsoError is the config store's refusal of a var whose further
// envelopes fail CheckSealedAlso. It names the var and never an envelope.
type SealedAlsoError struct {
	Var string
	Err error
}

func (e *SealedAlsoError) Error() string {
	return fmt.Sprintf("config: var %s: %v", e.Var, e.Err)
}

func (e *SealedAlsoError) Unwrap() error { return e.Err }

// checkSealedAlsoSets is CheckSealedAlso over a manifest's vars, in var-name
// order so a manifest with several defects always refuses on the same one.
// putManifestAt, the one manifest write, runs it, so a malformed or unbound
// copy is stored by no door.
func checkSealedAlsoSets(sets map[string]Var) error {
	keys := make([]string, 0, len(sets))
	for k := range sets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := CheckSealedAlso(sets[k]); err != nil {
			return &SealedAlsoError{Var: k, Err: err}
		}
	}
	return nil
}

// sortedKeys is m's keys in order.
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
