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

// DefaultHosts is the /etc/hosts an image gets when it brings none (#1349).
// Docker and Kubernetes write /etc/hosts into a container when it starts,
// so an image's layers almost never carry one, and libraries that read it
// (Ruby's Resolv, which Excon uses) fail without it. Only localhost: the
// instance's hostname is the box's and is not known when the image is
// built.
const DefaultHosts = "127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost ip6-loopback\n"

// hostsFile is where DefaultHosts goes.
const hostsFile = "etc/hosts"

// AddMountPoints adds what MountPoints and MountFiles name that the tree
// does not have, and the parents they need, and DefaultHosts at etc/hosts
// unless the image has its own non-empty hosts file. A new directory is 0:0 mode 0755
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
// over it. An etc/hosts that is missing, empty (the placeholder a container
// export leaves), a directory, or a symlink that leads nowhere useful
// becomes DefaultHosts, 0:0 0644 (addDefaultHosts).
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
	return addDefaultHosts(t, when)
}

// addDefaultHosts writes DefaultHosts at etc/hosts unless the tree has a
// non-empty regular file there. A symlink there that resolves inside the
// tree to a non-empty regular file is replaced by that file (a hard link
// to its bytes, with its mode, owner and time), since its target may sit
// under a directory a box mounts over.
func addDefaultHosts(t *Tree, when time.Time) error {
	if err := t.mountDir(parentOf(hostsFile), when); err != nil {
		return err
	}
	e, ok := t.Lookup(hostsFile)
	if ok && e.Type == TypeFile && e.Size > 0 {
		return nil
	}
	if ok && e.Type == TypeSymlink {
		if p, found := t.Resolve(hostsFile); found {
			if target, ok := t.Lookup(p); ok && target.Type == TypeFile && target.Size > 0 {
				c := *target
				c.Path = hostsFile
				return t.add(&c)
			}
		}
	}
	src, err := t.writeBlob(strings.NewReader(DefaultHosts), int64(len(DefaultHosts)))
	if err != nil {
		return err
	}
	return t.add(&Entry{Path: hostsFile, Type: TypeFile, Mode: 0o644, ModTime: when, Size: int64(len(DefaultHosts)), src: src})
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
