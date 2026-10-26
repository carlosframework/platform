package hafresh

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Marker is a release marker's carlos_release record: which box let the
// host go, for which lifetime, at which replica position and files
// generation, and whether that release was clean (the final sync
// succeeded and the files tree was complete). Only a clean marker can let
// a box keep its local copy; every other release writes Clean false.
type Marker struct {
	V        int       `json:"v"`
	Box      string    `json:"box"`
	IID      string    `json:"iid"`
	Lifetime string    `json:"lifetime"`
	TXID     uint64    `json:"txid"`
	FilesGen string    `json:"files_gen"`
	At       time.Time `json:"at"`
	Clean    bool      `json:"clean"`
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
type View struct {
	Absent bool
	Lock   Lock
	ETag   string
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
func DecodeLock(body []byte, etag string) (View, error) {
	var l Lock
	if err := json.Unmarshal(body, &l); err != nil {
		return View{}, fmt.Errorf("hafresh: decode lock: %w", err)
	}
	if l.ExpiresAt.IsZero() {
		return View{}, errors.New("hafresh: the lock has no expiry")
	}
	return View{Lock: l, ETag: etag}, nil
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
