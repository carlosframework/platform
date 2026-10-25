package rootfsimage

import (
	"io/fs"
	"strings"
	"time"
)

// MountPoints are the directories every image needs, because a box mounts
// something on each: the instance's data, its control socket directory and
// the platform's own files, and the kernel's own file systems. (The unit
// can only mount on a path that exists, and the image is read-only.)
var MountPoints = []string{"data", "run/carlos", "opt/carlos", "tmp", "dev", "proc", "sys"}

// MountFiles are the files every image needs, because a box binds a file
// onto each: root's resolver copy onto etc/resolv.conf.
var MountFiles = []string{"etc/resolv.conf"}

// AddMountPoints adds what MountPoints and MountFiles name that the tree
// does not have, and the parents they need. A new directory is 0:0 mode 0755
// ("tmp" is 01777), a new file 0:0 0644 and empty, all with the time of the
// tree's newest entry, so that adding them does not make a rebuild of the
// same source differ.
//
// What the image already has is kept as it is: a directory with its own
// owner and mode, a file with its bytes. A mount point or a parent of one
// that is a file or a symlink is MountPointError. (They are told apart by
// Lookup, not Resolve: a symlink at "tmp" would send the mount somewhere
// else.) A mount file that is not a regular file, such as the symlink most
// images make of resolv.conf, becomes the empty file, since the box binds
// over it.
func AddMountPoints(t *Tree) error {
	when := t.Newest()
	for _, p := range MountPoints {
		if err := t.mountDir(p, when); err != nil {
			return err
		}
	}
	for _, p := range MountFiles {
		if err := t.mountDir(parentOf(p), when); err != nil {
			return err
		}
		if e, ok := t.Lookup(p); ok && e.Type == TypeFile {
			continue
		}
		src, err := t.writeBlob(strings.NewReader(""), 0)
		if err != nil {
			return err
		}
		if err := t.add(&Entry{Path: p, Type: TypeFile, Mode: 0o644, ModTime: when, src: src}); err != nil {
			return err
		}
	}
	return nil
}

// mountDir makes sure p and each of its parents is a directory of the tree.
func (t *Tree) mountDir(p string, when time.Time) error {
	cur := ""
	for _, c := range components(p) {
		cur = joinRel(cur, c)
		e, ok := t.Lookup(cur)
		switch {
		case !ok:
			mode := fs.FileMode(0o755)
			if cur == "tmp" {
				mode = 0o777 | fs.ModeSticky
			}
			if err := t.add(&Entry{Path: cur, Type: TypeDir, Mode: mode, ModTime: when}); err != nil {
				return err
			}
		case e.Type == TypeFile:
			return MountPointError{Path: cur, Type: "file"}
		case e.Type == TypeSymlink:
			return MountPointError{Path: cur, Type: "symlink"}
		}
	}
	return nil
}
