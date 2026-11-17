package hafresh

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Marker is a release marker's carlos_release record: which box let the
// host go, for which lifetime, at which replica position and files
// generation, and whether that release was clean (the final sync
// succeeded and the files tree was complete). Only a clean marker can let
// a box keep its local copy; every other release writes Clean false.
//
// Settled says the releasing holder never replicated under the lease (a
// failed wake before replication, an acquire's late-acknowledgement
// cleanup, an adoption): no replica request of its can be in flight. A
// holder that did replicate never writes it, even after a final sync
// that succeeded: litestream's store close cancels its monitors' requests
// (compaction, snapshot, retention) without proof that S3 did not get
// them. An unclean marker that is not settled may therefore have a write
// in flight into the prefix the successor writes, so DecideAcquire holds
// it for a lease term from At (MarkerOpensAt). A clean marker opens at
// once whatever it says (Paul, 2026-11-12: the drain's fast handover
// stays); storage generations close that exposure. Markers written before
// the field read as not settled.
type Marker struct {
	V        int       `json:"v"`
	Box      string    `json:"box"`
	IID      string    `json:"iid"`
	Lifetime string    `json:"lifetime"`
	TXID     uint64    `json:"txid"`
	FilesGen string    `json:"files_gen"`
	At       time.Time `json:"at"`
	Clean    bool      `json:"clean"`
	Settled  bool      `json:"settled,omitempty"`
	// Finalized says the release's replica finalization (final sync and
	// store close) and its final files commit both succeeded: the marker is
	// unclean only for a reason that left no storage write outstanding (a
	// files tree that could not be published completely, a local release
	// record that could not be written). Its storage exposure is then a
	// clean marker's, and it opens at once like one (2026-11-12 follow-up:
	// files objects are create-only and the manifest moves by CAS, so a
	// files-only release cannot collide the way an L0 can).
	Finalized bool `json:"finalized,omitempty"`
}

// MarkerOpensAt is when m lets another holder take the lock, for a lease
// term of term: at once (the zero time) when m is clean, settled or
// finalized;
// otherwise At plus term, the same margin an expired lock gives a write
// its dead owner already sent (N-HA9). At is written after the holder's
// finalization, so every replica request it sent was sent before At.
// Every marker the lease package writes carries an At (releaseWithMarker
// stamps it); one without reads as written at the zero time, long open.
func MarkerOpensAt(m Marker, term time.Duration) time.Time {
	if m.Clean || m.Settled || m.Finalized || m.At.IsZero() {
		return time.Time{}
	}
	return m.At.Add(term)
}

// Lock is lock.json as region HA reads it: litestream's lease fields, plus
// the release marker an HA host's lock carries once it is released.
type Lock struct {
	Generation int64     `json:"generation"`
	ExpiresAt  time.Time `json:"expires_at"`
	Owner      string    `json:"owner"`
	Release    *Marker   `json:"carlos_release,omitempty"`
}

// View is one read of a lock: absent, or the lock and the ETag it was read
// at. Every conditional write is made against exactly the ETag of the
// view it classified.
//
// Unknown lists, sorted, the lock body's carlos_ keys this binary does not
// know (UnknownFields): a later release's lock, which every take refuses
// (ReasonUnknownField). Nil when there are none.
type View struct {
	Absent  bool
	Lock    Lock
	ETag    string
	Unknown []string
}

// knownLockFields are the lock body keys this binary reads. Any other key
// starting carlos_ was written by a later release (storage generations
// writes carlos_generation and carlos_release_g), and a take that does not
// know what it means must not write over it. Other keys are ignored:
// litestream may add fields of its own.
var knownLockFields = map[string]bool{"generation": true, "expires_at": true, "owner": true, "carlos_release": true}

// UnknownFields is the sorted list of body's top-level carlos_ keys that
// are not knownLockFields, nil when there are none. A body that is not a
// JSON object is an error.
func UnknownFields(body []byte) ([]string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	var unknown []string
	for k := range fields {
		if strings.HasPrefix(k, "carlos_") && !knownLockFields[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	return unknown, nil
}

// MarkerOwnerPrefix starts a release marker's owner. A marker is never a
// box owner (ParseOwner refuses it), so an old reader that only knows
// owners and expiry sees an expired lease of nobody it knows.
const MarkerOwnerPrefix = "released/v1;"

// markerExpiry is a marker's expires_at: long past, so every reader,
// litestream's own included, reads the lock as free of holders. Region HA
// never takes one on expiry alone; it reads the marker.
var markerExpiry = time.Unix(0, 0).UTC()

// MarkerOwner is the owner a marker for m carries:
// released/v1;ref=<box>;iid=<iid>, iid= left out while it is unknown.
func MarkerOwner(m Marker) string {
	s := MarkerOwnerPrefix + "ref=" + m.Box
	if m.IID != "" {
		s += ";iid=" + m.IID
	}
	return s
}

// MarkerBody is the lock.json body that releases an HA lock at
// generation: expired since 1970, owned by the marker owner, with m as its
// carlos_release. The generation stays the released lease's; the next
// take writes generation+1.
func MarkerBody(generation int64, m Marker) ([]byte, error) {
	if m.Box == "" {
		return nil, errors.New("hafresh: a release marker names its box")
	}
	return json.Marshal(Lock{Generation: generation, ExpiresAt: markerExpiry, Owner: MarkerOwner(m), Release: &m})
}

// DecodeLock reads a lock.json body read at etag. A body that is not a
// lock, or a lock with no expiry, is an error, never "free": absence is
// only ever S3's own answer, which the caller reads before calling this.
// The view's Unknown lists the carlos_ fields this binary does not know.
func DecodeLock(body []byte, etag string) (View, error) {
	var l Lock
	if err := json.Unmarshal(body, &l); err != nil {
		return View{}, fmt.Errorf("hafresh: decode lock: %w", err)
	}
	if l.ExpiresAt.IsZero() {
		return View{}, errors.New("hafresh: the lock has no expiry")
	}
	unknown, err := UnknownFields(body)
	if err != nil {
		return View{}, fmt.Errorf("hafresh: decode lock: %w", err)
	}
	return View{Lock: l, ETag: etag, Unknown: unknown}, nil
}

// HAOn reports whether the lock is HA-format: a release marker (the
// carlos_release record, or a marker owner), or an owner that parses with
// ;ha=1. An HA-format lock is never written by the legacy acquire, and a
// box treats its host as HA from then on.
func (v View) HAOn() bool {
	if v.Absent {
		return false
	}
	if v.Lock.Release != nil || strings.HasPrefix(v.Lock.Owner, MarkerOwnerPrefix) {
		return true
	}
	o, ok := ParseOwner(v.Lock.Owner)
	return ok && o.HA
}
