package rootfsimage

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"
)

func TestFlattenWhiteoutsAndOpaqueDirs(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "etc/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "etc/old.conf", typ: tar.TypeReg, mode: 0o644, body: "old"},
		tEntry{name: "var/cache/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "var/cache/a", typ: tar.TypeReg, mode: 0o644, body: "a"},
		tEntry{name: "var/cache/sub/b", typ: tar.TypeReg, mode: 0o644, body: "b"},
	))
	apply(t, tr, layerTar(t,
		tEntry{name: "etc/.wh.old.conf", typ: tar.TypeReg},
		tEntry{name: "var/cache/new", typ: tar.TypeReg, mode: 0o644, body: "new"}, // before the opaque marker in the stream
		tEntry{name: "var/cache/.wh..wh..opq", typ: tar.TypeReg},
	))
	for _, gone := range []string{"etc/old.conf", "var/cache/a", "var/cache/sub", "var/cache/sub/b", "etc/.wh.old.conf", "var/cache/.wh..wh..opq"} {
		if _, ok := tr.Lookup(gone); ok {
			t.Errorf("%s survived", gone)
		}
	}
	if e, ok := tr.Lookup("var/cache/new"); !ok || readAll(t, tr, e) != "new" {
		t.Error("the opaque dir dropped an entry of its own layer")
	}
	if _, ok := tr.Lookup("var/cache"); !ok {
		t.Error("the opaque dir itself went")
	}
}

// Final review finding 3: an ordinary whiteout removes lower-layer content
// only. The target and what this layer added under it survive, whichever
// side of the whiteout they sit in the stream, for a replaced directory and
// for a replaced file.
func TestFlattenWhiteoutKeepsItsOwnLayersAdditions(t *testing.T) {
	lower := func(t *testing.T) *Tree {
		tr := NewTree(t.TempDir())
		apply(t, tr, layerTar(t,
			tEntry{name: "a/", typ: tar.TypeDir, mode: 0o755},
			tEntry{name: "a/old", typ: tar.TypeReg, mode: 0o644, body: "old"},
			tEntry{name: "a/sub/deep", typ: tar.TypeReg, mode: 0o644, body: "deep"},
			tEntry{name: "f", typ: tar.TypeReg, mode: 0o644, body: "lower f"},
		))
		return tr
	}
	dirAdd := tEntry{name: "a/new", typ: tar.TypeReg, mode: 0o644, body: "new"}
	dirWh := tEntry{name: ".wh.a", typ: tar.TypeReg}
	fileAdd := tEntry{name: "f", typ: tar.TypeReg, mode: 0o644, body: "upper f"}
	fileWh := tEntry{name: ".wh.f", typ: tar.TypeReg}
	for _, c := range []struct {
		name  string
		layer []tEntry
	}{
		{"additions before the whiteouts", []tEntry{dirAdd, fileAdd, dirWh, fileWh}},
		{"whiteouts before the additions", []tEntry{dirWh, fileWh, dirAdd, fileAdd}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tr := lower(t)
			apply(t, tr, layerTar(t, c.layer...))
			for _, gone := range []string{"a/old", "a/sub", "a/sub/deep"} {
				if _, ok := tr.Lookup(gone); ok {
					t.Errorf("%s survived the whiteout of its directory", gone)
				}
			}
			if e, ok := tr.Lookup("a"); !ok || e.Type != TypeDir {
				t.Errorf("a = %+v, %v; want the directory", e, ok)
			}
			if e, ok := tr.Lookup("a/new"); !ok || readAll(t, tr, e) != "new" {
				t.Errorf("a/new, added by the whiteout's own layer, is gone or wrong")
			}
			if e, ok := tr.Lookup("f"); !ok || readAll(t, tr, e) != "upper f" {
				t.Errorf("f, replaced by the whiteout's own layer, is gone or wrong")
			}
		})
	}
	// A whiteout with nothing of its own layer under it still removes.
	tr := lower(t)
	apply(t, tr, layerTar(t, dirWh, fileWh))
	for _, gone := range []string{"a", "a/old", "a/sub", "a/sub/deep", "f"} {
		if _, ok := tr.Lookup(gone); ok {
			t.Errorf("%s survived a plain whiteout", gone)
		}
	}
}

