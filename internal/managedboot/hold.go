package managedboot

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The managed box hold (managed fleets 2c-lite Task 1, Paul's rule 21).
//
// Before the console terminates a box it is removing, the box closes
// admission itself. The console signs a hold naming the box's fleet, label
// and launch op with its release key and sends it down the probe path: the
// hub forwards it, unchanged, down that box's own channel and nothing it
// says is a proof. The box's root verifies it against its own root-owned
// identity and commits it in the root admission directory as HoldPath and
// then HeldMarker. Every workload unit's admission drop-in carries
// ConditionPathExists=!HeldMarker beside the admitted condition, so once
// the marker exists systemd starts no workload unit on any routing path (the
// hub fallback, a stale bound proxy, replica routing, another hub). The
// heartbeat then carries the hold id root committed and root's own systemd
// count of workload units still running, which is what the console waits
// for. The hold is one-way: nothing removes HoldPath or HeldMarker, and the
// first hold id is kept and reported for every later hold.

const (
	// HoldKind keeps a hold from verifying as any other payload the
	// console's release key signs (a ready object included) and the reverse.
	HoldKind = "managed-hold"
	// MaxHoldBytes bounds a signed hold on every reader; a real one is
	// about 450 bytes.
	MaxHoldBytes = 1 << 10
)

// HoldRecord is the console's signed statement that this launch of one box
// is being removed and must take no new instances. The identity root holds
// is fleet, label, op and the release key, so the record names every field
// root can check and nothing it cannot.
type HoldRecord struct {
	Schema     int       `json:"schema"`
	Kind       string    `json:"kind"`
	Fleet      string    `json:"fleet"`
	Label      string    `json:"label"`
	Op         string    `json:"op"`
	HoldID     string    `json:"hold_id"`
	DrainStart int64     `json:"drain_start"`
	IssuedAt   time.Time `json:"issued_at"`
}

// Channel is the hub channel the hold is for.
func (h HoldRecord) Channel() string { return h.Fleet + "/" + h.Label }

var (
	errHold = errors.New("managedboot: invalid hold")
	// holdFields are every member of a hold payload, each exactly once.
	holdFields      = []string{"schema", "kind", "fleet", "label", "op", "hold_id", "drain_start", "issued_at"}
	holdReplyFields = []string{"fleet", "label", "op", "hold_id"}
)

func (h HoldRecord) valid() bool {
	return h.Schema == 1 && h.Kind == HoldKind && nameRE.MatchString(h.Fleet) && nameRE.MatchString(h.Label) &&
		opRE.MatchString(h.Op) && nonceRE.MatchString(h.HoldID) && h.DrainStart > 0 && !h.IssuedAt.IsZero() &&
		h.IssuedAt.Location() == time.UTC
}

// SignHold encodes r as the signed {payload, sig} wrapper SignReady uses,
// under the same console release key.
func SignHold(priv ed25519.PrivateKey, r HoldRecord) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("managedboot: no usable signing key for the hold")
	}
	r.IssuedAt = r.IssuedAt.UTC()
	if !r.valid() {
		return nil, errHold
	}
	payload, err := json.Marshal(r)
	if err != nil {
		return nil, errHold
	}
	b64 := base64.StdEncoding.EncodeToString(payload)
	w, err := json.Marshal(readyWrapper{Payload: b64, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(b64)))})
	if err != nil || len(w) > MaxHoldBytes {
		return nil, errHold
	}
	return w, nil
}

// decodeHold is the strict decode VerifyHold and PeekHold share: at most
// MaxHoldBytes, a {payload, sig} wrapper with no grant and no other member
// and nothing after it, and a payload with exactly the hold's members,
// valid. It returns the record and the wrapper.
func decodeHold(wire []byte) (HoldRecord, readyWrapper, error) {
	var w readyWrapper
	if len(wire) > MaxHoldBytes || !strictDecode(wire, &w) {
		return HoldRecord{}, w, errHold
	}
	payload, err := base64.StdEncoding.DecodeString(w.Payload)
	if err != nil {
		return HoldRecord{}, w, errHold
	}
	var r HoldRecord
	if strictProbe(payload, &r, holdFields, "", nil) != nil || !r.valid() {
		return HoldRecord{}, w, errHold
	}
	return r, w, nil
}

// VerifyHold checks wire against pub and the box's identity:
// VerifyReady's strictness, a signature by pub itself, then kind HoldKind,
// schema 1, want's fleet, label and op, a 64-hex hold id, a positive drain
// start and a nonzero UTC IssuedAt. There is no freshness bound: a
// replayed hold can only hold the one launch it names, and holding is
// one-way anyway.
func VerifyHold(pub ed25519.PublicKey, wire []byte, want Identity) (HoldRecord, error) {
	if len(pub) != ed25519.PublicKeySize {
		return HoldRecord{}, errHold
	}
	r, w, err := decodeHold(wire)
	if err != nil {
		return HoldRecord{}, err
	}
	sig, err := base64.StdEncoding.DecodeString(w.Sig)
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, []byte(w.Payload), sig) {
		return HoldRecord{}, errors.New("managedboot: hold signature does not verify")
	}
	if r.Fleet != want.Fleet || r.Label != want.Label || r.Op != want.Op {
		return HoldRecord{}, errors.New("managedboot: hold names another box")
	}
	return r, nil
}

