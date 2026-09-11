//go:build linux

package instancefs

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const resolveFlags = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS

// openDir opens dir itself as a directory fd, also refusing symlinks in
// dir's own components: the instance directory's parent is the agent's,
// but the instance directory itself could have been swapped for a
// symlink by a same-uid process before the mount option landed.
func openDir(dir string) (int, error) {
	fd, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return -1, fmt.Errorf("%w: %s", ErrSymlink, dir)
		}
		return -1, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	return fd, nil
}

// OpenBeneath opens name under dir with openat2, following no symlink at
// any component and never leaving dir.
func OpenBeneath(dir, name string, flag int, perm os.FileMode) (*os.File, error) {
	rel, err := cleanRel(name)
	if err != nil {
		return nil, err
	}
	dfd, err := openDir(dir)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dfd)
	how := unix.OpenHow{
		Flags:   uint64(flag) | unix.O_CLOEXEC,
		Mode:    uint64(perm.Perm()),
		Resolve: resolveFlags,
	}
	fd, err := unix.Openat2(dfd, rel, &how)
	if err != nil {
		switch {
		case errors.Is(err, unix.ELOOP):
			return nil, fmt.Errorf("%w: %s", ErrSymlink, filepath.Join(dir, rel))
		case errors.Is(err, unix.EXDEV):
			return nil, fmt.Errorf("%w: %s", ErrEscapes, filepath.Join(dir, rel))
		}
		return nil, &os.PathError{Op: "openat2", Path: filepath.Join(dir, rel), Err: err}
	}
	return os.NewFile(uintptr(fd), filepath.Join(dir, rel)), nil
}

// WriteAtomic writes data to a fresh O_EXCL temp file beside name and
// renames it over name. rename(2) replaces the directory entry and never
// follows a symlink at the destination, so a planted link is displaced,
// not written through. The temp name is random, so no same-uid process
// can pre-plant it (the O_EXCL refuses it if one does).
func WriteAtomic(dir, name string, data []byte, perm os.FileMode) error {
	rel, err := cleanRel(name)
	if err != nil {
		return err
	}
	if strings.Contains(rel, "/") {
		return fmt.Errorf("%w: WriteAtomic takes a bare file name, got %q", ErrEscapes, name)
	}
	dfd, err := openDir(dir)
	if err != nil {
		return err
	}
	defer unix.Close(dfd)
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmp := "." + rel + ".tmp-" + hex.EncodeToString(rnd[:])
	how := unix.OpenHow{
		Flags:   unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_CLOEXEC,
		Mode:    uint64(perm.Perm()),
		Resolve: resolveFlags,
	}
	fd, err := unix.Openat2(dfd, tmp, &how)
	if err != nil {
		return &os.PathError{Op: "openat2", Path: filepath.Join(dir, tmp), Err: err}
	}
	f := os.NewFile(uintptr(fd), filepath.Join(dir, tmp))
	cleanup := func() { f.Close(); _ = unix.Unlinkat(dfd, tmp, 0) }
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = unix.Unlinkat(dfd, tmp, 0)
		return err
	}
	if err := unix.Renameat(dfd, tmp, dfd, rel); err != nil {
		_ = unix.Unlinkat(dfd, tmp, 0)
		return &os.PathError{Op: "renameat", Path: filepath.Join(dir, rel), Err: err}
	}
	return nil
}

// MountNoSymfollow reports whether mountpoint is a mountpoint whose
// options include nosymfollow, by reading /proc/self/mountinfo. A path
// that is not a mountpoint is (false, nil).
func MountNoSymfollow(mountpoint string) (bool, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return false, err
	}
	defer f.Close()
	want := filepath.Clean(mountpoint)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if mountinfoLineHas(sc.Text(), want, "nosymfollow") {
			return true, nil
		}
	}
	return false, sc.Err()
}

// mountinfoLineHas parses one mountinfo line: field 5 is the mountpoint
// (octal-escaped), field 6 the per-mount options.
func mountinfoLineHas(line, mountpoint, option string) bool {
	fields := strings.Fields(line)
	if len(fields) < 6 {
		return false
	}
	if unescapeMountinfo(fields[4]) != mountpoint {
		return false
	}
	for _, o := range strings.Split(fields[5], ",") {
		if o == option {
			return true
		}
	}
	return false
}

// unescapeMountinfo undoes the \040-style escapes mountinfo applies to
// spaces, tabs, newlines and backslashes in paths.
func unescapeMountinfo(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			var v int
			if _, err := fmt.Sscanf(s[i+1:i+4], "%o", &v); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
