// Package-file doc: control/serial is the deploy signal (carlos-deploy spec
// §3): an UNSIGNED counter the console bumps after any bucket write a box
// loop consumes. It carries no authority — it can only trigger verified work
// sooner — which is why it is the one object in the bucket outside the
// Ed25519 envelope. Boxes react to any CHANGE, not only increments, so a
// reset or a lost-increment race can never wedge a box into ignoring bumps.
//
// app_policy_rev says "some app policy changed" (#1357): the console sets it
// to a fresh random token (BumpSerialAppPolicy) in the same CAS that bumps
// the serial after it writes or deletes a control/app-policy/ object, and a
// fleet box that sees it move lists the policies early. It is one opaque
// token for the whole deployment because every fleet box of every account
// reads this unsigned object: a per-account or per-app field would publish
// other accounts' ids and activity to every tenant's box. It is random, not
// a counter, because a binary that predates it drops it on its own bump; a
// counter could drop to zero and climb back to a value a box last saw, so a
// box that missed the middle read would miss the change. A random token
// never repeats, so a drop costs at most one spurious listing, or, when it
// lands before a box saw the token (the box sees the same empty value
// twice), a wait for the fleet backstop, as before this field. BumpSerial
// copies it forward, so an unrelated bump of a current binary never hides a
// policy change.
package release

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// SerialKey deliberately sits at the bucket top level: nothing that lists or
// parses app shapes (ChannelsPrefix, appPrefix) ever sees it.
const SerialKey = "control/serial"

type SerialDoc struct {
	Schema   int    `json:"schema"`
	Serial   int64  `json:"serial"`
	BumpedAt string `json:"bumped_at"`
	// AppPolicyRev is the app-policy token (package doc); empty until the
	// first policy write, and omitted from the object while empty.
	AppPolicyRev string `json:"app_policy_rev,omitempty"`
}

// ReadSerial returns the current serial, its etag for CAS, and nil for a
// missing object (zero doc, "" etag) — absence is the ordinary pre-first-bump
// state, not an error. A present-but-unparseable object also reads as the
// zero doc WITH its real etag, so the next bump overwrites the garbage.
func ReadSerial(ctx context.Context, s Store) (SerialDoc, string, error) {
	body, etag, err := s.Get(ctx, SerialKey)
	if errors.Is(err, os.ErrNotExist) {
		return SerialDoc{}, "", nil
	}
	if err != nil {
		return SerialDoc{}, "", err
	}
	var doc SerialDoc
	if json.Unmarshal(body, &doc) != nil {
		return SerialDoc{}, etag, nil // garbage: recoverable, next bump replaces it
	}
	return doc, etag, nil
}

// BumpSerial increments the serial with a small CAS retry loop, carrying the
// app-policy token forward unchanged. Callers must treat failure as
// log-only: a lost bump costs latency (the hourly floor still converges
// everything), never correctness, and must never fail the user-facing write
// that triggered it.
func BumpSerial(ctx context.Context, s Store, now time.Time) error {
	return bumpSerial(ctx, s, func(doc SerialDoc) (SerialDoc, error) {
		return SerialDoc{Schema: 1, Serial: doc.Serial + 1, BumpedAt: now.UTC().Format(time.RFC3339), AppPolicyRev: doc.AppPolicyRev}, nil
	})
}

// BumpSerialAppPolicy is BumpSerial that also sets a fresh app-policy token,
// for the console after it writes or deletes a control/app-policy/ object.
// Failure is log-only, exactly as for BumpSerial.
func BumpSerialAppPolicy(ctx context.Context, s Store, now time.Time) error {
	return bumpSerial(ctx, s, func(doc SerialDoc) (SerialDoc, error) {
		rev, err := newAppPolicyRev()
		if err != nil {
			return SerialDoc{}, err
		}
		return SerialDoc{Schema: 1, Serial: doc.Serial + 1, BumpedAt: now.UTC().Format(time.RFC3339), AppPolicyRev: rev}, nil
	})
}

// newAppPolicyRev returns 16 random bytes as 32 hex characters.
func newAppPolicyRev() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// bumpSerial is the CAS loop both bumps share: next builds the doc to write
// from the one just read, afresh on every attempt.
func bumpSerial(ctx context.Context, s Store, next func(SerialDoc) (SerialDoc, error)) error {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		doc, etag, err := ReadSerial(ctx, s)
		if err != nil {
			return err
		}
		nextDoc, err := next(doc)
		if err != nil {
			return err
		}
		body, err := json.Marshal(nextDoc)
		if err != nil {
			return err
		}
		// A caller whose context ended stops here, before the write, every
		// attempt: a store may ignore the context (DirStore does), and a
		// request that has ended must announce nothing (db region forward,
		// Astra round 1, P2).
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err = s.Put(ctx, SerialKey, body, etag); err == nil {
			return nil
		} else if errors.Is(err, ErrCASConflict) {
			lastErr = err
			continue // someone else bumped — their change signal serves ours too,
			// but retry so OUR write's announcement isn't silently coalesced away
		} else {
			return err
		}
	}
	return fmt.Errorf("bump %s: lost CAS race %d times: %w", SerialKey, 4, lastErr)
}
