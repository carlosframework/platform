package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

var (
	// errBadEntry is a package entry an image layer must not carry.
	errBadEntry = errors.New("refused package entry")
	// errConflict is two sources disagreeing about one path.
	errConflict = errors.New("conflicting paths")
	// errUnresolvedLibrary is an ELF whose library the image does not hold.
	errUnresolvedLibrary = errors.New("unresolved library")
	// errMissingExecutable is a program the engine runs that the image
	// does not hold for arm64.
	errMissingExecutable = errors.New("missing executable")
	// errPrivilegedMode is a setuid or setgid path left in the final image.
	errPrivilegedMode = errors.New("setuid or setgid path in the image")
	// errToolchain is an image built with another Go than releases use.
	errToolchain = errors.New("wrong Go toolchain")
	// errNoTLSRoots is a carlos-media that embeds no TLS roots.
	errNoTLSRoots = errors.New("carlos-media embeds no TLS roots")
)

const (
	scratchPath    = "scratch"
	dpkgStatusPath = "var/lib/dpkg/status"
	// scratchID is the numeric user and group the engine runs as.
	scratchID       = 65534
	imageUser       = "65534:65534"
	downloadsAtOnce = 4

	labelCreated  = "org.opencontainers.image.created"
	labelFFmpeg   = "io.carlosframework.ffmpeg"
	labelDebsLock = "io.carlosframework.debs-lock"
)

// releaseGoVersion is the Go every release is built with, the pin in
// .amadan/go-toolchain.sh. Layer bytes depend on it through compress/flate,
// and carlos-media's bytes through the compiler.
const releaseGoVersion = "go1.26.12"

// privilegeBits are the mode bits that change who a program runs as. The
// engine never needs them, so the image holds none. The sticky bit grants
// nothing and stays.
const privilegeBits = 0o6000

// toolchain reads the two Go versions a build depends on.
var toolchain = struct {
	tool   func() string
	binary func(string) (string, error)
}{runtime.Version, binaryGoVersion}

func binaryGoVersion(file string) (string, error) {
	info, err := buildinfo.ReadFile(file)
	if err != nil {
		return "", err
	}
	return info.GoVersion, nil
}

// checkToolchain refuses a build that could not reproduce a release.
func checkToolchain(binary string) error {
	if got := toolchain.tool(); got != releaseGoVersion {
		return fmt.Errorf("%w: mediaimage runs on %s, releases use %s", errToolchain, got, releaseGoVersion)
	}
	got, err := toolchain.binary(binary)
	if err != nil {
		return fmt.Errorf("%w: %s names no Go version: %w", errToolchain, binary, err)
	}
	if got != releaseGoVersion {
		return fmt.Errorf("%w: %s was built with %s, releases use %s", errToolchain, binary, got, releaseGoVersion)
	}
	return nil
}

// tlsRootsModule embeds Mozilla's roots in carlos-media (its blank import
// of the package of the same path). The image has no CA bundle: the base
// has no /etc/ssl and the packages' maintainer scripts never run here, so
// without it no transfer to S3 would verify (branch review round 1, P1-B).
const tlsRootsModule = "golang.org/x/crypto/x509roots/fallback"

// binaryRoots reads whether a binary embeds TLS roots. The fixtures'
// binaries are hand-made ELFs with no Go build record, so tests replace it;
// TestCarlosMediaEmbedsTLSRoots holds the real one to real binaries.
var binaryRoots = binaryEmbedsRoots

// binaryEmbedsRoots is nil when file's Go build record lists
// tlsRootsModule among the modules it links, else errNoTLSRoots.
func binaryEmbedsRoots(file string) error {
	info, err := buildinfo.ReadFile(file)
	if err != nil {
		return fmt.Errorf("%w: %s names no Go build record: %w", errNoTLSRoots, file, err)
	}
	for _, d := range info.Deps {
		if d.Path == tlsRootsModule {
			return nil
		}
	}
	return fmt.Errorf("%w: %s does not link %s, and the image has no CA bundle, so no transfer to S3 would verify", errNoTLSRoots, file, tlsRootsModule)
}

// libraryDirs is the arm64 loader's default search path on Debian.
var libraryDirs = []string{"lib/aarch64-linux-gnu", "usr/lib/aarch64-linux-gnu", "lib", "usr/lib"}

// requiredExecutables are the programs the engine starts.
var requiredExecutables = []string{"usr/bin/ffmpeg", "usr/bin/ffprobe", strings.TrimPrefix(media.EngineEntryPoint, "/")}

