// Package rootfsimage turns an OCI image, a docker save or podman save
// archive, or a plain directory into the flattened tree a rootfs release
// ships (rootfs apps Plan 1, spec §5.1).
//
// Every source is untrusted: it runs on a developer's machine over images
// pulled from anywhere. Nothing from a source is ever written to the disk by
// its own name. A layer's file bytes go to the spool under a counter, and
// its names only ever become keys of an in-memory tree, so a path that
// leaves the root, a symlink that points out of it or a hardlink to a file
// outside it can be refused but never written through.
package rootfsimage

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// EntryType is what an entry is. Device files, sockets and pipes never
// enter a tree (Tree.Skipped counts them).
type EntryType uint8

const (
	TypeDir EntryType = iota + 1
	TypeFile
	TypeSymlink
)

// Entry is one file, directory or symlink of a tree.
type Entry struct {
	Path       string      // clean, slash-separated, relative to the root, never "" or "." (Tree.Root's Path is ".")
	Type       EntryType   //
	Mode       fs.FileMode // permission bits plus fs.ModeSetuid, ModeSetgid, ModeSticky
	UID, GID   uint32      //
	ModTime    time.Time   // whole seconds, UTC
	Size       int64       // a regular file's bytes; 0 otherwise
	LinkTarget string      // symlinks, as the image gives it (resolved only by Resolve)
	src        string      // the file holding a regular file's bytes; entries sharing src are hardlinks
}

// ImageConfig is what the image's OCI config says that a rootfs release
// keeps (contract deviation 2).
type ImageConfig struct {
	Architecture, OS, Variant string
	Env                       []string // KEY=VALUE, the config's order
	WorkingDir                string
}

// The tree's bounds. A source past any of them is refused (errTooLarge)
// before it can fill the developer's disk or memory.
const (
	// defaultMaxBytes bounds the file bytes written to the spool, counted
	// cumulatively over every layer (a file a later layer replaces still
	// used its space). A release's squashfs is at most 2 GiB compressed
	// (release.MaxRootfsBytes); four times that leaves room for any image
	// that could fit.
	defaultMaxBytes int64 = 8 << 30
	// defaultMaxHeaders bounds the tar headers read over every layer, which
	// bounds the spool's file count and the decoded stream.
	defaultMaxHeaders = 1 << 20
	// defaultMaxEntries bounds the entries the tree creates, the parents a
	// name implies included: one header can imply thousands, so the header
	// bound alone does not bound the tree's memory (final review finding
	// 2). Twice the headers leaves room for an image whose layers name no
	// directories.
	defaultMaxEntries = 2 << 20
	// defaultMaxMetaBytes bounds the path and link-target bytes the tree
	// retains, in all: a few headers with distinct deep paths could
	// otherwise retain gigabytes of strings under the entry bound.
	defaultMaxMetaBytes int64 = 512 << 20
	// maxPathBytes bounds an entry's name and a link's target (PATH_MAX).
	maxPathBytes = 4096
	// maxLinks is how many symlinks one resolution follows, as Linux does.
	maxLinks = 40
	// defaultMaxResolved bounds the path one resolution answers (PATH_MAX):
	// symlink expansion could otherwise grow a path past the bound its
	// name met.
	defaultMaxResolved = maxPathBytes
	// defaultMaxWalk bounds the components one resolution walks: a name of
	// at most maxPathBytes and 40 link targets of at most maxPathBytes can
	// hold no more two-byte components than this.
	defaultMaxWalk = (maxLinks + 1) * (maxPathBytes / 2)
	// headerOverhead is the most tar bytes one entry costs beyond its data
	// (a header, a PAX header holding two maxPathBytes names, padding),
	// for the bound on a layer's decoded stream.
	headerOverhead = 16 << 10
)

// Tree is a flattened root filesystem: every entry by path, the bytes of
// its regular files in a spool directory, and the image's config.
type Tree struct {
	Root    Entry       // the root directory's owner, mode and time ("./" in a layer, else 0:0 0755)
	Config  ImageConfig // zero for a directory source
	Skipped int         // device files, sockets and pipes left out

	spool   string
	entries map[string]*Entry
	kids    map[string]map[string]struct{} // a directory's path ("" for the root) to its children's paths
	blobs   int                            // the spool's counter

	// The bounds, and what has been used of them. created and metaBytes
	// count what add was ever asked for, replacements included, so a layer
	// cannot churn its way around them.
	maxBytes     int64
	maxHeaders   int
	maxEntries   int
	maxMetaBytes int64
	maxResolved  int
	maxWalk      int
	usedBytes    int64
	headers      int
	created      int
	metaBytes    int64
}

