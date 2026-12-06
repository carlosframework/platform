package managedboot

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

const (
	// IdentityPath says "this is a managed box": root:root 0644 in the
	// root-owned /etc/carlos, written once at the first boot's commit.
	IdentityPath = "/etc/carlos/managed-box.json"
	// RootAdmissionDir is root:root 0700, created at the commit; Task 3's
	// verified admission owns what is inside it.
	RootAdmissionDir = "/var/lib/carlos-managed-root"
	// AdmittedMarker is written once by root's verified admission and never
	// removed. Every workload unit is conditioned on it.
	AdmittedMarker = RootAdmissionDir + "/admitted"
	// HoldPath is root's verified hold record and HeldMarker its commit
	// point (managed fleets 2c-lite, rule 21): written once by root's
	// verified hold commit and never removed. Every workload unit is
	// conditioned on HeldMarker's absence.
	HoldPath   = RootAdmissionDir + "/hold.json"
	HeldMarker = RootAdmissionDir + "/held"
	// KeyStatusPath is the fleet secrets key's status, root 0644 (Task 4).
	KeyStatusPath = "/etc/carlos/managed-key-status.json"
)

// Identity is the managed box's root-owned record of who it is and which
// key its console signs with.
type Identity struct {
	Fleet         string `json:"fleet"`
	Label         string `json:"label"`
	Op            string `json:"op"`
	ReleasePubkey string `json:"release_pubkey"`
}

var errIdentity = errors.New("managedboot: invalid managed box identity")

// Validate checks every field against the same allowlists as LaunchInput.
func (id Identity) Validate() error {
	if !nameRE.MatchString(id.Fleet) || !nameRE.MatchString(id.Label) || !opRE.MatchString(id.Op) || !validPubkey(id.ReleasePubkey) {
		return errIdentity
	}
	return nil
}

// IdentityOf is the identity a box enrolled from in records.
func IdentityOf(in LaunchInput) Identity {
	return Identity{Fleet: in.Fleet, Label: in.Label, Op: in.Op, ReleasePubkey: in.Frozen.ReleasePubkey}
}

// EncodeIdentity is the one encoding of IdentityPath's bytes.
func EncodeIdentity(id Identity) ([]byte, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(id)
	if err != nil {
		return nil, errIdentity
	}
	return append(b, '\n'), nil
}

// ParseIdentity reads IdentityPath's bytes strictly: unknown fields,
// trailing values, invalid fields and any encoding other than
// EncodeIdentity's are refused.
func ParseIdentity(b []byte) (Identity, error) {
	var id Identity
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&id) != nil {
		return Identity{}, errIdentity
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return Identity{}, errIdentity
	}
	canonical, err := EncodeIdentity(id)
	if err != nil || !bytes.Equal(canonical, b) {
		return Identity{}, errIdentity
	}
	return id, nil
}

// LoadIdentity reads root+IdentityPath. The bool is "this is a managed
// box": false with no error only when the file (or /etc/carlos) is absent.
// Every component from root down is opened without following a symlink and
// must be owned by root and not writable by group or other; a file that is
// there but fails any check is a managed box with an error, never "not
// managed".
func LoadIdentity(root string) (Identity, bool, error) {
	return loadIdentity(root, 0)
}

// LoadIdentityAs is LoadIdentity with owner.UID as the expected owner in
// place of root. Only tests call it, for a fake root they own.
func LoadIdentityAs(root string, owner RootOwner) (Identity, bool, error) {
	return loadIdentity(root, owner.UID)
}
