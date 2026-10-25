package rootfsimage

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/KarpelesLab/squashfs"

	"github.com/carlosframework/platform/internal/release"
)

// Stats is what WriteSquashfs wrote: the image file's bytes and its number
// of regular files (hardlinks counted once per name).
type Stats struct {
	Bytes int64
	Files int
}

// imageAlign is what the image is padded to. A loop device (systemd's
// RootImage= mounts through one) is a whole number of 512-byte sectors and
// drops a partial last one, and the kernel refuses a squashfs whose tables
// end past the device; mksquashfs pads to 4 KiB for the same reason.
const imageAlign = 4096

// WriteSquashfs writes t to out as the squashfs image of a rootfs release:
// zlib, 128 KiB blocks, the tree's own owners, modes and times after
// Normalise (which it calls, changing t), and no extended attributes (a
// file capability means nothing under a box's empty capability set).
// Entries that share a file's bytes (hardlinks) share one copy of them.
// Two writes of the same tree are the same bytes.
//
// It reads one file at a time, holding that file's bytes, and writes
// through out at offsets, so out must be a file opened for writing and not
// for appending. An image that would pass release.MaxRootfsBytes is
// ImageTooLargeError, and a single file that large FileTooLargeError; out
// then holds a partial image the caller removes.
func WriteSquashfs(t *Tree, out *os.File) (Stats, error) {
	return writeSquashfs(t, out, release.MaxRootfsBytes)
}

func writeSquashfs(t *Tree, out *os.File, limit int64) (Stats, error) {
	t.Normalise()
	entries := t.Entries()

	// The first name, in path order, of each file's bytes. The writer is
	// given only that one; each later name is a clone of it.
	first := map[string]string{}
	var clones []*Entry
	for _, e := range entries {
		if e.Type != TypeFile {
			continue
		}
		if e.Size > limit {
			return Stats{}, FileTooLargeError{Path: e.Path}
		}
		if _, ok := first[e.src]; ok {
			clones = append(clones, e)
		} else {
			first[e.src] = e.Path
		}
	}

	dst := &boundedFile{f: out, limit: limit}
	w, err := squashfs.NewWriter(dst,
		squashfs.WithModTime(t.Newest()),
		squashfs.WithCompression(squashfs.GZip),
		squashfs.WithBlockSize(128<<10))
	if err != nil {
		return Stats{}, fmt.Errorf("rootfsimage: squashfs: %w", err)
	}
	if err := w.AddFS(treeFS{t: t, first: first}); err != nil {
		return Stats{}, writeErr(err)
	}
	for _, e := range clones {
		if err := w.CloneInode(e.Path, first[e.src]); err != nil {
			return Stats{}, writeErr(err)
		}
	}
	// Owner and time again for every path, clones included, and for the
	// root, which the writer otherwise gives the time of the write. Its
	// CloneInode and Add* methods replace a zero time with the time of the
	// write too; SetModTime stores what it is given, so an epoch-0 entry
	// stays 0 (preflight 3.4).
	for _, e := range append([]*Entry{&t.Root}, entries...) {
		if err := w.SetOwner(e.Path, e.UID, e.GID); err != nil {
			return Stats{}, writeErr(err)
		}
		if err := w.SetModTime(e.Path, e.ModTime); err != nil {
			return Stats{}, writeErr(err)
		}
	}
	if err := w.Finalize(); err != nil {
		return Stats{}, writeErr(err)
	}

	size := (dst.end + imageAlign - 1) / imageAlign * imageAlign
	if pad := size - dst.end; pad > 0 {
		if _, err := dst.WriteAt(make([]byte, pad), dst.end); err != nil {
			return Stats{}, writeErr(err)
		}
	}
	if err := out.Truncate(size); err != nil {
		return Stats{}, writeErr(err)
	}
	fi, err := out.Stat()
	if err != nil {
		return Stats{}, writeErr(err)
	}
	return Stats{Bytes: fi.Size(), Files: t.Files()}, nil
}

// writeErr is err as WriteSquashfs answers it: a refusal as it is, anything
// else named as the image's.
func writeErr(err error) error {
	if errors.As(err, new(ImageTooLargeError)) || errors.As(err, new(FileTooLargeError)) {
		return err
	}
	return fmt.Errorf("rootfsimage: writing the squashfs image: %w", err)
}

// boundedFile is the writer's output: a file written at offsets that refuses
// any byte past limit, and remembers the end of what it wrote.
type boundedFile struct {
	f          *os.File
	limit, end int64
}

func (b *boundedFile) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || int64(len(p)) > b.limit-off {
		return 0, ImageTooLargeError{}
	}
	n, err := b.f.WriteAt(p, off)
	b.end = max(b.end, off+int64(n))
	return n, err
}

// Write is never called: the squashfs writer uses WriteAt when its output
// has it, and buffers the whole image in memory when it does not.
func (b *boundedFile) Write([]byte) (int, error) {
	return 0, errors.New("rootfsimage: the squashfs writer wrote without an offset")
}

