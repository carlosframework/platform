// Envelope format and key handling for per-app secrets: ECDH-P256 ephemeral
// -> HKDF-SHA256 -> AES-256-GCM, base64-encoded for storage in a Manifest
// Var's Envelope field. Three wire shapes, told apart by their first bytes
// (EnvelopeVersionOf):
//
//	v1 (unbound): ephPub(65) || nonce(12) || ciphertext
//	v2 (bound):   "CSB2" || ephPub(65) || nonce(12) || ciphertext
//	v3 (bound):   "CSB3" || enc(1665) || ciphertext
//
// v3 is the post-quantum envelope (HPKE MLKEM1024-P384, sealed to
// CARLOS_SECRETS_KEM_KEY's public half); its codec is internal/secretseal,
// and OpenKeys picks the key each version needs. Each version is opened
// only as itself: a recognised prefix that fails is never retried as
// another version. The rest of this comment is about v1 and v2.
//
// v2 authenticates the (account, app) it was sealed for as GCM associated
// data, so a box opens it only while rendering that app's config — see
// Binding. Every seal for a current console is v2. v1 is what envelopes
// written before that look like: it still opens anywhere, so the config store
// keeps one only where it already sits (checkUnboundSets) and a copied one is
// refused at the write. An uncompressed point always starts 0x04, so the two
// can never be mistaken for each other. Mirrors the shape the framework's crypto core plans for its own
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
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/hkdf"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/secretseal"
)

// randReader is a var so tests can inject determinism for golden vectors.
var randReader io.Reader = rand.Reader

// hkdfInfo domain-separates this derivation from any other use of the same
// shared secret, the same convention the framework crypto core's Sign
// context strings use for its own purposes.
const hkdfInfo = "carlos-secrets-v1"

// boundPrefix marks a v2 (bound) envelope and boundInfo is its HKDF info.
// The info string differs from v1's on purpose: a v2 envelope with its
// prefix cut off would otherwise be a well-formed v1 envelope, and opening
// it as one would skip the binding. With a different key derivation (and
// the associated data missing) that downgrade fails the GCM tag instead.
const (
	boundPrefix = "CSB2"
	boundInfo   = "carlos-secrets-v2"
)

const (
	ephLen   = 65 // uncompressed P-256 point
	nonceLen = 12
)

// Binding names the config a secret belongs to: the account sqid and the app
// whose bundle it is sealed into (tenant-isolation audit, discussion #220).
// One CARLOS_SECRETS_KEY opens every envelope in a deployment, so without
// this a v1 envelope copied from one tenant's config into another's would be
// decrypted into the second tenant's process environment. The environment
// bundle is not part of it: moving a secret between one app's own bundles
// crosses no tenant boundary.
type Binding struct {
	Account string
	App     string
}

// aad is the associated data a v2 envelope authenticates: length-prefixed
// fields, so no choice of names can make two bindings encode the same.
func (b Binding) aad() ([]byte, error) {
	if !release.ValidAccount(b.Account) || !release.ValidApp(b.App) {
		return nil, fmt.Errorf("envelope binding: invalid account/app %q/%q", b.Account, b.App)
	}
	var out []byte
	for _, f := range []string{boundPrefix, b.Account, b.App} {
		out = binary.BigEndian.AppendUint32(out, uint32(len(f)))
		out = append(out, f...)
	}
	return out, nil
}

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

// Seal encrypts plaintext for pub as the config of b: a v2 envelope bound to
// b, which only a render of b's own config opens. It is SealBound; the name
// stays for the callers that seal an app's config.
//
// Until hunt H3-M3 it wrote v1 unless a deployment switch
// (CONSOLE_SECRETS_ENVELOPE_V2) said otherwise, and the switch was on in no
// deployment, so every new secret could be copied into another tenant's
// config and opened there. Every box has read v2 since v0.23.0, which is
// why the switch could go.
func Seal(pub *ecdh.PublicKey, b Binding, plaintext []byte) (string, error) {
	return SealBound(pub, b, plaintext)
}

// SealBound writes a v2 envelope bound to b: only a render of b's own config
// opens it.
func SealBound(pub *ecdh.PublicKey, b Binding, plaintext []byte) (string, error) {
	aad, err := b.aad()
	if err != nil {
		return "", err
	}
	eph, nonce, err := freshEphemeral()
	if err != nil {
		return "", err
	}
	return sealWith(eph, nonce, pub, boundPrefix, boundInfo, aad, plaintext)
}