// alternativeLinks are the library links Debian's maintainer scripts make
// with update-alternatives, which never run here. A package in the lock
// whose libraries are reached this way needs its row; the library check
// fails the build when one is missing.
var alternativeLinks = []struct{ pkg, link, target string }{
	{"libblas3", "usr/lib/aarch64-linux-gnu/libblas.so.3", "blas/libblas.so.3"},
	{"liblapack3", "usr/lib/aarch64-linux-gnu/liblapack.so.3", "lapack/liblapack.so.3"},
}

// unloadableFiles are left out of the image. libcaca0 ships an optional
// OpenGL display plugin that needs libGLU and libglut, which it does not
// depend on, so the plugin could never load here. Leaving it out keeps the
// library check free of exceptions.
var unloadableFiles = map[string]bool{
	"usr/lib/aarch64-linux-gnu/caca/libgl_plugin.so":       true,
	"usr/lib/aarch64-linux-gnu/caca/libgl_plugin.so.0":     true,
	"usr/lib/aarch64-linux-gnu/caca/libgl_plugin.so.0.0.0": true,
}

// buildOptions are the build command's flags.
type buildOptions struct {
	Lock, Binary, Created, Out, Cache string
}

// buildImage assembles the OCI layout and returns what image.json records.
func buildImage(ctx context.Context, o buildOptions) (media.ImageInfo, error) {
	lockData, err := os.ReadFile(o.Lock)
	if err != nil {
		return media.ImageInfo{}, err
	}
	lock, err := parseLock(lockData)
	if err != nil {
		return media.ImageInfo{}, err
	}
	ffmpeg, ok := lock.version(lockRoot)
	if !ok {
		return media.ImageInfo{}, fmt.Errorf("%w: no %s package", errBadLock, lockRoot)
	}
	created, err := time.Parse(time.RFC3339, o.Created)
	if err != nil {
		return media.ImageInfo{}, fmt.Errorf("--created: %w", err)
	}
	created = created.UTC().Truncate(time.Second)
	if o.Out == "" || o.Binary == "" || o.Cache == "" {
		return media.ImageInfo{}, errors.New("--out, --binary and --cache are required")
	}
	if err := checkToolchain(o.Binary); err != nil {
		return media.ImageInfo{}, err
	}
	if err := binaryRoots(o.Binary); err != nil {
		return media.ImageInfo{}, err
	}
	ref, err := parseImageRef(lock.Base)
	if err != nil {
		return media.ImageInfo{}, err
	}
	store, err := openStore(o.Cache)
	if err != nil {
		return media.ImageInfo{}, err
	}
	base, err := loadBase(ctx, store, ref)
	if err != nil {
		return media.ImageInfo{}, err
	}
	if err := fetchDebs(ctx, store, lock.Entries); err != nil {
		return media.ImageInfo{}, err
	}

	if err := os.MkdirAll(filepath.Dir(o.Out), 0o755); err != nil {
		return media.ImageInfo{}, err
	}
	work, err := os.MkdirTemp(filepath.Dir(o.Out), ".media-image-work-")
	if err != nil {
		return media.ImageInfo{}, err
	}
	defer os.RemoveAll(work)
	layout := filepath.Join(work, "layout")
	spool := filepath.Join(work, "spool")
	for _, dir := range []string{filepath.Join(layout, "blobs", "sha256"), spool} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return media.ImageInfo{}, err
		}
	}

	root := newTree()
	var layers []ociDescriptor
	diffIDs := slices.Clone(base.Config.RootFS.DiffIDs)
	for _, layer := range base.Manifest.Layers {
		if err := scanLayerBlob(store.path(layer.Digest), root, spool); err != nil {
			return media.ImageInfo{}, fmt.Errorf("base layer %s: %w", layer.Digest, err)
		}
		if err := copyFile(store.path(layer.Digest), filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(layer.Digest, "sha256:"))); err != nil {
			return media.ImageInfo{}, err
		}
		layers = append(layers, ociDescriptor{MediaType: mediaTypeOCILayer, Digest: layer.Digest, Size: layer.Size})
	}

	statusFile, err := baseStatusFile(store, base)
	if err != nil {
		return media.ImageInfo{}, err
	}
	plan, err := planDebs(ctx, store, lock, statusFile, root, spool)
	if err != nil {
		return media.ImageInfo{}, err
	}
	addLayer := func(items []layerItem) error {
		desc, diffID, err := writeLayer(layout, spool, items, created)
		if err != nil {
			return err
		}
		layers = append(layers, desc)
		diffIDs = append(diffIDs, diffID)
		return scanLayerBlob(filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(desc.Digest, "sha256:")), root, spool)
	}
	if err := addLayer(plan); err != nil {
		return media.ImageInfo{}, err
	}
	// The top layer is planned last: it covers whatever privileged paths
	// the layers below it left.
	top, err := planTopLayer(o.Binary, root, spool)
	if err != nil {
		return media.ImageInfo{}, err
	}
	if err := addLayer(top); err != nil {
		return media.ImageInfo{}, err
	}
	if err := checkImage(root); err != nil {
		return media.ImageInfo{}, err
	}

	stamp := created.Format(time.RFC3339)
	config := ociConfig{
		Created: stamp, Architecture: "arm64", OS: "linux",
		Config: ociImageConfig{
			User:       imageUser,
			Env:        base.Config.Config.Env,
			Entrypoint: []string{media.EngineEntryPoint},
			Volumes:    map[string]struct{}{"/" + scratchPath: {}},
			Labels: map[string]string{
				labelCreated:  stamp,
				labelFFmpeg:   ffmpeg,
				labelDebsLock: hex.EncodeToString(sha256Sum(lockData)),
			},
		},
		RootFS: ociRootFS{Type: "layers", DiffIDs: diffIDs},
	}
	info, err := writeLayout(layout, config, layers, stamp, ffmpeg)
	if err != nil {
		return media.ImageInfo{}, err
	}
	if err := publishLayout(layout, o.Out); err != nil {
		return media.ImageInfo{}, err
	}
	return info, nil
}

