//go:build linux

package host

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// read is one read of the fence: the directory, then the file, both by
// descriptor with no symlink followed. Absence of either is no fence;
// anything else unexpected fences (fail closed).
func (l fenceLocation) read() fenceState {
	fd, err := unix.Openat2(unix.AT_FDCWD, l.dir, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if errors.Is(err, unix.ENOENT) {
		return fenceState{}
	}
	if err != nil {
		return fenceState{Present: true, Err: err}
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || int(st.Uid) != l.owner || st.Mode&0022 != 0 {
		return fenceState{Present: true, Err: errFenceInvalid}
	}
	leaf, err := unix.Openat2(fd, groupFenceFile, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH})
	if errors.Is(err, unix.ENOENT) {
		return fenceState{}
	}
	if err != nil {
		return fenceState{Present: true, Err: err}
	}
	f := os.NewFile(uintptr(leaf), groupFenceFile)
	defer f.Close()
	if unix.Fstat(leaf, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || int(st.Uid) != l.owner || st.Mode&0022 != 0 || st.Nlink != 1 {
		return fenceState{Present: true, Err: errFenceInvalid}
	}
	b, err := io.ReadAll(io.LimitReader(f, groupFenceMax+1))
	if err != nil {
		return fenceState{Present: true, Err: err}
	}
	p, err := decodeStartFence(b)
	if err != nil {
		return fenceState{Present: true, Err: err}
	}
	return fenceState{Present: true, Transaction: p.Transaction}
}

// openFenceDir opens the fence directory under the root's protected
// ancestors (as openMaintenanceDirectory does), creating it 0755 when
// create is set. Its owner must be l.owner and it must not be writable by
// group or others.
func (l fenceLocation) openDir(create bool) (*os.File, error) {
	rel, err := filepath.Rel(l.root, l.dir)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return nil, errGroupMaintenance
	}
	parent, err := openFenceParent(l.root, filepath.Dir(rel), l.owner)
	if err != nil {
		return nil, err
	}
	defer unix.Close(parent)
	name := filepath.Base(rel)
	how := &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH}
	fd, err := unix.Openat2(parent, name, how)
	if errors.Is(err, unix.ENOENT) && create {
		if err = unix.Mkdirat(parent, name, 0755); err != nil && !errors.Is(err, unix.EEXIST) {
			return nil, err
		}
		if err = unix.Fsync(parent); err != nil {
			return nil, err
		}
		fd, err = unix.Openat2(parent, name, how)
		if err == nil {
			// The umask may have taken bits away; the agent needs to
			// traverse and read.
			err = unix.Fchmod(fd, 0755)
		}
	}
	if err != nil {
		if fd > 0 {
			unix.Close(fd)
		}
		return nil, err
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || int(st.Uid) != l.owner || st.Mode&0022 != 0 {
		unix.Close(fd)
		return nil, errGroupMaintenance
	}
	return os.NewFile(uintptr(fd), l.dir), nil
}

// openFenceParent opens rel under root by descriptor, each ancestor owned
// by owner or root and not writable by group or others.
func openFenceParent(root, rel string, owner int) (int, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, root, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return -1, err
	}
	check := func(fd int) bool {
		var st unix.Stat_t
		return unix.Fstat(fd, &st) == nil && (int(st.Uid) == owner || st.Uid == 0) && st.Mode&0022 == 0
	}
	if rel == "." {
		if !check(fd) {
			unix.Close(fd)
			return -1, errGroupMaintenance
		}
		return fd, nil
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if !check(fd) {
			unix.Close(fd)
			return -1, errGroupMaintenance
		}
		next, e := unix.Openat2(fd, part, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH})
		unix.Close(fd)
		if e != nil {
			return -1, e
		}
		fd = next
	}
	if !check(fd) {
		unix.Close(fd)
		return -1, errGroupMaintenance
	}
	return fd, nil
}

// install writes the fence for txn: a fence of the same transaction is
// kept as it is, and one of another transaction (or an invalid one)
// refuses. The write is a new file renamed into place, fsynced.
func (l fenceLocation) install(txn string, now time.Time) error {
	if !groupTransactionID.MatchString(txn) {
		return errGroupMaintenance
	}
	dir, err := l.openDir(true)
	if err != nil {
		return err
	}
	defer dir.Close()
	switch s := l.read(); {
	case s.Present && s.Err != nil:
		return errors.Join(errFenceInvalid, s.Err)
	case s.Present && s.Transaction != txn:
		return errFenceOther
	case s.Present:
		return nil
	}
	body, err := json.Marshal(startFence{V: 1, Transaction: txn, At: now.Unix()})
	if err != nil {
		return err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	name := ".fence-" + hex.EncodeToString(nonce[:])
	fd := int(dir.Fd())
	leaf, err := unix.Openat2(fd, name, &unix.OpenHow{Flags: unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_CLOEXEC, Mode: 0644, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH})
	if err != nil {
		return err
	}
	defer unix.Unlinkat(fd, name, 0)
	f := os.NewFile(uintptr(leaf), name)
	defer f.Close()
	if err = f.Chmod(0644); err != nil {
		return err
	}
	if _, err = f.Write(body); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	// RENAME_NOREPLACE: a fence another writer installed meanwhile stays.
	if err = unix.Renameat2(fd, name, fd, groupFenceFile, unix.RENAME_NOREPLACE); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return errFenceOther
		}
		return err
	}
	return dir.Sync()
}

// remove removes the fence of txn. No fence is success; a fence of
// another transaction refuses; an invalid fence refuses (the operator
// removes it by hand).
func (l fenceLocation) remove(txn string) error {
	if !groupTransactionID.MatchString(txn) {
		return errGroupMaintenance
	}
	dir, err := l.openDir(false)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	switch s := l.read(); {
	case !s.Present:
		return nil
	case s.Err != nil:
		return errors.Join(errFenceInvalid, s.Err)
	case s.Transaction != txn:
		return errFenceOther
	}
	if err := unix.Unlinkat(int(dir.Fd()), groupFenceFile, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return dir.Sync()
}