// SealUnbound writes the v1 envelope: no binding, opens under any account's
// config. Only the CLI calls it, for a console from before v2 that does not
// name the account (an older console's CheckEnvelope reads the v2 prefix as
// a bad point and refuses it). A current console names the account on every
// app, and its config store refuses a new v1 (UnboundEnvelopeError).
func SealUnbound(pub *ecdh.PublicKey, plaintext []byte) (string, error) {
	eph, nonce, err := freshEphemeral()
	if err != nil {
		return "", err
	}
	return sealWith(eph, nonce, pub, "", hkdfInfo, nil, plaintext)
}

func freshEphemeral() (*ecdh.PrivateKey, []byte, error) {
	eph, err := ecdh.P256().GenerateKey(randReader)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, nonceLen)
	if _, err := io.ReadFull(randReader, nonce); err != nil {
		return nil, nil, err
	}
	return eph, nonce, nil
}

// sealWith is the sealing core with the ephemeral key and nonce supplied —
// the seam the golden-vector tests use for a deterministic envelope.
func sealWith(eph *ecdh.PrivateKey, nonce []byte, pub *ecdh.PublicKey, prefix, info string, aad, plaintext []byte) (string, error) {
	shared, err := eph.ECDH(pub)
	if err != nil {
		return "", err
	}
	gcm, err := gcmFor(shared, info)
	if err != nil {
		return "", err
	}
	ciphertext := gcm.Seal(nil, nonce, plaintext, aad)
	out := make([]byte, 0, len(prefix)+ephLen+nonceLen+len(ciphertext))
	out = append(out, prefix...)
	out = append(out, eph.PublicKey().Bytes()...)
	out = append(out, nonce...)
	out = append(out, ciphertext...)
	return base64.StdEncoding.EncodeToString(out), nil
}

// EnvelopeVersion is an envelope's wire version, read without any key.
type EnvelopeVersion int

const (
	EnvelopeInvalid EnvelopeVersion = iota // not base64
	EnvelopeV1
	EnvelopeCSB2
	EnvelopeCSB3
	EnvelopeUnknown   // starts "CSB" with a version this binary does not know
	EnvelopeMalformed // ClassifyEnvelope only: a recognised version that fails its structure check
)

func (v EnvelopeVersion) String() string {
	switch v {
	case EnvelopeInvalid:
		return "invalid"
	case EnvelopeV1:
		return "v1"
	case EnvelopeCSB2:
		return "CSB2"
	case EnvelopeCSB3:
		return "CSB3"
	case EnvelopeUnknown:
		return "unknown"
	case EnvelopeMalformed:
		return "malformed"
	}
	return fmt.Sprintf("EnvelopeVersion(%d)", int(v))
}

// versionPrefix is what every versioned envelope starts with. A v1
// envelope starts with an uncompressed point's 0x04, so it never does.
const versionPrefix = "CSB"

// errUnknownEnvelopeVersion is OpenKeys' terminal refusal of a "CSB"
// envelope whose version this binary does not read.
var errUnknownEnvelopeVersion = errors.New("envelope: unknown envelope version")

// EnvelopeVersionOf reads envelopeB64's version off its prefix alone: what
// OpenKeys dispatches on. It says nothing about whether the rest is well
// formed (ClassifyEnvelope does).
func EnvelopeVersionOf(envelopeB64 string) EnvelopeVersion {
	raw, err := base64.StdEncoding.DecodeString(envelopeB64)
	if err != nil {
		return EnvelopeInvalid
	}
	return versionOf(raw)
}

// versionOf is EnvelopeVersionOf on decoded bytes: the exact prefix.
func versionOf(raw []byte) EnvelopeVersion {
	s := string(raw[:min(len(raw), len(boundPrefix))])
	switch {
	case s == boundPrefix:
		return EnvelopeCSB2
	case s == secretseal.Prefix:
		return EnvelopeCSB3
	case strings.HasPrefix(s, versionPrefix):
		return EnvelopeUnknown
	}
	return EnvelopeV1
}

// prefixLen is how many bytes of version prefix v's envelopes carry.
func prefixLen(v EnvelopeVersion) int {
	switch v {
	case EnvelopeCSB2:
		return len(boundPrefix)
	case EnvelopeCSB3:
		return len(secretseal.Prefix)
	}
	return 0
}

