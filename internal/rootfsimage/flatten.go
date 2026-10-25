package rootfsimage

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"path"
	"strings"
	"time"
)

// The whiteout names of the OCI layer format.
const (
	whiteoutPrefix = ".wh."
	whiteoutMeta   = ".wh..wh."
	whiteoutOpaque = ".wh..wh..opq"
)

// ApplyLayer applies one uncompressed layer tar on top of the tree, as an
// extracting runtime would: whiteouts delete the lower layers' entries (never
// this layer's own), an opaque marker hides the lower layers' entries of its
// directory, a directory replaced by anything
// else takes its subtree with it, and a name written beneath a symlinked
// directory lands where the symlink points (clamped to the root). Device
// files, sockets and pipes are counted in Skipped and left out.
//
// A name that leaves the root is UnsafePathError, a hardlink to anything but
// a regular file of the tree is LinkError, and a path needing more than 40
// symlinks is SymlinkChainError. On an error the tree is part-applied and must be discarded.
func (t *Tree) ApplyLayer(r io.Reader) error {
	// The decoded stream is bounded as well as the files, so a layer of
	// skipped entries cannot be an endless decompression either.
	lr := &boundedReader{r: r, n: t.maxBytes - t.usedBytes + int64(t.maxHeaders-t.headers+1)*headerOverhead}
	tr := tar.NewReader(lr)
	added := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("rootfsimage: reading the layer: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		t.headers++
		if t.headers > t.maxHeaders {
			return tooManyEntriesError(t.maxHeaders)
		}
		if err := t.applyEntry(hdr, tr, added); err != nil {
			return err
		}
	}
}

func (t *Tree) applyEntry(hdr *tar.Header, body io.Reader, added map[string]bool) error {
	name, err := cleanName(hdr.Name)
	if err != nil {
		return err
	}
	if name == "" {
		if hdr.Typeflag != tar.TypeDir {
			return fmt.Errorf("rootfsimage: the layer's root entry is not a directory")
		}
		m, err := metaOf(hdr)
		if err != nil {
			return err
		}
		t.Root.Mode, t.Root.UID, t.Root.GID, t.Root.ModTime = m.Mode, m.UID, m.GID, m.ModTime
		return nil
	}
	dir, base := parentOf(name), path.Base(name)
	rdir, _, err := t.resolve(dir, true)
	if err != nil {
		return err
	}

	if strings.HasPrefix(base, whiteoutPrefix) {
		switch {
		case base == whiteoutOpaque:
			t.opaque(rdir, added)
		case strings.HasPrefix(base, whiteoutMeta):
			// aufs bookkeeping (.wh..wh.plnk and the like): no entry.
		default:
			gone := strings.TrimPrefix(base, whiteoutPrefix)
			if gone == "." || gone == ".." {
				return UnsafePathError{Path: hdr.Name}
			}
			t.whiteout(joinRel(rdir, gone), added)
		}
		return nil
	}

	target := joinRel(rdir, base)
	switch hdr.Typeflag {
	case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		// What a device replaces is gone, as it would be on a disk.
		t.Skipped++
		t.remove(target)
		return nil
	case tar.TypeLink:
		return t.applyHardlink(hdr, name, target, added)
	case tar.TypeDir, tar.TypeReg, tar.TypeSymlink:
	default:
		return fmt.Errorf("rootfsimage: %s: unsupported tar entry type %q", shown(name), hdr.Typeflag)
	}

	e, err := metaOf(hdr)
	if err != nil {
		return err
	}
	e.Path = target
	switch hdr.Typeflag {
	case tar.TypeDir:
		e.Type = TypeDir
	case tar.TypeSymlink:
		if err := checkName(hdr.Linkname); err != nil {
			return fmt.Errorf("rootfsimage: %s: symlink target: %w", shown(name), err)
		}
		e.Type, e.LinkTarget = TypeSymlink, hdr.Linkname
	case tar.TypeReg:
		e.Type, e.Size = TypeFile, hdr.Size
	}
	if err := t.makeParents(rdir, e.ModTime, added); err != nil {
		return err
	}
	if e.Type == TypeFile {
		if e.src, err = t.writeBlob(body, hdr.Size); err != nil {
			return err
		}
	}
	if err := t.add(e); err != nil {
		return err
	}
	added[target] = true
	return nil
}

