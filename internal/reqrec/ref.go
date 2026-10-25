package reqrec

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"strings"
	"time"
)

// A reference code is what a blocked visitor reads out to the app's owner. It
// is self-describing on purpose: it carries the rule, the tier, the minute and
// the box, so the console can still say which rule fired (and offer the
// exception) when the full record was sampled away or evicted from the log
// sink. Sealing it with the deployment's mesh key stops anyone minting a code
// that points support at a rule that never fired.
//
// Layout, 25 bytes, then lower-case Crockford base32 without padding (40
// characters, no leftover bits):
//
//	0      high nibble version (1), low nibble flags (bit 0 = sealed)
//	1-4    Unix minutes, uint32 big-endian
//	5      tier
//	6-9    RuleHash
//	10-11  BoxHash
//	12-19  random nonce, so two blocks in one minute get different codes
//	20-24  first 5 bytes of HMAC-SHA256(key, "carlos-edge-ref\n" + bytes 0-19),
//	       zero when unsealed
//
// The nonce is 8 bytes because codes are not sampled: every block mints one,
// and the console finds a record by its code. With 3 bytes, 300 blocks of one
// rule in one minute on one box shared a nonce about once in 370 minutes,
// and a shared code shows one request's record for another. With 8 the
// chance is negligible at any rate a box can serve.

// Tier is the protection tier that produced a block.
type Tier uint8

const (
	TierNone Tier = iota
	TierHard
	TierProbe
	TierAttack
	TierTenant
	TierBurst
	TierChallenge
)

var tierNames = [...]string{"none", "hard", "probe", "attack", "tenant", "burst", "challenge"}

func (t Tier) String() string {
	if int(t) < len(tierNames) {
		return tierNames[t]
	}
	return "unknown"
}

// Ref is a decoded reference code. Verified is only true when the code is
// sealed and one of the keys given to ParseRef matched.
type Ref struct {
	At       time.Time
	Tier     Tier
	RuleHash uint32
	BoxHash  uint16
	Sealed   bool
	Verified bool
}

var (
	ErrBadRef    = errors.New("reqrec: malformed reference code")
	ErrForgedRef = errors.New("reqrec: reference code seal does not verify")
)

const (
	refLen     = 25
	refVersion = 1
	flagSealed = 1
	macOffset  = 20
	macLen     = refLen - macOffset

	refAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	refSealTag  = "carlos-edge-ref\n"
)

var refEncoding = base32.NewEncoding(refAlphabet).WithPadding(base32.NoPadding)

// RuleHash is the 4-byte identity of a rule id inside a reference code.
func RuleHash(ruleID string) uint32 {
	sum := sha256.Sum256([]byte("carlos-edge-rule\n" + ruleID))
	return binary.BigEndian.Uint32(sum[:4])
}

// BoxHash is the 2-byte identity of a box name inside a reference code.
func BoxHash(box string) uint16 {
	sum := sha256.Sum256([]byte("carlos-edge-box\n" + box))
	return binary.BigEndian.Uint16(sum[:2])
}

func refMAC(key, head []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(refSealTag))
	m.Write(head)
	return m.Sum(nil)[:macLen]
}

func encodeRef(b []byte) string { return refEncoding.EncodeToString(b) }

// NewRef mints a code for a block at the given time. A nil or empty key writes
// an unsealed code, which a box without the mesh key still has to be able to
// show.
func NewRef(at time.Time, tier Tier, ruleID, box string, key []byte) string {
	var b [refLen]byte
	b[0] = refVersion << 4
	if len(key) > 0 {
		b[0] |= flagSealed
	}
	binary.BigEndian.PutUint32(b[1:5], uint32(at.Unix()/60))
	b[5] = byte(tier)
	binary.BigEndian.PutUint32(b[6:10], RuleHash(ruleID))
	binary.BigEndian.PutUint16(b[10:12], BoxHash(box))
	// crypto/rand does not fail on supported platforms; if it ever did, a
	// zero nonce only costs uniqueness, not correctness.
	_, _ = rand.Read(b[12:macOffset])
	if len(key) > 0 {
		copy(b[macOffset:], refMAC(key, b[:macOffset]))
	}
	return encodeRef(b[:])
}

// normalizeRef undoes what people do to a code on its way back to us: case,
// spacing, hyphens, and the look-alike letters Crockford folds together.
// It is CanonicalRef without the shape check.
func normalizeRef(code string) string {
	var sb strings.Builder
	for _, c := range strings.ToLower(code) {
		switch c {
		case ' ', '-':
			continue
		case 'o':
			c = '0'
		case 'i', 'l':
			c = '1'
		}
		sb.WriteRune(c)
	}
	return sb.String()
}

// CanonicalRef returns the one spelling of a pasted code that the edge
// writes into a record's ref field: lower case, no spaces or hyphens, and
// Crockford's look-alikes folded (o to 0, i and l to 1). ParseRef verifies
// this form and the console looks records up by it, so a code that verifies
// always finds its record. A string that cannot be a code (wrong length, a
// letter outside the alphabet) is ErrBadRef; the version, tier and seal are
// ParseRef's to judge.
func CanonicalRef(code string) (string, error) {
	s := normalizeRef(code)
	if len(s) != refEncoding.EncodedLen(refLen) {
		return "", ErrBadRef
	}
	if b, err := refEncoding.DecodeString(s); err != nil || len(b) != refLen {
		return "", ErrBadRef
	}
	return s, nil
}

// ParseRef decodes a code. With keys given, a sealed code must verify against
// one of them (current key first, then the next one during rotation) or it is
// ErrForgedRef. With no keys it decodes with Verified=false, which is how a
// reader without the mesh key still gets the rule and the time. Empty keys are
// ignored, so a caller passing a missing key gets the no-keys behaviour.
func ParseRef(code string, keys ...[]byte) (Ref, error) {
	s, err := CanonicalRef(code)
	if err != nil {
		return Ref{}, err
	}
	b, _ := refEncoding.DecodeString(s) // CanonicalRef decoded it already
	if b[0]>>4 != refVersion || b[5] > byte(TierChallenge) {
		return Ref{}, ErrBadRef
	}
	r := Ref{
		At:       time.Unix(int64(binary.BigEndian.Uint32(b[1:5]))*60, 0).UTC(),
		Tier:     Tier(b[5]),
		RuleHash: binary.BigEndian.Uint32(b[6:10]),
		BoxHash:  binary.BigEndian.Uint16(b[10:12]),
		Sealed:   b[0]&flagSealed != 0,
	}
	if !r.Sealed {
		return r, nil
	}
	checked := false
	for _, k := range keys {
		if len(k) == 0 {
			continue
		}
		checked = true
		if hmac.Equal(b[macOffset:], refMAC(k, b[:macOffset])) {
			r.Verified = true
			return r, nil
		}
	}
	if checked {
		return Ref{}, ErrForgedRef
	}
	return r, nil
}