func sha256Sum(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}

// fetchDebs makes every locked package present and verified.
func fetchDebs(ctx context.Context, store blobStore, entries []lockEntry) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make([]error, len(entries))
	slots := make(chan struct{}, downloadsAtOnce)
	var wg sync.WaitGroup
	for i, e := range entries {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			err := store.ensure(ctx, e.SHA256, e.Size, func(ctx context.Context) (io.ReadCloser, error) {
				return httpGet(ctx, e.URL)
			})
			if err != nil {
				errs[i] = fmt.Errorf("%s: %w", e.Package, err)
				cancel()
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
	return errors.Join(errs...)
}

// writeLayout writes the config, manifest, index and image.json.
func writeLayout(layout string, config ociConfig, layers []ociDescriptor, stamp, ffmpeg string) (media.ImageInfo, error) {
	configData, err := json.Marshal(config)
	if err != nil {
		return media.ImageInfo{}, err
	}
	configDesc, err := writeBlob(layout, mediaTypeOCIConfig, configData)
	if err != nil {
		return media.ImageInfo{}, err
	}
	manifestData, err := json.Marshal(ociManifest{SchemaVersion: 2, MediaType: mediaTypeOCIManifest, Config: configDesc, Layers: layers})
	if err != nil {
		return media.ImageInfo{}, err
	}
	manifestDesc, err := writeBlob(layout, mediaTypeOCIManifest, manifestData)
	if err != nil {
		return media.ImageInfo{}, err
	}
	manifestDesc.Platform = &ociPlatform{Architecture: "arm64", OS: "linux"}
	indexData, err := json.Marshal(ociIndex{SchemaVersion: 2, MediaType: mediaTypeOCIIndex, Manifests: []ociDescriptor{manifestDesc}})
	if err != nil {
		return media.ImageInfo{}, err
	}
	info := media.ImageInfo{Digest: manifestDesc.Digest, BuiltAt: stamp, FFmpeg: ffmpeg}
	infoData, err := json.Marshal(info)
	if err != nil {
		return media.ImageInfo{}, err
	}
	for name, data := range map[string][]byte{
		"index.json": indexData,
		"oci-layout": []byte(`{"imageLayoutVersion":"1.0.0"}`),
		"image.json": append(infoData, '\n'),
	} {
		if err := os.WriteFile(filepath.Join(layout, name), data, 0o644); err != nil {
			return media.ImageInfo{}, err
		}
	}
	return info, nil
}

func writeBlob(layout, mediaType string, data []byte) (ociDescriptor, error) {
	digest := digestBytes(data)
	path := filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:"))
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return ociDescriptor{}, err
	}
	return ociDescriptor{MediaType: mediaType, Digest: digest, Size: int64(len(data))}, nil
}