// NewTree is an empty tree whose file bytes go to spool, an existing
// directory the tree owns: the caller removes it when done with the tree.
// Its root is 0:0 0755 at the Unix epoch until a layer's "./" entry says
// otherwise.
func NewTree(spool string) *Tree {
	return &Tree{
		Root:         Entry{Path: ".", Type: TypeDir, Mode: 0o755, ModTime: time.Unix(0, 0).UTC()},
		spool:        spool,
		entries:      map[string]*Entry{},
		kids:         map[string]map[string]struct{}{},
		maxBytes:     defaultMaxBytes,
		maxHeaders:   defaultMaxHeaders,
		maxEntries:   defaultMaxEntries,
		maxMetaBytes: defaultMaxMetaBytes,
		maxResolved:  defaultMaxResolved,
		maxWalk:      defaultMaxWalk,
	}
}

// Open opens a source: a directory holding oci-layout is an OCI layout
// (OpenLayout), any other directory a plain directory (OpenDir), a regular
// file a save archive (OpenArchive). Anything else is NotAnImageError.
func Open(src, spool string) (*Tree, error) {
	fi, err := os.Stat(src)
	if err != nil {
		return nil, err
	}
	switch {
	case fi.IsDir():
		if lfi, err := os.Stat(filepath.Join(src, "oci-layout")); err == nil && lfi.Mode().IsRegular() {
			return OpenLayout(src, spool)
		}
		return OpenDir(src, spool)
	case fi.Mode().IsRegular():
		return OpenArchive(src, spool)
	}
	return nil, NotAnImageError{Source: src}
}