func TestFlattenOpaqueDirKeepsALowerParentOfItsOwnEntries(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "srv/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "srv/sub/", typ: tar.TypeDir, mode: 0o750},
		tEntry{name: "srv/sub/old", typ: tar.TypeReg, mode: 0o644, body: "old"},
	))
	// srv/sub/new comes with no header of its own for srv/sub.
	apply(t, tr, layerTar(t,
		tEntry{name: "srv/.wh..wh..opq", typ: tar.TypeReg},
		tEntry{name: "srv/sub/new", typ: tar.TypeReg, mode: 0o644, body: "new"},
	))
	if _, ok := tr.Lookup("srv/sub/old"); ok {
		t.Error("srv/sub/old survived the opaque dir")
	}
	if e, ok := tr.Lookup("srv/sub/new"); !ok || readAll(t, tr, e) != "new" {
		t.Error("srv/sub/new missing")
	}
}

func TestFlattenKeepsOwnershipModesAndTimes(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "./", typ: tar.TypeDir, mode: 0o750, uid: 0, gid: 0, mtime: 1_600_000_009},
		tEntry{name: "home/shop/", typ: tar.TypeDir, mode: 0o750, uid: 1000, gid: 1000, mtime: 1_600_000_001},
		tEntry{name: "usr/bin/su", typ: tar.TypeReg, mode: 0o4755, body: "su", mtime: 1_600_000_002},
		tEntry{name: "var/mail/", typ: tar.TypeDir, mode: 0o2755, gid: 8, mtime: 1_600_000_003},
		tEntry{name: "tmp/", typ: tar.TypeDir, mode: 0o1777, mtime: 1_600_000_004},
		tEntry{name: "bin", typ: tar.TypeSymlink, mode: 0o777, link: "usr/bin", mtime: 1_600_000_005},
	))
	cases := []struct {
		path     string
		typ      EntryType
		mode     fs.FileMode
		uid, gid uint32
		mtime    int64
	}{
		{"home/shop", TypeDir, 0o750, 1000, 1000, 1_600_000_001},
		{"usr/bin/su", TypeFile, fs.ModeSetuid | 0o755, 0, 0, 1_600_000_002},
		{"var/mail", TypeDir, fs.ModeSetgid | 0o755, 0, 8, 1_600_000_003},
		{"tmp", TypeDir, fs.ModeSticky | 0o777, 0, 0, 1_600_000_004},
		{"bin", TypeSymlink, 0o777, 0, 0, 1_600_000_005},
	}
	for _, c := range cases {
		e := mustLookup(t, tr, c.path)
		if e.Type != c.typ || e.Mode != c.mode || e.UID != c.uid || e.GID != c.gid || e.ModTime.Unix() != c.mtime {
			t.Errorf("%s = type %d mode %v %d:%d %d, want type %d mode %v %d:%d %d",
				c.path, e.Type, e.Mode, e.UID, e.GID, e.ModTime.Unix(), c.typ, c.mode, c.uid, c.gid, c.mtime)
		}
	}
	if e := mustLookup(t, tr, "bin"); e.LinkTarget != "usr/bin" {
		t.Errorf("bin -> %q", e.LinkTarget)
	}
	if tr.Root.Mode != 0o750 || tr.Root.ModTime.Unix() != 1_600_000_009 {
		t.Errorf("root = %v %d, want the ./ entry's 0750 1600000009", tr.Root.Mode, tr.Root.ModTime.Unix())
	}
	if got := tr.Newest().Unix(); got != 1_600_000_009 {
		t.Errorf("Newest = %d, want the root's 1600000009", got)
	}
	if tr.Files() != 1 {
		t.Errorf("Files = %d, want 1", tr.Files())
	}
}