// publishLayout moves the finished layout to out, replacing an earlier
// layout but never a directory that is something else.
func publishLayout(layout, out string) error {
	if _, err := os.Stat(out); err == nil {
		if _, err := os.Stat(filepath.Join(out, "oci-layout")); err != nil {
			return fmt.Errorf("%s exists and is not an image layout", out)
		}
		if err := os.RemoveAll(out); err != nil {
			return err
		}
	}
	return os.Rename(layout, out)
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// layerItem is one entry of a layer this tool writes.
type layerItem struct {
	path     string
	typ      byte
	mode     int64
	uid, gid int
	link     string
	size     int64
	sum      string // spool file of a regular file
}

// tarName is the entry's name in the layer; a directory ends in a slash.
func (i layerItem) tarName() string {
	if i.typ == tar.TypeDir {
		return i.path + "/"
	}
	return i.path
}

// spoolFile copies r into the spool under its sha256.
func spoolFile(spool string, r io.Reader) (sum string, size int64, err error) {
	tmp, err := os.CreateTemp(spool, ".in-*")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h := sha256.New()
	size, err = io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		return "", 0, err
	}
	if err := tmp.Close(); err != nil {
		return "", 0, err
	}
	sum = hex.EncodeToString(h.Sum(nil))
	return sum, size, os.Rename(tmp.Name(), filepath.Join(spool, sum))
}

// mergedRoot reports whether a top-level name lives under /usr on a
// merged-/usr system.
func mergedRoot(name string) bool {
	return name == "bin" || name == "sbin" || strings.HasPrefix(name, "lib")
}

// underUsr rewrites a clean relative path onto merged /usr.
func underUsr(p string) string {
	first, _, _ := strings.Cut(p, "/")
	if mergedRoot(first) {
		return "usr/" + p
	}
	return p
}

// cleanEntry validates a package entry's name and returns its path in the
// image. The package's root directory returns "". An absolute name fails
// on its empty first component.
func cleanEntry(name string) (string, error) {
	p := strings.TrimSuffix(strings.TrimPrefix(name, "./"), "/")
	if p == "" || p == "." {
		return "", nil
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("%w: %s leaves the root", errBadEntry, name)
		}
		if strings.HasPrefix(part, ".wh.") {
			return "", fmt.Errorf("%w: %s would delete files from a lower layer", errBadEntry, name)
		}
	}
	return underUsr(p), nil
}

// relativeTo returns target as a path relative to the directory dir.
func relativeTo(dir, target string) string {
	from, to := strings.Split(dir, "/"), strings.Split(target, "/")
	if dir == "." || dir == "" {
		from = nil
	}
	i := 0
	for i < len(from) && i < len(to) && from[i] == to[i] {
		i++
	}
	parts := make([]string, 0, len(from)-i+len(to)-i)
	for range from[i:] {
		parts = append(parts, "..")
	}
	return path.Join(append(parts, to[i:]...)...)
}

// rewriteLink keeps a symlink true after its entry moved from original to
// moved. drop is true for a link that names its own merged path: the alias
// /bin/x -> /usr/bin/x is the file itself on merged /usr.
func rewriteLink(original, moved, link string) (target string, drop bool) {
	// Rooting the join first stops a link that climbs past / at /, as the
	// kernel does.
	resolved := path.Join("/", path.Dir(original), link)
	if strings.HasPrefix(link, "/") {
		resolved = path.Clean(link)
	}
	canonical := underUsr(strings.TrimPrefix(resolved, "/"))
	if canonical == moved {
		return "", true
	}
	if strings.HasPrefix(link, "/") || original == moved {
		return link, false
	}
	return relativeTo(path.Dir(moved), canonical), false
}

// debPlan collects the package layer's entries by path.
type debPlan struct {
	entries map[string]layerItem
	spool   string
}

// add records an entry; two sources must agree about a path. A directory
// and a symlink at one path resolve to the symlink, as dpkg leaves them.
func (p *debPlan) add(item layerItem) error {
	old, ok := p.entries[item.path]
	if !ok {
		p.entries[item.path] = item
		return nil
	}
	switch {
	case old.typ == tar.TypeDir && item.typ == tar.TypeDir:
	case old.typ == tar.TypeSymlink && item.typ == tar.TypeDir:
	case old.typ == tar.TypeDir && item.typ == tar.TypeSymlink:
		p.entries[item.path] = item
	case old.typ == tar.TypeReg && item.typ == tar.TypeReg && old.sum == item.sum:
	case old.typ == tar.TypeSymlink && item.typ == tar.TypeSymlink && old.link == item.link:
	default:
		return fmt.Errorf("%w: two packages ship different %s", errConflict, item.path)
	}
	return nil
}

