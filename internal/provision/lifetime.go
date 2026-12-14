package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"

	"github.com/carlosframework/platform/internal/release"
)

// The host incarnation slot is the durable lifetime of a hostname on a
// claims-off deployment: control/host-incarnations/<host>.json names the
// record key (account and app) that owns the hostname and the incarnation
// number of that lifetime. A record is trusted only while LifetimeOf says
// the slot still vouches for it. The slot is written only by conditional
// writes, so two creators of one hostname cannot both win.

const (
	// SlotLive is a lifetime in progress; SlotRetired is one that ended.
	SlotLive    = "live"
	SlotRetired = "retired"
)

// HostIncarnation is the body of a host incarnation slot. Account and App
// are the record key the lifetime belongs to. RecordETag is set only by a
// migration slot, binding it to the one record body it was written for.
type HostIncarnation struct {
	Incarnation uint64 `json:"incarnation"`
	State       string `json:"state"`
	Account     string `json:"account"`
	App         string `json:"app"`
	Intent      string `json:"intent,omitempty"`
	RecordETag  string `json:"record_etag,omitempty"`
}

// Valid reports whether the slot is a well-formed body.
func (h HostIncarnation) Valid() bool {
	return h.Incarnation > 0 && (h.State == SlotLive || h.State == SlotRetired) &&
		h.Account != "" && h.App != ""
}

// HostIncarnationKey is the slot's bucket key, or "" for a host that fails
// ValidHostShape.
func HostIncarnationKey(host string) string {
	if !ValidHostShape(host) {
		return ""
	}
	return "control/host-incarnations/" + host + ".json"
}

// ErrSlotMalformed marks a slot body that does not decode or is not Valid.
var ErrSlotMalformed = errors.New("provision: host incarnation slot is malformed")

// ErrLifetimeExhausted marks an incarnation number that does not fit the
// console's int64 counters. It is refused before anything is written.
var ErrLifetimeExhausted = errors.New("provision: lifetime counter exhausted")

// ReadHostIncarnation returns the slot and the ETag it was read under, or
// nil, "", nil when no slot exists.
func ReadHostIncarnation(ctx context.Context, s release.Store, host string) (*HostIncarnation, string, error) {
	key := HostIncarnationKey(host)
	if key == "" {
		return nil, "", fmt.Errorf("provision: host incarnation slot: invalid host %q", host)
	}
	raw, etag, err := s.Get(ctx, key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", nil
		}
		return nil, "", err
	}
	var slot HostIncarnation
	if err := json.Unmarshal(raw, &slot); err != nil {
		return nil, "", fmt.Errorf("%w: %s: %w", ErrSlotMalformed, key, err)
	}
	if !slot.Valid() {
		return nil, "", fmt.Errorf("%w: %s: failed validation", ErrSlotMalformed, key)
	}
	if slot.Incarnation > math.MaxInt64 {
		return nil, etag, fmt.Errorf("%s: %w", host, ErrLifetimeExhausted)
	}
	return &slot, etag, nil
}

// WriteHostIncarnation writes the slot conditionally and returns the new
// ETag. ifMatch == "" is create-only (a lost race is release.ErrCASConflict);
// otherwise the write is guarded by If-Match.
func WriteHostIncarnation(ctx context.Context, s release.Store, host string, slot HostIncarnation, ifMatch string) (string, error) {
	key := HostIncarnationKey(host)
	if key == "" {
		return "", fmt.Errorf("provision: host incarnation slot: invalid host %q", host)
	}
	if !slot.Valid() {
		return "", fmt.Errorf("%w: refusing to write an invalid slot for %s", ErrSlotMalformed, host)
	}
	body, err := json.Marshal(slot)
	if err != nil {
		return "", err
	}
	return s.Put(ctx, key, body, ifMatch)
}

// LifetimeVerdict is LifetimeOf's answer. LifetimeCorrupt and
// LifetimeUnreadable are for callers that could not read the record or the
// slot; LifetimeOf itself answers only valid or stale.
type LifetimeVerdict int

const (
	LifetimeValid LifetimeVerdict = iota
	LifetimeStale
	LifetimeCorrupt
	LifetimeUnreadable
)

// LifetimeOf decides whether the slot vouches for the record read under
// recordETag. Pure: it reads nothing.
func LifetimeOf(rec *Record, recordETag string, slot *HostIncarnation) LifetimeVerdict {
	if rec == nil || rec.Retired {
		return LifetimeStale
	}
	owned := slot != nil && slot.Account == rec.Account && slot.App == rec.App
	switch {
	case rec.Incarnation == 0 && rec.IncarnationMigrating == "":
		if slot == nil {
			return LifetimeValid
		}
	case rec.IncarnationMigrating != "":
		if slot == nil {
			return LifetimeValid
		}
		if slot.Incarnation == 1 && slot.State == SlotLive && owned &&
			slot.Intent == "migration "+rec.IncarnationMigrating && slot.RecordETag == recordETag {
			return LifetimeValid
		}
	default:
		if owned && slot.State == SlotLive && slot.Incarnation == rec.Incarnation {
			return LifetimeValid
		}
	}
	return LifetimeStale
}

// TombstoneBody turns a record body into its tombstone: schema, host,
// account, app, incarnation and record_seq (the last two only when present)
// are kept, retired is set, everything else is dropped but a kind that
// cannot hold data (static, service): a tombstone is a record still, and
// without it the hostname history's check would take the tombstone of an
// exempt record for one the history should have marked (#1952). Write it
// with WriteRecord against before, so record_seq advances by one.
func TombstoneBody(before []byte) ([]byte, error) {
	fields, _, err := RecordSequence(before)
	if err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	for _, name := range []string{"schema", "host", "account", "app", "incarnation", "record_seq", "demo", "demo_claim"} {
		if v, ok := fields[name]; ok {
			out[name] = v
		}
	}
	if kind, err := decodeKindFields(before); err == nil && !(Record{Kind: kind.Kind}).DataKind() {
		out["kind"] = json.RawMessage(strconv.Quote(kind.Kind))
	}
	out["retired"] = json.RawMessage(strconv.FormatBool(true))
	return json.Marshal(out)
}

// ErrRecordCorrupt marks a record body that does not decode or disagrees
// with its own path.
var ErrRecordCorrupt = errors.New("provision: record is corrupt")

// GetRecordRaw reads one record including a tombstone. A corrupt body
// returns ErrRecordCorrupt with raw and etag still set, so a caller can act
// on exactly what it observed. A store error returns no bytes.
func GetRecordRaw(ctx context.Context, s release.Store, acct, app, host string) (rec *Record, raw []byte, etag string, err error) {
	raw, etag, err = s.Get(ctx, RecordKey(acct, app, host))
	if err != nil {
		return nil, nil, "", err
	}
	rec, err = decodeRecordAt(raw, acct, app, host)
	return rec, raw, etag, err
}

func decodeRecordAt(raw []byte, acct, app, host string) (*Record, error) {
	decoded, err := DecodeRecord(raw)
	if err != nil {
		return nil, fmt.Errorf("provision: record %s/%s/%s: %w: %w", acct, app, host, ErrRecordCorrupt, err)
	}
	if decoded.Account != acct || decoded.App != app || decoded.Host != host {
		return nil, fmt.Errorf("provision: record %s/%s/%s: %w: record disagrees with its own path", acct, app, host, ErrRecordCorrupt)
	}
	return &decoded, nil
}
