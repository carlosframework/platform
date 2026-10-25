package rootfsimage

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/klauspost/compress/zstd"
)

// The media types an OCI layout or a docker save archive uses for indexes
// and image manifests. Anything else an index lists (signatures, other
// artifacts) is not an image and is passed over.
const (
	mediaOCIIndex       = "application/vnd.oci.image.index.v1+json"
	mediaDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaOCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	mediaDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
)

// The reader's bounds on what an index can make it read.
const (
	// maxJSONBytes bounds index.json, every index, manifest and config.
	maxJSONBytes = 4 << 20
	// maxIndexDepth is how many indexes deep index.json may nest.
	maxIndexDepth = 4
	// maxDescriptors bounds the descriptors read over every index.
	maxDescriptors = 1024
	// maxZstdWindow is the zstd window the decoder accepts, the zstd
	// tool's own default limit.
	maxZstdWindow = 1 << 27
)

var sha256Digest = regexp.MustCompile(`^sha256:([0-9a-f]{64})$`)

// blobStore reads the files of an OCI layout, wherever it is: a directory
// (layoutStore) or the entries of an archive (archiveStore).
type blobStore interface {
	// open reads the regular file at name, slash-separated and relative,
	// answering its size.
	open(name string) (io.ReadCloser, int64, error)
	has(name string) bool
}