// addDeb reads one package's data tar into the plan.
func (p *debPlan) addDeb(ctx context.Context, file, pkg string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := readDeb(ctx, f)
	if err != nil {
		return fmt.Errorf("%s: %w", pkg, err)
	}
	defer data.Close()
	regular := map[string]layerItem{}
	r := tar.NewReader(data)
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%s: %w", pkg, err)
		}
		item, err := p.readEntry(h, r, regular)
		if err != nil {
			return fmt.Errorf("%s: %w", pkg, err)
		}
		if item == nil {
			continue
		}
		if item.typ == tar.TypeReg {
			regular[item.path] = *item
		}
		if err := p.add(*item); err != nil {
			return fmt.Errorf("%s: %w", pkg, err)
		}
	}
	// Reading to the end surfaces a decompressor that failed late.
	if _, err := io.Copy(io.Discard, data); err != nil {
		return fmt.Errorf("%s: %w", pkg, err)
	}
	return nil
}

// readEntry turns a tar entry into a layer item; nil means it adds nothing.
func (p *debPlan) readEntry(h *tar.Header, r io.Reader, regular map[string]layerItem) (*layerItem, error) {
	clean, err := cleanEntry(h.Name)
	if err != nil || clean == "" || unloadableFiles[clean] {
		return nil, err
	}
	item := layerItem{path: clean, typ: h.Typeflag, mode: h.Mode & 0o7777 &^ privilegeBits}
	switch h.Typeflag {
	case tar.TypeDir:
	case tar.TypeReg:
		if item.sum, item.size, err = spoolFile(p.spool, r); err != nil {
			return nil, err
		}
	case tar.TypeSymlink:
		original := strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/")
		target, drop := rewriteLink(original, clean, h.Linkname)
		if drop {
			return nil, nil
		}
		item.link = target
	case tar.TypeLink:
		// A layer sorted by path cannot promise a hard link's target comes
		// first, so the link becomes a copy.
		target, err := cleanEntry(h.Linkname)
		if err != nil {
			return nil, err
		}
		source, ok := regular[target]
		if !ok {
			return nil, fmt.Errorf("%w: hard link %s has no target in its package", errBadEntry, h.Name)
		}
		item.typ, item.sum, item.size = tar.TypeReg, source.sum, source.size
	default:
		return nil, fmt.Errorf("%w: %s is not a file, directory or link", errBadEntry, h.Name)
	}
	return &item, nil
}

// lookup views the base tree with the plan on top.
func (p *debPlan) lookup(root *tree) func(string) *node {
	return func(name string) *node {
		lower := root.nodes[name]
		item, ok := p.entries[name]
		if ok && item.typ == tar.TypeDir && lower != nil && lower.kind == kindLink {
			return lower // settle drops this directory; the base's symlink stays
		}
		if ok {
			switch item.typ {
			case tar.TypeSymlink:
				return &node{kind: kindLink, link: item.link}
			case tar.TypeDir:
				return &node{kind: kindDir}
			}
			return &node{kind: kindFile}
		}
		return lower
	}
}

// settle fits the plan onto the base: entries follow symlinked parents,
// directories that already exist are left to the base (so no directory
// entry ever covers a base symlink), and a file never replaces a directory.
func (p *debPlan) settle(root *tree) error {
	names := make([]string, 0, len(p.entries))
	for name := range p.entries {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		item, ok := p.entries[name]
		if !ok {
			continue
		}
		moved := path.Join(resolvePath(p.lookup(root), path.Dir(name), true), path.Base(name))
		if moved != name {
			delete(p.entries, name)
			item.path = moved
			if err := p.add(item); err != nil {
				return err
			}
		}
	}
	for name, item := range p.entries {
		lower := root.nodes[name]
		if lower == nil {
			continue
		}
		switch {
		case item.typ == tar.TypeDir && lower.kind != kindFile:
			delete(p.entries, name)
		case item.typ == tar.TypeDir:
			return fmt.Errorf("%w: a package directory %s covers a base file", errConflict, name)
		case lower.kind == kindDir:
			return fmt.Errorf("%w: a package entry %s covers a base directory", errConflict, name)
		}
	}
	return nil
}

// addParents adds any parent directory neither the items nor the tree hold.
func addParents(items map[string]layerItem, root *tree) {
	for _, name := range slices.Collect(maps.Keys(items)) {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if _, ok := items[dir]; ok || root.nodes[dir] != nil {
				continue
			}
			items[dir] = layerItem{path: dir, typ: tar.TypeDir, mode: 0o755}
		}
	}
}

// sortedItems orders a layer by entry name.
func sortedItems(items map[string]layerItem) []layerItem {
	out := make([]layerItem, 0, len(items))
	for _, item := range items {
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b layerItem) int { return strings.Compare(a.tarName(), b.tarName()) })
	return out
}