func TestFlattenTruncatesTimesToTheSecond(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	h := &tar.Header{Name: "f", Typeflag: tar.TypeReg, Mode: 0o644, Format: tar.FormatPAX}
	h.ModTime = time.Unix(1_600_000_000, 700_000_000)
	if err := tw.WriteHeader(h); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	tr := NewTree(t.TempDir())
	apply(t, tr, buf.Bytes())
	if e := mustLookup(t, tr, "f"); e.ModTime.Nanosecond() != 0 || e.ModTime.Unix() != 1_600_000_000 {
		t.Errorf("mtime = %v, want 1600000000 exactly", e.ModTime)
	}
}

func TestFlattenNewTreeRoot(t *testing.T) {
	tr := NewTree(t.TempDir())
	if tr.Root.Type != TypeDir || tr.Root.Mode != 0o755 || tr.Root.UID != 0 || tr.Root.GID != 0 || tr.Root.Path != "." {
		t.Errorf("root = %+v, want a 0:0 0755 dir", tr.Root)
	}
	if e, ok := tr.Lookup("."); !ok || e != &tr.Root {
		t.Error(`Lookup(".") is not the root`)
	}
}

func TestFlattenReplacesADirWithAFileAndBack(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "opt/app/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "opt/app/a", typ: tar.TypeReg, mode: 0o644, body: "a"},
		tEntry{name: "opt/app/sub/b", typ: tar.TypeReg, mode: 0o644, body: "b"},
		tEntry{name: "srv/data", typ: tar.TypeReg, mode: 0o644, body: "file"},
	))
	apply(t, tr, layerTar(t,
		tEntry{name: "opt/app", typ: tar.TypeReg, mode: 0o644, body: "now a file"},
		tEntry{name: "srv/data/", typ: tar.TypeDir, mode: 0o700},
		tEntry{name: "srv/data/x", typ: tar.TypeReg, mode: 0o600, body: "x"},
	))
	for _, gone := range []string{"opt/app/a", "opt/app/sub", "opt/app/sub/b"} {
		if _, ok := tr.Lookup(gone); ok {
			t.Errorf("%s survived its dir becoming a file", gone)
		}
	}
	if e := mustLookup(t, tr, "opt/app"); e.Type != TypeFile || readAll(t, tr, e) != "now a file" {
		t.Errorf("opt/app = %+v", e)
	}
	if e := mustLookup(t, tr, "srv/data"); e.Type != TypeDir || e.Mode != 0o700 {
		t.Errorf("srv/data = %+v, want a 0700 dir", e)
	}
	if e := mustLookup(t, tr, "srv/data/x"); readAll(t, tr, e) != "x" {
		t.Error("srv/data/x lost its bytes")
	}
	// A dir over a dir keeps its children and takes the new metadata.
	apply(t, tr, layerTar(t, tEntry{name: "srv/data/", typ: tar.TypeDir, mode: 0o755, uid: 7}))
	if e := mustLookup(t, tr, "srv/data"); e.Mode != 0o755 || e.UID != 7 {
		t.Errorf("srv/data = %+v, want 0755 uid 7", e)
	}
	mustLookup(t, tr, "srv/data/x")
}

