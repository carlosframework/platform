//go:build linux

package managedboot

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	admissionName = "admission.json"
	markerName    = "admitted"
)

func admissionDoubt(what string) error {
	return fmt.Errorf("%w: %s", ErrAdmissionRefused, what)
}

// openAdmissionDir opens root+RootAdmissionDir one component at a time
// without following a link. Every ancestor must be owned by owner.UID and
// not writable by group or other (so nobody else can rename the directory
// away); the directory itself must be owner.UID:owner.GID, mode 0700.
func openAdmissionDir(root string, owner RootOwner) (int, error) {
	if root == "" {
		root = "/"
	}
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	parts := strings.Split(strings.TrimPrefix(filepath.Clean(RootAdmissionDir), "/"), "/")
	for n, part := range parts {
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			return -1, admissionDoubt("cannot open " + part + ": " + err.Error())
		}
		fd = next
		var st unix.Stat_t
		if err = unix.Fstat(fd, &st); err != nil {
			unix.Close(fd)
			return -1, err
		}
		if int(st.Uid) != owner.UID || st.Mode&0o022 != 0 {
			unix.Close(fd)
			return -1, admissionDoubt(part + " is not owned by root or is writable by others")
		}
		if n == len(parts)-1 && (int(st.Gid) != owner.GID || st.Mode&0o7777 != 0o700) {
			unix.Close(fd)
			return -1, admissionDoubt(RootAdmissionDir + " is not root:root 0700")
		}
	}
	return fd, nil
}

// openOwnedFile opens name in dfd without following a link and checks it
// is a single-link regular owner.UID:owner.GID file of mode 0600.
func openOwnedFile(dfd int, name string, owner RootOwner) (*os.File, error) {
	fd, err := unix.Openat(dfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || int(st.Uid) != owner.UID || int(st.Gid) != owner.GID || st.Mode&0o7777 != 0o600 {
		unix.Close(fd)
		return nil, admissionDoubt(name + " is not a root-owned 0600 single-link regular file")
	}
	return os.NewFile(uintptr(fd), name), nil
}

// readAdmission returns the verified record's bytes, ENOENT when there is
// none, or a refusal when what is there is not a verified record.
func readAdmission(dfd int, owner RootOwner, pub ed25519.PublicKey, id Identity) ([]byte, error) {
	f, err := openOwnedFile(dfd, admissionName, owner)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxReadyBytes+1))
	if err != nil {
		return nil, err
	}
	if _, err = VerifyReady(pub, b, id); err != nil {
		return nil, admissionDoubt(admissionName + " does not verify: " + err.Error())
	}
	return b, nil
}

func rootAdmitted(root string, owner RootOwner, id Identity, pub ed25519.PublicKey) (bool, error) {
	dfd, err := openAdmissionDir(root, owner)
	if err != nil {
		return false, err
	}
	defer unix.Close(dfd)
	marker, err := openOwnedFile(dfd, markerName, owner)
	if errors.Is(err, unix.ENOENT) {
		// Not admitted yet. A verified record without the marker is a
		// commit cut short; the next relay completes it.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	marker.Close()
	if _, err = readAdmission(dfd, owner, pub, id); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return false, admissionDoubt("the admitted marker has no admission record")
		}
		return false, err
	}
	return true, nil
}

func commitAdmission(root string, wire []byte, owner RootOwner, id Identity, pub ed25519.PublicKey) error {
	dfd, err := openAdmissionDir(root, owner)
	if err != nil {
		return err
	}
	defer unix.Close(dfd)
	_, err = readAdmission(dfd, owner, pub, id)
	if errors.Is(err, unix.ENOENT) {
		err = writeAdmission(dfd, wire, owner, pub, id)
	}
	if err != nil {
		return err
	}
	return createMarker(dfd, owner)
}

// writeAdmission installs wire as admissionName without ever replacing an
// existing record: a concurrent commit that got there first wins, and its
// record is verified like any other.
func writeAdmission(dfd int, wire []byte, owner RootOwner, pub ed25519.PublicKey, id Identity) error {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := "." + admissionName + "." + hex.EncodeToString(suffix[:])
	fd, err := unix.Openat(dfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), tmp)
	defer unix.Unlinkat(dfd, tmp, 0)
	if err = f.Chmod(0o600); err == nil {
		if _, err = f.Write(wire); err == nil {
			err = f.Sync()
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	err = unix.Renameat2(dfd, tmp, dfd, admissionName, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		// A filesystem without RENAME_NOREPLACE: a hard link also refuses
		// to replace; the deferred unlink drops the temporary name.
		err = unix.Linkat(dfd, tmp, dfd, admissionName, 0)
	}
	if errors.Is(err, unix.EEXIST) {
		_, err = readAdmission(dfd, owner, pub, id)
		return err
	}
	if err != nil {
		return err
	}
	if err = unix.Unlinkat(dfd, tmp, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return unix.Fsync(dfd)
}

// createMarker is the commit point: AdmittedMarker, created exclusively and
// durably. An existing marker must itself pass the owner checks.
func createMarker(dfd int, owner RootOwner) error {
	fd, err := unix.Openat(dfd, markerName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if errors.Is(err, unix.EEXIST) {
		f, err := openOwnedFile(dfd, markerName, owner)
		if err != nil {
			return err
		}
		return f.Close()
	}
	if err != nil {
		return err
	}
	if err = unix.Fchmod(fd, 0o600); err == nil {
		err = unix.Fsync(fd)
	}
	if cerr := unix.Close(fd); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return unix.Fsync(dfd)
}
