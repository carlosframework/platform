//go:build linux

package instancefs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// dirID is a directory's storage identity: the device and inode fstat
// reports for an open descriptor.
type dirID struct{ dev, ino uint64 }

func identityOf(fd int, path string) (dirID, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return dirID{}, &os.PathError{Op: "fstat", Path: path, Err: err}
	}
	return dirID{uint64(st.Dev), uint64(st.Ino)}, nil
}

// openHeld opens the directory rel beneath the held descriptor root (which
// names rootPath, for errors) with openat2: no symlink at any component,
// never leaving root. absent is true only when that lookup answers ENOENT.
func openHeld(root int, rootPath, rel string) (fd int, id dirID, absent bool, err error) {
	path := filepath.Join(rootPath, rel)
	how := unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NONBLOCK | unix.O_CLOEXEC, Resolve: resolveFlags}
	fd, err = unix.Openat2(root, rel, &how)
	switch {
	case errors.Is(err, unix.ENOENT):
		return -1, dirID{}, true, nil
	case errors.Is(err, unix.ELOOP):
		return -1, dirID{}, false, fmt.Errorf("%w: %s", ErrSymlink, path)
	case errors.Is(err, unix.EXDEV):
		return -1, dirID{}, false, fmt.Errorf("%w: %s", ErrEscapes, path)
	case err != nil:
		return -1, dirID{}, false, &os.PathError{Op: "openat2", Path: path, Err: err}
	}
	if id, err = identityOf(fd, path); err != nil {
		unix.Close(fd)
		return -1, dirID{}, false, err
	}
	return fd, id, false, nil
}

// namesIn lists the directory the descriptor dir holds. It opens "."
// relative to dir, which is that same directory whatever has been renamed
// since, so each listing starts at the beginning and no path is resolved.
func namesIn(dir int, path string) ([]string, error) {
	fd, err := unix.Openat(dir, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "openat", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	return f.Readdirnames(-1)
}

// PurgeProven removes every entry that match selects from the directory
// rel under root ("." is root itself), and returns nil only with proof
// that the storage it began with holds none of them and is still what the
// path names. It is the one place a purge of seed data is done and proved
// (fleet seeded create, Task 10 review round 2):
//
// The invariant: the cleanup proof covers the same storage identity that
// held the data. A purge that lists a directory, then reopens it by path to
// remove and again to check, proves nothing if the directory is renamed
// aside and an empty one put in its place between two of those steps: the
// removals and the check then run on the empty replacement, and the data
// sits untouched under another name. So nothing here is reopened by path.
//
//   - root is opened once, with no symlink at any component, and rel once
//     beneath that descriptor, the same way. Both descriptors are held to
//     the end, and each directory's identity (device and inode) is taken
//     from its descriptor.
//   - The listing, every removal (unlinkat, and recursive removal, relative
//     to the held descriptor; no symlink followed, a link is unlinked and
//     never its target) and the check that nothing match selects is left
//     all go through the held descriptor of rel.
//   - Last, rel is resolved again beneath the held root descriptor and root
//     again by its path, and each must be the directory first opened. A
//     path that now names other storage, or a symlink, is ErrNotProven.
//   - A rel that was absent at open (its lookup beneath root answered "no
//     such entry") holds nothing; it must still be absent at the end.
//
// Every failure is an error, and none of them is proof: a root that will
// not open (ErrDirUnopened), a symlink at any component (ErrSymlink), an
// entry that cannot be removed, anything left or changed (ErrNotProven).
func PurgeProven(root, rel string, match func(name string) bool) error {
	crel, err := cleanRel(rel)
	if err != nil {
		return err
	}
	rootFD, err := openDir(root)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrDirUnopened, err)
	}
	defer unix.Close(rootFD)
	rootID, err := identityOf(rootFD, root)
	if err != nil {
		return err
	}
	betweenDirAndLookup()
	path := filepath.Join(root, crel)
	dirFD, id, absent, err := openHeld(rootFD, root, crel)
	if err != nil {
		return err
	}
	if !absent {
		defer unix.Close(dirFD)
		names, err := namesIn(dirFD, path)
		if err != nil {
			return err
		}
		purgeHook("listed")
		for _, n := range names {
			if match(n) {
				if err := removeAt(dirFD, n, filepath.Join(path, n), 0); err != nil {
					return err
				}
			}
		}
	} else {
		purgeHook("listed")
	}
	purgeHook("removed")
	if !absent {
		names, err := namesIn(dirFD, path)
		if err != nil {
			return err
		}
		var left []string
		for _, n := range names {
			if match(n) {
				left = append(left, n)
			}
		}
		if len(left) != 0 {
			return fmt.Errorf("%w: %s still holds %s", ErrNotProven, path, strings.Join(left, ", "))
		}
	}
	// The paths must still name what was purged.
	nowFD, now, nowAbsent, err := openHeld(rootFD, root, crel)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotProven, err)
	}
	if !nowAbsent {
		unix.Close(nowFD)
	}
	if nowAbsent != absent || now != id {
		return fmt.Errorf("%w: %s is not the directory this purge opened (it was replaced, removed or created meanwhile)", ErrNotProven, path)
	}
	againFD, err := openDir(root)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotProven, err)
	}
	again, err := identityOf(againFD, root)
	unix.Close(againFD)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotProven, err)
	}
	if again != rootID {
		return fmt.Errorf("%w: %s is not the directory this purge opened (it was replaced meanwhile)", ErrNotProven, root)
	}
	return nil
}
