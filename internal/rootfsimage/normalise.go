package rootfsimage

import (
	"io/fs"
	"math"
	"time"
)

// Normalise makes every entry what a box can use, and WriteSquashfs calls
// it before writing (controller ruling, index "Ownership and modes are
// normalised at ship"). A box runs every process of an image as one
// unprivileged user, not as the image's USER, so a file at 0600 or a
// directory at 0700 would be closed to the app itself. The image is
// read-only and mounted only in its own instance, so opening it to that
// user exposes nothing to anyone else.
//
//   - Every entry, the root included, is owned by 0:0.
//   - Others may read every file and enter every directory, and may run
//     every file that has any execute bit. No other bit is cleared.
//   - Setuid and setgid are cleared (they cannot work under the box's
//     NoNewPrivileges and empty capability set); sticky stays.
//   - A symlink's mode is 0777, as Linux gives every symlink.
//   - The root is 0755: the squashfs writer gives the root that mode
//     whatever the tree says.
//   - A time before the epoch becomes the epoch, and one past what
//     squashfs's unsigned 32-bit seconds hold becomes the last it holds.
//
// Calling it again changes nothing.
func (t *Tree) Normalise() {
	normalise(&t.Root)
	t.Root.Mode = 0o755
	for _, e := range t.entries {
		normalise(e)
	}
}

func normalise(e *Entry) {
	e.UID, e.GID = 0, 0
	m := e.Mode &^ (fs.ModeSetuid | fs.ModeSetgid)
	switch e.Type {
	case TypeDir:
		m |= 0o005
	case TypeFile:
		m |= 0o004
		if m&0o111 != 0 {
			m |= 0o001
		}
	case TypeSymlink:
		m = 0o777
	}
	e.Mode = m
	switch s := e.ModTime.Unix(); {
	case s < 0:
		e.ModTime = time.Unix(0, 0).UTC()
	case s > math.MaxUint32:
		e.ModTime = time.Unix(math.MaxUint32, 0).UTC()
	}
}