// ClassifyEnvelope is EnvelopeVersionOf followed by that version's
// structure check, for counting what a bucket holds: a v1 or CSB2 envelope
// needs its length and a valid ephemeral point, a CSB3 one passes
// secretseal.Check. An envelope that seals an empty value is still well
// formed and counts as its version; only the write door refuses it
// (CheckEnvelope). A recognised version that fails is EnvelopeMalformed.
// Readers never use this: they dispatch on EnvelopeVersionOf, and a
// malformed envelope fails there on its own.
func ClassifyEnvelope(envelopeB64 string) EnvelopeVersion {
	raw, err := base64.StdEncoding.DecodeString(envelopeB64)
	if err != nil {
		return EnvelopeInvalid
	}
	switch v := versionOf(raw); v {
	case EnvelopeV1, EnvelopeCSB2:
		if checkP256Structure(raw[prefixLen(v):]) != nil {
			return EnvelopeMalformed
		}
		return v
	case EnvelopeCSB3:
		if err := secretseal.Check(raw); err != nil && !errors.Is(err, secretseal.ErrEmptyValue) {
			return EnvelopeMalformed
		}
		return v
	default:
		return v
	}
}

// EnvelopeBound reports whether envelopeB64 carries a binding, CSB2 or
// CSB3, read off its prefix without any key. Bad base64 reads as false. The
// console's config door uses it to refuse a v1 envelope for an app on a
// fleet, whose envelopes are always bound; the config store refuses one
// anywhere it is not already stored (checkUnboundSets); and accounts
// migrate refuses to copy a bound secret to another account.
func EnvelopeBound(envelopeB64 string) bool {
	switch EnvelopeVersionOf(envelopeB64) {
	case EnvelopeCSB2, EnvelopeCSB3:
		return true
	}
	return false
}

// UnboundEnvelopeError is the config store's refusal of a v1 envelope that is
// not already the value stored under Var in the bundle being written
// (checkUnboundSets). A v1 envelope opens under any binding, so a new one is
// either a copy of another config's secret or the work of a sealer from
// before v2; both are refused. It names the var and never the envelope.
type UnboundEnvelopeError struct{ Var string }

func (e *UnboundEnvelopeError) Error() string {
	return fmt.Sprintf("config: var %s: sealed in the old unbound format, which is accepted only where it is already stored; seal it again", e.Var)
}

// envelopeUnbound reports whether OpenKeys would read envelopeB64 as a v1
// envelope: it decodes, with the same decoder OpenKeys uses, and carries no
// version prefix. Anything that does not decode, or names a version this
// binary does not know, OpenKeys refuses outright, so it opens nowhere and
// is not this question.
func envelopeUnbound(envelopeB64 string) bool {
	return EnvelopeVersionOf(envelopeB64) == EnvelopeV1
}

// User-facing text of the opener's refusals, one place each. The comment
// on each is its id in the copy review (approved by Paul, review
// eqi3vvcitroy2gbx5rotjn7nee).
const (
	// err.nokemkey
	noKEMKeyText = "envelope: sealed with the post-quantum key (CSB3), and no CARLOS_SECRETS_KEM_KEY is set here"
	// err.nosecretskey
	noSecretsKeyText = "envelope: sealed with the P-256 key, and no CARLOS_SECRETS_KEY is set here"
	// err.recipient.mismatch
	recipientMismatchFormat = "envelope: sealed to %s, but the key here is %s"
	// err.recipient.malformed
	recipientMalformedText = "envelope: claims a recipient that isn't a key fingerprint"
)

var (
	// ErrNoKEMKey: a CSB3 envelope reached a process with no usable KEM
	// key. When CARLOS_SECRETS_KEM_KEY was set but did not parse, the
	// error is a *kemKeyError: it reads as Keys.KEMProblem, not as this
	// text (which would say the variable is not set), and still matches
	// ErrNoKEMKey under errors.Is.
	ErrNoKEMKey = errors.New(noKEMKeyText)
	// ErrNoSecretsKey: a v1 or CSB2 envelope reached a process with no
	// CARLOS_SECRETS_KEY.
	ErrNoSecretsKey = errors.New(noSecretsKeyText)
)

// RecipientMismatchError: a CSB3 var's sealed_to names a key other than
// the one held here, reported before opening (spec decision 3). Claimed is
// "" when the claim is not a well-formed fingerprint, so a malformed claim
// is never echoed.
type RecipientMismatchError struct{ Claimed, Held string }

func (e *RecipientMismatchError) Error() string {
	if e.Claimed == "" {
		return recipientMalformedText
	}
	return fmt.Sprintf(recipientMismatchFormat, e.Claimed, e.Held)
}

// kemKeyError is a CSB3 envelope met with a CARLOS_SECRETS_KEM_KEY that is
// set but did not parse. It reads as the parse diagnostic (Keys.KEMProblem)
// alone, so the message never says the variable is unset, and it unwraps
// to both ErrNoKEMKey and the diagnostic.
type kemKeyError struct{ problem error }

