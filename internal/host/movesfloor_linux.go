//go:build linux

package host

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// movesDir is <DataDir>/.moves, opened with O_NOFOLLOW below a data dir
// root trusts, so nothing root reads or writes through it can be a
// symlink the sandboxed agent planted. Every operation on the floor files
// goes through one: the lock and the writes are all relative to its fd.
type movesDir struct {
	fd   int
	path string
	lock int // the flocked floor.lock fd, or -1
}

// floorLockFile serialises every writer of the floor files (root's apply,
// the agent's refresh) with every reader whose answer must not change under
// it (root's judgement of carlos.prev and its activation guard).
const floorLockFile = "floor.lock"

const floorLockPoll = 100 * time.Millisecond

// openMovesDir opens <root>/.moves. With create it makes the directory
// when missing; without, a missing directory is os.ErrNotExist.
//
// Crash ordering (fix round 2): with create, the parent (root) is fsynced
// EVERY time, after .moves is known to exist, whoever made it. A writer
// never relies on having created the directory itself: another writer may
// have made it and not yet synced the parent, or failed to. Only then is
// any file written inside, each renamed into place and followed by an fsync
// of .moves. So a floor write that returned nil survives a power loss,
// directory entry and all. A failed fsync is the open's error, which the
// writers report as a floor that could not be written (errFloorWrite, which
// defers an apply) and the activation guard as a lock it could not take.
// The cost is one fsync of the data dir per write.
func openMovesDir(root string, create bool) (*movesDir, error) {
	name := movesDirName
	rfd, err := syscall.Open(root, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", root, err)
	}
	defer syscall.Close(rfd)
	flags := syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fd, err := syscall.Openat(rfd, name, flags, 0)
	if errors.Is(err, syscall.ENOENT) && create {
		if err := syscall.Mkdirat(rfd, name, 0o755); err != nil && !errors.Is(err, syscall.EEXIST) {
			return nil, fmt.Errorf("mkdir %s: %w", filepath.Join(root, name), err)
		}
		if fd, err = syscall.Openat(rfd, name, flags, 0); err == nil {
			fchownToService(fd)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", filepath.Join(root, name), err)
	}
	if create {
		if err := syncParent(rfd); err != nil {
			syscall.Close(fd)
			return nil, fmt.Errorf("fsync %s: %w", root, err)
		}
	}
	return &movesDir{fd: fd, path: filepath.Join(root, name), lock: -1}, nil
}

// syncParent fsyncs the data dir. A variable so a test can count the calls.
var syncParent = func(fd int) error { return syscall.Fsync(fd) }

// Close releases the lock (closing its fd) and the directory.
func (d *movesDir) Close() {
	if d.lock >= 0 {
		syscall.Close(d.lock)
		d.lock = -1
	}
	syscall.Close(d.fd)
}

// Lock takes floor.lock, waiting up to floorLockWait.
func (d *movesDir) Lock() error { return d.lockNamed(floorLockFile, floorLockWait, errFloorLockBusy) }

// lockNamed takes an exclusive flock on the file name in the directory,
// waiting up to wait and then failing with busy. Opened read-only (a
// read-only fd can be flocked), so the agent can lock a file root created
// and root a file the agent created; O_NOFOLLOW and O_NONBLOCK so a symlink
// or a FIFO planted in its place cannot redirect or park root. The fd is
// kept until Close, which releases the lock. One lock per movesDir.
func (d *movesDir) lockNamed(name string, wait time.Duration, busy error) error {
	fd, err := syscall.Openat(d.fd, name, syscall.O_RDONLY|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0o644)
	if err != nil {
		return fmt.Errorf("open %s: %w", filepath.Join(d.path, name), err)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		syscall.Close(fd)
		return fmt.Errorf("%s is not a regular file", filepath.Join(d.path, name))
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			d.lock = fd
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			syscall.Close(fd)
			return fmt.Errorf("lock %s: %w", filepath.Join(d.path, name), err)
		}
		if time.Now().After(deadline) {
			syscall.Close(fd)
			return fmt.Errorf("lock %s: %w", filepath.Join(d.path, name), busy)
		}
		time.Sleep(floorLockPoll)
	}
}

// WriteDurable writes data to .moves/name the way writeDurable does (a
// temp file, fsync, rename, fsync of the directory), all relative to the
// directory's fd. The temp name is random, so two writers never share one.
func (d *movesDir) WriteDurable(name string, data []byte, mode os.FileMode) error {
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := name + ".tmp." + hex.EncodeToString(suffix[:])
	fd, err := syscall.Openat(d.fd, tmp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, uint32(mode.Perm()))
	if err != nil {
		return fmt.Errorf("create %s: %w", filepath.Join(d.path, tmp), err)
	}
	f := os.NewFile(uintptr(fd), filepath.Join(d.path, tmp))
	werr := func() error {
		if _, err := f.Write(data); err != nil {
			return err
		}
		if err := f.Chmod(mode.Perm()); err != nil {
			return err
		}
		return f.Sync()
	}()
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = syscall.Renameat(d.fd, tmp, d.fd, name)
	}
	if werr != nil {
		syscall.Unlinkat(d.fd, tmp)
		return fmt.Errorf("write %s: %w", filepath.Join(d.path, name), werr)
	}
	if err := syscall.Fsync(d.fd); err != nil {
		return fmt.Errorf("fsync %s: %w", d.path, err)
	}
	return nil
}

// fchownToService hands a directory root just created to the service user,
// best-effort: a process that is not root, or a box with no such user (a
// test), keeps the owner it has.
func fchownToService(fd int) {
	if os.Geteuid() != 0 {
		return
	}
	u, err := user.Lookup(serviceUser)
	if err != nil {
		return
	}
	uid, uerr := strconv.Atoi(u.Uid)
	gid, gerr := strconv.Atoi(u.Gid)
	if uerr != nil || gerr != nil {
		return
	}
	syscall.Fchown(fd, uid, gid)
}

// floorLockCannotExist reports whether err, from opening or locking the
// floor lock, means the lock cannot exist on this box at all: .moves or
// floor.lock cannot be created (a read-only, full or unwritable data dir).
// Then no writer can arm a floor either, which is what makes the F15
// fallback safe. Contention (errFloorLockBusy) is never this: a writer is
// active.
func floorLockCannotExist(err error) bool {
	if errors.Is(err, errFloorLockBusy) {
		return false
	}
	for _, e := range []syscall.Errno{syscall.EROFS, syscall.ENOSPC, syscall.EACCES, syscall.EPERM, syscall.EDQUOT} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}