func TestFlattenHardlinksShareBytes(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "usr/bin/ruby", typ: tar.TypeReg, mode: 0o755, body: "ruby 3.3"},
		tEntry{name: "usr/bin/ruby2", typ: tar.TypeLink, link: "usr/bin/ruby"},
		tEntry{name: "usr/bin/ruby3", typ: tar.TypeLink, link: "/usr/bin/ruby"},
	))
	ruby, ruby2 := mustLookup(t, tr, "usr/bin/ruby"), mustLookup(t, tr, "usr/bin/ruby2")
	if ruby.src != ruby2.src || ruby2.Type != TypeFile || ruby2.Mode != 0o755 || ruby2.Size != ruby.Size {
		t.Errorf("ruby2 = %+v, want ruby's file %+v", ruby2, ruby)
	}
	if mustLookup(t, tr, "usr/bin/ruby3").src != ruby.src {
		t.Error("an absolute hardlink name did not share the bytes")
	}
	apply(t, tr, layerTar(t, tEntry{name: "usr/bin/ruby", typ: tar.TypeReg, mode: 0o755, body: "ruby 3.4"}))
	if got := readAll(t, tr, mustLookup(t, tr, "usr/bin/ruby2")); got != "ruby 3.3" {
		t.Errorf("ruby2 = %q after ruby was replaced, want the old bytes", got)
	}
	if got := readAll(t, tr, mustLookup(t, tr, "usr/bin/ruby")); got != "ruby 3.4" {
		t.Errorf("ruby = %q", got)
	}

	for _, c := range []struct {
		name   string
		layer  []tEntry
		path   string
		target string
	}{
		{"missing", []tEntry{{name: "a", typ: tar.TypeLink, link: "nowhere"}}, "a", "nowhere"},
		{"a dir", []tEntry{{name: "d/", typ: tar.TypeDir, mode: 0o755}, {name: "a", typ: tar.TypeLink, link: "d"}}, "a", "d"},
		{"a symlink", []tEntry{
			{name: "f", typ: tar.TypeReg, mode: 0o644, body: "f"},
			{name: "s", typ: tar.TypeSymlink, link: "f"},
			{name: "a", typ: tar.TypeLink, link: "s"},
		}, "a", "s"},
		{"outside the root", []tEntry{{name: "a", typ: tar.TypeLink, link: "../../etc/shadow"}}, "a", "../../etc/shadow"},
		{"the root", []tEntry{{name: "a", typ: tar.TypeLink, link: "./"}}, "a", "./"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tr := NewTree(t.TempDir())
			err := tr.ApplyLayer(bytes.NewReader(layerTar(t, c.layer...)))
			var le LinkError
			if !errors.As(err, &le) || le != (LinkError{Path: c.path, Target: c.target}) {
				t.Fatalf("err = %v, want LinkError{%s, %s}", err, c.path, c.target)
			}
			if _, ok := tr.Lookup("a"); ok {
				t.Error("the refused link was added")
			}
		})
	}
}

