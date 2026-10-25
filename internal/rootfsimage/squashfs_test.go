package rootfsimage

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/KarpelesLab/squashfs"
)

// bigBody is 300 KiB that zlib cannot shrink, so the image shows whether it
// holds the bytes once or twice: two full 128 KiB blocks and a 44 KiB
// fragment.
func bigBody() string {
	var b bytes.Buffer
	sum := sha256.Sum256([]byte("shop"))
	for b.Len() < 300<<10 {
		b.Write(sum[:])
		sum = sha256.Sum256(sum[:])
	}
	return b.String()[:300<<10]
}

// roundTripLayout writes the round trip's OCI layout and answers its
// directory. Its lower layer holds every kind of entry an image can, with
// owners and modes the ship normalises; its upper layer whites out a file.
func roundTripLayout(t *testing.T) string {
	t.Helper()
	lower := layerTar(t,
		tEntry{name: "srv/", typ: tar.TypeDir, mode: 0o750, uid: 1000, gid: 1000},
		tEntry{name: "srv/big.bin", typ: tar.TypeReg, mode: 0o644, body: bigBody()},
		tEntry{name: "srv/big.link", typ: tar.TypeLink, link: "srv/big.bin"},
		tEntry{name: "srv/empty", typ: tar.TypeReg, mode: 0o644},
		tEntry{name: "usr/bin/su", typ: tar.TypeReg, mode: 0o4755, body: "#!/bin/sh\n"},
		tEntry{name: "usr/bin/abs", typ: tar.TypeSymlink, link: "/usr/bin/su"},
		tEntry{name: "usr/bin/rel", typ: tar.TypeSymlink, link: "su"},
		tEntry{name: "dev/null", typ: tar.TypeChar, mode: 0o666},
		tEntry{name: "etc/old.conf", typ: tar.TypeReg, mode: 0o644, body: "old"},
		tEntry{name: "etc/master.key", typ: tar.TypeReg, mode: 0o600, uid: 1000, body: "secret"},
		tEntry{name: "etc/epoch", typ: tar.TypeReg, mode: 0o644, body: "built at 0", epoch: true},
		tEntry{name: "opt/private/", typ: tar.TypeDir, mode: 0o700},
		tEntry{name: "opt/private/run", typ: tar.TypeReg, mode: 0o750, body: "#!/bin/sh\n"},
		tEntry{name: "tmp/", typ: tar.TypeDir, mode: 0o1777},
	)
	upper := layerTar(t, tEntry{name: "etc/.wh.old.conf", typ: tar.TypeReg})
	dir := t.TempDir()
	writeLayout(t, dir, false, tImage{platform: "linux/arm64", layers: [][]byte{lower, upper}})
	return dir
}

