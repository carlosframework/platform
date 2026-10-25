package rootfsimage

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// OpenDir reads a plain directory as a tree: the directory itself is the
// root, and what it holds is the image's files.
//
// Every entry is owned by 0:0, since a developer's own uid means nothing on
// a box: Entry's UID and GID are never set from the source, and the tests
// check every entry. Modes and times come from Lstat, except the root, which
// is always mode 0755. A regular file is not copied: its
// src is its path in the directory, so the spool stays empty and the bytes
// are read when something opens the entry. Hardlinks (one device and inode)
// share one src. A symlink is kept as the link it is, with its target as it
// is written, and the walk never goes through one: a link to a directory
// outside the source is a link in the tree, and nothing beneath it is read.
// Device files, sockets and pipes are counted in Skipped and left out, as a
// layer's are.
//
// Only the source directory itself may be a symlink (the caller named it).
// On a system that does not keep Unix file modes it is DirSourceError.
func OpenDir(dir, spool string) (*Tree, error) {
	if err := dirSourceSupported(); err != nil {
		return nil, err
	}
	t := NewTree(spool)
	if err := readDir(t, dir); err != nil {
		return nil, err
	}
	return t, nil
}

func readDir(t *Tree, dir string) error {
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return err
	}
	fi, err := os.Stat(root)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("rootfsimage: %s is not a directory", shown(dir))
	}
	// The root is 0:0 0755 whatever the source directory is: boxes run
	// processes as an unprivileged user, and a 0700 root (a mktemp -d
	// source) would make the image unenterable. Only its time is the source's.
	t.Root = Entry{Path: ".", Type: TypeDir, Mode: 0o755, ModTime: timeOf(fi)}

	type fileKey struct{ dev, ino uint64 }
	linked := map[fileKey]string{} // the src of the first name of a multiply linked file
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("rootfsimage: reading %s: %w", shown(dir), err)
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if err := checkName(name); err != nil {
			return fmt.Errorf("rootfsimage: %s: %w", shown(name), err)
		}
		fi, err := d.Info()
		if err != nil {
			return fmt.Errorf("rootfsimage: reading %s: %w", shown(name), err)
		}
		e := &Entry{Path: name, Mode: modeOf(fi), ModTime: timeOf(fi)}
		switch m := fi.Mode(); {
		case m.IsDir():
			e.Type = TypeDir
		case m.IsRegular():
			e.Type, e.Size, e.src = TypeFile, fi.Size(), p
			if dev, ino, links, ok := fileID(fi); ok && links > 1 {
				k := fileKey{dev, ino}
				if first, seen := linked[k]; seen {
					e.src = first
				} else {
					linked[k] = p
				}
			}
		case m&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return fmt.Errorf("rootfsimage: reading %s: %w", shown(name), err)
			}
			if err := checkName(target); err != nil {
				return fmt.Errorf("rootfsimage: %s: symlink target: %w", shown(name), err)
			}
			e.Type, e.LinkTarget = TypeSymlink, target
		default:
			t.Skipped++
			return nil
		}
		t.headers++
		if t.headers > t.maxHeaders {
			return tooManyEntriesError(t.maxHeaders)
		}
		return t.add(e)
	})
}

// modeOf is the permission bits of fi with setuid, setgid and sticky.
func modeOf(fi fs.FileInfo) fs.FileMode {
	return fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
}

// timeOf is fi's modification time to the second, in UTC.
func timeOf(fi fs.FileInfo) time.Time {
	return fi.ModTime().Truncate(time.Second).UTC()
}