func TestFlattenFollowsASymlinkedParentInsideTheRoot(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "usr/lib/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "lib", typ: tar.TypeSymlink, link: "usr/lib"},
		tEntry{name: "up", typ: tar.TypeSymlink, link: "../../../etc"},
		tEntry{name: "abs", typ: tar.TypeSymlink, link: "/../../srv"},
	))
	apply(t, tr, layerTar(t,
		tEntry{name: "lib/libshop.so", typ: tar.TypeReg, mode: 0o644, body: "elf"},
		tEntry{name: "up/passwd", typ: tar.TypeReg, mode: 0o644, body: "root:x:0:0"},
		tEntry{name: "abs/www/index.html", typ: tar.TypeReg, mode: 0o644, body: "hi"},
	))
	for p, body := range map[string]string{
		"usr/lib/libshop.so": "elf",
		"etc/passwd":         "root:x:0:0",
		"srv/www/index.html": "hi",
	} {
		if e, ok := tr.Lookup(p); !ok || readAll(t, tr, e) != body {
			t.Errorf("%s missing or wrong", p)
		}
	}
	if e := mustLookup(t, tr, "lib"); e.Type != TypeSymlink {
		t.Error("lib stopped being a symlink")
	}
	for _, c := range []struct{ in, out string }{
		{"lib/libshop.so", "usr/lib/libshop.so"},
		{"up/passwd", "etc/passwd"},
		{"/up/../../lib", "usr/lib"},
		{"lib/../..", "."},
	} {
		got, ok := tr.Resolve(c.in)
		if !ok || got != c.out {
			t.Errorf("Resolve(%q) = %q, %v; want %q, true", c.in, got, ok, c.out)
		}
	}
	if got, ok := tr.Resolve("lib/none"); ok || got != "usr/lib/none" {
		t.Errorf("Resolve(lib/none) = %q, %v; want usr/lib/none, false", got, ok)
	}

	// 41 links in a chain: l0 -> l1 -> ... -> l40 -> d.
	var chain []tEntry
	chain = append(chain, tEntry{name: "d/", typ: tar.TypeDir, mode: 0o755})
	for i := 0; i <= 40; i++ {
		target := fmt.Sprintf("l%d", i+1)
		if i == 40 {
			target = "d"
		}
		chain = append(chain, tEntry{name: fmt.Sprintf("l%d", i), typ: tar.TypeSymlink, link: target})
	}
	long := NewTree(t.TempDir())
	apply(t, long, layerTar(t, chain...))
	err := long.ApplyLayer(bytes.NewReader(layerTar(t, tEntry{name: "l0/x", typ: tar.TypeReg, mode: 0o644, body: "x"})))
	var se SymlinkChainError
	if !errors.As(err, &se) || se.Path != "l0" {
		t.Fatalf("41 links: err = %v, want SymlinkChainError{l0}", err)
	}
	if _, ok := long.Resolve("l0/x"); ok {
		t.Error("Resolve followed 41 links")
	}
	// 40 is the most: l1 -> ... -> l40 -> d resolves.
	if got, _ := long.Resolve("l1"); got != "d" {
		t.Errorf("Resolve(l1) = %q, want d", got)
	}
	// A loop is the same refusal.
	loop := NewTree(t.TempDir())
	apply(t, loop, layerTar(t,
		tEntry{name: "a", typ: tar.TypeSymlink, link: "b"},
		tEntry{name: "b", typ: tar.TypeSymlink, link: "a"},
	))
	if err := loop.ApplyLayer(bytes.NewReader(layerTar(t, tEntry{name: "a/x", typ: tar.TypeReg}))); !errors.As(err, &se) {
		t.Fatalf("loop: err = %v, want SymlinkChainError", err)
	}
}

// Final review finding 4: ".." is interpreted after the symlinks before
// it, as the kernel walks a path, not cleaned away first. With lib -> usr/lib
// and x -> lib/../bin, x/foo is usr/bin/foo (lexically it would be bin/foo,
// where the runtime never looks), for a layer entry, a hardlink target and a
// lookup alike.
func TestFlattenResolvesDotDotAfterTheSymlinkBeforeIt(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "usr/lib/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "usr/bin/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "lib", typ: tar.TypeSymlink, link: "usr/lib"},
		tEntry{name: "x", typ: tar.TypeSymlink, link: "lib/../bin"},
	))
	apply(t, tr, layerTar(t,
		tEntry{name: "x/foo", typ: tar.TypeReg, mode: 0o755, body: "foo"},
		tEntry{name: "foo2", typ: tar.TypeLink, link: "lib/../bin/foo"},
	))
	foo := mustLookup(t, tr, "usr/bin/foo")
	if readAll(t, tr, foo) != "foo" {
		t.Error("usr/bin/foo has the wrong bytes")
	}
	if _, ok := tr.Lookup("bin/foo"); ok {
		t.Error("x/foo landed at bin/foo, where the kernel would not look")
	}
	if mustLookup(t, tr, "foo2").src != foo.src {
		t.Error("the hardlink through lib/../bin did not reach usr/bin/foo")
	}
	for _, c := range []struct{ in, out string }{
		{"x/foo", "usr/bin/foo"},
		{"lib/../bin/foo", "usr/bin/foo"},
		{"/x/../lib", "usr/lib"},
		{"x/../../..", "."},
	} {
		if got, ok := tr.Resolve(c.in); !ok || got != c.out {
			t.Errorf("Resolve(%q) = %q, %v; want %q, true", c.in, got, ok, c.out)
		}
	}
}

