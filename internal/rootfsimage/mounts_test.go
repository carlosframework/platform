package rootfsimage

import (
	"archive/tar"
	"errors"
	"io/fs"
	"testing"
	"time"
)

func TestAddMountPoints(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t, tEntry{name: "app/run", typ: tar.TypeReg, mode: 0o755, body: "x", mtime: 1_700_000_500}))
	newest := tr.Newest()
	if err := AddMountPoints(tr); err != nil {
		t.Fatal(err)
	}
	for _, p := range MountPoints {
		e := mustLookup(t, tr, p)
		if e.Type != TypeDir || e.UID != 0 || e.GID != 0 {
			t.Errorf("%s = type %d owner %d:%d", p, e.Type, e.UID, e.GID)
		}
		want := fs.FileMode(0o755)
		if p == "tmp" {
			want = 0o777 | fs.ModeSticky
		}
		if e.Mode != want {
			t.Errorf("%s mode = %v, want %v", p, e.Mode, want)
		}
		if !e.ModTime.Equal(newest) {
			t.Errorf("%s mtime = %v, want the tree's newest, %v", p, e.ModTime, newest)
		}
	}
	for _, p := range []string{"run", "opt", "etc"} {
		if e := mustLookup(t, tr, p); e.Type != TypeDir || e.Mode != 0o755 || e.UID != 0 || e.GID != 0 {
			t.Errorf("%s = %+v, want a 0:0 0755 directory", p, e)
		}
	}
	rc := mustLookup(t, tr, "etc/resolv.conf")
	if rc.Type != TypeFile || rc.Mode != 0o644 || rc.UID != 0 || rc.GID != 0 || rc.Size != 0 || !rc.ModTime.Equal(newest) {
		t.Errorf("etc/resolv.conf = %+v, want an empty 0:0 0644 regular file", rc)
	}
	if got := readAll(t, tr, rc); got != "" {
		t.Errorf("etc/resolv.conf holds %q", got)
	}
	if got := readAll(t, tr, mustLookup(t, tr, "app/run")); got != "x" {
		t.Errorf("the image's own file changed: %q", got)
	}

	// A second call changes nothing.
	n := len(tr.Entries())
	if err := AddMountPoints(tr); err != nil {
		t.Fatal(err)
	}
	if len(tr.Entries()) != n {
		t.Errorf("a second call changed the entry count from %d to %d", n, len(tr.Entries()))
	}
}

func TestAddMountPointsKeepsWhatTheImageHas(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "etc/", typ: tar.TypeDir, mode: 0o750, uid: 5, gid: 6, mtime: 1_600_000_000},
		tEntry{name: "etc/resolv.conf", typ: tar.TypeReg, mode: 0o600, body: "nameserver 10.0.0.1\n"},
		tEntry{name: "tmp/", typ: tar.TypeDir, mode: 0o700, uid: 1000, gid: 1000},
		tEntry{name: "data/keep", typ: tar.TypeReg, mode: 0o644, body: "k"},
	))
	if err := AddMountPoints(tr); err != nil {
		t.Fatal(err)
	}
	rc := mustLookup(t, tr, "etc/resolv.conf")
	if got := readAll(t, tr, rc); got != "nameserver 10.0.0.1\n" {
		t.Errorf("etc/resolv.conf = %q, want the image's bytes", got)
	}
	if rc.Mode != 0o600 {
		t.Errorf("etc/resolv.conf mode = %v, want the image's 0600", rc.Mode)
	}
	if e := mustLookup(t, tr, "etc"); e.Mode != 0o750 || e.UID != 5 || e.GID != 6 {
		t.Errorf("etc = %+v, want the image's own", e)
	}
	if e := mustLookup(t, tr, "tmp"); e.Mode != 0o700 || e.UID != 1000 {
		t.Errorf("tmp = %+v, want the image's 0700 kept", e)
	}
	mustLookup(t, tr, "data/keep")
}

func TestAddMountPointsReplacesAResolvConfSymlink(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "etc/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "etc/resolv.conf", typ: tar.TypeSymlink, link: "../run/systemd/resolve/stub-resolv.conf"},
	))
	if err := AddMountPoints(tr); err != nil {
		t.Fatal(err)
	}
	rc := mustLookup(t, tr, "etc/resolv.conf")
	if rc.Type != TypeFile || rc.Mode != 0o644 || rc.Size != 0 || rc.LinkTarget != "" {
		t.Errorf("etc/resolv.conf = %+v, want an empty regular file", rc)
	}
	if got := readAll(t, tr, rc); got != "" {
		t.Errorf("etc/resolv.conf holds %q", got)
	}
	// The link's target is not made: the mount point is the file itself.
	if _, ok := tr.Lookup("run/systemd"); ok {
		t.Error("run/systemd was made")
	}
}

func TestAddMountPointsReplacesAResolvConfDirectory(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "etc/resolv.conf/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "etc/resolv.conf/x", typ: tar.TypeReg, mode: 0o644, body: "x"},
	))
	if err := AddMountPoints(tr); err != nil {
		t.Fatal(err)
	}
	if rc := mustLookup(t, tr, "etc/resolv.conf"); rc.Type != TypeFile {
		t.Errorf("etc/resolv.conf = type %d, want a file", rc.Type)
	}
	if _, ok := tr.Lookup("etc/resolv.conf/x"); ok {
		t.Error("the directory's contents stayed")
	}
}

func TestAddMountPointsRefusesAFileOrSymlinkWhereBoxesMount(t *testing.T) {
	for _, c := range []struct {
		name string
		es   []tEntry
		want MountPointError
	}{
		{"a symlink at tmp", []tEntry{{name: "tmp", typ: tar.TypeSymlink, link: "var/tmp"}}, MountPointError{"tmp", "symlink"}},
		{"a file at opt/carlos", []tEntry{{name: "opt/carlos", typ: tar.TypeReg, mode: 0o644, body: "x"}}, MountPointError{"opt/carlos", "file"}},
		{"a symlink at run", []tEntry{{name: "run", typ: tar.TypeSymlink, link: "var/run"}}, MountPointError{"run", "symlink"}},
		{"a file at data", []tEntry{{name: "data", typ: tar.TypeReg, mode: 0o644, body: "x"}}, MountPointError{"data", "file"}},
		{"a symlink at etc", []tEntry{{name: "etc", typ: tar.TypeSymlink, link: "usr/etc"}}, MountPointError{"etc", "symlink"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tr := NewTree(t.TempDir())
			apply(t, tr, layerTar(t, c.es...))
			var me MountPointError
			if err := AddMountPoints(tr); !errors.As(err, &me) || me != c.want {
				t.Errorf("err = %v, want %+v", err, c.want)
			}
		})
	}
}

func TestMountPointErrorSpeaksTheDeck(t *testing.T) {
	got := MountPointError{"opt/carlos", "file"}.Error()
	want := "the image has opt/carlos as a file, and boxes mount a directory there. remove it from the image"
	if got != want {
		t.Errorf("%q\nwant %q", got, want)
	}
}

func TestAddMountPointsOnAnEmptyTreeUsesTheRootsTime(t *testing.T) {
	tr := NewTree(t.TempDir())
	tr.Root.ModTime = time.Unix(1_650_000_000, 0).UTC()
	if err := AddMountPoints(tr); err != nil {
		t.Fatal(err)
	}
	if e := mustLookup(t, tr, "data"); !e.ModTime.Equal(tr.Root.ModTime) {
		t.Errorf("data mtime = %v, want the root's %v", e.ModTime, tr.Root.ModTime)
	}
}