type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Platform    *platform         `json:"platform,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type platform struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Variant      string `json:"variant,omitempty"`
}

func (p platform) String() string {
	s := p.OS + "/" + p.Architecture
	if p.Variant != "" {
		s += "/" + p.Variant
	}
	return s
}

func (p platform) isArm64() bool {
	return p.OS == "linux" && p.Architecture == "arm64" && (p.Variant == "" || p.Variant == "v8")
}

type index struct {
	MediaType string       `json:"mediaType"`
	Manifests []descriptor `json:"manifests"`
}

type manifest struct {
	MediaType string       `json:"mediaType"`
	Config    descriptor   `json:"config"`
	Layers    []descriptor `json:"layers"`
}

type imageConfig struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Variant      string `json:"variant"`
	Config       struct {
		Env        []string `json:"Env"`
		WorkingDir string   `json:"WorkingDir"`
	} `json:"config"`
}

// OpenLayout flattens the linux/arm64 image of an OCI layout directory into
// a new tree spooled under spool. Every file of the layout is read through
// os.Root, so a blob that is a symlink out of the layout is refused.
func OpenLayout(dir, spool string) (*Tree, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("rootfsimage: %w", err)
	}
	defer root.Close()
	st := layoutStore{root}
	if !st.has("index.json") {
		return nil, NotAnImageError{Source: dir}
	}
	return openOCI(st, dir, spool)
}

// openOCI flattens the image an OCI layout's index.json leads to: nested
// indexes followed at most maxIndexDepth deep, attestation manifests
// (buildx's unknown/unknown entries) passed over, and of the images left
// the linux/arm64 one picked. Every blob is checked against its
// descriptor's size and sha256 digest (DigestError).
func openOCI(st blobStore, source, spool string) (*Tree, error) {
	raw, err := readFile(st, "index.json")
	if err != nil {
		return nil, err
	}
	var idx index
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, NotAnImageError{Source: source}
	}
	o := &ociReader{st: st, source: source}
	if err := o.collect(idx, 0); err != nil {
		return nil, err
	}
	pick, err := o.pick()
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := o.readJSON(pick, &m); err != nil {
		return nil, err
	}
	if m.Config.Digest == "" {
		return nil, NotAnImageError{Source: source}
	}
	var cfg imageConfig
	if err := o.readJSON(m.Config, &cfg); err != nil {
		return nil, err
	}
	t := NewTree(spool)
	if t.Config, err = checkConfig(cfg, source); err != nil {
		return nil, err
	}
	for _, l := range m.Layers {
		v, err := o.blob(l, -1)
		if err != nil {
			return nil, err
		}
		err = applyStream(t, v, v.drain)
		v.Close()
		if err != nil {
			return nil, err
		}
	}
	return t, nil
}

// checkConfig is the ImageConfig of a config that is linux/arm64, ArchError
// for one that names another platform, and NotAnImageError for one that
// names none (an artifact, not an image).
func checkConfig(cfg imageConfig, source string) (ImageConfig, error) {
	if cfg.OS == "" && cfg.Architecture == "" {
		return ImageConfig{}, NotAnImageError{Source: source}
	}
	p := platform{OS: cfg.OS, Architecture: cfg.Architecture, Variant: cfg.Variant}
	if p.OS != "linux" || p.Architecture != "arm64" {
		return ImageConfig{}, ArchError{Platform: p.String()}
	}
	return ImageConfig{
		Architecture: cfg.Architecture,
		OS:           cfg.OS,
		Variant:      cfg.Variant,
		Env:          cfg.Config.Env,
		WorkingDir:   cfg.Config.WorkingDir,
	}, nil
}

type ociReader struct {
	st          blobStore
	source      string
	descriptors int
	seen        map[string]bool
	cands       []descriptor
}

// collect gathers the image manifests idx leads to, deduplicated by digest.
func (o *ociReader) collect(idx index, depth int) error {
	if o.seen == nil {
		o.seen = map[string]bool{}
	}
	for _, d := range idx.Manifests {
		o.descriptors++
		if o.descriptors > maxDescriptors {
			return tooManyIndexEntriesError(maxDescriptors)
		}
		if isAttestation(d) || o.seen[d.Digest] {
			continue
		}
		o.seen[d.Digest] = true
		kind := d.MediaType
		var raw []byte
		if kind == "" {
			// A descriptor that does not say what it is: the blob does.
			var err error
			if raw, err = o.readBlob(d, maxJSONBytes); err != nil {
				return err
			}
			kind = sniffMediaType(raw)
		}
		switch kind {
		case mediaOCIIndex, mediaDockerList:
			if depth >= maxIndexDepth {
				return fmt.Errorf("rootfsimage: %s: its indexes nest more than %d deep", shown(o.source), maxIndexDepth)
			}
			if raw == nil {
				var err error
				if raw, err = o.readBlob(d, maxJSONBytes); err != nil {
					return err
				}
			}
			var sub index
			if err := json.Unmarshal(raw, &sub); err != nil {
				return fmt.Errorf("rootfsimage: index %s: %w", d.Digest, err)
			}
			if err := o.collect(sub, depth+1); err != nil {
				return err
			}
		case mediaOCIManifest, mediaDockerManifest:
			o.cands = append(o.cands, d)
		}
	}
	return nil
}

// pick is the one image to flatten. A manifest without a platform is a
// whole image whose platform only its config tells; one with a platform is
// a variant of a multi-platform image. So the pick is the one linux/arm64
// variant, or the one image without a platform (its config is checked
// next); more than one of those is ManyImagesError, and none is
// NoArm64Error naming the platforms there are.
func (o *ociReader) pick() (descriptor, error) {
	var arm, bare []descriptor
	var others []string
	for _, d := range o.cands {
		switch {
		case d.Platform == nil:
			bare = append(bare, d)
		case d.Platform.isArm64():
			arm = append(arm, d)
		default:
			s := d.Platform.String()
			if !slices.Contains(others, s) {
				others = append(others, s)
			}
		}
	}
	switch {
	case len(arm)+len(bare) > 1:
		return descriptor{}, ManyImagesError{N: len(arm) + len(bare)}
	case len(arm) == 1:
		return arm[0], nil
	case len(bare) == 1:
		return bare[0], nil
	case len(others) > 0:
		return descriptor{}, NoArm64Error{Platforms: others}
	}
	return descriptor{}, NotAnImageError{Source: o.source}
}

// isAttestation reports whether d is buildx's attestation manifest (an
// in-toto statement about an image, not an image).
func isAttestation(d descriptor) bool {
	if d.Annotations["vnd.docker.reference.type"] == "attestation-manifest" {
		return true
	}
	return d.Platform != nil && d.Platform.OS == "unknown" && d.Platform.Architecture == "unknown"
}

func sniffMediaType(raw []byte) string {
	var probe struct {
		MediaType string          `json:"mediaType"`
		Manifests json.RawMessage `json:"manifests"`
		Layers    json.RawMessage `json:"layers"`
		Config    json.RawMessage `json:"config"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return ""
	}
	switch {
	case probe.MediaType != "":
		return probe.MediaType
	case probe.Manifests != nil:
		return mediaOCIIndex
	case probe.Layers != nil || probe.Config != nil:
		return mediaOCIManifest
	}
	return ""
}

func (o *ociReader) readJSON(d descriptor, v any) error {
	raw, err := o.readBlob(d, maxJSONBytes)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("rootfsimage: blob %s: %w", d.Digest, err)
	}
	return nil
}

// readBlob is a whole blob of at most max bytes, verified.
func (o *ociReader) readBlob(d descriptor, max int64) ([]byte, error) {
	v, err := o.blob(d, max)
	if err != nil {
		return nil, err
	}
	defer v.Close()
	return io.ReadAll(v)
}

