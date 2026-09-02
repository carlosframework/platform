// The scan result object: apps/<acct>/<app>/scan-results/<sha256(key)>.json.
//
// It exists for one narrow case, and the case is not hypothetical. tag()
// declines to write a verdict when the object already carries eight foreign
// tags (S3 caps an object at ten) or when the pre-write tag read is denied.
// Both refusals are deliberate — they stop one object stalling a whole sweep —
// and the sweep tolerates them because it re-lists every 24h.
//
// A queue item does not. The on-demand drain scans, gets a real verdict, and
// deletes the item; without somewhere else to put that verdict the status door
// would answer "pending" forever while the callback said "clean". The app's
// declared source of truth would never arrive, and the two answers it did get
// would disagree.
//
// KEYED BY sha256(key), NOT by a queue id: the door asks by key, and ULID-named
// queue items would mean listing the whole prefix on every poll.
//
// AND VERSION-BOUND, which is the part that has been got wrong three times in
// this design's reviews. Without it: v1 scanned, tag not written because the
// cap fired, result says clean; the tenant overwrites with v2; the tag is still
// absent, the door falls through to the result object, and answers clean for
// bytes nobody has read. That is precisely the laundering the verdict tag's own
// version binding exists to stop, reintroduced by the mechanism meant to close
// a gap in it.
package objstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// ScanResultSchema is pinned; an unknown schema refuses rather than guessing.
const ScanResultSchema = 1

// ScanResult is a verdict that was reached but could not be written onto the
// object it describes.
type ScanResult struct {
	Schema  int    `json:"schema"`
	Key     string `json:"key"`
	Verdict string `json:"verdict"`
	// Version is the object version this verdict judged. A result whose
	// version does not match the object's current one is not an answer about
	// the object that is there now.
	Version   string    `json:"version"`
	Engine    string    `json:"engine,omitempty"`
	Signature string    `json:"signature,omitempty"`
	At        time.Time `json:"at"`
}

// ScanResultKey is where one key's unrecorded verdict lives.
//
// Under the APP's prefix, so PurgeApp removes it with everything else and the
// name-claim gate can see it. A top-level results prefix would survive app
// deletion invisibly, which is the same argument that keeps the queue here.
func ScanResultKey(acct, app, objectKey string) string {
	sum := sha256.Sum256([]byte(objectKey))
	return release.AppPrefix(acct, app) + "scan-results/" + hex.EncodeToString(sum[:]) + ".json"
}

// ScanResultsPrefix is the whole set, for the age sweep and for deletion when
// an app stops being scannable.
func ScanResultsPrefix(acct, app string) string {
	return release.AppPrefix(acct, app) + "scan-results/"
}

// WriteScanResult records a verdict the object itself could not carry.
//
// READ-THEN-CAS, not create-only. release.Store.Put has exactly two modes, and
// the second write for a key is a REPLACE: v1 unrecordable, tenant uploads v2,
// v2 also unrecordable. A create-only write there returns ErrCASConflict and
// silently drops the v2 verdict, leaving the door on "pending" until a sweep
// happens to tag it.
//
// The caller must have re-read store.json immediately before calling this. The
// race is the one writeSidecar documents — read the record, scan for seconds,
// a teardown and PurgeApp land, and a write under the purged prefix succeeds —
// but the consequence here is worse than a stranded sidecar. A stranded queue
// item is drained on the next tick because its index entry survives; a stranded
// result object is found by nothing, blocks the app-name claim gate, and
// because materialize counts any key under an app prefix and fails toward
// keeping the row, it RESURRECTS the deleted app on the next console boot.
func WriteScanResult(ctx context.Context, s release.Store, acct, app string, res *ScanResult) error {
	res.Schema = ScanResultSchema
	body, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	key := ScanResultKey(acct, app, res.Key)

	for attempt := 0; attempt < 2; attempt++ {
		_, etag, err := s.Get(ctx, key)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("objstore: read scan result %s/%s: %w", acct, app, err)
		}
		if errors.Is(err, os.ErrNotExist) {
			etag = "" // create-only
		}
		if _, err := s.Put(ctx, key, body, etag); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				continue // somebody moved under us; re-read and try once more
			}
			return fmt.Errorf("objstore: write scan result %s/%s: %w", acct, app, err)
		}
		return nil
	}
	return fmt.Errorf("objstore: write scan result %s/%s: lost the race twice", acct, app)
}

// ReadScanResult answers only about currentVersion. A result recorded for
// different bytes is ABSENT, not stale-but-usable: the comparison lives here so
// no door and no app ever handles the version token, and so nobody can forget
// to make it.
func ReadScanResult(ctx context.Context, s release.Store, acct, app, objectKey, currentVersion string) (*ScanResult, error) {
	raw, _, err := s.Get(ctx, ScanResultKey(acct, app, objectKey))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var res ScanResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("objstore: scan result %s/%s: %w", acct, app, err)
	}
	if res.Schema != ScanResultSchema {
		return nil, fmt.Errorf("objstore: scan result %s/%s: schema %d is not %d",
			acct, app, res.Schema, ScanResultSchema)
	}
	if res.Version != currentVersion {
		// Recorded about bytes that are no longer there.
		return nil, nil
	}
	return &res, nil
}

// DeleteScanResult drops one key's result — called when a later scan DOES
// persist a verdict onto the object, so the fallback cannot outlive the real
// answer.
func DeleteScanResult(ctx context.Context, s release.Store, acct, app, objectKey string) error {
	err := s.Delete(ctx, ScanResultKey(acct, app, objectKey))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