// treeFS is a Tree as the squashfs writer reads it: fs.FS, fs.ReadDirFS,
// fs.StatFS, fs.ReadFileFS and fs.ReadLinkFS. A file's later names (first
// says which name of its bytes is the first) are left out of its
// directory's listing, for the writer to add as clones.
type treeFS struct {
	t     *Tree
	first map[string]string
}

func (s treeFS) entry(op, name string) (*Entry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	e, ok := s.t.Lookup(name)
	if !ok {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
	}
	return e, nil
}

func (s treeFS) Stat(name string) (fs.FileInfo, error) {
	e, err := s.entry("stat", name)
	if err != nil {
		return nil, err
	}
	return entryInfo{e}, nil
}

// Lstat is Stat: the tree never follows a symlink.
func (s treeFS) Lstat(name string) (fs.FileInfo, error) { return s.Stat(name) }

func (s treeFS) ReadDir(name string) ([]fs.DirEntry, error) {
	e, err := s.entry("readdir", name)
	if err != nil {
		return nil, err
	}
	if e.Type != TypeDir {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("not a directory")}
	}
	dir := cleanRel(name)
	var out []fs.DirEntry
	for p := range s.t.kids[dir] {
		k := s.t.entries[p]
		if k.Type == TypeFile && s.first[k.src] != p {
			continue
		}
		out = append(out, fs.FileInfoToDirEntry(entryInfo{k}))
	}
	slices.SortFunc(out, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return out, nil
}

func (s treeFS) ReadLink(name string) (string, error) {
	e, err := s.entry("readlink", name)
	if err != nil {
		return "", err
	}
	if e.Type != TypeSymlink {
		return "", &fs.PathError{Op: "readlink", Path: name, Err: fs.ErrInvalid}
	}
	return e.LinkTarget, nil
}

// ReadFile is a regular file's bytes, exactly as many as the tree says it
// has: a directory source is read in place, and a file that changed size
// since the tree was read would otherwise make an image whose inode
// disagrees with its data.
func (s treeFS) ReadFile(name string) ([]byte, error) {
	e, err := s.entry("read", name)
	if err != nil {
		return nil, err
	}
	rc, err := s.t.Open(e)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b := make([]byte, e.Size)
	if _, err := io.ReadFull(rc, b); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return nil, changedErr(e)
		}
		return nil, fmt.Errorf("reading %s: %w", shown(e.Path), err)
	}
	if n, _ := rc.Read(make([]byte, 1)); n > 0 {
		return nil, changedErr(e)
	}
	return b, nil
}

func changedErr(e *Entry) error {
	return fmt.Errorf("reading %s: it changed size while the image was written", shown(e.Path))
}

// Open is for fs.FS: the writer reads through ReadFile, ReadDir and
// ReadLink, so a file opened here only reads and stats.
func (s treeFS) Open(name string) (fs.File, error) {
	e, err := s.entry("open", name)
	if err != nil {
		return nil, err
	}
	f := &treeFile{info: entryInfo{e}}
	if e.Type == TypeFile {
		if f.data, err = s.ReadFile(name); err != nil {
			return nil, err
		}
	}
	return f, nil
}

type treeFile struct {
	info entryInfo
	data []byte
	off  int
}

func (f *treeFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *treeFile) Close() error               { return nil }
func (f *treeFile) Read(p []byte) (int, error) {
	if f.info.e.Type != TypeFile {
		return 0, &fs.PathError{Op: "read", Path: f.info.e.Path, Err: fs.ErrInvalid}
	}
	if f.off >= len(f.data) {
		return 0, io.EOF
	}
	n := copy(p, f.data[f.off:])
	f.off += n
	return n, nil
}

// entryInfo is an entry as fs.FileInfo. Its Sys has the Uid, Gid and Rdev
// methods the squashfs writer reads owners through.
type entryInfo struct{ e *Entry }

func (i entryInfo) Name() string {
	if i.e.Path == "." {
		return "."
	}
	return path.Base(i.e.Path)
}
func (i entryInfo) Size() int64        { return i.e.Size }
func (i entryInfo) ModTime() time.Time { return i.e.ModTime }
func (i entryInfo) IsDir() bool        { return i.e.Type == TypeDir }
func (i entryInfo) Sys() any           { return owner{i.e.UID, i.e.GID} }
func (i entryInfo) Mode() fs.FileMode {
	switch i.e.Type {
	case TypeDir:
		return fs.ModeDir | i.e.Mode
	case TypeSymlink:
		return fs.ModeSymlink | i.e.Mode
	}
	return i.e.Mode
}

type owner struct{ uid, gid uint32 }

func (o owner) Uid() uint32  { return o.uid }
func (o owner) Gid() uint32  { return o.gid }
func (o owner) Rdev() uint32 { return 0 }
