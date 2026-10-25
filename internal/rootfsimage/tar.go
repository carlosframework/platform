package rootfsimage

import (
	"archive/tar"
	"fmt"
	"io"
	"io/fs"
)

// WriteTar writes the tree as one tar stream, the form a container
// runtime's import reads (rootfs apps Plan 1 Task 10, for carlos ship
// --check).
//
// It calls Normalise first: the check container runs as an unprivileged
// user, so it needs the same ownership and modes the box gets, and the tree
// is changed in place. Entries are written in path order, so a directory
// comes before what is in it. The root has no entry. Of the paths that
// share one file's bytes, the first in path order carries them and the
// others are hardlinks to it, as the tree holds them.
func (t *Tree) WriteTar(w io.Writer) error {
	t.Normalise()
	tw := tar.NewWriter(w)
	first := map[string]string{} // a file's spool name to the first path written for it
	for _, e := range t.Entries() {
		h := &tar.Header{
			Name:    e.Path,
			Mode:    tarMode(e.Mode),
			Uid:     int(e.UID),
			Gid:     int(e.GID),
			ModTime: e.ModTime,
		}
		switch e.Type {
		case TypeDir:
			h.Typeflag = tar.TypeDir
			h.Name += "/"
		case TypeSymlink:
			h.Typeflag, h.Linkname = tar.TypeSymlink, e.LinkTarget
		case TypeFile:
			if p, ok := first[e.src]; ok {
				h.Typeflag, h.Linkname = tar.TypeLink, p
				break
			}
			first[e.src] = e.Path
			h.Typeflag, h.Size = tar.TypeReg, e.Size
		default:
			return fmt.Errorf("rootfsimage: %s has an unknown type", shown(e.Path))
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if err := t.copyFile(tw, e); err != nil {
			return err
		}
	}
	return tw.Close()
}

func (t *Tree) copyFile(w io.Writer, e *Entry) error {
	rc, err := t.Open(e)
	if err != nil {
		return err
	}
	_, err = io.CopyN(w, rc, e.Size)
	if cerr := rc.Close(); err == nil {
		err = cerr
	}
	return err
}

// tarMode is a mode as tar's mode field holds it: the permission bits plus
// the setuid, setgid and sticky bits in their Unix positions.
func tarMode(m fs.FileMode) int64 {
	out := int64(m.Perm())
	if m&fs.ModeSetuid != 0 {
		out |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		out |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		out |= 0o1000
	}
	return out
}