// A ".." past a component that does not exist is the kernel's ENOENT: the
// lookup fails, and a layer cannot write through such a link. Lexically,
// missing/../etc would be etc.
func TestFlattenDotDotPastAMissingComponentIsNotFound(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "etc/passwd", typ: tar.TypeReg, mode: 0o644, body: "p"},
		tEntry{name: "s", typ: tar.TypeSymlink, link: "missing/../etc"},
	))
	if got, ok := tr.Resolve("missing/../etc/passwd"); ok {
		t.Errorf("Resolve(missing/../etc/passwd) = %q, true; want not found", got)
	}
	if got, ok := tr.Resolve("s/passwd"); ok {
		t.Errorf("Resolve(s/passwd) = %q, true; want not found", got)
	}
	before := len(tr.Entries())
	err := tr.ApplyLayer(bytes.NewReader(layerTar(t, tEntry{name: "s/group", typ: tar.TypeReg, mode: 0o644, body: "g"})))
	if err == nil {
		t.Fatal("a write through missing/../etc was accepted")
	}
	if _, ok := tr.Lookup("etc/group"); ok {
		t.Error("the entry landed at etc/group as if missing/.. were nothing")
	}
	if len(tr.Entries()) != before {
		t.Errorf("entries %d, want %d: the refused entry created something", len(tr.Entries()), before)
	}
}

func TestFlattenRefusesAWriteThroughAFile(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t, tEntry{name: "etc/passwd", typ: tar.TypeReg, mode: 0o644, body: "p"}))
	if err := tr.ApplyLayer(bytes.NewReader(layerTar(t, tEntry{name: "etc/passwd/x", typ: tar.TypeReg}))); err == nil {
		t.Fatal("a file under a file was accepted")
	}
}

func TestFlattenRefusesAnEntryOutsideTheRoot(t *testing.T) {
	for _, name := range []string{"../x", "a/../../x", "..", "x/.wh..."} {
		t.Run(name, func(t *testing.T) {
			tr := NewTree(t.TempDir())
			err := tr.ApplyLayer(bytes.NewReader(layerTar(t, tEntry{name: name, typ: tar.TypeReg, mode: 0o644, body: "x"})))
			var ue UnsafePathError
			if !errors.As(err, &ue) || ue.Path != name {
				t.Fatalf("err = %v, want UnsafePathError{%q}", err, name)
			}
			if len(tr.Entries()) != 0 {
				t.Errorf("entries = %d, want none", len(tr.Entries()))
			}
		})
	}
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "/abs/x", typ: tar.TypeReg, mode: 0o644, body: "abs"},
		tEntry{name: "./rel/x", typ: tar.TypeReg, mode: 0o644, body: "rel"},
		tEntry{name: "//dbl/./x", typ: tar.TypeReg, mode: 0o644, body: "dbl"},
	))
	for p, body := range map[string]string{"abs/x": "abs", "rel/x": "rel", "dbl/x": "dbl"} {
		if e, ok := tr.Lookup(p); !ok || readAll(t, tr, e) != body {
			t.Errorf("%s missing", p)
		}
	}
	for _, e := range tr.Entries() {
		if strings.HasPrefix(e.Path, "/") || strings.HasPrefix(e.Path, ".") || e.Path == "" {
			t.Errorf("unclean path %q", e.Path)
		}
	}
}