// openForShip opens a source as carlos ship does before writing: the tree,
// then the mount points.
func openForShip(t *testing.T, src string) *Tree {
	t.Helper()
	tr, err := Open(src, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := AddMountPoints(tr); err != nil {
		t.Fatal(err)
	}
	return tr
}

func roundTripTree(t *testing.T) *Tree {
	t.Helper()
	return openForShip(t, roundTripLayout(t))
}

// writeImage writes tr with WriteSquashfs to a new file and answers its path.
func writeImage(t *testing.T, tr *Tree) (string, Stats) {
	t.Helper()
	img := filepath.Join(t.TempDir(), "rootfs.squashfs")
	f, err := os.Create(img)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, err := WriteSquashfs(tr, f)
	if err != nil {
		t.Fatalf("WriteSquashfs: %v", err)
	}
	return img, st
}

// openSquashfs reads an image back with the writer's own library.
func openSquashfs(t *testing.T, img string) *squashfs.Superblock {
	t.Helper()
	f, err := os.Open(img)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	sb, err := squashfs.New(f)
	if err != nil {
		t.Fatalf("squashfs.New: %v", err)
	}
	return sb
}

// wantMode is the fs.FileMode the image should give e.
func wantMode(e *Entry) fs.FileMode {
	switch e.Type {
	case TypeDir:
		return fs.ModeDir | e.Mode
	case TypeSymlink:
		return fs.ModeSymlink | e.Mode
	}
	return e.Mode
}

func inodeOf(t *testing.T, fi fs.FileInfo) *squashfs.Inode {
	t.Helper()
	in, ok := fi.Sys().(*squashfs.Inode)
	if !ok {
		t.Fatalf("%s: Sys() is %T", fi.Name(), fi.Sys())
	}
	return in
}

// imagePaths is every path of the image but the root, sorted.
func imagePaths(t *testing.T, sb *squashfs.Superblock) []string {
	t.Helper()
	var out []string
	err := fs.WalkDir(sb, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != "." {
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func TestSquashfsRoundTrip(t *testing.T) {
	tr := roundTripTree(t)
	if tr.Skipped != 1 {
		t.Fatalf("Skipped = %d, want the char device", tr.Skipped)
	}
	img, st := writeImage(t, tr)
	fi, err := os.Stat(img)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != st.Bytes {
		t.Fatalf("Stats.Bytes = %d, file is %d", st.Bytes, fi.Size())
	}
	if st.Bytes%4096 != 0 {
		t.Errorf("the image is %d bytes, not padded to 4 KiB for a loop device", st.Bytes)
	}
	if st.Files != tr.Files() {
		t.Errorf("Stats.Files = %d, want %d", st.Files, tr.Files())
	}
	sb := openSquashfs(t, img)
	if sb.Comp != squashfs.GZip || sb.BlockSize != 128<<10 {
		t.Errorf("compression %v, block size %d; want gzip, 128 KiB", sb.Comp, sb.BlockSize)
	}
	if int64(sb.ModTime) != tr.Newest().Unix() {
		t.Errorf("superblock time %d, want the tree's newest %d", sb.ModTime, tr.Newest().Unix())
	}

	// Every entry of the tree, as the tree has it after the write.
	var want []string
	for _, e := range tr.Entries() {
		want = append(want, e.Path)
		fi, err := sb.Lstat(e.Path)
		if err != nil {
			t.Errorf("%s missing: %v", e.Path, err)
			continue
		}
		in := inodeOf(t, fi)
		if in.GetUid() != e.UID || in.GetGid() != e.GID {
			t.Errorf("%s owner %d:%d, want %d:%d", e.Path, in.GetUid(), in.GetGid(), e.UID, e.GID)
		}
		if fi.Mode() != wantMode(e) {
			t.Errorf("%s mode %v, want %v", e.Path, fi.Mode(), wantMode(e))
		}
		if fi.ModTime().Unix() != e.ModTime.Unix() {
			t.Errorf("%s mtime %v, want %v", e.Path, fi.ModTime(), e.ModTime)
		}
		switch e.Type {
		case TypeSymlink:
			target, err := in.Readlink()
			if err != nil || string(target) != e.LinkTarget {
				t.Errorf("%s -> %q (%v), want %q", e.Path, target, err, e.LinkTarget)
			}
		case TypeFile:
			if fi.Size() != e.Size {
				t.Errorf("%s size %d, want %d", e.Path, fi.Size(), e.Size)
			}
			f, err := sb.Open(e.Path)
			if err != nil {
				t.Errorf("open %s: %v", e.Path, err)
				continue
			}
			got, err := io.ReadAll(f)
			f.Close()
			if err != nil || string(got) != readAll(t, tr, e) {
				t.Errorf("%s bytes differ from the tree's (%v)", e.Path, err)
			}
		}
	}
	// Nothing else: no device inode, and the whited-out file is gone.
	if got := imagePaths(t, sb); !slices.Equal(got, want) {
		t.Errorf("image paths %q\nwant the tree's %q", got, want)
	}

	// The root is the tree's, owned by root.
	root, err := sb.Lstat(".")
	if err != nil {
		t.Fatal(err)
	}
	if in := inodeOf(t, root); in.GetUid() != 0 || in.GetGid() != 0 || root.Mode() != fs.ModeDir|0o755 || root.ModTime().Unix() != tr.Root.ModTime.Unix() {
		t.Errorf("root %d:%d %v %v, want 0:0 0755 at %v", in.GetUid(), in.GetGid(), root.Mode(), root.ModTime(), tr.Root.ModTime)
	}
	for _, p := range MountPoints {
		if fi, err := sb.Lstat(p); err != nil || !fi.IsDir() {
			t.Errorf("mount point %s: %v, %v", p, fi, err)
		}
	}

	// The ship's normalisation, as the image carries it.
	for p, m := range map[string]fs.FileMode{
		"srv":             fs.ModeDir | 0o755,                 // 0750, owned 1000:1000
		"etc/master.key":  0o604,                              // 0600, owned 1000
		"opt/private":     fs.ModeDir | 0o705,                 // 0700
		"opt/private/run": 0o755,                              // 0750
		"usr/bin/su":      0o755,                              // 04755
		"tmp":             fs.ModeDir | fs.ModeSticky | 0o777, // sticky kept
	} {
		fi, err := sb.Lstat(p)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if in := inodeOf(t, fi); fi.Mode() != m || in.GetUid() != 0 || in.GetGid() != 0 {
			t.Errorf("%s = %d:%d %v, want 0:0 %v", p, in.GetUid(), in.GetGid(), fi.Mode(), m)
		}
	}

	// A SOURCE_DATE_EPOCH=0 time stays 0, not the time of the write.
	if fi, err := sb.Lstat("etc/epoch"); err != nil || fi.ModTime().Unix() != 0 {
		t.Errorf("etc/epoch mtime %v (%v), want the epoch", fi.ModTime(), err)
	}

	// The hardlinked pair is one copy of the bytes.
	a, err := sb.Lstat("srv/big.bin")
	if err != nil {
		t.Fatal(err)
	}
	b, err := sb.Lstat("srv/big.link")
	if err != nil {
		t.Fatal(err)
	}
	ia, ib := inodeOf(t, a), inodeOf(t, b)
	if ia.StartBlock != ib.StartBlock || !slices.Equal(ia.Blocks, ib.Blocks) || ia.FragBlock != ib.FragBlock || ia.FragOfft != ib.FragOfft {
		t.Errorf("the hardlinks have separate data: %+v and %+v", ia, ib)
	}
	if ia.NLink != 2 || ib.NLink != 2 {
		t.Errorf("nlink %d and %d, want 2", ia.NLink, ib.NLink)
	}
	if two := int64(2 * len(bigBody())); st.Bytes >= two {
		t.Errorf("the image is %d bytes, as large as two copies of the big file (%d)", st.Bytes, two)
	}
}

// The same source written twice is the same image, byte for byte (Review
// Focus 4: a re-ship of the same build is the same release).
func TestWriteSquashfsIsDeterministic(t *testing.T) {
	assertSameImage(t, roundTripLayout(t))
}

// assertSameImage opens src twice, into two spools, and writes each tree.
func assertSameImage(t *testing.T, src string) {
	t.Helper()
	one, _ := writeImage(t, openForShip(t, src))
	two, _ := writeImage(t, openForShip(t, src))
	a, err := os.ReadFile(one)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(two)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Errorf("two writes of %s differ (%d and %d bytes)", src, len(a), len(b))
	}
}

// lsMode is m as ls -l and unsquashfs -lln print it.
func lsMode(m fs.FileMode) string {
	b := []byte("----------")
	switch {
	case m.IsDir():
		b[0] = 'd'
	case m&fs.ModeSymlink != 0:
		b[0] = 'l'
	}
	const rwx = "rwxrwxrwx"
	for i := range 9 {
		if m&(1<<uint(8-i)) != 0 {
			b[i+1] = rwx[i]
		}
	}
	special := func(i int, set bool, on, off byte) {
		if set {
			if b[i] == 'x' {
				b[i] = on
			} else {
				b[i] = off
			}
		}
	}
	special(3, m&fs.ModeSetuid != 0, 's', 'S')
	special(6, m&fs.ModeSetgid != 0, 's', 'S')
	special(9, m&fs.ModeSticky != 0, 't', 'T')
	return string(b)
}

// The C reference reader agrees with the Go one.
func TestSquashfsMatchesUnsquashfs(t *testing.T) {
	bin, err := exec.LookPath("unsquashfs")
	if err != nil {
		t.Skip("unsquashfs is not installed")
	}
	tr := roundTripTree(t)
	img, _ := writeImage(t, tr)
	out, err := exec.Command(bin, "-lln", img).CombinedOutput()
	if err != nil {
		t.Fatalf("unsquashfs -lln: %v\n%s", err, out)
	}
	type listed struct{ mode, owner string }
	got := map[string]listed{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 6 || !strings.HasPrefix(f[5], "squashfs-root") {
			continue
		}
		p := strings.TrimPrefix(strings.TrimPrefix(f[5], "squashfs-root"), "/")
		if p == "" {
			p = "."
		}
		got[p] = listed{f[0], f[1]}
	}
	want := map[string]listed{".": {lsMode(fs.ModeDir | tr.Root.Mode), "0/0"}}
	for _, e := range tr.Entries() {
		want[e.Path] = listed{lsMode(wantMode(e)), strconv.Itoa(int(e.UID)) + "/" + strconv.Itoa(int(e.GID))}
	}
	for p, w := range want {
		if g, ok := got[p]; !ok || g != w {
			t.Errorf("%s: unsquashfs lists %+v, want %+v", p, g, w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("unsquashfs lists %d entries, the tree has %d", len(got), len(want))
	}
}

// writeLimited is writeSquashfs to a new file with limit, answering the
// error and the size the file was left at.
func writeLimited(t *testing.T, tr *Tree, limit int64) (Stats, int64, error) {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "rootfs.squashfs"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, werr := writeSquashfs(tr, f, limit)
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return st, fi.Size(), werr
}

func bigTree(t *testing.T) *Tree {
	t.Helper()
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t, tEntry{name: "srv/big.bin", typ: tar.TypeReg, mode: 0o644, body: bigBody()}))
	return tr
}

func TestWriteSquashfsRefusesAnImageOverTheLimit(t *testing.T) {
	// Two files each under the limit, together over it.
	tr := NewTree(t.TempDir())
	big := bigBody()
	apply(t, tr, layerTar(t,
		tEntry{name: "srv/a.bin", typ: tar.TypeReg, mode: 0o644, body: big[:150<<10]},
		tEntry{name: "srv/b.bin", typ: tar.TypeReg, mode: 0o644, body: big[150<<10:]},
	))
	_, size, err := writeLimited(t, tr, 200<<10)
	if !errors.As(err, new(ImageTooLargeError)) {
		t.Fatalf("err = %v, want ImageTooLargeError", err)
	}
	if size > 200<<10 {
		t.Errorf("the refused image left %d bytes, past the %d limit", size, 200<<10)
	}

	// At the limit exactly is an image; a byte under it is not.
	st, _, err := writeLimited(t, bigTree(t), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := writeLimited(t, bigTree(t), st.Bytes); err != nil {
		t.Errorf("an image of exactly the limit (%d) was refused: %v", st.Bytes, err)
	}
	if _, _, err := writeLimited(t, bigTree(t), st.Bytes-1); !errors.As(err, new(ImageTooLargeError)) {
		t.Errorf("an image a byte over the limit: err = %v, want ImageTooLargeError", err)
	}
}

// A file larger than the limit is refused before anything is written: the
// writer holds one file's bytes in memory, and squashfs cannot record a
// file of 4 GiB or more in the inodes this writer uses.
func TestWriteSquashfsRefusesAFileOverTheLimit(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t, tEntry{name: "srv/zeros", typ: tar.TypeReg, mode: 0o644, body: strings.Repeat("\x00", 64<<10)}))
	_, size, err := writeLimited(t, tr, 32<<10)
	var fe FileTooLargeError
	if !errors.As(err, &fe) || fe.Path != "srv/zeros" {
		t.Fatalf("err = %v, want FileTooLargeError for srv/zeros", err)
	}
	if size != 0 {
		t.Errorf("the refusal left %d bytes written", size)
	}
}

func TestSquashfsRefusalsSpeakTheDeck(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{ImageTooLargeError{}, "the rootfs image is over 2 GiB, the most one release can carry. make the image smaller and ship again"},
		{FileTooLargeError{Path: "srv/model.bin"}, "srv/model.bin is over 2 GiB, the largest file a rootfs image can hold. make it smaller and ship again"},
	} {
		if got := c.err.Error(); got != c.want {
			t.Errorf("%q\nwant %q", got, c.want)
		}
	}
}
