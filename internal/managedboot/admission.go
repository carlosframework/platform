package managedboot

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
)

// AdmissionPath is root's verified admission record. It and AdmittedMarker
// live in RootAdmissionDir, root:root 0700, which the service user cannot
// enter, so no file carlos can create, replace or link decides admission.
//
// Admission closes there too (managed fleets 2c-lite, rule 21, hold.go):
// root's verified hold writes HoldPath and then HeldMarker beside them,
// and every workload unit's drop-in requires HeldMarker's absence as well
// as AdmittedMarker, so after a hold no workload starts on any routing
// path. The hold is one-way: nothing removes either file, and the first
// hold id is the one root reports. The hub only forwards a hold; root's
// own record is the authority.
const AdmissionPath = RootAdmissionDir + "/admission.json"

// RootOwner is the uid and gid every file root's admission decision reads
// must carry. Production is root (0, 0); only an unprivileged test passes
// its own ids for a fake root it owns.
type RootOwner struct{ UID, GID int }

// ErrAdmissionRefused marks a commit refused on its merits (identity,
// signature, names, ownership, modes, links): the root door answers 403.
// Any other CommitAdmission error is I/O, answered 5xx.
var ErrAdmissionRefused = errors.New("managedboot: admission refused")

var (
	errNotManaged    = fmt.Errorf("%w: this is not a managed box", ErrAdmissionRefused)
	errAdmissionRoot = fmt.Errorf("%w: root admission is root's alone", ErrAdmissionRefused)
)

// refused marks err as a refusal on its merits unless it is an I/O error.
func refused(err error) error {
	if err == nil || errors.Is(err, ErrAdmissionRefused) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrAdmissionRefused, err)
}

// CommitAdmission is root's verified admission of a managed box: euid 0
// only; the identity is loaded with LoadIdentity's checks; wire must verify
// with the identity's release key and name the identity's fleet, label and
// operation. It writes AdmissionPath (temp file, fsync, rename without
// replacing, directory fsync) and then creates AdmittedMarker (exclusive,
// fsync, directory fsync), the commit point. A replay with a valid record
// and no marker completes the marker; an existing valid record is kept,
// never replaced. Nothing removes the marker.
func CommitAdmission(root string, wire []byte) error {
	if os.Geteuid() != 0 {
		return errAdmissionRoot
	}
	return CommitAdmissionAs(root, wire, RootOwner{})
}

// RootAdmission is root's answer to "may workloads run": no identity file
// is a BYO box (false, true, nil). With an identity the box is admitted
// only when AdmittedMarker is a root-owned regular file and AdmissionPath
// is a root-owned 0600 single-link regular file in the root 0700
// directory, opened without following links, whose bytes verify again.
// Anything else is (true, false, err); a box that simply has not been
// admitted yet is (true, false, nil).
func RootAdmission(root string) (managed, admitted bool, err error) {
	return RootAdmissionAs(root, RootOwner{})
}

// CommitAdmissionAs is CommitAdmission with the expected owner given
// instead of root and no euid check. Only CommitAdmission and tests call
// it (TestManagedRootAdmitVerify's grep witness pins that).
func CommitAdmissionAs(root string, wire []byte, owner RootOwner) error {
	id, pub, err := admissionIdentity(root, owner)
	if err != nil {
		if errors.Is(err, errIdentity) {
			return refused(err)
		}
		return err
	}
	if _, err = VerifyReady(pub, wire, id); err != nil {
		return refused(err)
	}
	return commitAdmission(root, wire, owner, id, pub)
}

// RootAdmissionAs is RootAdmission with the expected owner given instead
// of root. Only RootAdmission and tests call it.
func RootAdmissionAs(root string, owner RootOwner) (managed, admitted bool, err error) {
	id, managed, err := loadIdentity(root, owner.UID)
	if err != nil {
		return true, false, err
	}
	if !managed {
		return false, true, nil
	}
	pub, err := base64.StdEncoding.DecodeString(id.ReleasePubkey)
	if err != nil {
		return true, false, errIdentity
	}
	admitted, err = rootAdmitted(root, owner, id, pub)
	return true, admitted && err == nil, err
}

func admissionIdentity(root string, owner RootOwner) (Identity, []byte, error) {
	id, managed, err := loadIdentity(root, owner.UID)
	if err != nil {
		return Identity{}, nil, err
	}
	if !managed {
		return Identity{}, nil, errNotManaged
	}
	pub, err := base64.StdEncoding.DecodeString(id.ReleasePubkey)
	if err != nil {
		return Identity{}, nil, errIdentity
	}
	return id, pub, nil
}