func TestFlattenSkipsDeviceFiles(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "dev/null", typ: tar.TypeReg, mode: 0o644, body: "lower"},
	))
	apply(t, tr, layerTar(t,
		tEntry{name: "dev/null", typ: tar.TypeChar, mode: 0o666},
		tEntry{name: "dev/sda", typ: tar.TypeBlock, mode: 0o660},
		tEntry{name: "run/pipe", typ: tar.TypeFifo, mode: 0o600},
	))
	if tr.Skipped != 3 {
		t.Errorf("Skipped = %d, want 3", tr.Skipped)
	}
	for _, gone := range []string{"dev/null", "dev/sda", "run/pipe"} {
		if _, ok := tr.Lookup(gone); ok {
			t.Errorf("%s is in the tree", gone)
		}
	}
}

func TestFlattenCreatesMissingParents(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t, tEntry{name: "a/b/c", typ: tar.TypeReg, mode: 0o600, uid: 5, body: "c", mtime: 1_650_000_000}))
	for _, p := range []string{"a", "a/b"} {
		e := mustLookup(t, tr, p)
		if e.Type != TypeDir || e.Mode != 0o755 || e.UID != 0 || e.GID != 0 {
			t.Errorf("%s = %+v, want a 0:0 0755 dir", p, e)
		}
	}
	var got []string
	for _, e := range tr.Entries() {
		got = append(got, e.Path)
	}
	if strings.Join(got, ",") != "a,a/b,a/b/c" {
		t.Errorf("Entries = %v", got)
	}
}

func TestFlattenKeepsPathsThatDifferOnlyInCase(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "etc/Foo", typ: tar.TypeReg, mode: 0o644, body: "upper"},
		tEntry{name: "etc/foo", typ: tar.TypeReg, mode: 0o644, body: "lower"},
	))
	if got := readAll(t, tr, mustLookup(t, tr, "etc/Foo")); got != "upper" {
		t.Errorf("etc/Foo = %q", got)
	}
	if got := readAll(t, tr, mustLookup(t, tr, "etc/foo")); got != "lower" {
		t.Errorf("etc/foo = %q", got)
	}
	if tr.Files() != 2 {
		t.Errorf("Files = %d, want 2", tr.Files())
	}
}