// planDebs builds the package layer's entries from every locked package.
func planDebs(ctx context.Context, store blobStore, lock lockFile, baseStatus []byte, root *tree, spool string) ([]layerItem, error) {
	plan := &debPlan{entries: map[string]layerItem{}, spool: spool}
	installed := map[string]string{}
	for _, e := range lock.Entries {
		if err := plan.addDeb(ctx, store.path(e.SHA256), e.Package); err != nil {
			return nil, err
		}
		control, err := readControl(ctx, store.path(e.SHA256), e)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Package, err)
		}
		installed[e.Package] = statusRecord(control)
	}
	sum, size, err := spoolFile(spool, bytes.NewReader(mergeStatus(baseStatus, installed)))
	if err != nil {
		return nil, err
	}
	if err := plan.add(layerItem{path: dpkgStatusPath, typ: tar.TypeReg, mode: 0o644, sum: sum, size: size}); err != nil {
		return nil, err
	}
	for _, alt := range alternativeLinks {
		if _, ok := lock.version(alt.pkg); !ok {
			continue
		}
		target := path.Join(path.Dir(alt.link), alt.target)
		if item, ok := plan.entries[target]; !ok || item.typ == tar.TypeDir {
			return nil, fmt.Errorf("%w: %s no longer ships %s", errUnresolvedLibrary, alt.pkg, target)
		}
		if err := plan.add(layerItem{path: alt.link, typ: tar.TypeSymlink, mode: 0o777, link: alt.target}); err != nil {
			return nil, err
		}
	}
	if err := plan.settle(root); err != nil {
		return nil, err
	}
	addParents(plan.entries, root)
	return sortedItems(plan.entries), nil
}

// planTopLayer is the binary, the scratch directory the engine writes to,
// and an unprivileged copy of every setuid or setgid path below it.
func planTopLayer(binary string, root *tree, spool string) ([]layerItem, error) {
	f, err := os.Open(binary)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sum, size, err := spoolFile(spool, f)
	if err != nil {
		return nil, err
	}
	entry := strings.TrimPrefix(media.EngineEntryPoint, "/")
	items := map[string]layerItem{
		entry:       {path: entry, typ: tar.TypeReg, mode: 0o755, sum: sum, size: size},
		scratchPath: {path: scratchPath, typ: tar.TypeDir, mode: 0o700, uid: scratchID, gid: scratchID},
	}
	for name, n := range root.nodes {
		if _, taken := items[name]; taken || n.mode&privilegeBits == 0 {
			continue
		}
		item := layerItem{path: name, mode: n.mode &^ privilegeBits, uid: n.uid, gid: n.gid}
		switch {
		case n.kind == kindDir:
			item.typ = tar.TypeDir
		case n.kind == kindFile && n.sum != "":
			item.typ, item.sum, item.size = tar.TypeReg, n.sum, n.size
		default:
			continue // checkImage refuses what cannot be copied
		}
		items[name] = item
	}
	addParents(items, root)
	return sortedItems(items), nil
}