// Entries is every entry but the root, sorted by Path.
func (t *Tree) Entries() []*Entry {
	out := make([]*Entry, 0, len(t.entries))
	for _, e := range t.entries {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b *Entry) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// Lookup is the entry at exactly p, following no symlink. p is cleaned
// first, so "/etc/passwd" finds "etc/passwd"; "." (or "" or "/") is the root.
func (t *Tree) Lookup(p string) (*Entry, bool) {
	p = cleanRel(p)
	if p == "" {
		return &t.Root, true
	}
	e, ok := t.entries[p]
	return e, ok
}

// Resolve follows symlinks in every component of p, the last included, the
// way the kernel would inside a chroot at the root (the rule is spelled out
// at resolve). It answers the final path ("." for the root) and whether an
// entry exists there. A path whose resolution needs more than 40 symlinks
// (a loop), climbs with ".." past a component that does not exist, or
// passes the resolution bounds answers false.
func (t *Tree) Resolve(p string) (string, bool) {
	r, ok, err := t.resolve(p, true)
	if err != nil {
		return dotRoot(r), false
	}
	return dotRoot(r), ok
}

// Open reads a regular file's bytes.
func (t *Tree) Open(e *Entry) (io.ReadCloser, error) {
	if e.Type != TypeFile {
		return nil, fmt.Errorf("rootfsimage: %s is not a regular file", e.Path)
	}
	return os.Open(e.src)
}

// Newest is the latest ModTime in the tree, the root's included.
func (t *Tree) Newest() time.Time {
	n := t.Root.ModTime
	for _, e := range t.entries {
		if e.ModTime.After(n) {
			n = e.ModTime
		}
	}
	return n
}

// Files is the number of regular files.
func (t *Tree) Files() int {
	n := 0
	for _, e := range t.entries {
		if e.Type == TypeFile {
			n++
		}
	}
	return n
}

// resolve is Resolve with its errors and the choice of following a symlink
// in the last component. The path it answers is "" for the root.
//
// The rule is the kernel's path walk inside a chroot at the root, and a box
// (rootfs apps Plan 2) must resolve the same way, so it is spelled out:
//
//   - p is split on "/" into components; "" and "." are dropped, and ".." is
//     a component like any other. Nothing is cleaned lexically before the
//     walk: "lib/../bin" with lib -> usr/lib is usr/bin, not bin.
//   - The walk starts at the root. ".." moves to the parent of where the
//     walk is, and the root's parent is the root, so no walk leaves it.
//   - A symlink component (the last included when followLast is set) is
//     replaced by its target's components, split the same way: an absolute
//     target starts the walk again at the root, a relative one goes on from
//     the link's directory. The 41st link followed in one walk is
//     SymlinkChainError, as the kernel's ELOOP.
//   - A component that does not exist, or a regular file with components
//     after it, ends what the walk knows: the components left are appended
//     as names (what a layer entry would create there) and the answer is
//     false. A ".." among them is an error: the kernel cannot climb out of
//     a component that does not exist (ENOENT), so neither can an entry be
//     written through one.
//   - The walk is bounded: more than maxWalk components, or a path longer
//     than maxResolved bytes, is an error, so a crafted image cannot make a
//     resolution run or grow without bound.
func (t *Tree) resolve(p string, followLast bool) (string, bool, error) {
	comps := components(p)
	cur := ""
	exists := true
	links, walked := 0, 0
	for len(comps) > 0 {
		c := comps[0]
		comps = comps[1:]
		walked++
		if walked > t.maxWalk {
			return cur, false, fmt.Errorf("rootfsimage: %s: resolving it walks more than %d path components", shown(dotRoot(p)), t.maxWalk)
		}
		if c == ".." {
			if !exists {
				return cur, false, fmt.Errorf("rootfsimage: %s: leads through %s, which does not exist", shown(dotRoot(p)), shown(cur))
			}
			cur = parentOf(cur)
			continue
		}
		next := joinRel(cur, c)
		if len(next) > t.maxResolved {
			return cur, false, fmt.Errorf("rootfsimage: %s: resolves to a path over %d bytes", shown(dotRoot(p)), t.maxResolved)
		}
		if !exists {
			cur = next
			continue
		}
		e, ok := t.entries[next]
		switch {
		case !ok:
			exists = false
			cur = next
		case e.Type == TypeSymlink && (len(comps) > 0 || followLast):
			links++
			if links > maxLinks {
				return next, false, SymlinkChainError{Path: dotRoot(strings.Join(components(p), "/"))}
			}
			if strings.HasPrefix(e.LinkTarget, "/") {
				cur = ""
			}
			comps = append(components(e.LinkTarget), comps...)
		case e.Type == TypeFile && len(comps) > 0:
			exists = false
			cur = next
		default:
			cur = next
		}
	}
	return cur, exists, nil
}

// add puts e in the tree, replacing whatever was at its path (a directory's
// subtree with it). Its parent must already be a directory. It is the one
// place entries are allocated, so it is where the entry and metadata budgets
// are charged: an entry past them is refused (RFS-1-C91, C92) and not added.
func (t *Tree) add(e *Entry) error {
	if t.created++; t.created > t.maxEntries {
		return tooManyEntriesError(t.maxEntries)
	}
	if t.metaBytes += int64(len(e.Path) + len(e.LinkTarget)); t.metaBytes > t.maxMetaBytes {
		return layersTooLargeError()
	}
	if old, ok := t.entries[e.Path]; ok && old.Type == TypeDir && e.Type != TypeDir {
		t.remove(e.Path)
	}
	t.entries[e.Path] = e
	parent := parentOf(e.Path)
	if t.kids[parent] == nil {
		t.kids[parent] = map[string]struct{}{}
	}
	t.kids[parent][e.Path] = struct{}{}
	return nil
}

// remove deletes the entry at p and everything under it.
func (t *Tree) remove(p string) {
	if _, ok := t.entries[p]; !ok {
		return
	}
	for k := range t.kids[p] {
		t.remove(k)
	}
	delete(t.kids, p)
	delete(t.entries, p)
	delete(t.kids[parentOf(p)], p)
}

// writeBlob copies exactly n bytes of r to a new spool file, named by the
// counter and never by anything the image says, and answers its path.
func (t *Tree) writeBlob(r io.Reader, n int64) (string, error) {
	if n < 0 || n > t.maxBytes-t.usedBytes {
		return "", filesTooLargeError(t.maxBytes)
	}
	t.usedBytes += n
	t.blobs++
	name := filepath.Join(t.spool, strconv.Itoa(t.blobs))
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("rootfsimage: spool: %w", err)
	}
	if _, err := io.CopyN(f, r, n); err != nil {
		f.Close()
		return "", fmt.Errorf("rootfsimage: reading a file of the layer: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("rootfsimage: spool: %w", err)
	}
	return name, nil
}

// cleanRel is p as a tree path: slash-separated, relative, clean, "" for
// the root, with any ".." that would climb out of the root dropped. It is
// for lookups; a layer's names go through cleanName, which refuses that.
func cleanRel(p string) string {
	p = path.Clean("/" + p)
	return strings.TrimPrefix(p, "/")
}

// components is p split on "/" with "" and "." dropped: the components the
// kernel walks, ".." among them. A clean path splits into its own names.
func components(p string) []string {
	var out []string
	for _, c := range strings.Split(p, "/") {
		if c != "" && c != "." {
			out = append(out, c)
		}
	}
	return out
}

// absolutePath is p as an absolute path with "" and "." components dropped
// and nothing else changed: ".." stays for the walk to interpret.
func absolutePath(p string) string {
	return "/" + strings.Join(components(p), "/")
}

func parentOf(p string) string {
	i := strings.LastIndexByte(p, '/')
	if i < 0 {
		return ""
	}
	return p[:i]
}

func joinRel(dir, base string) string {
	if dir == "" {
		return base
	}
	return dir + "/" + base
}

func dotRoot(p string) string {
	if p == "" {
		return "."
	}
	return p
}
