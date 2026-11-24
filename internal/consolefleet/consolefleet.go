// Package consolefleet is the one place the names behind the console's
// fleet socket live, shared by root's console step (internal/host), the
// edge that forwards fleet boxes' console calls (internal/edge) and the
// console that answers them (cmd/console), so none of the three can drift.
//
// The design: root gives console.service a runtime directory with one
// drop-in (DropInPath, DropInBody); systemd creates Dir when the console
// starts, owned by the console's user, and removes it when the console
// stops; the console binds Socket in it, serving only the box doors
// (BoxDoor); the edge forwards to Socket while root's record (Record)
// says the console holds the directory alone. Nothing here is read from a
// route record: records are not a tenancy boundary (a legacy direct-S3
// fleet box can write them), and Dir is under /run, which only root can
// create entries in. docs/superpowers/specs/
// 2026-11-24-hub-console-address-from-install-design.md has the argument.
package consolefleet

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"
)

const (
	// RuntimeDirName is the runtime directory root gives console.service.
	// The carlos- prefix is the platform's: internal/caps refuses it to
	// every app's runtime_dir (caps.ReservedRuntimeDir).
	RuntimeDirName = "carlos-console"
	// Dir is where systemd creates it.
	Dir = "/run/" + RuntimeDirName
	// Socket is the console's fleet listener, in Dir.
	Socket = Dir + "/fleet.sock"

	// Unit is the one unit root gives the directory to.
	Unit = "console.service"
	// DropInPath is root's drop-in on Unit.
	DropInPath = "/etc/systemd/system/" + Unit + ".d/70-carlos-fleet-socket.conf"
	// DropInBody sets no mode and no preservation, so a runtime directory
	// the unit already has keeps its own settings: the default mode 0755
	// and no preservation are what root checks for (Record.Exclusive).
	DropInBody = "[Service]\nRuntimeDirectory=" + RuntimeDirName + "\n"

	// StatusDir is root's public store for its record and its
	// reload-pending marker.
	StatusDir = "/var/lib/carlos-console-fleet"
	// StatusFile is the record's name in StatusDir.
	StatusFile = "status.json"
	// ReloadPending is the marker root writes before it changes the
	// drop-in and removes after a daemon-reload succeeds.
	ReloadPending = "reload-pending"

	// MaxRecord caps a record read.
	MaxRecord = 4096
)

// Outcomes of root's console step.
const (
	OutcomeInstalled = "installed"
	OutcomeUnchanged = "unchanged"
	OutcomeRemoved   = "removed"
	OutcomeAbsent    = "absent"
	OutcomeFailed    = "failed"
)

// Record is root's last console step. The edge acts on two fields:
// Exclusive, true when root saw the drop-in applied, the unit's runtime
// directory settings as the design needs them, no other claim on Dir and
// Dir (if present) owned by the console's user; and ConsoleUID, that user,
// which Dir's owner must still be when the edge forwards (task 3 review
// R1 P1: a process that held Dir before root looked keeps it whatever the
// claims on disk say, and the owner is what tells them apart).
type Record struct {
	Schema     int       `json:"schema"`
	Outcome    string    `json:"outcome"`
	Reason     string    `json:"reason,omitempty"`
	Exclusive  bool      `json:"exclusive"`
	ConsoleUID int       `json:"console_uid"`
	At         time.Time `json:"at"`
}

// DecodeRecord is the strict reading the edge and the agent share: at most
// MaxRecord bytes, one JSON document, no unknown field, schema 1, a known
// outcome.
func DecodeRecord(raw []byte) (Record, error) {
	if len(raw) > MaxRecord {
		return Record{}, fmt.Errorf("console fleet record: %d bytes, the limit is %d", len(raw), MaxRecord)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var r Record
	if err := dec.Decode(&r); err != nil {
		return Record{}, fmt.Errorf("console fleet record: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return Record{}, errors.New("console fleet record: more than one JSON document")
	}
	if r.Schema != 1 {
		return Record{}, fmt.Errorf("console fleet record: schema %d, want 1", r.Schema)
	}
	if r.ConsoleUID < 0 {
		return Record{}, fmt.Errorf("console fleet record: console_uid %d", r.ConsoleUID)
	}
	switch r.Outcome {
	case OutcomeInstalled, OutcomeUnchanged, OutcomeRemoved, OutcomeAbsent, OutcomeFailed:
	default:
		return Record{}, fmt.Errorf("console fleet record: unknown outcome %q", r.Outcome)
	}
	return r, nil
}

// BoxDoor reports whether r is one of the box doors the hub hands to the
// local console, and the only requests the console's fleet socket answers:
// POST, a clean path, no raw path, under /api/fleet/replicas/ or
// /api/fleet/seeds/ (a box's placed and failed reports).
func BoxDoor(r *http.Request) bool {
	p := r.URL.Path
	if r.Method != http.MethodPost || r.URL.RawPath != "" || path.Clean(p) != p {
		return false
	}
	return strings.HasPrefix(p, "/api/fleet/replicas/") || strings.HasPrefix(p, "/api/fleet/seeds/")
}
