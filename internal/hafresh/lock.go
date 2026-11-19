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
	// MinTXID is the lowest TXID a storage generations take from this
	// marker may start at (TakeBound): written only by the release of a
	// generations lock whose take never switched head.json (a refusal, a
	// failure before or during the take, a lost race), so that the bound
	// that take enforced, its predecessor's clean TXID or an earlier
	// failed take's MinTXID, outlives the release that replaced that
	// marker. Additive and inside the record: absent (0) on every other
	// marker.
	MinTXID uint64 `json:"min_txid,omitempty"`
	// Gen is the marker's format, not part of its record: true for a
	// storage-generations host's marker, written with the owner suffix
	// ;gen=1 and its record in carlos_release_g instead of carlos_release
	// (spec §9), so that a binary from before storage generations refuses
	// it. DecodeLock sets it from the field it read; MarkerOwner and
	// MarkerBody write the format it names. It is never serialized inside
	// the record, so a local release record does not carry it
	// (SameRecord compares records without it).
	Gen bool `json:"-"`
}

// TakeBound is the TXID a generation take over m must reach (the lease's
// PlanStart lower bound): the TXID a clean m records, or MinTXID, the
// bound a failed take carried forward, whichever is higher.
func (m Marker) TakeBound() uint64 {
	b := m.MinTXID
	if m.Clean && m.TXID > b {
		b = m.TXID
	}
	return b
}

