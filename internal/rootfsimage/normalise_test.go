package rootfsimage

import (
	"archive/tar"
	"io/fs"
	"math"
	"testing"
	"time"
)

// The ship's normalisation (controller ruling, index "Ownership and modes
// are normalised at ship"): a box runs every image process as one
// unprivileged user, so every entry becomes 0:0, others may read every file
// and enter every directory, and setuid and setgid go.
func TestNormalise(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "./", typ: tar.TypeDir, mode: 0o700, uid: 5, gid: 5},
		tEntry{name: "config/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "config/master.key", typ: tar.TypeReg, mode: 0o600, uid: 1000, gid: 1000, body: "k"},
		tEntry{name: "private/", typ: tar.TypeDir, mode: 0o700, uid: 1000},
		tEntry{name: "private/run", typ: tar.TypeReg, mode: 0o750, body: "#!/bin/sh\n"},
		tEntry{name: "usr/bin/su", typ: tar.TypeReg, mode: 0o4755, body: "su"},
		tEntry{name: "usr/bin/wall", typ: tar.TypeReg, mode: 0o2711, body: "wall"},
		tEntry{name: "srv/", typ: tar.TypeDir, mode: 0o2770},
		tEntry{name: "srv/user-only", typ: tar.TypeReg, mode: 0o100, body: "x"},
		tEntry{name: "tmp/", typ: tar.TypeDir, mode: 0o1777},
		tEntry{name: "var/", typ: tar.TypeDir, mode: 0o777},
		tEntry{name: "var/open", typ: tar.TypeReg, mode: 0o666, body: "o"},
		tEntry{name: "bin", typ: tar.TypeSymlink, mode: 0o755, link: "usr/bin"},
		tEntry{name: "old", typ: tar.TypeReg, mode: 0o644, body: "o", mtime: -5},
		tEntry{name: "late", typ: tar.TypeReg, mode: 0o644, body: "l", mtime: 1 << 33},
	))
	tr.Normalise()
	want := map[string]fs.FileMode{
		"config":            0o755,
		"config/master.key": 0o604, // 0600: others read
		"private":           0o705, // 0700: others enter
		"private/run":       0o755, // 0750: others read, and run what has an x bit
		"usr/bin/su":        0o755, // 04755: setuid cleared
		"usr/bin/wall":      0o715, // 02711: setgid cleared
		"srv":               0o775, // 02770 directory: setgid cleared
		"srv/user-only":     0o105, // any x bit makes others' x
		"tmp":               0o777 | fs.ModeSticky,
		"var":               0o777, // never narrowed
		"var/open":          0o666,
		"bin":               0o777, // a symlink's mode means nothing; links get the usual one
		"old":               0o644,
		"late":              0o644,
	}
	for p, m := range want {
		e := mustLookup(t, tr, p)
		if e.Mode != m || e.UID != 0 || e.GID != 0 {
			t.Errorf("%s = %d:%d %v, want 0:0 %v", p, e.UID, e.GID, e.Mode, m)
		}
	}
	if r := tr.Root; r.Mode != 0o755 || r.UID != 0 || r.GID != 0 {
		t.Errorf("root = %d:%d %v, want 0:0 0755", r.UID, r.GID, r.Mode)
	}
	// Times squashfs cannot record are brought to the nearest it can.
	if got := mustLookup(t, tr, "old").ModTime; !got.Equal(time.Unix(0, 0)) {
		t.Errorf("old mtime = %v, want the epoch", got)
	}
	if got := mustLookup(t, tr, "late").ModTime; got.Unix() != math.MaxUint32 {
		t.Errorf("late mtime = %d, want %d", got.Unix(), uint32(math.MaxUint32))
	}

	// A second pass changes nothing.
	before := map[string]Entry{}
	for _, e := range tr.Entries() {
		before[e.Path] = *e
	}
	tr.Normalise()
	for _, e := range tr.Entries() {
		if *e != before[e.Path] {
			t.Errorf("%s changed on a second pass: %+v, was %+v", e.Path, *e, before[e.Path])
		}
	}
}