func TestFlattenRefusesMalformedLayers(t *testing.T) {
	long := strings.Repeat("a/", maxPathBytes/2+1)
	for _, c := range []struct {
		name  string
		layer []byte
	}{
		{"not a tar", bytes.Repeat([]byte("hello "), 200)},
		{"a truncated file", layerTar(t, tEntry{name: "f", typ: tar.TypeReg, mode: 0o644, body: strings.Repeat("x", 2000)})[:1024]},
		{"a path too long", layerTar(t, tEntry{name: long + "f", typ: tar.TypeReg, mode: 0o644})},
		{"an empty symlink", layerTar(t, tEntry{name: "s", typ: tar.TypeSymlink})},
		{"a negative uid", layerTar(t, tEntry{name: "f", typ: tar.TypeReg, mode: 0o644, uid: -1})},
		{"a file as the root", layerTar(t, tEntry{name: "./", typ: tar.TypeSymlink, link: "x"})},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := NewTree(t.TempDir()).ApplyLayer(bytes.NewReader(c.layer)); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestFlattenBoundsTheTreeBytes(t *testing.T) {
	tr := NewTree(t.TempDir())
	tr.maxBytes = 10
	apply(t, tr, layerTar(t, tEntry{name: "a", typ: tar.TypeReg, mode: 0o644, body: "123456"}))
	err := tr.ApplyLayer(bytes.NewReader(layerTar(t, tEntry{name: "b", typ: tar.TypeReg, mode: 0o644, body: "123456"})))
	if !errors.Is(err, errTooLarge) {
		t.Fatalf("err = %v, want errTooLarge", err)
	}
}

// Final review finding 2: the budgets are charged where entries are
// allocated, so the parents a name implies count, and the bytes of paths
// and link targets have a bound of their own.
func TestFlattenBoundsTheEntriesItCreates(t *testing.T) {
	tr := NewTree(t.TempDir())
	tr.maxEntries = 3
	// One header, four entries: a, a/b, a/b/c and the file.
	err := tr.ApplyLayer(bytes.NewReader(layerTar(t, tEntry{name: "a/b/c/d", typ: tar.TypeReg})))
	if !errors.Is(err, errTooLarge) || err.Error() != "the image has more than 3 entries, so it was not shipped" {
		t.Fatalf("err = %v, want C91 at 3", err)
	}
	if len(tr.Entries()) > 3 {
		t.Errorf("%d entries were kept past the budget", len(tr.Entries()))
	}
	mounted := NewTree(t.TempDir())
	mounted.maxEntries = 2
	if err := AddMountPoints(mounted); !errors.Is(err, errTooLarge) {
		t.Errorf("mount points past the budget: err = %v, want errTooLarge", err)
	}
}

func TestFlattenBoundsTheMetadataBytes(t *testing.T) {
	tr := NewTree(t.TempDir())
	tr.maxMetaBytes = 10
	err := tr.ApplyLayer(bytes.NewReader(layerTar(t, tEntry{name: "abcdefghijkl", typ: tar.TypeReg})))
	if !errors.Is(err, errTooLarge) || err.Error() != "the image's layers are too large, so it was not shipped" {
		t.Fatalf("a 12-byte path over a 10-byte budget: err = %v, want C92", err)
	}
	tr = NewTree(t.TempDir())
	tr.maxMetaBytes = 10
	// A short name whose link target is long counts the target too.
	err = tr.ApplyLayer(bytes.NewReader(layerTar(t, tEntry{name: "s", typ: tar.TypeSymlink, link: "0123456789"})))
	if !errors.Is(err, errTooLarge) {
		t.Fatalf("a 1-byte name with a 10-byte target over a 10-byte budget: err = %v, want errTooLarge", err)
	}
}

// One resolution is bounded in the bytes it answers and the components it
// walks, so a symlink's expansion cannot grow a path or a walk past what a
// name alone could.
func TestFlattenBoundsAResolution(t *testing.T) {
	long := NewTree(t.TempDir())
	long.maxResolved = 12
	apply(t, long, layerTar(t,
		tEntry{name: "d/eeeeeeeeeeeeeeee/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "s", typ: tar.TypeSymlink, link: "d/eeeeeeeeeeeeeeee"},
	))
	if err := long.ApplyLayer(bytes.NewReader(layerTar(t, tEntry{name: "s/x", typ: tar.TypeReg}))); err == nil {
		t.Error("an entry whose resolved path passes the bound was accepted")
	}
	if _, ok := long.Resolve("s/x"); ok {
		t.Error("Resolve answered a path past the bound")
	}
	if _, ok := long.Lookup("d/eeeeeeeeeeeeeeee/x"); ok {
		t.Error("the entry was added past the bound")
	}

	walk := NewTree(t.TempDir())
	walk.maxWalk = 3
	apply(t, walk, layerTar(t, tEntry{name: "a/b/c", typ: tar.TypeReg})) // the parent a/b walks 2
	if err := walk.ApplyLayer(bytes.NewReader(layerTar(t, tEntry{name: "a/b/c/d/e", typ: tar.TypeReg}))); err == nil {
		t.Error("an entry whose parent walks 4 components over a bound of 3 was accepted")
	}
	if _, ok := walk.Resolve("a/b/c/d"); ok {
		t.Error("Resolve walked 4 components over a bound of 3")
	}
}

func TestFlattenBoundsTheEntries(t *testing.T) {
	tr := NewTree(t.TempDir())
	tr.maxHeaders = 3
	err := tr.ApplyLayer(bytes.NewReader(layerTar(t,
		tEntry{name: "a", typ: tar.TypeReg},
		tEntry{name: "b", typ: tar.TypeReg},
		tEntry{name: "c", typ: tar.TypeReg},
		tEntry{name: "d", typ: tar.TypeReg},
	)))
	if !errors.Is(err, errTooLarge) {
		t.Fatalf("err = %v, want errTooLarge", err)
	}
}