// blob opens the blob d names, refusing one whose size is not the
// descriptor's or past max (when max >= 0). The reader answers DigestError
// in place of io.EOF when the bytes do not hash to the digest.
func (o *ociReader) blob(d descriptor, max int64) (*verifier, error) {
	m := sha256Digest.FindStringSubmatch(d.Digest)
	if m == nil {
		return nil, fmt.Errorf("rootfsimage: %s: malformed or unsupported digest %s", shown(o.source), shown(d.Digest))
	}
	if d.Size < 0 {
		return nil, fmt.Errorf("rootfsimage: %s: blob %s has a negative size", shown(o.source), d.Digest)
	}
	if max >= 0 && d.Size > max {
		return nil, blobTooLargeError(d.Digest, d.Size, max)
	}
	rc, size, err := o.st.open("blobs/sha256/" + m[1])
	if err != nil {
		return nil, err
	}
	if size != d.Size {
		rc.Close()
		return nil, DigestError{Digest: d.Digest}
	}
	want, _ := hex.DecodeString(m[1])
	return &verifier{rc: rc, r: io.LimitReader(rc, size), h: sha256.New(), want: want, digest: d.Digest}, nil
}

// verifier hashes what it reads and, at the end, answers DigestError
// instead of io.EOF when the hash is not the digest's.
type verifier struct {
	rc     io.ReadCloser
	r      io.Reader
	h      hash.Hash
	want   []byte
	digest string
	done   error
}

func (v *verifier) Read(p []byte) (int, error) {
	if v.done != nil {
		return 0, v.done
	}
	n, err := v.r.Read(p)
	v.h.Write(p[:n])
	if err == io.EOF {
		v.done = io.EOF
		if !bytes.Equal(v.h.Sum(nil), v.want) {
			v.done = DigestError{Digest: v.digest}
		}
		return n, v.done
	}
	return n, err
}

// drain reads what is left of the blob, answering DigestError if its bytes
// did not match.
func (v *verifier) drain() error {
	_, err := io.Copy(io.Discard, v)
	return err
}

func (v *verifier) Close() error { return v.rc.Close() }

// applyStream applies one layer blob to t, decompressing it by its magic
// bytes (gzip, zstd, or a plain tar). drain, when set, reads the rest of the
// blob and checks it; a blob that fails that check is DigestError whatever
// else went wrong, since its corruption explains the rest.
func applyStream(t *Tree, r io.Reader, drain func() error) error {
	br := bufio.NewReader(r)
	magic, _ := br.Peek(4)
	var layer io.Reader = br
	var err error
	switch {
	case len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b:
		var zr *gzip.Reader
		if zr, err = gzip.NewReader(br); err == nil {
			defer zr.Close()
			layer = zr
		}
	case bytes.Equal(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		var zd *zstd.Decoder
		if zd, err = zstd.NewReader(br, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(maxZstdWindow)); err == nil {
			defer zd.Close()
			layer = zd
		}
	}
	if err != nil {
		err = fmt.Errorf("rootfsimage: decompressing a layer: %w", err)
	} else {
		err = t.ApplyLayer(layer)
	}
	if drain != nil {
		if derr := drain(); derr != nil {
			var de DigestError
			if errors.As(derr, &de) || err == nil {
				return derr
			}
		}
	}
	return err
}

// readFile is a whole file of the store, at most maxJSONBytes.
func readFile(st blobStore, name string) ([]byte, error) {
	rc, size, err := st.open(name)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	if size > maxJSONBytes {
		return nil, jsonTooLargeError(name, size, maxJSONBytes)
	}
	return io.ReadAll(io.LimitReader(rc, size))
}

// layoutStore reads a layout directory through os.Root: a name, or a
// symlink on the way to it, that leaves the directory fails to open, and
// only regular files are read (a FIFO would block the open).
type layoutStore struct{ root *os.Root }

func (s layoutStore) open(name string) (io.ReadCloser, int64, error) {
	name = filepath.FromSlash(name)
	fi, err := s.root.Stat(name)
	if err != nil {
		return nil, 0, fmt.Errorf("rootfsimage: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("rootfsimage: %s in the layout is not a regular file", shown(name))
	}
	f, err := s.root.Open(name)
	if err != nil {
		return nil, 0, fmt.Errorf("rootfsimage: %w", err)
	}
	if fi, err = f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, 0, fmt.Errorf("rootfsimage: %s in the layout is not a regular file", shown(name))
	}
	return f, fi.Size(), nil
}

func (s layoutStore) has(name string) bool {
	fi, err := s.root.Stat(filepath.FromSlash(name))
	return err == nil && fi.Mode().IsRegular()
}
