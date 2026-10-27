package provision

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// RuntimeRootfsV1 is Record.Runtime for a rootfs image: the registry's
// value, so the record and the row it converges onto cannot disagree on the
// spelling. Plan 4's create door writes provision.RuntimeRootfsV1.
const RuntimeRootfsV1 = registry.RuntimeRootfsV1

// RuntimeFromManifest is the runtime and hibernation a record is minted with
// for a release: a rootfs release gives RuntimeRootfsV1 and a pointer to a
// copy of its Hibernate; anything else (nil included) gives "", nil, which
// leaves a binary record exactly as it is minted today.
func RuntimeFromManifest(m *release.Manifest) (runtime string, hibernate *bool) {
	if m == nil || !m.IsRootfs() {
		return "", nil
	}
	h := m.Hibernate
	return RuntimeRootfsV1, &h
}

// validateRuntime is ValidateShape's runtime rails: an unknown runtime
// refuses (ValidRuntime), and a rootfs-v1 record is an instance whose
// process the activator spawns from its image, with its hibernation stated,
// and nothing a rootfs instance does not have in v1: no upstream, no unit,
// no replica role or placements, no pool (D6) and no seed (D5).
func validateRuntime(rec Record) error {
	if !registry.ValidRuntime(rec.Runtime) {
		return fmt.Errorf("runtime %q: want \"\" or %q", rec.Runtime, RuntimeRootfsV1)
	}
	if rec.Runtime != RuntimeRootfsV1 {
		return nil
	}
	switch {
	case rec.Hibernate == nil:
		return errors.New("runtime rootfs-v1 with no hibernate: a rootfs record states its hibernation at mint, from the release")
	case rec.KindOrDefault() != "instance":
		return fmt.Errorf("runtime rootfs-v1 with kind %s: a rootfs image runs as an instance", rec.KindOrDefault())
	case len(rec.AddrsOrDefault()) > 0:
		return errors.New("runtime rootfs-v1 with addr: the activator spawns a rootfs instance, so it proxies to no upstream")
	case rec.Unit != "":
		return errors.New("runtime rootfs-v1 with unit: a rootfs instance's units are the platform's own")
	case rec.Role != "":
		return fmt.Errorf("runtime rootfs-v1 with role %s: a rootfs record is never a replica", rec.Role)
	case len(rec.Replicas) > 0:
		return errors.New("runtime rootfs-v1 with replicas: a rootfs record names no replica placements")
	case rec.Pool != "":
		return errors.New("runtime rootfs-v1 with pool: a rootfs record is never pooled")
	case rec.Seed != nil:
		return errors.New("runtime rootfs-v1 with seed: seeds and imports are not offered for rootfs records")
	}
	return nil
}

// ErrRuntimeProtected is WriteRecord's refusal of a write that changes an
// instance's runtime, or a rootfs instance's hibernation, after its mint
// (spec §5.0). Either changes only by deletion and a new mint.
var ErrRuntimeProtected = errors.New("provision: an instance's runtime, and a rootfs instance's hibernation, are fixed when it is created")

// runtimeFields is all runtimeFixed reads of a record body. Decoding with
// encoding/json, as DecodeRecord does, gives the same answer every reader of
// the record gets; protectedSpellings first makes sure there is only one
// key it could have matched, for every field here (protectedKeys is derived
// from these tags, so the two cannot diverge).
type runtimeFields struct {
	Runtime   string          `json:"runtime"`
	Hibernate *bool           `json:"hibernate"`
	Host      string          `json:"host"`
	Region    string          `json:"region"`
	Move      json.RawMessage `json:"move"`
}

// protectedKeys are the fields runtimeFixed protects: the json key of every
// field of runtimeFields, read from its tags.
var protectedKeys = func() []string {
	t := reflect.TypeOf(runtimeFields{})
	keys := make([]string, 0, t.NumField())
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" {
			panic("provision: runtimeFields." + t.Field(i).Name + " needs a json key")
		}
		keys = append(keys, name)
	}
	return keys
}()

// protectedSpellings refuses a body that carries a protected field under a
// spelling other than its own ("RUNTIME", "Hibernate", "REGION"). It runs
// on both bodies before every exemption runtimeFixed makes (create,
// write-back, tombstone). encoding/json
// matches keys case-insensitively and the last one wins, and
// AdvanceRecordSequence re-marshals the fields sorted, so two spellings
// could pass the guard in one order and be stored in the other.
// RecordSequence already refuses an exact duplicate.
func protectedSpellings(fields map[string]json.RawMessage) error {
	for name := range fields {
		for _, k := range protectedKeys {
			if name != k && strings.EqualFold(name, k) {
				return ErrRecordSequence
			}
		}
	}
	return nil
}