func (e *kemKeyError) Error() string   { return e.problem.Error() }
func (e *kemKeyError) Unwrap() []error { return []error{ErrNoKEMKey, e.problem} }

// OpenKeys is the production opener: it decrypts envelopeB64 for the config
// named by b with whichever of k's keys the envelope's version needs.
// claim is the var's sealed_to, "" when the caller has none.
//
// It dispatches on the exact prefix (EnvelopeVersionOf) and never falls
// through: a recognised version that fails its length check or AEAD is a
// terminal error (spec decision 2). Then it checks that version's key, then
// the claim, then opens.
//
//   - v1 and CSB2 need CARLOS_SECRETS_KEY and open as they always have
//     (openP256). The claim is not compared for them.
//   - CSB3 needs CARLOS_SECRETS_KEM_KEY. A claim that names another key is
//     a *RecipientMismatchError before any decryption. An empty claim is
//     never a mismatch.
func OpenKeys(k Keys, b Binding, envelopeB64, claim string) ([]byte, error) {
	raw, err := decodeEnvelope(envelopeB64)
	if err != nil {
		return nil, err
	}
	switch v := versionOf(raw); v {
	case EnvelopeV1, EnvelopeCSB2:
		if k.p256 == nil {
			return nil, ErrNoSecretsKey
		}
		return openP256(k.p256, b, raw[prefixLen(v):], v == EnvelopeCSB2)
	case EnvelopeCSB3:
		if _, err := b.aad(); err != nil {
			return nil, err
		}
		if k.kem == nil {
			if k.kemErr != nil {
				return nil, &kemKeyError{problem: k.kemErr}
			}
			return nil, ErrNoKEMKey
		}
		if held := k.kem.PublicKey().Fingerprint(); claim != "" && claim != held {
			e := &RecipientMismatchError{Held: held}
			if secretseal.ValidFingerprint(claim) {
				e.Claimed = claim
			}
			return nil, e
		}
		plain, err := secretseal.Open(k.kem, secretseal.Binding{Account: b.Account, App: b.App}, raw)
		if err != nil {
			return nil, fmt.Errorf("envelope: %w", err)
		}
		return plain, nil
	default:
		return nil, errUnknownEnvelopeVersion
	}
}

// decodeEnvelope is the base64 decoder every opener uses, with the opener's
// long-standing error.
func decodeEnvelope(envelopeB64 string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(envelopeB64)
	if err != nil {
		return nil, fmt.Errorf("envelope: invalid base64: %w", err)
	}
	return raw, nil
}

