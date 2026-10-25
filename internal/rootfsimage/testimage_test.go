package rootfsimage

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Builders for the tests: layer tars, OCI layouts and the two docker save
// archive forms, written with archive/tar and encoding/json only.

// defaultMtime is the time an entry gets when its tEntry leaves mtime 0
// (and epoch false).
const defaultMtime int64 = 1_700_000_000

type tEntry struct {
	name     string
	typ      byte  // tar.TypeReg, TypeDir, TypeSymlink, TypeLink, TypeChar, TypeFifo
	mode     int64 // with c_ISUID etc. as tar writes them
	uid, gid int
	body     string
	link     string
	mtime    int64
	epoch    bool // mtime is the Unix epoch itself, as SOURCE_DATE_EPOCH=0 builds write
}

// layerTar is one uncompressed layer holding es, in order.
func layerTar(t *testing.T, es ...tEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range es {
		mt := e.mtime
		if mt == 0 && !e.epoch {
			mt = defaultMtime
		}
		h := &tar.Header{
			Name:     e.name,
			Typeflag: e.typ,
			Mode:     e.mode,
			Uid:      e.uid,
			Gid:      e.gid,
			Linkname: e.link,
			ModTime:  time.Unix(mt, 0),
			Format:   tar.FormatPAX,
		}
		if e.typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatalf("header %s: %v", e.name, err)
		}
		if e.typ == tar.TypeReg {
			if _, err := io.WriteString(tw, e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gzipped(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zstded(t *testing.T, b []byte) []byte {
	t.Helper()
	zw, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer zw.Close()
	return zw.EncodeAll(b, nil)
}

type tImage struct {
	platform string // "linux/arm64"; "" = no platform in the index
	config   string // the config's os/arch when it differs from platform ("" = platform, or linux/arm64)
	env      []string
	workdir  string
	layers   [][]byte // already compressed or not, as the test wants
}

const (
	mtOCIIndex    = "application/vnd.oci.image.index.v1+json"
	mtOCIManifest = "application/vnd.oci.image.manifest.v1+json"
	mtOCIConfig   = "application/vnd.oci.image.config.v1+json"
	mtOCILayer    = "application/vnd.oci.image.layer.v1.tar"
	mtInToto      = "application/vnd.in-toto+json"
)

type tDescriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Platform    *tPlatform        `json:"platform,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type tPlatform struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Variant      string `json:"variant,omitempty"`
}

func parsePlatform(s string) *tPlatform {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "/")
	p := &tPlatform{OS: parts[0], Architecture: parts[1]}
	if len(parts) > 2 {
		p.Variant = parts[2]
	}
	return p
}

// blobWriter collects a layout's blobs by digest.
type blobWriter struct {
	t     *testing.T
	blobs map[string][]byte // hex -> bytes
	order []string
}

func newBlobWriter(t *testing.T) *blobWriter {
	return &blobWriter{t: t, blobs: map[string][]byte{}}
}

func (w *blobWriter) add(mediaType string, b []byte) tDescriptor {
	sum := sha256.Sum256(b)
	h := hex.EncodeToString(sum[:])
	if _, ok := w.blobs[h]; !ok {
		w.order = append(w.order, h)
	}
	w.blobs[h] = b
	return tDescriptor{MediaType: mediaType, Digest: "sha256:" + h, Size: int64(len(b))}
}

func (w *blobWriter) addJSON(mediaType string, v any) tDescriptor {
	b, err := json.Marshal(v)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.add(mediaType, b)
}

// image writes one image's config, layers and manifest, returning the
// manifest's descriptor with the index platform set from img.platform, and
// the blob paths of its config and layers (what a docker manifest.json names).
func (w *blobWriter) image(img tImage) (tDescriptor, string, []string) {
	cp := img.config
	if cp == "" {
		cp = img.platform
	}
	if cp == "" {
		cp = "linux/arm64"
	}
	p := parsePlatform(cp)
	cfg := map[string]any{
		"architecture": p.Architecture,
		"os":           p.OS,
		"config":       map[string]any{"Env": img.env, "WorkingDir": img.workdir},
		"rootfs":       map[string]any{"type": "layers", "diff_ids": []string{}},
	}
	if p.Variant != "" {
		cfg["variant"] = p.Variant
	}
	cd := w.addJSON(mtOCIConfig, cfg)
	var layers []tDescriptor
	var layerPaths []string
	for _, l := range img.layers {
		ld := w.add(mtOCILayer, l)
		layers = append(layers, ld)
		layerPaths = append(layerPaths, blobPath(ld))
	}
	md := w.addJSON(mtOCIManifest, map[string]any{
		"schemaVersion": 2,
		"mediaType":     mtOCIManifest,
		"config":        cd,
		"layers":        layers,
	})
	md.Platform = parsePlatform(img.platform)
	return md, blobPath(cd), layerPaths
}

func blobPath(d tDescriptor) string {
	return "blobs/sha256/" + strings.TrimPrefix(d.Digest, "sha256:")
}

// attestation writes an attestation manifest for the image whose manifest
// is md, as buildx puts beside every image.
func (w *blobWriter) attestation(md tDescriptor) tDescriptor {
	cd := w.addJSON(mtOCIConfig, map[string]any{"architecture": "unknown", "os": "unknown", "rootfs": map[string]any{"type": "layers"}})
	ld := w.add(mtInToto, []byte(`{"_type":"https://in-toto.io/Statement/v0.1"}`))
	ad := w.addJSON(mtOCIManifest, map[string]any{
		"schemaVersion": 2,
		"mediaType":     mtOCIManifest,
		"config":        cd,
		"layers":        []tDescriptor{ld},
	})
	ad.Platform = &tPlatform{Architecture: "unknown", OS: "unknown"}
	ad.Annotations = map[string]string{
		"vnd.docker.reference.digest": md.Digest,
		"vnd.docker.reference.type":   "attestation-manifest",
	}
	return ad
}

// manifests writes every image (and its attestation when attest is set),
// returning the index descriptors and the docker manifest.json rows.
func (w *blobWriter) manifests(attest bool, imgs []tImage) ([]tDescriptor, []map[string]any) {
	var ds []tDescriptor
	var legacy []map[string]any
	for i, img := range imgs {
		md, cfg, layers := w.image(img)
		ds = append(ds, md)
		if attest {
			ds = append(ds, w.attestation(md))
		}
		legacy = append(legacy, map[string]any{
			"Config":   cfg,
			"RepoTags": []string{fmt.Sprintf("shop:%d", i)},
			"Layers":   layers,
		})
	}
	return ds, legacy
}

func indexJSON(t *testing.T, ds []tDescriptor) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": mtOCIIndex, "manifests": ds})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const ociLayoutFile = `{"imageLayoutVersion":"1.0.0"}`

// writeLayout writes an OCI layout directory: oci-layout, index.json listing
// each image's manifest, and blobs/sha256/...; attest adds an unknown/unknown
// attestation manifest per image.
func writeLayout(t *testing.T, dir string, attest bool, imgs ...tImage) {
	t.Helper()
	w := newBlobWriter(t)
	ds, _ := w.manifests(attest, imgs)
	files := map[string][]byte{
		"oci-layout": []byte(ociLayoutFile),
		"index.json": indexJSON(t, ds),
	}
	for h, b := range w.blobs {
		files["blobs/sha256/"+h] = b
	}
	for name, b := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// writeOCIArchive writes a layout inside a tar as Docker 25+ docker save
// does: index.json names one nested image index that lists the images (and
// their attestations), and a docker manifest.json sits beside it.
func writeOCIArchive(t *testing.T, path string, attest bool, imgs ...tImage) {
	t.Helper()
	w := newBlobWriter(t)
	ds, legacy := w.manifests(attest, imgs)
	nested := w.add(mtOCIIndex, indexJSON(t, ds))
	nested.Annotations = map[string]string{"io.containerd.image.name": "docker.io/library/shop:latest"}
	mj, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	var entries []tarFile
	entries = append(entries, tarFile{"blobs/", nil, true}, tarFile{"blobs/sha256/", nil, true})
	for _, h := range w.order {
		entries = append(entries, tarFile{"blobs/sha256/" + h, w.blobs[h], false})
	}
	entries = append(entries,
		tarFile{"index.json", indexJSON(t, []tDescriptor{nested}), false},
		tarFile{"manifest.json", mj, false},
		tarFile{"oci-layout", []byte(ociLayoutFile), false},
	)
	writeTarFile(t, path, entries)
}

// writeLegacyArchive writes the pre-OCI docker save form: manifest.json,
// <id>/layer.tar per layer and <hash>.json per config.
func writeLegacyArchive(t *testing.T, path string, imgs ...tImage) {
	t.Helper()
	var entries []tarFile
	var manifest []map[string]any
	written := map[string]bool{} // two images with one config share its file
	for i, img := range imgs {
		cp := img.config
		if cp == "" {
			cp = img.platform
		}
		if cp == "" {
			cp = "linux/arm64"
		}
		p := parsePlatform(cp)
		cfg, err := json.Marshal(map[string]any{
			"architecture": p.Architecture,
			"os":           p.OS,
			"config":       map[string]any{"Env": img.env, "WorkingDir": img.workdir},
		})
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(cfg)
		cfgName := hex.EncodeToString(sum[:]) + ".json"
		if !written[cfgName] {
			written[cfgName] = true
			entries = append(entries, tarFile{cfgName, cfg, false})
		}
		var layers []string
		for j, l := range img.layers {
			id := fmt.Sprintf("%064x", i*1000+j+1)
			entries = append(entries, tarFile{id + "/", nil, true}, tarFile{id + "/layer.tar", l, false})
			layers = append(layers, id+"/layer.tar")
		}
		manifest = append(manifest, map[string]any{
			"Config":   cfgName,
			"RepoTags": []string{fmt.Sprintf("shop:%d", i)},
			"Layers":   layers,
		})
	}
	mj, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	entries = append(entries, tarFile{"manifest.json", mj, false})
	writeTarFile(t, path, entries)
}

type tarFile struct {
	name string
	body []byte
	dir  bool
}

func writeTarFile(t *testing.T, path string, files []tarFile) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range files {
		h := &tar.Header{Name: f.name, Mode: 0o644, ModTime: time.Unix(defaultMtime, 0), Typeflag: tar.TypeReg, Size: int64(len(f.body))}
		if f.dir {
			h.Typeflag, h.Mode, h.Size = tar.TypeDir, 0o755, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if !f.dir {
			if _, err := tw.Write(f.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// apply applies one layer and fails the test on an error.
func apply(t *testing.T, tr *Tree, layer []byte) {
	t.Helper()
	if err := tr.ApplyLayer(bytes.NewReader(layer)); err != nil {
		t.Fatalf("ApplyLayer: %v", err)
	}
}

// readAll is a regular file's bytes.
func readAll(t *testing.T, tr *Tree, e *Entry) string {
	t.Helper()
	rc, err := tr.Open(e)
	if err != nil {
		t.Fatalf("Open %s: %v", e.Path, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// mustLookup is the entry at p, failing the test when there is none.
func mustLookup(t *testing.T, tr *Tree, p string) *Entry {
	t.Helper()
	e, ok := tr.Lookup(p)
	if !ok {
		t.Fatalf("%s missing", p)
	}
	return e
}
