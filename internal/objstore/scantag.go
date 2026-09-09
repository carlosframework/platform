package objstore

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
)

// Signed verdict tags: why the security property is authenticity and not
// write-permission.
//
// The design began with "the app cannot write the carlos-scan tag", enforced
// by keeping s3:PutObjectTagging out of the app's IAM policy. That rule was
// necessary, correctly enforced, and — three times over — not the property.
// There are several ways to attach a tag to an object, and the IAM condition
// key that covers them (s3:RequestObjectTagKeys) is not populated by every
// gateway for every route. A browser-direct POST-policy upload against MinIO
// sets carlos-scan freely with the Deny in place; no condition key describes
// "this request is a form upload", so IAM cannot be made to reach it.
//
// SO WE STOP TRYING TO MAKE THE TAG UNWRITABLE AND MAKE IT UNFORGEABLE. Every
// verdict carries an HMAC over the facts it asserts, keyed by a secret only
// the console holds. A tag that does not verify is not a verdict — it reads as
// unknown, and the object is scanned. An app can still write the bytes; it
// cannot make them mean anything.
//
// This is gateway-independent, which is the point: it closes the routes we
// found, the ones we did not, and the ones a future S3 implementation adds.
// The IAM Denys stay, demoted to defence in depth, which is the job they were
// always suited to.
//
// WHAT IT DOES NOT DO. An app can still forge `infected` on its own object and
// have `scan enforce on` deny reads of it. That is a tenant harming only
// itself with a credential it already holds, and it is not worth a second
// mechanism.

// TagSignature is the fourth tag: the one that makes the other three mean
// something. It is in isScanTag, so the scanner owns and replaces it.
const TagSignature = "carlos-scan-sig"

// sigFormat is the version prefix on the tag value. A format change gets a new
// prefix rather than a new parser guess: `v2:...` read by this build is an
// unknown signature, which reads as no verdict, which rescans. Safe direction.
const sigFormat = "v1"

// scanFacts is exactly what a verdict asserts, and therefore exactly what the
// signature covers. Anything a reader will later trust has to be in here — a
// field left out is a field an attacker may vary freely while keeping a
// legitimately issued signature.
type scanFacts struct {
	bucket  string
	key     string
	version string
	verdict string
	at      string
}

// TagSigner signs and verifies verdict tags. It holds the deployment's tag
// key, and optionally the previous one so a rotation does not invalidate every
// stored verdict at once.
type TagSigner struct {
	current  tagKey
	previous *tagKey
}

type tagKey struct {
	secret []byte
	id     string
}

// ErrNoTagKey is what a deployment gets for asking to scan without a key to
// sign verdicts with. It is a refusal and not a fallback: signing with nothing
// would verify every forgery ever written.
var ErrNoTagKey = errors.New("objstore: no scan tag key (CARLOS_SCAN_TAG_KEY)")

// NewTagSigner builds the signer from the deployment's current key and,
// optionally, the previous one. Both come from the environment and neither
// ever leaves the console — unlike the callback key, which is derived per app
// and delivered, this one is never given to anybody.
func NewTagSigner(current, previous string) (*TagSigner, error) {
	if strings.TrimSpace(current) == "" {
		return nil, ErrNoTagKey
	}
	if previous != "" && previous == current {
		// A rotation that rotated to itself. Accepting it would leave an
		// operator believing a key had been retired while every signature
		// still verifies under it.
		return nil, errors.New("objstore: the previous scan tag key is identical to the current one — that is not a rotation")
	}
	s := &TagSigner{current: newTagKey(current)}
	if previous != "" {
		p := newTagKey(previous)
		s.previous = &p
	}
	return s, nil
}

// newTagKey derives the public identifier for a key. It is a domain-separated
// hash rather than any part of the key itself, so a tag can name which key
// signed it without the tag becoming a place the key leaks.
func newTagKey(secret string) tagKey {
	h := hmac.New(sha256.New, []byte("carlos-scan-tag-key-id"))
	h.Write([]byte(secret))
	return tagKey{secret: []byte(secret), id: hex.EncodeToString(h.Sum(nil))[:16]}
}

// Sign returns the value for the TagSignature tag: v1:<key-id>:<mac>.
func (s *TagSigner) Sign(f scanFacts) string {
	return sigFormat + ":" + s.current.id + ":" + hex.EncodeToString(mac(s.current.secret, f))
}

// Verify reports whether sig is a signature this deployment issued over f, and
// whether it was issued under the PREVIOUS key — which is valid, and wants
// re-signing so the old key can eventually be dropped.
//
// Every failure mode is the same answer: false. A malformed value, an unknown
// key id, a truncated MAC and a deliberate forgery are indistinguishable to a
// caller and should be, because the response to all of them is identical —
// treat it as no verdict and scan the object.
func (s *TagSigner) Verify(f scanFacts, sig string) (ok bool, stale bool) {
	parts := strings.Split(sig, ":")
	if len(parts) != 3 || parts[0] != sigFormat {
		return false, false
	}
	got, err := hex.DecodeString(parts[2])
	if err != nil || len(got) != sha256.Size {
		return false, false
	}
	switch parts[1] {
	case s.current.id:
		return hmac.Equal(got, mac(s.current.secret, f)), false
	}
	if s.previous != nil && parts[1] == s.previous.id {
		return hmac.Equal(got, mac(s.previous.secret, f)), true
	}
	return false, false
}

// mac is the signature over the facts, under one key.
//
// THE ENCODING IS LENGTH-PREFIXED, NOT DELIMITED, and that is not fastidiousness.
// An S3 object key may contain any byte a delimiter could be — `|`, `:`, a
// newline, a NUL. With a delimiter, an app that controls its own object keys
// can arrange for two different (bucket, key, version, verdict, at) tuples to
// serialise identically, and then a signature legitimately issued for one
// object is a valid signature for another. Length prefixes make that
// impossible rather than unlikely.
//
// The format label goes in first, so a future encoding cannot collide with
// this one either.
func mac(secret []byte, f scanFacts) []byte {
	h := hmac.New(sha256.New, secret)
	for _, s := range []string{sigFormat, f.bucket, f.key, f.version, f.verdict, f.at} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	return h.Sum(nil)
}