// runtimeFixed is WriteRecord's guard, run on the body it is handed and
// again on the final bytes it puts: before is the stored body the write is
// If-Match'd on ({} for a create), body the one it writes. Either carrying a
// protected field under another spelling is ErrRecordSequence. A create
// passes. So does a write-back that moves no field (record_seq aside: a
// fence or a supersede writes the stored bytes again, even a record that
// would not pass below), and the exact tombstone of before (retirement
// ends the life; the hostname's next life is a new mint). Otherwise the
// runtime must be byte-equal, a stored rootfs-v1 record's hibernate must
// be present in both and equal, and a stored record with a runtime keeps
// its region and gets no move (rootfsStaysPut, a RootfsMoveError). A body
// that does not decode is ErrRecordSequence, as RecordSequence answers it.
func runtimeFixed(before, body []byte) error {
	prior, _, err := RecordSequence(before)
	if err != nil {
		return err
	}
	next, _, err := RecordSequence(body)
	if err != nil {
		return err
	}
	if err := protectedSpellings(prior); err != nil {
		return err
	}
	if err := protectedSpellings(next); err != nil {
		return err
	}
	if len(prior) == 0 {
		return nil
	}
	if sameFieldsButSeq(prior, next) || isTombstoneOf(before, next) {
		return nil
	}
	var was, now runtimeFields
	if json.Unmarshal(before, &was) != nil || json.Unmarshal(body, &now) != nil {
		return ErrRecordSequence
	}
	if was.Runtime != now.Runtime {
		return ErrRuntimeProtected
	}
	if was.Runtime == RuntimeRootfsV1 && (was.Hibernate == nil || now.Hibernate == nil || *was.Hibernate != *now.Hibernate) {
		return ErrRuntimeProtected
	}
	return rootfsStaysPut(was, now)
}

// isTombstoneOf reports whether next, a body's fields, is
// TombstoneBody(before) with record_seq left to WriteRecord's own
// sequencing (the final bytes, and a store wrapper's nested WriteRecord,
// carry the advanced counter).
func isTombstoneOf(before []byte, next map[string]json.RawMessage) bool {
	tomb, err := TombstoneBody(before)
	if err != nil {
		return false
	}
	want, _, err := RecordSequence(tomb)
	if err != nil {
		return false
	}
	return sameFieldsButSeq(want, next)
}

// sameFieldsButSeq reports whether a and b carry the same fields with the
// same values, compared compacted (a sequenced write re-marshals them), and
// record_seq not compared.
func sameFieldsButSeq(a, b map[string]json.RawMessage) bool {
	n := 0
	for k, v := range a {
		if k == "record_seq" {
			continue
		}
		n++
		w, ok := b[k]
		if !ok || !sameJSON(v, w) {
			return false
		}
	}
	_, seq := b["record_seq"]
	if seq {
		n++
	}
	return n == len(b)
}

func sameJSON(a, b []byte) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return false
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}

// RootfsMoveError is a move a record's runtime refuses: a record minted
// with a runtime (rootfs-v1, or one this build does not know, which is
// fixed and inert) never moves. It wraps ErrMoveConflict, as SeedMoveError
// does, so a door that meets it under a CAS can answer its own sentence.
type RootfsMoveError struct{ Host string }

func (e *RootfsMoveError) Error() string {
	return ErrMoveConflict.Error() + ": " + e.Host + " has a runtime, and a record with a runtime does not move"
}

func (e *RootfsMoveError) Unwrap() error { return ErrMoveConflict }

// rootfsMoveRefusal is the runtime rule of every write that moves a record
// (the move-start transitions and SetRecordRegion), beside seedMoveRefusal
// at each of its call sites, under the record CAS. Any non-empty runtime
// refuses. WriteRecord holds the same rule on the bytes it stores
// (rootfsStaysPut), for a writer that bypasses the transitions.
func rootfsMoveRefusal(rec *Record) error {
	if rec.Runtime != "" {
		return &RootfsMoveError{Host: rec.Host}
	}
	return nil
}

// rootfsStaysPut is runtimeFixed's move rule, after its create, write-back
// and tombstone exemptions: a stored record with a runtime keeps its region
// and is never given a move (a move it somehow already carries may only be
// left as it is or cleared).
func rootfsStaysPut(was, now runtimeFields) error {
	if was.Runtime == "" {
		return nil
	}
	if now.Region != was.Region || (moveSet(now.Move) && !(moveSet(was.Move) && sameJSON(was.Move, now.Move))) {
		return &RootfsMoveError{Host: was.Host}
	}
	return nil
}

// moveSet reports whether a record body's move field carries a move.
func moveSet(raw json.RawMessage) bool {
	return len(raw) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}
