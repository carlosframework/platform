package signin

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"
)

// ListPrefix is where the per-account revocation lists live in the
// deployment bucket (spec §6.1).
const ListPrefix = "control/signin/revocations/"

// ListLifetime bounds valid_until - signed_at.
const ListLifetime = 10 * time.Minute

// MaxListBytes bounds a list object read from the bucket. A list keeps one
// entry per subject removed in the last 12 h + 5 min (about 90 bytes
// each), so this is over ten thousand removals; a larger object is
// refused, which closes the account's sign-in apps (fail closed).
const MaxListBytes = 1 << 20

// listDomain separates a list signature from every other root-key
// signature.
const listDomain = "carlos signin-revocations v1\n"

// ListKey is the bucket key of sqid's list, or "" when sqid is not a valid
// account sqid, so no caller can build a key outside ListPrefix.
func ListKey(sqid string) string {
	if !validAccount(sqid) {
		return ""
	}
	return ListPrefix + sqid + ".json"
}

// Entry is one revocation: a subject's cutoff, or (All) the account-wide
// cutoff. A pass is void when an entry for its subject, or the all entry,
// has At >= the pass's iat.
type Entry struct {
	Sub string `json:"sub,omitempty"`
	All bool   `json:"all,omitempty"`
	At  int64  `json:"at"`
}

// List is the revocation list payload (spec §6.1). Field order is the wire
// order.
type List struct {
	V          int     `json:"v"`
	Account    string  `json:"a"`
	Revision   uint64  `json:"revision"`
	Entries    []Entry `json:"entries"`
	SignedAt   int64   `json:"signed_at"`
	ValidUntil int64   `json:"valid_until"`
}

type listWire struct {
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

func (l List) valid() error {
	if l.V != 1 || !validAccount(l.Account) || l.Revision == 0 || l.Entries == nil {
		return errors.New("signin: list shape")
	}
	if l.SignedAt <= 0 || l.ValidUntil <= l.SignedAt || l.ValidUntil-l.SignedAt > int64(ListLifetime/time.Second) {
		return errors.New("signin: list lifetime")
	}
	seen := make(map[string]bool, len(l.Entries))
	all := false
	for _, e := range l.Entries {
		if e.At <= 0 {
			return errors.New("signin: list entry shape")
		}
		switch {
		case e.All && e.Sub == "":
			if all {
				return errors.New("signin: two account-wide entries")
			}
			all = true
		case !e.All && hex64Re.MatchString(e.Sub):
			if seen[e.Sub] {
				return errors.New("signin: duplicate subject entry")
			}
			seen[e.Sub] = true
		default:
			return errors.New("signin: list entry shape")
		}
	}
	return nil
}

// SignList produces the bucket object for l. Nil entries are written as
// an empty array.
func SignList(priv ed25519.PrivateKey, l List) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("signin: no signing key")
	}
	if l.Entries == nil {
		l.Entries = []Entry{}
	}
	if err := l.valid(); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(l)
	if err != nil {
		return nil, err
	}
	b := base64.StdEncoding.EncodeToString(payload)
	wire, err := json.Marshal(listWire{Payload: b,
		Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(listDomain+b)))})
	if err != nil {
		return nil, err
	}
	if len(wire) > MaxListBytes {
		// Every edge would refuse it: fail here, where it is seen.
		return nil, errors.New("signin: list over MaxListBytes")
	}
	return wire, nil
}

// OpenList checks the signature, the shape and that the list names sqid.
// It does not judge the time: the publisher reads the revision of an
// expired list too, and the edge asks Cutoffs.Current at each admission.
func OpenList(pub ed25519.PublicKey, wire []byte, sqid string) (List, error) {
	if len(pub) != ed25519.PublicKeySize {
		return List{}, errors.New("signin: no public key")
	}
	if len(wire) == 0 || len(wire) > MaxListBytes {
		return List{}, errors.New("signin: list length")
	}
	var w listWire
	if err := decodeCanonical(wire, &w); err != nil {
		return List{}, err
	}
	sig, err := b64std.DecodeString(w.Sig)
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, []byte(listDomain+w.Payload), sig) {
		return List{}, errors.New("signin: bad list signature")
	}
	payload, err := b64std.DecodeString(w.Payload)
	if err != nil {
		return List{}, errors.New("signin: list encoding")
	}
	var l List
	if err := decodeCanonical(payload, &l); err != nil {
		return List{}, err
	}
	if err := l.valid(); err != nil {
		return List{}, err
	}
	if !eq(l.Account, sqid) {
		return List{}, errors.New("signin: list names another account")
	}
	return l, nil
}

// Cutoffs is a list as admission reads it: its time window, each subject's
// newest cutoff and the account-wide one, so judging a pass is two lookups
// however many removals the list holds (spec §3.7). It shares nothing with
// the list it was made from and never changes, so any number of requests
// may read one.
type Cutoffs struct {
	signedAt, validUntil int64
	subs                 map[string]int64
	all                  int64
	hasAll               bool
}

// Cutoffs indexes the list. OpenList lets one entry per subject and one
// account-wide entry through; should a list hold more, the newest counts,
// since a pass is void under any entry at or after its iat.
func (l List) Cutoffs() Cutoffs {
	c := Cutoffs{signedAt: l.SignedAt, validUntil: l.ValidUntil, subs: make(map[string]int64, len(l.Entries))}
	for _, e := range l.Entries {
		if e.All {
			if !c.hasAll || e.At > c.all {
				c.all, c.hasAll = e.At, true
			}
			continue
		}
		if at, ok := c.subs[e.Sub]; !ok || e.At > at {
			c.subs[e.Sub] = e.At
		}
	}
	return c
}

// Current is the admission window of spec §6.3, judged at now on the
// edge's clock: signed_at < now + 5 min and now + 5 min < valid_until. It
// is asked at every admission, never once when the list arrives.
func (c Cutoffs) Current(now time.Time) bool {
	lim := now.Add(MaxClockSkew)
	return time.Unix(c.signedAt, 0).Before(lim) && lim.Before(time.Unix(c.validUntil, 0))
}

// Voids reports whether the list revokes a pass for sub issued at iat: an
// entry for sub, or the account-wide entry, with at >= iat.
func (c Cutoffs) Voids(sub string, iat int64) bool {
	if c.hasAll && c.all >= iat {
		return true
	}
	at, ok := c.subs[sub]
	return ok && at >= iat
}