// SameRecord reports whether m and o record the same release, whatever
// format each was (or will be) written in: Gen is left out.
func (m Marker) SameRecord(o Marker) bool {
	m.Gen = o.Gen
	return m == o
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
//
// A storage-generations host (spec §9) writes two more fields: a held lock
// carries GenName (carlos_generation, the holder's generation), and its
// release marker keeps its record in carlos_release_g, which decodes into
// Release with Release.Gen set. Lock's JSON (lockJSON) writes Release under
// the field its Gen names, and with neither set its bytes are the release
// before storage generations wrote.
//
// MinTXID (carlos_min_txid) is a held generations lock's take bound: the
// lowest TXID its take may start at, carried from the lock that take was
// acquired over (View.TakeBound), so that a holder dying before its switch
// or its release does not drop the bound a clean release set. The holder's
// first lock write after its switch leaves it out.
type Lock struct {
	Generation int64
	ExpiresAt  time.Time
	Owner      string
	Release    *Marker
	GenName    string
	MinTXID    uint64
}

// lockJSON is Lock's body: the field order and names lock.json has always
// had, then the two storage-generations fields, each left out when unset.
type lockJSON struct {
	Generation int64     `json:"generation"`
	ExpiresAt  time.Time `json:"expires_at"`
	Owner      string    `json:"owner"`
	Release    *Marker   `json:"carlos_release,omitempty"`
	ReleaseG   *Marker   `json:"carlos_release_g,omitempty"`
	GenName    string    `json:"carlos_generation,omitempty"`
	MinTXID    uint64    `json:"carlos_min_txid,omitempty"`
}

// MarshalJSON writes l with its marker record under carlos_release_g when
// the marker's Gen is set, carlos_release otherwise.
func (l Lock) MarshalJSON() ([]byte, error) {
	j := lockJSON{Generation: l.Generation, ExpiresAt: l.ExpiresAt, Owner: l.Owner, GenName: l.GenName, MinTXID: l.MinTXID}
	if l.Release != nil && l.Release.Gen {
		j.ReleaseG = l.Release
	} else {
		j.Release = l.Release
	}
	return json.Marshal(j)
}

// UnmarshalJSON reads a lock body. A carlos_release_g record decodes into
// Release with Gen set. Both records at once, an empty or null
// carlos_release_g, a carlos_generation that is not a non-empty string, or
// a carlos_min_txid that is present but not a non-negative integer (null
// included) is an error: a generations field this binary cannot read is never read
// as absent, so the lock is never taken as an ordinary one.
func (l *Lock) UnmarshalJSON(b []byte) error {
	var j struct {
		lockJSON
		ReleaseG json.RawMessage `json:"carlos_release_g"`
		GenName  json.RawMessage `json:"carlos_generation"`
		MinTXID  json.RawMessage `json:"carlos_min_txid"`
	}
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*l = Lock{Generation: j.Generation, ExpiresAt: j.ExpiresAt, Owner: j.Owner, Release: j.Release}
	if j.MinTXID != nil {
		// Present: a non-negative integer. null is malformed, never "no
		// bound": absent is the only way to write none.
		if string(j.MinTXID) == "null" || json.Unmarshal(j.MinTXID, &l.MinTXID) != nil {
			return errors.New("hafresh: carlos_min_txid is not a TXID")
		}
	}
	if j.GenName != nil {
		if err := json.Unmarshal(j.GenName, &l.GenName); err != nil || l.GenName == "" {
			return errors.New("hafresh: carlos_generation is not a generation name")
		}
	}
	if j.ReleaseG != nil {
		var m *Marker
		if err := json.Unmarshal(j.ReleaseG, &m); err != nil || m == nil {
			return errors.New("hafresh: carlos_release_g is not a release record")
		}
		if l.Release != nil {
			return errors.New("hafresh: the lock carries both carlos_release and carlos_release_g")
		}
		m.Gen = true
		l.Release = m
	}
	return nil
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

// knownLockFields are the lock body keys this binary reads, storage
// generations' carlos_generation, carlos_release_g and carlos_min_txid
// included. Any other
// key starting carlos_ was written by a later release, and a take that does
// not know what it means must not write over it. Other keys are ignored:
// litestream may add fields of its own.
var knownLockFields = map[string]bool{"generation": true, "expires_at": true, "owner": true,
	"carlos_release": true, "carlos_release_g": true, "carlos_generation": true, "carlos_min_txid": true}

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

// markerGenSuffix ends a storage-generations marker's owner (spec §9). A
// binary from before storage generations finds that owner with no
// carlos_release record and refuses it (ReasonBadMarker).
const markerGenSuffix = ";gen=1"

// MarkerOwner is the owner a marker for m carries:
// released/v1;ref=<box>;iid=<iid>, iid= left out while it is unknown, and
// ;gen=1 appended when m is a storage-generations marker (m.Gen).
func MarkerOwner(m Marker) string {
	s := MarkerOwnerPrefix + "ref=" + m.Box
	if m.IID != "" {
		s += ";iid=" + m.IID
	}
	if m.Gen {
		s += markerGenSuffix
	}
	return s
}

// MarkerBody is the lock.json body that releases an HA lock at
// generation: expired since 1970, owned by the marker owner, with m as its
// carlos_release, or as its carlos_release_g when m.Gen (a
// storage-generations host's marker). The generation stays the released
// lease's; the next take writes generation+1.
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
// carlos_release or carlos_release_g record, or a marker owner), a
// storage-generations lock (Generations), or an owner that parses with
// ;ha=1. An HA-format lock is never written by the legacy acquire, and a
// box treats its host as HA from then on.
func (v View) HAOn() bool {
	if v.Absent {
		return false
	}
	if v.Lock.Release != nil || strings.HasPrefix(v.Lock.Owner, MarkerOwnerPrefix) {
		return true
	}
	if v.Generations() {
		return true
	}
	o, ok := ParseOwner(v.Lock.Owner)
	return ok && o.HA
}

// TakeBound is the TXID a generation take over this lock must reach: 0
// for an absent lock; otherwise the higher of the marker's
// (Marker.TakeBound: a clean TXID, or the min_txid a release before a
// switch carried) and the held lock's own carlos_min_txid (Lock.MinTXID:
// the bound a take that died before its switch was acquired with).
func (v View) TakeBound() uint64 {
	if v.Absent {
		return 0
	}
	b := v.Lock.MinTXID
	if m := v.Lock.Release; m != nil && m.TakeBound() > b {
		b = m.TakeBound()
	}
	return b
}

// Generations reports whether the lock is a storage-generations host's: a
// held lock carrying carlos_generation, or a generations release marker
// (carlos_release_g). Generations mode is sticky: every take of such a lock
// writes a generations lock again (lease.classifyAndTake), whatever the
// box's switch says.
func (v View) Generations() bool {
	return v.Lock.GenName != "" || (v.Lock.Release != nil && v.Lock.Release.Gen)
}