// openP256 opens a v1 (bound false) or CSB2 (bound true) envelope's body,
// raw with any version prefix already removed, with priv. Only OpenKeys
// calls it (TestBoxOpenersUseLoadedKeys). A CSB2 body opens only for b. A
// v1 body opens regardless of b: those were written before the binding
// existed and are most of every production bucket today.
//
// That v1 path is the residual the binding cannot close by itself: a v1
// envelope carries nothing that says whose it is. So the write side holds
// it (hunt H3-M3). Nothing seals v1 for a current console (Seal), and the
// config store accepts a v1 envelope only as the value already stored under
// that name in that bundle (checkUnboundSets), so one copied from another
// tenant's config is refused at every door. Stripping a v2 envelope down to
// v1 does not get past this either (see boundInfo). What is left is the
// fixed set of v1 envelopes already stored, which open here for the config
// they sit in, and a writer with direct bucket access, who is past every
// door. Sunset: re-seal those as v2, then refuse v1 here
// (docs/superpowers/notes/2026-11-29-secret-envelope-v1-sunset.md).
func openP256(priv *ecdh.PrivateKey, b Binding, raw []byte, bound bool) ([]byte, error) {
	var err error
	info, aad := hkdfInfo, []byte(nil)
	if bound {
		info = boundInfo
		if aad, err = b.aad(); err != nil {
			return nil, err
		}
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
	gcm, err := gcmFor(shared, info)
	if err != nil {
		return nil, err
	}
	plaintext, err := gcm.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		if bound {
			return nil, fmt.Errorf("envelope: decryption failed (sealed for another app or account, or corrupt): %w", err)
		}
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
// (or, for CSB3, CARLOS_SECRETS_KEM_KEY) can do that, and by design the
// console never holds either. What it proves is the shape OpenKeys would
// not reject outright — the cheap half of its preamble, minus the key
// agreement. It dispatches on the version as OpenKeys does: v1 and CSB2
// are checked here, CSB3 by secretseal.Check, and a version this console
// does not know is refused. Errors name the defect and NEVER echo the
// envelope: it is someone's ciphertext, and this function's callers put its
// error text into HTTP responses and logs.
func CheckEnvelope(envelopeB64 string) error {
	raw, err := base64.StdEncoding.DecodeString(envelopeB64)
	if err != nil {
		return errors.New("envelope is not valid base64")
	}
	switch v := versionOf(raw); v {
	case EnvelopeV1, EnvelopeCSB2:
		// Both carry the same body after CSB2's prefix, so the checks read
		// the body; the binding itself only a box can verify.
		return checkP256Envelope(raw[prefixLen(v):])
	case EnvelopeCSB3:
		switch err := secretseal.Check(raw); {
		case err == nil:
			return nil
		case errors.Is(err, secretseal.ErrEmptyValue):
			return errors.New(emptyValueRefusal)
		case errors.Is(err, secretseal.ErrShort):
			return fmt.Errorf("envelope too short (%d bytes, want at least %d)", len(raw), secretseal.MinLen)
		case errors.Is(err, secretseal.ErrNoEncapsulatedKey):
			return errors.New("envelope has no valid encapsulated key")
		default:
			return fmt.Errorf("envelope: %w", err)
		}
	default:
		return errors.New("envelope has a version this console does not know")
	}
}

// p256MinLen is the shortest v1 or CSB2 body: 16 is the GCM tag, which is
// present even for empty plaintext — so this is the length of the shortest
// envelope Seal can produce, not an arbitrary floor.
const p256MinLen = ephLen + nonceLen + 16

// checkP256Structure is the structural half of CheckEnvelope for a v1 or
// CSB2 body (version prefix removed): room for a nonce and a tag, and a
// valid ephemeral point. ClassifyEnvelope uses it alone.
func checkP256Structure(raw []byte) error {
	if len(raw) < p256MinLen {
		return fmt.Errorf("envelope too short (%d bytes, want at least %d)", len(raw), p256MinLen)
	}
	if _, err := ecdh.P256().NewPublicKey(raw[:ephLen]); err != nil {
		return errors.New("envelope has no valid ephemeral key")
	}
	return nil
}

// emptyValueRefusal is CheckEnvelope's refusal of an envelope that seals an
// empty value, the same sentence for every version.
const emptyValueRefusal = "envelope seals an empty value. To remove a secret use `carlos secrets unset`. For a deliberately empty value use `carlos env set`"

// checkP256Envelope is CheckEnvelope for a v1 or CSB2 body.
func checkP256Envelope(raw []byte) error {
	if err := checkP256Structure(raw); err != nil {
		return err
	}
	// LAST, and deliberately after the structural checks: this one is about
	// the VALUE inside a well-formed envelope, where every check above is
	// about whether there is a well-formed envelope at all. Run earlier it
	// would answer "seals an empty value" for a 93-byte run of garbage that
	// seals nothing — naming a defect the caller does not have, which is
	// the one thing every refusal here must not do.
	//
	// EXACTLY the floor means the plaintext was empty: AES-GCM is
	// length-preserving, so an envelope carries len(plaintext) bytes beyond
	// the ephemeral point, the nonce and the tag. That makes emptiness the
	// one property of a secret's VALUE this side of the seal can read
	// without a key — and reading it is worth doing, because an empty
	// secret is almost always a substitution that produced nothing rather
	// than a value someone meant. Discussion #16: values arriving as
	// "$(op read ...)" where a mistyped field name returns empty, sealed
	// and stored and reported as set, surfacing hours later as an OAuth
	// provider silently not offered.
	//
	// Enforced HERE as well as in `carlos secrets set` for the reason the
	// environment-name check above it is: a door must not depend on its
	// client's manners. The CLI's check is on the plaintext, before Seal
	// and before any network; this one is the same rule expressed on the
	// far side of the seal, and it also covers an older CLI that has not
	// got the first one.
	//
	// A caller who genuinely wants an empty value wants an env var, not a
	// secret: `carlos env set KEY=` stores one, and it is not sealed
	// because there is nothing in it to protect.
	if len(raw) == p256MinLen {
		return errors.New(emptyValueRefusal)
	}
	return nil
}

// gcmFor derives the AES-256-GCM cipher an ECDH shared secret drives.
func gcmFor(shared []byte, info string) (cipher.AEAD, error) {
	r := hkdf.New(sha256.New, shared, nil, []byte(info))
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