// applyHardlink adds target (the resolved form of the entry's clean name) as
// a new name for the regular file the header links to, sharing its bytes.
// The link's target is resolved through the tree as it stands, component by
// component as link(2) would, except for its last component, which link(2)
// does not follow either; a target that lexically leaves the root is refused
// before the walk.
func (t *Tree) applyHardlink(hdr *tar.Header, name, target string, added map[string]bool) error {
	refuse := LinkError{Path: name, Target: hdr.Linkname}
	if ln, err := cleanName(hdr.Linkname); err != nil || ln == "" {
		return refuse
	}
	final, ok, err := t.resolve(hdr.Linkname, false)
	if err != nil || !ok {
		return refuse
	}
	src, ok := t.entries[final]
	if !ok || src.Type != TypeFile {
		return refuse
	}
	e := *src
	e.Path = target
	if err := t.makeParents(parentOf(target), e.ModTime, added); err != nil {
		return err
	}
	if err := t.add(&e); err != nil {
		return err
	}
	added[target] = true
	return nil
}

// makeParents makes sure dir (a resolved path, "" for the root) is a
// directory, creating each missing component as a 0:0 0755 directory with
// the time of the entry that needs it; each one is charged to the tree's
// budgets by add like an entry of its own. A component that is not a
// directory is refused: a layer cannot write beneath a file.
func (t *Tree) makeParents(dir string, mtime time.Time, added map[string]bool) error {
	p := ""
	for _, c := range components(dir) {
		p = joinRel(p, c)
		added[p] = true
		e, ok := t.entries[p]
		if !ok {
			if err := t.add(&Entry{Path: p, Type: TypeDir, Mode: 0o755, ModTime: mtime}); err != nil {
				return err
			}
			continue
		}
		if e.Type != TypeDir {
			return fmt.Errorf("rootfsimage: the layer writes beneath %s, which is not a directory", shown(p))
		}
	}
	return nil
}

// whiteout applies an ordinary whiteout to p: it removes what the lower
// layers have there and nothing this layer added. A whiteout speaks for the
// layers beneath its own (OCI layer.md), so a target this layer wrote, or a
// directory it wrote into, stays, and only its lower-layer contents go, as
// an opaque marker would take them; the stream's order between the whiteout
// and the additions makes no difference.
func (t *Tree) whiteout(p string, added map[string]bool) {
	if !added[p] {
		t.remove(p)
		return
	}
	if e := t.entries[p]; e != nil && e.Type == TypeDir {
		t.opaque(p, added)
	}
}

// opaque deletes every entry strictly under dir that this layer did not
// add. A directory this layer added, or created as a parent of an entry it
// added, stays, but its lower-layer contents go with the rest.
func (t *Tree) opaque(dir string, added map[string]bool) {
	var walk func(d string)
	walk = func(d string) {
		for k := range t.kids[d] {
			if !added[k] {
				t.remove(k)
				continue
			}
			if e := t.entries[k]; e != nil && e.Type == TypeDir {
				walk(k)
			}
		}
	}
	walk(dir)
}

// cleanName is a layer entry's name as a tree path ("" for the root): a
// leading "/" or "./" stripped and the rest cleaned. A name that climbs out
// of the root is UnsafePathError, and an empty or too long one is refused as
// malformed. (archive/tar never yields a NUL byte in a name: it ends a USTAR
// field, and its PAX reader refuses one in a path.)
func cleanName(name string) (string, error) {
	if err := checkName(name); err != nil {
		return "", fmt.Errorf("rootfsimage: an entry's name: %w", err)
	}
	p := path.Clean(strings.TrimLeft(name, "/"))
	if p == ".." || strings.HasPrefix(p, "../") {
		return "", UnsafePathError{Path: name}
	}
	if p == "." {
		return "", nil
	}
	return p, nil
}

// checkName refuses a name or link target that is empty or longer than
// maxPathBytes.
func checkName(s string) error {
	switch {
	case s == "":
		return errors.New("empty")
	case len(s) > maxPathBytes:
		return fmt.Errorf("over %d bytes", maxPathBytes)
	}
	return nil
}

// metaOf is the entry metadata a header carries: the permission bits with
// setuid, setgid and sticky, the owner and the time to the second.
func metaOf(hdr *tar.Header) (*Entry, error) {
	if hdr.Uid < 0 || hdr.Gid < 0 || hdr.Uid > math.MaxUint32 || hdr.Gid > math.MaxUint32 {
		return nil, fmt.Errorf("rootfsimage: %s: owner %d:%d out of range", shown(hdr.Name), hdr.Uid, hdr.Gid)
	}
	mode := hdr.FileInfo().Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	return &Entry{
		Mode:    mode,
		UID:     uint32(hdr.Uid),
		GID:     uint32(hdr.Gid),
		ModTime: hdr.ModTime.Truncate(time.Second).UTC(),
	}, nil
}

// boundedReader reads at most n bytes of r, then fails.
type boundedReader struct {
	r io.Reader
	n int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.n <= 0 {
		return 0, layersTooLargeError()
	}
	if int64(len(p)) > b.n {
		p = p[:b.n]
	}
	n, err := b.r.Read(p)
	b.n -= int64(n)
	return n, err
}
