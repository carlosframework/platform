package rootfsimage

import (
	"archive/tar"
	"bytes"
	"io"
	"io/fs"
	"testing"
)

func tarTree(t *testing.T) *Tree {
	t.Helper()
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "./", typ: tar.TypeDir, mode: 0o700, uid: 5, gid: 5},
		tEntry{name: "app/", typ: tar.TypeDir, mode: 0o750, uid: 1000, gid: 1000, mtime: 1_600_000_000},
		tEntry{name: "app/config.ru", typ: tar.TypeReg, mode: 0o600, uid: 1000, gid: 1000, body: "run App\n", mtime: 1_600_000_001},
		tEntry{name: "app/empty", typ: tar.TypeReg, mode: 0o644},
		tEntry{name: "usr/bin/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "usr/bin/ruby", typ: tar.TypeReg, mode: 0o4755, body: "ruby 3.3"},
		tEntry{name: "usr/bin/ruby2", typ: tar.TypeLink, link: "usr/bin/ruby"},
		tEntry{name: "usr/bin/ruby3", typ: tar.TypeLink, link: "usr/bin/ruby"},
		tEntry{name: "bin", typ: tar.TypeSymlink, mode: 0o755, link: "usr/bin"},
		tEntry{name: "tmp/", typ: tar.TypeDir, mode: 0o1777},
	))
	return tr
}

// The stream is what ApplyLayer reads: the tree it gives back has the same
// entries, owners, modes, times, link targets, bytes and hardlink sharing,
// as the tree stands after the normalisation WriteTar applies to it (the
// check container runs as an unprivileged user, so it needs the box's
// ownership and modes).
func TestWriteTarRoundTripsThroughApplyLayer(t *testing.T) {
	src := tarTree(t)
	var buf bytes.Buffer
	if err := src.WriteTar(&buf); err != nil {
		t.Fatal(err)
	}
	// Normalised in place.
	if e := mustLookup(t, src, "app/config.ru"); e.UID != 0 || e.Mode != 0o604 {
		t.Errorf("app/config.ru = %d %v after WriteTar, want 0 0604", e.UID, e.Mode)
	}
	if e := mustLookup(t, src, "usr/bin/ruby"); e.Mode != 0o755 {
		t.Errorf("usr/bin/ruby = %v after WriteTar, want setuid cleared", e.Mode)
	}

	got := NewTree(t.TempDir())
	apply(t, got, buf.Bytes())

	want := src.Entries()
	have := got.Entries()
	if len(have) != len(want) {
		t.Fatalf("%d entries, want %d", len(have), len(want))
	}
	groups := func(es []*Entry) map[string]string { // a path to the first path sharing its bytes
		first := map[string]string{}
		out := map[string]string{}
		for _, e := range es {
			if e.Type != TypeFile {
				continue
			}
			if _, ok := first[e.src]; !ok {
				first[e.src] = e.Path
			}
			out[e.Path] = first[e.src]
		}
		return out
	}
	wg, hg := groups(want), groups(have)
	for i, w := range want {
		h := have[i]
		if h.Path != w.Path || h.Type != w.Type || h.Mode != w.Mode || h.UID != w.UID || h.GID != w.GID ||
			!h.ModTime.Equal(w.ModTime) || h.LinkTarget != w.LinkTarget || h.Size != w.Size {
			t.Errorf("entry %d = %+v, want %+v", i, *h, *w)
		}
		if w.Type == TypeFile && readAll(t, got, h) != readAll(t, src, w) {
			t.Errorf("%s has other bytes", w.Path)
		}
		if wg[w.Path] != hg[w.Path] {
			t.Errorf("%s shares bytes with %q, want %q", w.Path, hg[w.Path], wg[w.Path])
		}
	}
	if wg["usr/bin/ruby3"] != "usr/bin/ruby" || wg["usr/bin/ruby2"] != "usr/bin/ruby" {
		t.Fatalf("the fixture has no hardlinks: %v", wg)
	}
}

func TestWriteTarShape(t *testing.T) {
	var buf bytes.Buffer
	if err := tarTree(t).WriteTar(&buf); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&buf)
	var names []string
	types := map[string]byte{}
	links := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		types[h.Name] = h.Typeflag
		links[h.Name] = h.Linkname
		if h.Uid != 0 || h.Gid != 0 {
			t.Errorf("%s is owned by %d:%d", h.Name, h.Uid, h.Gid)
		}
		if h.Typeflag == tar.TypeLink && h.Size != 0 {
			t.Errorf("hardlink %s carries %d bytes", h.Name, h.Size)
		}
	}
	wantNames := []string{"app/", "app/config.ru", "app/empty", "bin", "tmp/", "usr/", "usr/bin/", "usr/bin/ruby", "usr/bin/ruby2", "usr/bin/ruby3"}
	if len(names) != len(wantNames) {
		t.Fatalf("names = %q, want %q", names, wantNames)
	}
	for i := range names {
		if names[i] != wantNames[i] {
			t.Fatalf("names = %q, want %q", names, wantNames)
		}
	}
	if types["usr/bin/ruby"] != tar.TypeReg || types["usr/bin/ruby2"] != tar.TypeLink || links["usr/bin/ruby2"] != "usr/bin/ruby" || links["usr/bin/ruby3"] != "usr/bin/ruby" {
		t.Errorf("types = %v, links = %v", types, links)
	}
	if types["bin"] != tar.TypeSymlink || links["bin"] != "usr/bin" {
		t.Errorf("bin = %v -> %q", types["bin"], links["bin"])
	}
}

func TestWriteTarKeepsSticky(t *testing.T) {
	tr := tarTree(t)
	var buf bytes.Buffer
	if err := tr.WriteTar(&buf); err != nil {
		t.Fatal(err)
	}
	got := NewTree(t.TempDir())
	apply(t, got, buf.Bytes())
	if e := mustLookup(t, got, "tmp"); e.Mode != 0o777|fs.ModeSticky {
		t.Errorf("tmp = %v, want 0777 sticky", e.Mode)
	}
}
