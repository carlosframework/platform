//go:build linux

package managedboot

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

const (
	holdName = "hold.json"
	heldName = "held"
)

func realFsync(fd int) error { return unix.Fsync(fd) }

// holdFsync is every fsync the hold commit and RootHold make: unix.Fsync,
// a variable so a test can fail or block one.
var holdFsync = realFsync

// lockHold takes the one root hold lock: an exclusive flock on the
// admission directory's descriptor, released when it is closed. Every
// commit and every RootHold read take it, across processes too, so a read
// never sees a commit half done.
func lockHold(dfd int) error {
	for {
		err := unix.Flock(dfd, unix.LOCK_EX)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// openHoldFile is openOwnedFile for the hold's two names, with a link (or
// another kind of file that refuses to open) at the name a refusal rather
// than I/O.
func openHoldFile(dfd int, name string, owner RootOwner) (*os.File, error) {
	f, err := openOwnedFile(dfd, name, owner)
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENXIO) {
		return nil, admissionDoubt(name + " is a link or not a regular file")
	}
	return f, err
}

// syncFile fsyncs f through holdFsync.
func syncFile(f *os.File) error { return holdFsync(int(f.Fd())) }

// readHold opens and verifies hold.json; ENOENT when there is none. The
// open file is returned for the caller to fsync and close.
func readHold(dfd int, owner RootOwner, pub ed25519.PublicKey, id Identity) (HoldRecord, *os.File, error) {
	f, err := openHoldFile(dfd, holdName, owner)
	if err != nil {
		return HoldRecord{}, nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxHoldBytes+1))
	if err != nil {
		f.Close()
		return HoldRecord{}, nil, err
	}
	rec, err := VerifyHold(pub, b, id)
	if err != nil {
		f.Close()
		return HoldRecord{}, nil, admissionDoubt(holdName + " does not verify: " + err.Error())
	}
	return rec, f, nil
}

// syncExistingHold fsyncs an existing, verified hold.json and the directory:
// a record left by a commit cut short, or by a concurrent one, is durable
// before any id leaves root.
func syncExistingHold(dfd int, f *os.File) error {
	err := syncFile(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return holdFsync(dfd)
}

func commitHold(root string, wire []byte, owner RootOwner, id Identity, pub ed25519.PublicKey, rec HoldRecord) (string, error) {
	dfd, err := openAdmissionDir(root, owner)
	if err != nil {
		return "", err
	}
	defer unix.Close(dfd)
	if err = lockHold(dfd); err != nil {
		return "", err
	}
	marker, err := openHoldFile(dfd, heldName, owner)
	switch {
	case errors.Is(err, unix.ENOENT):
	case err != nil:
		return "", err
	default:
		marker.Close()
	}
	kept, f, err := readHold(dfd, owner, pub, id)
	switch {
	case errors.Is(err, unix.ENOENT) && marker != nil:
		return "", admissionDoubt("the held marker has no hold record")
	case errors.Is(err, unix.ENOENT):
		if kept, err = writeHold(dfd, wire, owner, pub, id, rec); err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	default:
		// The first hold is kept, whatever id this one carries.
		if err = syncExistingHold(dfd, f); err != nil {
			return "", err
		}
	}
	if err = createHeld(dfd, owner); err != nil {
		return "", err
	}
	return kept.HoldID, nil
}

// writeHold installs wire as hold.json exactly as writeAdmission installs
// admission.json: temp file, fsync, rename without replacing, directory
// fsync. A record that is already there (a concurrent writer outside this
// lock cannot exist, but a filesystem race is answered the same way) is
// verified, fsynced with the directory and kept.
func writeHold(dfd int, wire []byte, owner RootOwner, pub ed25519.PublicKey, id Identity, rec HoldRecord) (HoldRecord, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return HoldRecord{}, err
	}
	tmp := "." + holdName + "." + hex.EncodeToString(suffix[:])
	fd, err := unix.Openat(dfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return HoldRecord{}, err
	}
	f := os.NewFile(uintptr(fd), tmp)
	defer unix.Unlinkat(dfd, tmp, 0)
	if err = f.Chmod(0o600); err == nil {
		if _, err = f.Write(wire); err == nil {
			err = syncFile(f)
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return HoldRecord{}, err
	}
	err = unix.Renameat2(dfd, tmp, dfd, holdName, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		err = unix.Linkat(dfd, tmp, dfd, holdName, 0)
	}
	if errors.Is(err, unix.EEXIST) {
		kept, f, err := readHold(dfd, owner, pub, id)
		if err != nil {
			return HoldRecord{}, err
		}
		return kept, syncExistingHold(dfd, f)
	}
	if err != nil {
		return HoldRecord{}, err
	}
	if err = unix.Unlinkat(dfd, tmp, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return HoldRecord{}, err
	}
	return rec, holdFsync(dfd)
}

// createHeld is the commit point: held, created exactly as createMarker
// creates admitted (exclusive, no-follow, 0600, fsync, directory fsync).
// An existing held must pass the owner checks and is fsynced with the
// directory before the commit reports an id.
func createHeld(dfd int, owner RootOwner) error {
	fd, err := unix.Openat(dfd, heldName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if errors.Is(err, unix.EEXIST) {
		f, err := openHoldFile(dfd, heldName, owner)
		if err != nil {
			return err
		}
		return syncExistingHold(dfd, f)
	}
	if err != nil {
		return err
	}
	if err = unix.Fchmod(fd, 0o600); err == nil {
		err = holdFsync(fd)
	}
	if cerr := unix.Close(fd); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return holdFsync(dfd)
}

func rootHeld(root string, owner RootOwner, id Identity, pub ed25519.PublicKey) (string, bool, error) {
	dfd, err := openAdmissionDir(root, owner)
	if err != nil {
		return "", true, err
	}
	defer unix.Close(dfd)
	if err = lockHold(dfd); err != nil {
		return "", true, err
	}
	marker, err := openHoldFile(dfd, heldName, owner)
	if errors.Is(err, unix.ENOENT) {
		return "", false, nil
	}
	if err != nil {
		return "", true, err
	}
	defer marker.Close()
	rec, f, err := readHold(dfd, owner, pub, id)
	if errors.Is(err, unix.ENOENT) {
		return "", true, admissionDoubt("the held marker has no hold record")
	}
	if err != nil {
		return "", true, err
	}
	// No id from a record or marker that is not yet durable.
	err = syncFile(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = syncFile(marker)
	}
	if err == nil {
		err = holdFsync(dfd)
	}
	if err != nil {
		return "", true, err
	}
	return rec.HoldID, true, nil
}

// heldMarkerPresent reports whether held is there and root's: ENOENT is
// not held; any other answer is held, with an error unless the marker
// passes the owner checks.
func heldMarkerPresent(root string, owner RootOwner) (bool, error) {
	dfd, err := openAdmissionDir(root, owner)
	if err != nil {
		return true, err
	}
	defer unix.Close(dfd)
	marker, err := openHoldFile(dfd, heldName, owner)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	marker.Close()
	return true, nil
}
