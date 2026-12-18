package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The hostname history (nearest-region never-reuse; spec
// docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md
// §1, §4). A mark at control/hosts-used/<host>.json means "this hostname may
// hold data". Every data-kind create writer puts one, create-only, before it
// persists anything; no code path ever deletes one. Beside the marks live two
// objects whose names cannot be hostnames: @mode (the console's history
// mode) and @floor (the oldest record-writing build allowed once active).

// HostsUsedPrefix is where the marks, the mode and the floor live, in the
// console's control store.
const HostsUsedPrefix = "control/hosts-used/"

// HostsModeKey and HostsFloorKey start with "@", which no valid hostname
// does, so a listing of HostsUsedPrefix tells them from marks.
const (
	HostsModeKey  = HostsUsedPrefix + "@mode"
	HostsFloorKey = HostsUsedPrefix + "@floor"
)

// The history modes (spec §4). Absent in the store means incomplete. The
// history becomes active, or is invalidated by an operator, only offline
// with the console stopped (console hosts-used); a serving console can only
// move active to invalidated.
const (
	HostsModeIncomplete  = "incomplete"
	HostsModeActive      = "active"
	HostsModeInvalidated = "invalidated"
)

// ErrKindChange refuses an in-place write that changes a record's kind: an
// exempt record (static, service) must never become a data kind without the
// mark its create would have written.
var ErrKindChange = errors.New("provision: a record's kind cannot change")

// HostUse is a mark's body. It records who first marked the hostname and
// why. A released name stays marked. Only import can use its additional
// binding, and only after checking storage again.
type HostUse struct {
	Host    string     `json:"host"`
	Account string     `json:"account"`
	App     string     `json:"app"`
	Kind    string     `json:"kind"`
	Source  string     `json:"source"`
	At      time.Time  `json:"at"`
	Import  *ImportUse `json:"import,omitempty"`
}

// ImportUse binds a single attempt to the exact input and app lifetime.
// Only the finish of a rolled-back seed can make this binding retryable.
type ImportUse struct {
	ID          string     `json:"id"`
	Fingerprint string     `json:"fingerprint"`
	RolledBack  bool       `json:"rolled_back,omitempty"`
	Evidence    string     `json:"evidence,omitempty"`
	ReleasedBy  string     `json:"released_by,omitempty"`
	ReleasedAt  *time.Time `json:"released_at,omitempty"`
}

// HostsUsedKey is host's mark key, or "" for a host that fails
// ValidHostShape (uppercase, a trailing dot, a slash, "@mode").
func HostsUsedKey(host string) string {
	if !ValidHostShape(host) {
		return ""
	}
	return HostsUsedPrefix + host + ".json"
}

// MarkHostUsed writes u's mark create-only. fresh reports that this call
// wrote it; a mark already present is (false, nil) and its body is left as
// it was. Any other store error passes through: the caller does not know
// whether the hostname is marked.
func MarkHostUsed(ctx context.Context, s release.Store, u HostUse) (fresh bool, err error) {
	key := HostsUsedKey(u.Host)
	if key == "" {
		return false, fmt.Errorf("provision: hosts used: %q is not a hostname", u.Host)
	}
	body, err := json.Marshal(u)
	if err != nil {
		return false, err
	}
	if _, err := s.Put(ctx, key, body, ""); err != nil {
		if errors.Is(err, release.ErrCASConflict) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// HostIsUsed reports whether host's mark exists. An unreadable store is an
// error, never "unused".
func HostIsUsed(ctx context.Context, s release.Store, host string) (bool, error) {
	key := HostsUsedKey(host)
	if key == "" {
		return false, fmt.Errorf("provision: hosts used: %q is not a hostname", host)
	}
	_, _, err := s.Get(ctx, key)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	}
	return false, err
}

// DataKind reports whether a record of r's kind can hold data: every kind
// but static and service (spec §1). An addr-backed instance is a data kind,
// because its Addrs can change. Sidecars are always data kinds and are
// marked by their own writer.
func (r Record) DataKind() bool {
	switch r.KindOrDefault() {
	case "static", "service":
		return false
	}
	return true
}

func validHostsMode(m string) bool {
	switch m {
	case HostsModeIncomplete, HostsModeActive, HostsModeInvalidated:
		return true
	}
	return false
}

// HostsState is the @mode object: the mode, and the facts that go with it.
// A merge-A body carries the mode alone, and still reads.
type HostsState struct {
	Mode string `json:"mode"`
	// Examined is the regions and fleets activation examined
	// ("region:<code>", "fleet:<name>"). A data-kind create anywhere else
	// is refused once active (S4).
	Examined []string `json:"examined,omitempty"`
	// FleetTargets is, for each fleet on the roster at activation, the
	// listing targets it used (its boxes and its bucket).
	FleetTargets map[string][]string `json:"fleet_targets,omitempty"`
	// RegionTargets is the listing targets the regions used at activation:
	// closing a fleet never excuses one of them.
	RegionTargets []string `json:"region_targets,omitempty"`
	// FirstBox is, for each fleet recorded since activation at its first
	// add-box (#519), that box's label: its add-box completes the
	// enrollment while no box of that label is active.
	FirstBox map[string]string `json:"first_box,omitempty"`
	// Closed is the fleets closed instead of scanned ("fleet:<name>"),
	// which take no data-kind create.
	Closed []string `json:"closed,omitempty"`
	// Reason says why the history was invalidated.
	Reason string    `json:"reason,omitempty"`
	At     time.Time `json:"at,omitempty"`
}

// ReadHostsState reads @mode. Absent is {Mode: incomplete} with no ETag. A
// body that does not name a known mode is an error, never a default.
func ReadHostsState(ctx context.Context, s release.Store) (HostsState, string, error) {
	raw, etag, err := s.Get(ctx, HostsModeKey)
	if errors.Is(err, os.ErrNotExist) {
		return HostsState{Mode: HostsModeIncomplete}, "", nil
	}
	if err != nil {
		return HostsState{}, "", err
	}
	var st HostsState
	if err := json.Unmarshal(raw, &st); err != nil {
		return HostsState{}, "", fmt.Errorf("provision: hosts used: %s: %w", HostsModeKey, err)
	}
	if !validHostsMode(st.Mode) {
		return HostsState{}, "", fmt.Errorf("provision: hosts used: %s names no known mode (%q)", HostsModeKey, st.Mode)
	}
	return st, etag, nil
}

// WriteHostsState writes @mode on ifMatch ("" is create-only, as Store.Put)
// and returns the new ETag. A lost race is release.ErrCASConflict.
func WriteHostsState(ctx context.Context, s release.Store, st HostsState, ifMatch string) (string, error) {
	if !validHostsMode(st.Mode) {
		return "", fmt.Errorf("provision: hosts used: unknown mode %q", st.Mode)
	}
	body, err := json.Marshal(st)
	if err != nil {
		return "", err
	}
	return s.Put(ctx, HostsModeKey, body, ifMatch)
}

// ReadHostsMode reads @mode's mode alone (ReadHostsState).
func ReadHostsMode(ctx context.Context, s release.Store) (mode, etag string, err error) {
	st, etag, err := ReadHostsState(ctx, s)
	return st.Mode, etag, err
}

// WriteHostsMode writes a state carrying the mode alone (WriteHostsState).
func WriteHostsMode(ctx context.Context, s release.Store, mode, ifMatch string) (string, error) {
	return WriteHostsState(ctx, s, HostsState{Mode: mode}, ifMatch)
}

// HostsFloor is the oldest console and CLI build allowed to write records
// once the history is active (spec §4).
type HostsFloor struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// ReadHostsFloor reads @floor; absent is (nil, "", nil).
func ReadHostsFloor(ctx context.Context, s release.Store) (*HostsFloor, string, error) {
	raw, etag, err := s.Get(ctx, HostsFloorKey)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	var f HostsFloor
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, "", fmt.Errorf("provision: hosts used: %s: %w", HostsFloorKey, err)
	}
	return &f, etag, nil
}

// WriteHostsFloor writes @floor on ifMatch, as WriteHostsMode. A floor that
// names no commit is refused and nothing is written: roll-console.sh checks
// commits only, so it would refuse every later console roll (#442).
func WriteHostsFloor(ctx context.Context, s release.Store, f HostsFloor, ifMatch string) (string, error) {
	if f.Commit == "" {
		return "", fmt.Errorf("provision: hosts used: %s: the floor names no commit", HostsFloorKey)
	}
	body, err := json.Marshal(f)
	if err != nil {
		return "", err
	}
	return s.Put(ctx, HostsFloorKey, body, ifMatch)
}

// checkKindUnchanged is WriteRecord's kind immutability for an in-place
// write (a create from {} never reaches it). before is the If-Match read and
// body the exact bytes about to be written. Both are decoded as
// DecodeRecord decodes a record (json.Unmarshal into the field: names match
// case-insensitively and a later match wins), so the check sees the kind
// every reader will see, whatever spellings or order the bytes carry. A
// tombstone is no live record (and names only an exempt kind,
// TombstoneBody), so retiring a record of any kind still lands. Absent and "" read as
// instance. A body that does not decode is refused, except an exact rewrite
// of before's own bytes (exact), which changes nothing.
func checkKindUnchanged(before, body []byte, exact bool) error {
	a, errA := decodeKindFields(body)
	if errA == nil && a.Retired {
		return nil
	}
	b, errB := decodeKindFields(before)
	if errA != nil || errB != nil {
		if exact {
			return nil
		}
		return ErrKindChange
	}
	if kindOrInstance(a.Kind) != kindOrInstance(b.Kind) {
		return ErrKindChange
	}
	return nil
}

// kindFields is the part of a record body the kind check reads, with the
// same tags Record and the tombstone use.
type kindFields struct {
	Kind    string `json:"kind"`
	Retired bool   `json:"retired"`
}

func decodeKindFields(raw []byte) (kindFields, error) {
	var f kindFields
	err := json.Unmarshal(raw, &f)
	return f, err
}

func kindOrInstance(k string) string {
	if k == "" {
		return "instance"
	}
	return k
}