// writeLayer writes a reproducible gzip tar blob: fixed owners and times,
// no names, no extended records.
func writeLayer(layout, spool string, items []layerItem, created time.Time) (ociDescriptor, string, error) {
	dir := filepath.Join(layout, "blobs", "sha256")
	tmp, err := os.CreateTemp(dir, ".layer-*")
	if err != nil {
		return ociDescriptor{}, "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	blobHash, diffHash := sha256.New(), sha256.New()
	counted := &countingWriter{w: io.MultiWriter(tmp, blobHash)}
	gz, err := gzip.NewWriterLevel(counted, gzip.BestCompression)
	if err != nil {
		return ociDescriptor{}, "", err
	}
	w := tar.NewWriter(io.MultiWriter(gz, diffHash))
	for _, item := range items {
		if err := writeItem(w, spool, item, created); err != nil {
			return ociDescriptor{}, "", fmt.Errorf("%s: %w", item.path, err)
		}
	}
	if err := w.Close(); err != nil {
		return ociDescriptor{}, "", err
	}
	if err := gz.Close(); err != nil {
		return ociDescriptor{}, "", err
	}
	if err := tmp.Chmod(0o644); err != nil {
		return ociDescriptor{}, "", err
	}
	if err := tmp.Close(); err != nil {
		return ociDescriptor{}, "", err
	}
	sum := hex.EncodeToString(blobHash.Sum(nil))
	if err := os.Rename(tmp.Name(), filepath.Join(dir, sum)); err != nil {
		return ociDescriptor{}, "", err
	}
	desc := ociDescriptor{MediaType: mediaTypeOCILayer, Digest: "sha256:" + sum, Size: counted.n}
	return desc, "sha256:" + hex.EncodeToString(diffHash.Sum(nil)), nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func writeItem(w *tar.Writer, spool string, item layerItem, created time.Time) error {
	h := &tar.Header{
		Name: item.tarName(), Typeflag: item.typ, Mode: item.mode, Linkname: item.link,
		Uid: item.uid, Gid: item.gid, Size: item.size, ModTime: created, Format: tar.FormatPAX,
	}
	if err := w.WriteHeader(h); err != nil {
		return err
	}
	if item.typ != tar.TypeReg {
		return nil
	}
	f, err := os.Open(filepath.Join(spool, item.sum))
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

type nodeKind int

const (
	kindFile nodeKind = iota
	kindDir
	kindLink
)

// elfInfo is what the library check needs from an ELF file.
type elfInfo struct {
	machine                elf.Machine
	needed, rpath, runpath []string
}

// node is one path of the layered image.
type node struct {
	kind     nodeKind
	link     string
	elf      *elfInfo
	mode     int64
	uid, gid int
	sum      string // spool file of a privileged regular file
	size     int64
}

// tree is the image's file system as its layers build it up.
type tree struct{ nodes map[string]*node }

func newTree() *tree { return &tree{nodes: map[string]*node{}} }

// resolvePath walks p through symlinks and returns the path it names. A
// walk that never ends returns p unchanged.
func resolvePath(lookup func(string) *node, p string, followLast bool) string {
	pending := strings.Split(p, "/")
	current := ""
	for hops := 0; len(pending) > 0; {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if current = path.Dir(current); current == "." {
				current = ""
			}
			continue
		}
		next := path.Join(current, part)
		n := lookup(next)
		if n == nil || n.kind != kindLink || (len(pending) == 0 && !followLast) {
			current = next
			continue
		}
		if hops++; hops > 40 {
			return p
		}
		if strings.HasPrefix(n.link, "/") {
			current = ""
		}
		pending = append(strings.Split(n.link, "/"), pending...)
	}
	return current
}

func (t *tree) lookup(name string) *node { return t.nodes[name] }

// put places a node, removing whatever a directory it replaces held.
func (t *tree) put(name string, n *node) {
	if old := t.nodes[name]; old != nil && old.kind == kindDir && n.kind != kindDir {
		t.removeChildren(name)
	}
	t.nodes[name] = n
}

func (t *tree) removeChildren(name string) {
	prefix := name + "/"
	for child := range t.nodes {
		if strings.HasPrefix(child, prefix) {
			delete(t.nodes, child)
		}
	}
}

// scanLayerBlob applies a gzip layer to the tree.
func scanLayerBlob(file string, t *tree, spool string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	return scanLayer(gz, t, spool)
}

// scanLayer applies one layer: its whiteouts first, as they only ever hide
// what lower layers hold, then its entries. A privileged regular file's
// bytes go to the spool, for the unprivileged copy above it.
func scanLayer(r io.Reader, t *tree, spool string) error {
	type entry struct {
		name, hardlink string
		node           *node
	}
	var entries []entry
	var whiteouts []string
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/")
		if name == "" || name == "." {
			continue
		}
		if strings.HasPrefix(path.Base(name), ".wh.") {
			whiteouts = append(whiteouts, name)
			continue
		}
		e := entry{name: name}
		switch h.Typeflag {
		case tar.TypeDir:
			e.node = &node{kind: kindDir, mode: h.Mode & 0o7777, uid: h.Uid, gid: h.Gid}
		case tar.TypeSymlink:
			e.node = &node{kind: kindLink, link: h.Linkname}
		case tar.TypeLink:
			e.hardlink = strings.TrimSuffix(strings.TrimPrefix(h.Linkname, "./"), "/")
		case tar.TypeReg:
			n, err := scanFile(h, tr, spool)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			e.node = n
		default:
			e.node = &node{kind: kindFile, mode: h.Mode & 0o7777}
		}
		entries = append(entries, e)
	}
	for _, name := range whiteouts {
		dir, base := path.Dir(name), path.Base(name)
		if dir == "." {
			dir = ""
		}
		if base == ".wh..wh..opq" {
			if dir == "" {
				t.nodes = map[string]*node{}
			} else {
				t.removeChildren(dir)
			}
			continue
		}
		hidden := path.Join(dir, strings.TrimPrefix(base, ".wh."))
		t.removeChildren(hidden)
		delete(t.nodes, hidden)
	}
	for _, e := range entries {
		n := e.node
		if e.hardlink != "" {
			if n = t.nodes[e.hardlink]; n == nil {
				return fmt.Errorf("%s: hard link to a missing file", e.name)
			}
		}
		parent := resolvePath(t.lookup, path.Dir(e.name), true)
		t.put(path.Join(parent, path.Base(e.name)), n)
	}
	return nil
}

// scanFile reads one regular file of a layer.
func scanFile(h *tar.Header, r io.Reader, spool string) (*node, error) {
	n := &node{kind: kindFile, mode: h.Mode & 0o7777, uid: h.Uid, gid: h.Gid}
	if n.mode&privilegeBits != 0 {
		var err error
		if n.sum, n.size, err = spoolFile(spool, r); err != nil {
			return nil, err
		}
		f, err := os.Open(filepath.Join(spool, n.sum))
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	info, err := readELF(r)
	n.elf = info
	return n, err
}

// readELF parses a file that starts with the ELF magic; anything else, and
// a file debug/elf cannot read, is plain data.
func readELF(r io.Reader) (*elfInfo, error) {
	var magic [4]byte
	if _, err := io.ReadFull(r, magic[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, nil
		}
		return nil, err
	}
	if string(magic[:]) != elf.ELFMAG {
		return nil, nil
	}
	rest, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	f, err := elf.NewFile(bytes.NewReader(append(magic[:], rest...)))
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	if f.Class != elf.ELFCLASS64 || (f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN) {
		return nil, nil
	}
	info := &elfInfo{machine: f.Machine}
	if info.needed, err = f.DynString(elf.DT_NEEDED); err != nil {
		return nil, nil
	}
	rpath, _ := f.DynString(elf.DT_RPATH)
	runpath, _ := f.DynString(elf.DT_RUNPATH)
	info.rpath = splitSearchPath(rpath)
	info.runpath = splitSearchPath(runpath)
	return info, nil
}

func splitSearchPath(values []string) []string {
	var out []string
	for _, v := range values {
		out = append(out, strings.Split(v, ":")...)
	}
	return out
}

// isArm64 reports whether a resolved path is an arm64 ELF file.
func (t *tree) isArm64(name string) bool {
	n := t.nodes[resolvePath(t.lookup, name, true)]
	return n != nil && n.kind == kindFile && n.elf != nil && n.elf.machine == elf.EM_AARCH64
}

// findLibrary searches for a DT_NEEDED name as the arm64 loader would.
func (t *tree) findLibrary(owner string, info *elfInfo, lib string) bool {
	if strings.Contains(lib, "/") {
		return t.isArm64(strings.TrimPrefix(lib, "/"))
	}
	var dirs []string
	if len(info.runpath) == 0 {
		dirs = append(dirs, info.rpath...)
	}
	dirs = append(dirs, info.runpath...)
	for _, dir := range dirs {
		dir = strings.NewReplacer("${ORIGIN}", "/"+path.Dir(owner), "$ORIGIN", "/"+path.Dir(owner)).Replace(dir)
		if strings.HasPrefix(dir, "/") && t.isArm64(path.Join(dir[1:], lib)) {
			return true
		}
	}
	for _, dir := range libraryDirs {
		if t.isArm64(path.Join(dir, lib)) {
			return true
		}
	}
	return false
}

// checkImage fails unless the engine's programs are present for arm64,
// every arm64 ELF's libraries resolve inside the image, and no path is
// setuid or setgid.
func checkImage(t *tree) error {
	var privileged []string
	for name, n := range t.nodes {
		if n.kind != kindLink && n.mode&privilegeBits != 0 {
			privileged = append(privileged, "/"+name)
		}
	}
	if len(privileged) > 0 {
		slices.Sort(privileged)
		return fmt.Errorf("%w: %s", errPrivilegedMode, strings.Join(privileged, ", "))
	}
	for _, name := range requiredExecutables {
		if !t.isArm64(name) {
			return fmt.Errorf("%w: /%s is not an arm64 program", errMissingExecutable, name)
		}
	}
	var missing []string
	for name, n := range t.nodes {
		if n.kind != kindFile || n.elf == nil || n.elf.machine != elf.EM_AARCH64 {
			continue
		}
		for _, lib := range n.elf.needed {
			if !t.findLibrary(name, n.elf, lib) {
				missing = append(missing, "/"+name+" needs "+lib)
			}
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("%w: %s", errUnresolvedLibrary, strings.Join(missing, "; "))
	}
	return nil
}