// PeekHold is VerifyHold's strict decode with no signature or identity
// check. It is for routing only (the hub's channel, the box's pre-check),
// never for a decision.
func PeekHold(wire []byte) (HoldRecord, error) {
	r, _, err := decodeHold(wire)
	return r, err
}

// NewHoldID is a fresh hold id: 32 random bytes, hex (NewProbeNonce).
func NewHoldID() (string, error) { return NewProbeNonce() }

// HoldReply is the box's answer to a hold: its identity and the hold id
// root committed, which is the first hold's when there were several.
type HoldReply struct {
	Fleet  string `json:"fleet"`
	Label  string `json:"label"`
	Op     string `json:"op"`
	HoldID string `json:"hold_id"`
}

func (r HoldReply) valid() bool {
	return nameRE.MatchString(r.Fleet) && nameRE.MatchString(r.Label) && opRE.MatchString(r.Op) && nonceRE.MatchString(r.HoldID)
}

// EncodeHoldReply is the one encoding of a valid reply.
func EncodeHoldReply(r HoldReply) ([]byte, error) {
	if !r.valid() {
		return nil, errHold
	}
	b, err := json.Marshal(r)
	if err != nil || len(b) > MaxProbeReply {
		return nil, errHold
	}
	return b, nil
}

// ParseHoldReply decodes at most MaxProbeReply bytes strictly: every
// member exactly once, none null, nothing unknown or trailing.
func ParseHoldReply(b []byte) (HoldReply, error) {
	var r HoldReply
	if len(b) > MaxProbeReply || strictProbe(b, &r, holdReplyFields, "", nil) != nil || !r.valid() {
		return HoldReply{}, errHold
	}
	return r, nil
}

// Answers reports whether r is this box's answer to h: the same fleet,
// label and op and a well-formed hold id, which may be an earlier hold's
// (the box keeps and reports the first).
func (r HoldReply) Answers(h HoldRecord) bool {
	return r.Fleet == h.Fleet && r.Label == h.Label && r.Op == h.Op && nonceRE.MatchString(r.HoldID)
}

// CommitHold is root's commit of a hold: euid 0 only, then CommitHoldAs
// with root as the owner. It returns the hold id root holds, which is the
// first committed hold's.
func CommitHold(root string, wire []byte) (string, error) {
	if os.Geteuid() != 0 {
		return "", errAdmissionRoot
	}
	return CommitHoldAs(root, wire, RootOwner{})
}

// CommitHoldAs is CommitHold with the expected owner given instead of root
// and no euid check. Only CommitHold and tests call it.
//
// The identity is loaded through the no-follow root-owned walk and the
// hold must verify with its release key. Then, under the hold lock (an
// exclusive flock on the admission directory, which every commit and every
// RootHold takes), an existing hold.json that verifies is kept and its id
// returned; otherwise hold.json is written (temp, fsync, rename without
// replacing, directory fsync); then held is created (exclusive, no-follow,
// 0600, fsync, directory fsync), the commit point. Whenever either file
// already exists, it and the directory are fsynced before an id is
// returned. Refusals on the merits wrap ErrAdmissionRefused and write
// nothing; anything else is I/O. Nothing ever removes held or hold.json.
func CommitHoldAs(root string, wire []byte, owner RootOwner) (string, error) {
	id, pub, err := admissionIdentity(root, owner)
	if err != nil {
		if errors.Is(err, errIdentity) {
			return "", refused(err)
		}
		return "", err
	}
	rec, err := VerifyHold(pub, wire, id)
	if err != nil {
		return "", refused(err)
	}
	return commitHold(root, wire, owner, id, pub, rec)
}

// CheckHold is the no-write check the root door makes before anything
// else costs (managed fleets 2c-lite Task 1 review, Astra P2-2 / Fable
// P2-1): CheckHoldAs with root as the owner. CommitHold verifies again.
func CheckHold(root string, wire []byte) error {
	return CheckHoldAs(root, wire, RootOwner{})
}

// CheckHoldAs loads the identity through the no-follow root-owned walk and
// verifies wire against it, writing nothing. Its refusals wrap
// ErrAdmissionRefused exactly as CommitHoldAs's do; anything else is I/O.
// Only CheckHold and tests call it.
func CheckHoldAs(root string, wire []byte, owner RootOwner) error {
	id, pub, err := admissionIdentity(root, owner)
	if err != nil {
		if errors.Is(err, errIdentity) {
			return refused(err)
		}
		return err
	}
	if _, err = VerifyHold(pub, wire, id); err != nil {
		return refused(err)
	}
	return nil
}

// RootHold is root's hold state: RootHoldAs with root as the owner.
func RootHold(root string) (holdID string, held bool, err error) {
	return RootHoldAs(root, RootOwner{})
}

// RootHoldAs is RootHold with the expected owner given instead of root.
// Only RootHold and tests call it.
//
// Not a managed box (no identity: BYO) is ("", false, nil), never an
// error, so a BYO box's starts are never refused. A managed identity that
// fails its checks is ("", true, err). Under the hold lock: no held marker
// is ("", false, nil); a root-owned 0600 single-link marker and a hold.json
// that verifies again are fsynced with the directory and give (first id,
// true, nil); an fsync error is ("", true, err); anything else (a marker
// without a record, a link or another owner's file at either name, a
// record that no longer verifies) is ("", true, err). Anything at held
// still makes systemd refuse starts, so held is true in every doubtful
// case, but no hold id ever comes from one.
func RootHoldAs(root string, owner RootOwner) (holdID string, held bool, err error) {
	id, managed, err := loadIdentity(root, owner.UID)
	if err != nil {
		return "", true, err
	}
	if !managed {
		return "", false, nil
	}
	pub, err := base64.StdEncoding.DecodeString(id.ReleasePubkey)
	if err != nil {
		return "", true, errIdentity
	}
	return rootHeld(root, owner, id, pub)
}

// RootHeldMarker is the cheap answer to "is this box held": RootHeldMarkerAs
// with root as the owner. It reads only whether the held marker is there,
// with no lock, no record read and no fsync, so it never yields a hold id;
// the root door's every answer carries it (review fix: held present on
// every answer, the join's fast tick paying no fsync).
func RootHeldMarker(root string) (bool, error) {
	return RootHeldMarkerAs(root, RootOwner{})
}

// RootHeldMarkerAs is RootHeldMarker with the expected owner given instead
// of root. Only RootHeldMarker and tests call it. Not a managed box is
// (false, nil); a managed identity that fails its checks, or anything at
// the marker's name that is not a root-owned 0600 single-link file, is
// (true, err): doubt is held, as for RootHold. A marker a commit has
// created but not yet fsynced reads as held, the safe direction.
func RootHeldMarkerAs(root string, owner RootOwner) (bool, error) {
	_, managed, err := loadIdentity(root, owner.UID)
	if err != nil {
		return true, err
	}
	if !managed {
		return false, nil
	}
	return heldMarkerPresent(root, owner)
}

// AdmissionDropInsCurrent is root's coverage check before it commits a
// hold: for every unit in required, etc/systemd/system/<unit>.d/
// AdmissionDropInName under root must be a regular, single-link, 0644 file
// of owner's, reached through a chain of owner's directories with no group
// or other write and no link followed, whose bytes are exactly
// AdmissionDropIn. Every other admission drop-in present must be current
// too. Coverage comes from required, an independent list, never from the
// drop-ins that happen to exist; an empty required is an error.
func AdmissionDropInsCurrent(root string, owner RootOwner, required []string) error {
	if len(required) == 0 {
		return errors.New("managedboot: no required unit to check the admission drop-ins against")
	}
	checked := map[string]bool{}
	for _, u := range required {
		if unitType(u) == "" || strings.ContainsAny(u, "/") {
			return fmt.Errorf("managedboot: %q is not a unit name", u)
		}
		checked[u] = true
		if err := admissionDropInCurrent(root, owner, u); err != nil {
			return err
		}
	}
	others, err := admissionDropInUnits(root)
	if err != nil {
		return fmt.Errorf("managedboot: list the admission drop-ins: %w", err)
	}
	for _, u := range others {
		if checked[u] {
			continue
		}
		if err := admissionDropInCurrent(root, owner, u); err != nil && !errors.Is(err, errDropInMissing) {
			return err
		}
	}
	return nil
}

var errDropInMissing = errors.New("managedboot: admission drop-in missing")

func admissionDropInCurrent(root string, owner RootOwner, unit string) error {
	b, present, err := readDropIn(root, unit, owner.UID)
	switch {
	case err != nil:
		return fmt.Errorf("managedboot: the admission drop-in of %s: %w", unit, err)
	case !present:
		return fmt.Errorf("%w: %s", errDropInMissing, unit)
	case !bytes.Equal(b, []byte(AdmissionDropIn)):
		return fmt.Errorf("managedboot: the admission drop-in of %s is not current", unit)
	}
	return nil
}

// admissionDropInUnits names every unit with a drop-in directory under
// root's etc/systemd/system: real directories and symlinks alike, since
// systemd follows a linked drop-in directory (Astra r1 P1-1). Each is then
// read through the no-follow walk, which refuses a link, so a linked
// directory fails the coverage check rather than escaping it. None when
// the directory is absent.
func admissionDropInUnits(root string) ([]string, error) {
	if root == "" {
		root = "/"
	}
	entries, err := os.ReadDir(filepath.Join(root, "etc/systemd/system"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if unit, ok := strings.CutSuffix(e.Name(), ".d"); ok && (e.IsDir() || e.Type()&fs.ModeSymlink != 0) && unitType(unit) != "" {
			out = append(out, unit)
		}
	}
	return out, nil
}
