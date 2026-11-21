package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	//lint:ignore SA1019 test only: signs fixture InRelease files; release.go verifies them with gpgv, not with this package
	"golang.org/x/crypto/openpgp"
	//lint:ignore SA1019 test only: signs fixture InRelease files; release.go verifies them with gpgv, not with this package
	"golang.org/x/crypto/openpgp/clearsign"
	//lint:ignore SA1019 test only: signs fixture InRelease files; release.go verifies them with gpgv, not with this package
	"golang.org/x/crypto/openpgp/packet"

	"github.com/carlosframework/platform/internal/media"
)

const testCreated = "2026-11-16T10:00:00Z"

// The fixtures' carlos-media is a hand-made ELF with no Go build record,
// and this test binary may run on any Go. TestBuildEnforcesTheReleaseToolchain
// and TestBuildRefusesABinaryWithNoTLSRoots put the real checks back.
func init() {
	toolchain.tool = func() string { return releaseGoVersion }
	toolchain.binary = func(string) (string, error) { return releaseGoVersion, nil }
	binaryRoots = func(string) error { return nil }
}

// fx is one entry of a fixture tar.
type fx struct {
	name string
	typ  byte
	mode int64
	link string
	body []byte
}

func file(name string, body []byte) fx {
	return fx{name: name, typ: tar.TypeReg, mode: 0o644, body: body}
}
func dir(name string) fx { return fx{name: name, typ: tar.TypeDir, mode: 0o755} }
func symlink(name, target string) fx {
	return fx{name: name, typ: tar.TypeSymlink, mode: 0o777, link: target}
}

func tarBytes(t *testing.T, files []fx) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, f := range files {
		h := &tar.Header{Name: f.name, Typeflag: f.typ, Mode: f.mode, Linkname: f.link, Size: int64(len(f.body)), Uid: 1000, Gid: 1000, Uname: "builder", Gname: "builder"}
		if err := w.WriteHeader(h); err != nil {
			t.Fatalf("tar header %s: %v", f.name, err)
		}
		if _, err := w.Write(f.body); err != nil {
			t.Fatalf("tar body %s: %v", f.name, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// arBytes writes a Debian-shaped ar archive.
func arBytes(members ...fx) []byte {
	var buf bytes.Buffer
	buf.WriteString("!<arch>\n")
	for _, m := range members {
		fmt.Fprintf(&buf, "%-16s%-12d%-6d%-6d%-8s%-10d`\n", m.name, 0, 0, 0, "100644", len(m.body))
		buf.Write(m.body)
		if len(m.body)%2 == 1 {
			buf.WriteByte('\n')
		}
	}
	return buf.Bytes()
}

func debBytes(t *testing.T, control string, files []fx) []byte {
	t.Helper()
	return arBytes(
		fx{name: "debian-binary", body: []byte("2.0\n")},
		fx{name: "control.tar.gz", body: gzipBytes(t, tarBytes(t, []fx{file("./control", []byte(control))}))},
		fx{name: "data.tar.gz", body: gzipBytes(t, tarBytes(t, files))},
	)
}

// elfBytes builds a minimal ELF64 shared object for machine with the
// given DT_NEEDED entries, enough for debug/elf to read.
func elfBytes(t *testing.T, machine elf.Machine, needed ...string) []byte {
	t.Helper()
	dynstr := []byte{0}
	var dynamic bytes.Buffer
	le := binary.LittleEndian
	for _, n := range needed {
		_ = binary.Write(&dynamic, le, []uint64{uint64(elf.DT_NEEDED), uint64(len(dynstr))})
		dynstr = append(append(dynstr, n...), 0)
	}
	_ = binary.Write(&dynamic, le, []uint64{uint64(elf.DT_NULL), 0})
	shstr := []byte("\x00.dynstr\x00.dynamic\x00.shstrtab\x00")

	const headerSize, sectionSize = 64, 64
	dynstrOff := uint64(headerSize)
	dynamicOff := dynstrOff + uint64(len(dynstr))
	shstrOff := dynamicOff + uint64(dynamic.Len())
	sectionsOff := shstrOff + uint64(len(shstr))

	var out bytes.Buffer
	out.Write([]byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	_ = binary.Write(&out, le, elf.Header64{}.Type)
	out.Truncate(16)
	_ = binary.Write(&out, le, uint16(elf.ET_DYN))
	_ = binary.Write(&out, le, uint16(machine))
	_ = binary.Write(&out, le, uint32(1))
	_ = binary.Write(&out, le, []uint64{0, 0, sectionsOff})
	_ = binary.Write(&out, le, uint32(0))
	_ = binary.Write(&out, le, []uint16{headerSize, 56, 0, sectionSize, 4, 3})
	out.Write(dynstr)
	out.Write(dynamic.Bytes())
	out.Write(shstr)
	section := func(name, typ uint32, off, size uint64, link uint32, entsize uint64) {
		_ = binary.Write(&out, le, elf.Section64{Name: name, Type: typ, Off: off, Size: size, Link: link, Addralign: 1, Entsize: entsize})
	}
	section(0, uint32(elf.SHT_NULL), 0, 0, 0, 0)
	section(1, uint32(elf.SHT_STRTAB), dynstrOff, uint64(len(dynstr)), 0, 0)
	section(9, uint32(elf.SHT_DYNAMIC), dynamicOff, uint64(dynamic.Len()), 1, 16)
	section(18, uint32(elf.SHT_STRTAB), shstrOff, uint64(len(shstr)), 0, 0)
	return out.Bytes()
}

func arm(t *testing.T, needed ...string) []byte { return elfBytes(t, elf.EM_AARCH64, needed...) }

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func putBlob(t *testing.T, cache string, data []byte) string {
	t.Helper()
	sum := digestOf(data)
	dir := filepath.Join(cache, "blobs", "sha256")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sum), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return sum
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

const multiarch = "usr/lib/aarch64-linux-gnu/"

// baseFiles is a small merged-/usr Debian root.
func baseFiles(t *testing.T) []fx {
	return []fx{
		symlink("bin", "usr/bin"), symlink("lib", "usr/lib"), symlink("sbin", "usr/sbin"),
		dir("etc/"), dir("usr/"), dir("usr/bin/"), dir("usr/lib/"), dir(multiarch), dir("usr/sbin/"),
		dir("usr/local/"), dir("usr/local/bin/"), dir("usr/share/"), dir("var/"), dir("var/lib/"), dir("var/lib/dpkg/"),
		file(multiarch+"libc.so.6", arm(t)),
		file("var/lib/dpkg/status", []byte("Package: libc6\nStatus: install ok installed\nVersion: 2.41-12\n\n")),
	}
}

// putBase stores a base image in the cache and returns its pinned ref. The
// index also lists an amd64 image, which a build must never use.
func putBase(t *testing.T, cache string, files []fx) string {
	t.Helper()
	raw := tarBytes(t, files)
	layer := gzipBytes(t, raw)
	layerSum := putBlob(t, cache, layer)
	config := mustJSON(t, map[string]any{
		"architecture": "arm64", "os": "linux",
		"config": map[string]any{"Env": []string{"PATH=/usr/local/bin:/usr/bin"}, "Cmd": []string{"bash"}},
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{"sha256:" + digestOf(raw)}},
	})
	configSum := putBlob(t, cache, config)
	manifest := mustJSON(t, map[string]any{
		"schemaVersion": 2, "mediaType": mediaTypeDockerManifest,
		"config": map[string]any{"mediaType": "application/vnd.docker.container.image.v1+json", "digest": "sha256:" + configSum, "size": len(config)},
		"layers": []any{map[string]any{"mediaType": mediaTypeDockerLayer, "digest": "sha256:" + layerSum, "size": len(layer)}},
	})
	manifestSum := putBlob(t, cache, manifest)
	index := mustJSON(t, map[string]any{
		"schemaVersion": 2, "mediaType": mediaTypeDockerList,
		"manifests": []any{
			map[string]any{"mediaType": mediaTypeDockerManifest, "digest": "sha256:" + strings.Repeat("a", 64), "size": 1, "platform": map[string]any{"architecture": "amd64", "os": "linux"}},
			map[string]any{"mediaType": mediaTypeDockerManifest, "digest": "sha256:" + manifestSum, "size": len(manifest), "platform": map[string]any{"architecture": "arm64", "os": "linux", "variant": "v8"}},
		},
	})
	return "docker.io/library/debian@sha256:" + putBlob(t, cache, index)
}

// fixture is a build's inputs on disk.
type fixture struct {
	cache, lock, binary, out string
	base                     []fx
	debs                     map[string][]fx
	control                  map[string]string // replaces a package's control file
}

const fixtureVersion = "7:7.1.5-0+deb13u1"

func fixtureControl(name string) string {
	return "Package: " + name + "\nSource: src-" + name + "\nVersion: " + fixtureVersion +
		"\nArchitecture: arm64\nMaintainer: Debian\nDescription: a fixture\n spread over two lines\n"
}

func ffmpegDebs(t *testing.T) map[string][]fx {
	return map[string][]fx{
		"ffmpeg": {
			dir("./usr/"), dir("./usr/bin/"),
			{name: "./usr/bin/ffmpeg", typ: tar.TypeReg, mode: 0o755, body: arm(t, "libavcodec.so.61", "libc.so.6")},
			{name: "./usr/bin/ffprobe", typ: tar.TypeReg, mode: 0o755, body: arm(t, "libc.so.6")},
		},
		"libavcodec61": {
			dir("./lib/"), dir("./lib/aarch64-linux-gnu/"),
			file("./lib/aarch64-linux-gnu/libavcodec.so.61.19.101", arm(t, "libc.so.6")),
			symlink("./lib/aarch64-linux-gnu/libavcodec.so.61", "libavcodec.so.61.19.101"),
		},
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{
		cache:  filepath.Join(root, "cache"),
		lock:   filepath.Join(root, "debs.lock"),
		binary: filepath.Join(root, "carlos-media"),
		out:    filepath.Join(root, "dist", "media-image"),
		base:   baseFiles(t),
		debs:   ffmpegDebs(t),
	}
	if err := os.WriteFile(f.binary, arm(t), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// write stores the debs and base and writes the lock.
func (f *fixture) write(t *testing.T) lockFile {
	t.Helper()
	l := lockFile{Snapshot: "20261116T000000Z", Base: putBase(t, f.cache, f.base)}
	for name, files := range f.debs {
		control, ok := f.control[name]
		if !ok {
			control = fixtureControl(name)
		}
		data := debBytes(t, control, files)
		l.Entries = append(l.Entries, lockEntry{
			Package: name, Version: fixtureVersion,
			URL:    "https://deb.invalid/" + name + ".deb",
			SHA256: putBlob(t, f.cache, data), Size: int64(len(data)),
		})
	}
	if err := os.WriteFile(f.lock, l.render(), 0o644); err != nil {
		t.Fatal(err)
	}
	return l
}

func (f *fixture) options() buildOptions {
	return buildOptions{Lock: f.lock, Binary: f.binary, Created: testCreated, Out: f.out, Cache: f.cache}
}

func (f *fixture) build(t *testing.T) media.ImageInfo {
	t.Helper()
	f.write(t)
	info, err := buildImage(t.Context(), f.options())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return info
}

// buildErr builds a fixture that must be refused and returns why.
func (f *fixture) buildErr(t *testing.T) error {
	t.Helper()
	f.write(t)
	_, err := buildImage(t.Context(), f.options())
	if err == nil {
		t.Fatal("the build succeeded; want a refusal")
	}
	return err
}

func readLayout(t *testing.T, out string) (ociManifest, ociConfig) {
	t.Helper()
	var index ociIndex
	readJSONFile(t, filepath.Join(out, "index.json"), &index)
	if len(index.Manifests) != 1 {
		t.Fatalf("index holds %d manifests, want 1", len(index.Manifests))
	}
	var m ociManifest
	readJSONFile(t, blobPath(out, index.Manifests[0].Digest), &m)
	var c ociConfig
	readJSONFile(t, blobPath(out, m.Config.Digest), &c)
	return m, c
}

func blobPath(out, digest string) string {
	return filepath.Join(out, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:"))
}

func readJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// layerEntry is one tar entry of a built layer.
type layerEntry struct {
	hdr  tar.Header
	body []byte
}

func readLayer(t *testing.T, out, digest string) []layerEntry {
	t.Helper()
	blob, err := os.Open(blobPath(out, digest))
	if err != nil {
		t.Fatal(err)
	}
	defer blob.Close()
	gz, err := gzip.NewReader(blob)
	if err != nil {
		t.Fatal(err)
	}
	r := tar.NewReader(gz)
	var entries []layerEntry
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return entries
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, layerEntry{hdr: *h, body: body})
	}
}

// builtEntries returns the deb layer and the binary layer by path.
func builtEntries(t *testing.T, out string) (debs, top map[string]layerEntry) {
	t.Helper()
	m, _ := readLayout(t, out)
	if len(m.Layers) != 3 {
		t.Fatalf("image has %d layers, want base + debs + binary", len(m.Layers))
	}
	index := func(digest string) map[string]layerEntry {
		entries := map[string]layerEntry{}
		for _, e := range readLayer(t, out, digest) {
			entries[e.hdr.Name] = e
		}
		return entries
	}
	return index(m.Layers[1].Digest), index(m.Layers[2].Digest)
}

func TestLockParsesAndSorts(t *testing.T) {
	sum := strings.Repeat("c", 64)
	l := lockFile{Snapshot: "20261116T000000Z", Base: "docker.io/library/debian@sha256:" + strings.Repeat("b", 64), Entries: []lockEntry{
		{Package: "zlib1g", Version: "1:1.3", URL: "https://deb.invalid/z.deb", SHA256: sum, Size: 9},
		{Package: "ffmpeg", Version: "7:7.1.5-0+deb13u1", URL: "https://deb.invalid/f.deb", SHA256: sum, Size: 7},
	}}
	got := string(l.render())
	want := "# snapshot 20261116T000000Z\n# base " + l.Base + "\n" +
		"ffmpeg\t7:7.1.5-0+deb13u1\thttps://deb.invalid/f.deb\t" + sum + "\t7\n" +
		"zlib1g\t1:1.3\thttps://deb.invalid/z.deb\t" + sum + "\t9\n"
	if got != want {
		t.Fatalf("render:\n%s\nwant:\n%s", got, want)
	}
	parsed, err := parseLock([]byte(got))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Snapshot != l.Snapshot || parsed.Base != l.Base || len(parsed.Entries) != 2 ||
		parsed.Entries[0].Package != "ffmpeg" || parsed.Entries[1].Size != 9 {
		t.Fatalf("parsed = %+v", parsed)
	}
	if v, ok := parsed.version("ffmpeg"); !ok || v != "7:7.1.5-0+deb13u1" {
		t.Fatalf("version(ffmpeg) = %q, %v", v, ok)
	}
}

func TestLockRefusesAMalformedFile(t *testing.T) {
	sum := strings.Repeat("c", 64)
	head := "# snapshot 20261116T000000Z\n# base docker.io/library/debian@sha256:" + strings.Repeat("b", 64) + "\n"
	row := func(pkg string) string { return pkg + "\t1\thttps://deb.invalid/x.deb\t" + sum + "\t7\n" }
	for name, data := range map[string]string{
		"no snapshot":  "# base docker.io/library/debian@sha256:" + strings.Repeat("b", 64) + "\n" + row("a"),
		"no base":      "# snapshot 20261116T000000Z\n" + row("a"),
		"bad snapshot": "# snapshot yesterday\n# base docker.io/library/debian@sha256:" + strings.Repeat("b", 64) + "\n" + row("a"),
		"base by tag":  "# snapshot 20261116T000000Z\n# base docker.io/library/debian:trixie\n" + row("a"),
		"few columns":  head + "a\t1\thttps://deb.invalid/x.deb\t" + sum + "\n",
		"short hash":   head + "a\t1\thttps://deb.invalid/x.deb\tabc\t7\n",
		"zero size":    head + "a\t1\thttps://deb.invalid/x.deb\t" + sum + "\t0\n",
		"unsorted":     head + row("b") + row("a"),
		"duplicate":    head + row("a") + row("a"),
		"plain http":   head + "a\t1\thttp://deb.invalid/x.deb\t" + sum + "\t7\n",
		"no packages":  head,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseLock([]byte(data)); !errors.Is(err, errBadLock) {
				t.Fatalf("parseLock = %v, want errBadLock", err)
			}
		})
	}
}

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.0", "1.0", 0},
		{"1.0", "1.1", -1},
		{"1.10", "1.9", 1},
		{"1:1.0", "2.0", 1},
		{"7:7.1.5-0+deb13u1", "7:7.1.5-0", 1},
		{"1.0~rc1", "1.0", -1},
		{"1.0~rc1-1", "1.0~rc1-1+b1", -1},
		{"1.0-1", "1.0-1~bpo13+1", 1},
		{"1.0a", "1.0+", -1},
		{"2.41-12", "2.41-12+deb13u1", -1},
	} {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
		if got := compareVersions(c.b, c.a); got != -c.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", c.b, c.a, got, -c.want)
		}
	}
}

const packagesFixture = `Package: ffmpeg
Version: 7:7.1.5-0+deb13u1
Architecture: arm64
Pre-Depends: libpre1
Depends: libavcodec61 (>= 7:7.1), missing-first | libalt1, virtual-gl, libloop-a, libbase1, libtoonew (>= 2) | libfallback1
Recommends: recommended-pkg
Suggests: suggested-pkg
Filename: pool/main/f/ffmpeg/ffmpeg_7.1.5-0+deb13u1_arm64.deb
Size: 100
SHA256: 0000000000000000000000000000000000000000000000000000000000000001

Package: libavcodec61
Version: 7:7.1.5-0+deb13u1
Architecture: arm64
Filename: pool/main/f/ffmpeg/libavcodec61.deb
Size: 101
SHA256: 0000000000000000000000000000000000000000000000000000000000000002

Package: libpre1
Version: 1.0-1
Architecture: arm64
Filename: pool/main/libp/libpre1.deb
Size: 102
SHA256: 0000000000000000000000000000000000000000000000000000000000000003

Package: libalt1
Version: 1.0-1
Architecture: arm64
Filename: pool/main/liba/libalt1.deb
Size: 103
SHA256: 0000000000000000000000000000000000000000000000000000000000000004

Package: zz-provider
Version: 1.0-1
Architecture: arm64
Provides: virtual-gl (= 1.0)
Filename: pool/main/z/zz-provider.deb
Size: 104
SHA256: 0000000000000000000000000000000000000000000000000000000000000005

Package: aa-provider
Version: 1.0-1
Architecture: arm64
Provides: other-name, virtual-gl
Filename: pool/main/a/aa-provider.deb
Size: 105
SHA256: 0000000000000000000000000000000000000000000000000000000000000006

Package: libloop-a
Version: 1.0-1
Architecture: arm64
Depends: libloop-b
Filename: pool/main/libl/libloop-a.deb
Size: 106
SHA256: 0000000000000000000000000000000000000000000000000000000000000007

Package: libloop-b
Version: 1.0-1
Architecture: arm64
Depends: libloop-a:any
Filename: pool/main/libl/libloop-b.deb
Size: 107
SHA256: 0000000000000000000000000000000000000000000000000000000000000008

Package: libbase1
Version: 2.0-1
Architecture: arm64
Filename: pool/main/libb/libbase1.deb
Size: 108
SHA256: 0000000000000000000000000000000000000000000000000000000000000009

Package: libtoonew
Version: 1.0-1
Architecture: arm64
Filename: pool/main/libt/libtoonew.deb
Size: 109
SHA256: 000000000000000000000000000000000000000000000000000000000000000a

Package: libfallback1
Version: 1.0-1
Architecture: arm64
Filename: pool/main/libf/libfallback1.deb
Size: 110
SHA256: 000000000000000000000000000000000000000000000000000000000000000b

Package: recommended-pkg
Version: 1.0-1
Architecture: arm64
Filename: pool/main/r/recommended.deb
Size: 111
SHA256: 000000000000000000000000000000000000000000000000000000000000000c

Package: suggested-pkg
Version: 1.0-1
Architecture: arm64
Filename: pool/main/s/suggested.deb
Size: 112
SHA256: 000000000000000000000000000000000000000000000000000000000000000d
`

func TestResolveClosure(t *testing.T) {
	index, err := parsePackages(strings.NewReader(packagesFixture), "https://snap.invalid/debian/T/")
	if err != nil {
		t.Fatal(err)
	}
	base, err := parseStatus(strings.NewReader("Package: libbase1\nStatus: install ok installed\nVersion: 2.0-1\n\nPackage: libpre1\nStatus: deinstall ok config-files\nVersion: 1.0-1\n\n"))
	if err != nil {
		t.Fatal(err)
	}
	closure, err := resolveClosure(index, base, "ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range closure {
		names = append(names, p.Name)
	}
	want := []string{"aa-provider", "ffmpeg", "libalt1", "libavcodec61", "libfallback1", "libloop-a", "libloop-b", "libpre1"}
	if !slices.Equal(names, want) {
		t.Fatalf("closure = %v\nwant      %v", names, want)
	}
	if got := closure[1].URL; got != "https://snap.invalid/debian/T/pool/main/f/ffmpeg/ffmpeg_7.1.5-0+deb13u1_arm64.deb" {
		t.Fatalf("url = %q", got)
	}
}

func TestResolveClosureTakesTheNewestAcrossSuites(t *testing.T) {
	older := "Package: ffmpeg\nVersion: 7:7.1.1-1\nArchitecture: arm64\nFilename: pool/old.deb\nSize: 1\nSHA256: " + strings.Repeat("1", 64) + "\n\n"
	newer := "Package: ffmpeg\nVersion: 7:7.1.5-0+deb13u1\nArchitecture: arm64\nFilename: pool/new.deb\nSize: 2\nSHA256: " + strings.Repeat("2", 64) + "\n\n"
	a, err := parsePackages(strings.NewReader(newer), "https://snap.invalid/security/")
	if err != nil {
		t.Fatal(err)
	}
	b, err := parsePackages(strings.NewReader(older), "https://snap.invalid/main/")
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range [][]debPackage{append(slices.Clone(a), b...), append(slices.Clone(b), a...)} {
		closure, err := resolveClosure(index, nil, "ffmpeg")
		if err != nil {
			t.Fatal(err)
		}
		if len(closure) != 1 || closure[0].Version != "7:7.1.5-0+deb13u1" {
			t.Fatalf("closure = %+v", closure)
		}
	}
}

func TestResolveClosureUpgradesAnOlderBasePackage(t *testing.T) {
	data := "Package: ffmpeg\nVersion: 2\nArchitecture: arm64\nDepends: libc6\nFilename: pool/f.deb\nSize: 1\nSHA256: " + strings.Repeat("1", 64) + "\n\n" +
		"Package: libc6\nVersion: 2.41-12+deb13u1\nArchitecture: arm64\nFilename: pool/l.deb\nSize: 1\nSHA256: " + strings.Repeat("2", 64) + "\n\n"
	index, err := parsePackages(strings.NewReader(data), "https://snap.invalid/")
	if err != nil {
		t.Fatal(err)
	}
	closure, err := resolveClosure(index, map[string]string{"libc6": "2.41-12"}, "ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	if len(closure) != 2 || closure[1].Name != "libc6" {
		t.Fatalf("closure = %+v, want libc6 upgraded over the base", closure)
	}
}

func TestResolveClosureRefusesAnUnresolvedDependency(t *testing.T) {
	data := "Package: ffmpeg\nVersion: 1\nArchitecture: arm64\nDepends: libgone1 | libgone2 (>= 3)\nFilename: pool/f.deb\nSize: 1\nSHA256: " + strings.Repeat("1", 64) + "\n\n"
	index, err := parsePackages(strings.NewReader(data), "https://snap.invalid/")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolveClosure(index, nil, "ffmpeg"); !errors.Is(err, errUnresolved) {
		t.Fatalf("resolveClosure = %v, want errUnresolved", err)
	}
	if _, err := resolveClosure(index, nil, "not-a-package"); !errors.Is(err, errUnresolved) {
		t.Fatalf("resolveClosure(no root) = %v, want errUnresolved", err)
	}
}

// fakeRegistry is a registry v2 on 127.0.0.1, for pulls and pushes.
type fakeRegistry struct {
	mu         sync.Mutex
	blobs      map[string][]byte
	manifests  map[string][]byte
	uploads    map[string][]byte
	puts       []string
	password   string
	tamper     bool
	failDigest bool                      // a manifest read by digest answers 500
	redirect   string                    // every POST, PATCH and PUT is sent here instead
	location   func(stage string) string // replaces an upload's Location
	// ecr answers a blob PATCH the way Amazon ECR does: 201 Created with a
	// Location and a Range, where the OCI spec says 202 (media spike,
	// 2026-11-20).
	ecr bool
	// status replaces the success code of a stage: "start" (POST), "data"
	// (PATCH), "finish" (blob PUT) or "manifest" (manifest PUT). The stage
	// still does its work, so only the client's reading of it is tested.
	status map[string]int
	srv    *httptest.Server
}

func newFakeRegistry(t *testing.T) *fakeRegistry {
	t.Helper()
	r := &fakeRegistry{blobs: map[string][]byte{}, manifests: map[string][]byte{}, uploads: map[string][]byte{}}
	r.srv = httptest.NewServer(r)
	t.Cleanup(r.srv.Close)
	return r
}

func (r *fakeRegistry) host() string { return strings.TrimPrefix(r.srv.URL, "http://") }

func (r *fakeRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.password != "" {
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte("AWS:"+r.password))
		if req.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	if r.redirect != "" && req.Method != http.MethodGet && req.Method != http.MethodHead {
		w.Header().Set("Location", r.redirect)
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	locate := func(stage, normal string) {
		w.Header().Set("Location", normal)
		if r.location != nil {
			w.Header().Set("Location", r.location(stage))
		}
	}
	answer := func(stage string, normal int) {
		if code, ok := r.status[stage]; ok {
			normal = code
		}
		w.WriteHeader(normal)
	}
	path := strings.TrimPrefix(req.URL.Path, "/v2/engine/")
	switch {
	case strings.HasPrefix(path, "blobs/uploads/") && req.Method == http.MethodPost:
		id := strconv.Itoa(len(r.uploads) + 1)
		r.uploads[id] = nil
		locate("start", "/v2/engine/blobs/uploads/"+id+"?state=s")
		answer("start", http.StatusAccepted)
	case strings.HasPrefix(path, "blobs/uploads/") && req.Method == http.MethodPatch:
		id := strings.TrimPrefix(path, "blobs/uploads/")
		body, _ := io.ReadAll(req.Body)
		r.uploads[id] = append(r.uploads[id], body...)
		locate("data", "/v2/engine/blobs/uploads/"+id+"?state=t")
		if r.ecr {
			w.Header().Set("Range", fmt.Sprintf("0-%d", len(r.uploads[id])-1))
			answer("data", http.StatusCreated)
			return
		}
		answer("data", http.StatusAccepted)
	case strings.HasPrefix(path, "blobs/uploads/") && req.Method == http.MethodPut:
		id := strings.TrimPrefix(path, "blobs/uploads/")
		digest := req.URL.Query().Get("digest")
		if "sha256:"+digestOf(r.uploads[id]) != digest {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.blobs[digest] = r.uploads[id]
		answer("finish", http.StatusCreated)
	case strings.HasPrefix(path, "blobs/"):
		data, ok := r.blobs[strings.TrimPrefix(path, "blobs/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if req.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	case strings.HasPrefix(path, "manifests/") && req.Method == http.MethodPut:
		ref := strings.TrimPrefix(path, "manifests/")
		body, _ := io.ReadAll(req.Body)
		r.puts = append(r.puts, ref)
		r.manifests[ref] = body
		r.manifests["sha256:"+digestOf(body)] = body
		w.Header().Set("Docker-Content-Digest", "sha256:"+digestOf(body))
		answer("manifest", http.StatusCreated)
	case strings.HasPrefix(path, "manifests/sha256:") && r.failDigest:
		w.WriteHeader(http.StatusInternalServerError)
	case strings.HasPrefix(path, "manifests/"):
		data, ok := r.manifests[strings.TrimPrefix(path, "manifests/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.tamper {
			data = append(slices.Clone(data), ' ')
		}
		w.Header().Set("Content-Type", mediaTypeOCIManifest)
		w.Header().Set("Docker-Content-Digest", "sha256:"+digestOf(data))
		_, _ = w.Write(data)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// testSnapshot is long past, so a release valid at the snapshot has expired
// by any wall clock.
const testSnapshot = "20200115T000000Z"

var signingKeys = sync.OnceValues(func() (*openpgp.Entity, *openpgp.Entity) {
	make := func(name string) *openpgp.Entity {
		key, err := openpgp.NewEntity(name, "", name+"@example.invalid", &packet.Config{RSABits: 2048})
		if err != nil {
			panic(err)
		}
		return key
	}
	return make("archive"), make("stranger")
})

func clearsigned(t *testing.T, key *openpgp.Entity, text string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := clearsign.Encode(&buf, key.PrivateKey, &packet.Config{DefaultHash: crypto.SHA256})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, text); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func releaseText(codename, date, until string, index []byte) string {
	text := "Origin: Debian\nCodename: " + codename + "\nDate: " + date + "\n"
	if until != "" {
		text += "Valid-Until: " + until + "\n"
	}
	return text + fmt.Sprintf("SHA256:\n %s %d %s\n", digestOf(index), len(index), packagesIndex)
}

const (
	testReleaseDate  = "Wed, 01 Jan 2020 00:00:00 UTC"
	testReleaseUntil = "Wed, 22 Jan 2020 00:00:00 UTC"
)

// signedArchive is a snapshot.debian.org on 127.0.0.1, with a base image in
// a fake registry.
type signedArchive struct {
	files   map[string][]byte
	hits    atomic.Int32
	url     string
	keyring string
	base    string
	index   []byte // trixie's Packages.xz
}

const (
	trixieRelease = "/debian/" + testSnapshot + "/dists/trixie/InRelease"
	trixieIndex   = "/debian/" + testSnapshot + "/dists/trixie/" + packagesIndex
)

func newSignedArchive(t *testing.T) *signedArchive {
	t.Helper()
	requireXZ(t)
	requireGPGV(t)
	reg := newFakeRegistry(t)
	status := "Package: libbase1\nStatus: install ok installed\nVersion: 2.0-1\n\n"
	layer := gzipBytes(t, tarBytes(t, []fx{dir("var/"), dir("var/lib/"), dir("var/lib/dpkg/"), file("var/lib/dpkg/status", []byte(status))}))
	config := []byte(`{"architecture":"arm64","os":"linux","rootfs":{"type":"layers","diff_ids":["sha256:` + strings.Repeat("d", 64) + `"]}}`)
	reg.blobs["sha256:"+digestOf(layer)] = layer
	reg.blobs["sha256:"+digestOf(config)] = config
	manifest := mustJSON(t, map[string]any{
		"schemaVersion": 2, "mediaType": mediaTypeOCIManifest,
		"config": map[string]any{"mediaType": mediaTypeOCIConfig, "digest": "sha256:" + digestOf(config), "size": len(config)},
		"layers": []any{map[string]any{"mediaType": mediaTypeOCILayer, "digest": "sha256:" + digestOf(layer), "size": len(layer)}},
	})
	index := mustJSON(t, map[string]any{
		"schemaVersion": 2, "mediaType": mediaTypeOCIIndex,
		"manifests": []any{map[string]any{"mediaType": mediaTypeOCIManifest, "digest": "sha256:" + digestOf(manifest), "size": len(manifest), "platform": map[string]any{"architecture": "arm64", "os": "linux"}}},
	})
	reg.manifests["sha256:"+digestOf(manifest)] = manifest
	reg.manifests["sha256:"+digestOf(index)] = index

	key, _ := signingKeys()
	var ring bytes.Buffer
	if err := key.Serialize(&ring); err != nil {
		t.Fatal(err)
	}
	a := &signedArchive{files: map[string][]byte{}, base: reg.host() + "/engine@sha256:" + digestOf(index)}
	a.keyring = filepath.Join(t.TempDir(), "archive.gpg")
	if err := os.WriteFile(a.keyring, ring.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct{ archive, suite, packages string }{
		{"debian", "trixie", "Package: ffmpeg\nVersion: 1\nArchitecture: arm64\nDepends: libbase1\nFilename: pool/main/f/ffmpeg.deb\nSize: 3\nSHA256: " + strings.Repeat("1", 64) + "\n\nPackage: libbase1\nVersion: 2.0-1\nArchitecture: arm64\nFilename: pool/main/l/libbase1.deb\nSize: 4\nSHA256: " + strings.Repeat("2", 64) + "\n\n"},
		{"debian", "trixie-updates", ""},
		{"debian-security", "trixie-security", "Package: ffmpeg\nVersion: 2\nArchitecture: arm64\nDepends: libbase1\nFilename: pool/updates/main/f/ffmpeg.deb\nSize: 5\nSHA256: " + strings.Repeat("3", 64) + "\n\n"},
	} {
		compressed := xzBytes(t, []byte(s.packages))
		root := "/" + s.archive + "/" + testSnapshot + "/dists/" + s.suite + "/"
		a.files[root+packagesIndex] = compressed
		a.files[root+"InRelease"] = clearsigned(t, key, releaseText(s.suite, testReleaseDate, testReleaseUntil, compressed))
		if s.suite == "trixie" {
			a.index = compressed
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		a.hits.Add(1)
		body, ok := a.files[req.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	a.url = srv.URL
	return a
}

func (a *signedArchive) options(out string) lockOptions {
	return lockOptions{Snapshot: testSnapshot, Base: a.base, Out: out, Keyring: a.keyring, Archive: a.url}
}

func TestLockCommandEndToEnd(t *testing.T) {
	a := newSignedArchive(t)
	out := filepath.Join(t.TempDir(), "debs.lock")
	if err := writeLock(t.Context(), a.options(out)); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := "# snapshot " + testSnapshot + "\n# base " + a.base + "\n" +
		"ffmpeg\t2\t" + a.url + "/debian-security/" + testSnapshot + "/pool/updates/main/f/ffmpeg.deb\t" + strings.Repeat("3", 64) + "\t5\n"
	if string(data) != want {
		t.Fatalf("lock:\n%s\nwant:\n%s", data, want)
	}
}

// TestLockRefusesAnUnauthenticatedIndex: nothing reaches the package
// resolver unless Debian's keys vouch for the release and the release for
// the index's exact bytes.
func TestLockRefusesAnUnauthenticatedIndex(t *testing.T) {
	key, stranger := signingKeys()
	signed := func(a *signedArchive, text string) { a.files[trixieRelease] = clearsigned(t, key, text) }
	for name, c := range map[string]struct {
		mutate func(a *signedArchive)
		want   error
	}{
		"a changed release": {func(a *signedArchive) {
			a.files[trixieRelease] = bytes.Replace(a.files[trixieRelease], []byte("Origin: Debian"), []byte("Origin: Debiam"), 1)
		}, errBadRelease},
		"another key's signature": {func(a *signedArchive) {
			a.files[trixieRelease] = clearsigned(t, stranger, releaseText("trixie", testReleaseDate, testReleaseUntil, a.index))
		}, errBadRelease},
		"no signature": {func(a *signedArchive) {
			a.files[trixieRelease] = []byte(releaseText("trixie", testReleaseDate, testReleaseUntil, a.index))
		}, errBadRelease},
		"text before the signed message": {func(a *signedArchive) {
			a.files[trixieRelease] = append([]byte("Codename: trixie\n\n"), a.files[trixieRelease]...)
		}, errBadRelease},
		"text after the signature": {func(a *signedArchive) {
			a.files[trixieRelease] = append(slices.Clone(a.files[trixieRelease]), []byte("Codename: trixie\n")...)
		}, errBadRelease},
		"another suite's release": {func(a *signedArchive) {
			signed(a, releaseText("bookworm", testReleaseDate, testReleaseUntil, a.index))
		}, errBadRelease},
		"expired at the snapshot": {func(a *signedArchive) {
			signed(a, releaseText("trixie", testReleaseDate, "Fri, 10 Jan 2020 00:00:00 UTC", a.index))
		}, errBadRelease},
		"dated after the snapshot": {func(a *signedArchive) {
			signed(a, releaseText("trixie", "Mon, 20 Jan 2020 00:00:00 UTC", testReleaseUntil, a.index))
		}, errBadRelease},
		"a release that omits the index": {func(a *signedArchive) {
			signed(a, "Origin: Debian\nCodename: trixie\nDate: "+testReleaseDate+"\nSHA256:\n "+strings.Repeat("a", 64)+" 1 other/Packages.xz\n")
		}, errBadRelease},
		"a substituted index of the same size": {func(a *signedArchive) {
			forged := slices.Clone(a.index)
			forged[len(forged)/2] ^= 0xff
			a.files[trixieIndex] = forged
		}, errBadHash},
		"an index of another size": {func(a *signedArchive) {
			a.files[trixieIndex] = append(slices.Clone(a.index), 0)
		}, errBadHash},
	} {
		t.Run(name, func(t *testing.T) {
			a := newSignedArchive(t)
			c.mutate(a)
			out := filepath.Join(t.TempDir(), "debs.lock")
			if err := writeLock(t.Context(), a.options(out)); !errors.Is(err, c.want) {
				t.Fatalf("writeLock = %v, want %v", err, c.want)
			}
			if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a refused run wrote the lock")
			}
		})
	}
}

// TestLockAcceptsAReleaseWithNoExpiry: Debian's stable suite has no
// Valid-Until. TestLockCommandEndToEnd covers one that expired in 2020,
// long before today but after its snapshot.
func TestLockAcceptsAReleaseWithNoExpiry(t *testing.T) {
	key, _ := signingKeys()
	a := newSignedArchive(t)
	a.files[trixieRelease] = clearsigned(t, key, releaseText("trixie", testReleaseDate, "", a.index))
	if err := writeLock(t.Context(), a.options(filepath.Join(t.TempDir(), "debs.lock"))); err != nil {
		t.Fatal(err)
	}
}

// TestCheckGPGVStatus: Debian signs with several keys. One key we do not
// hold is normal; one signature that fails is not.
func TestCheckGPGVStatus(t *testing.T) {
	const good = "[GNUPG:] GOODSIG AAAA Debian\n[GNUPG:] VALIDSIG BBBB 2026-11-16\n"
	for name, c := range map[string]struct {
		status string
		ok     bool
	}{
		"one good signature":          {good, true},
		"a good one and an unknown":   {"[GNUPG:] ERRSIG CCCC 1 8 01 0 9\n[GNUPG:] NO_PUBKEY CCCC\n" + good, true},
		"a good one and a bad one":    {good + "[GNUPG:] BADSIG DDDD Debian\n", false},
		"only an unknown key":         {"[GNUPG:] ERRSIG CCCC 1 8 01 0 9\n[GNUPG:] NO_PUBKEY CCCC\n", false},
		"an expired key":              {"[GNUPG:] EXPKEYSIG AAAA Debian\n[GNUPG:] VALIDSIG BBBB 2026-11-16\n", false},
		"a revoked key":               {"[GNUPG:] REVKEYSIG AAAA Debian\n[GNUPG:] VALIDSIG BBBB 2026-11-16\n", false},
		"good without a valid line":   {"[GNUPG:] GOODSIG AAAA Debian\n", false},
		"nothing":                     {"", false},
		"a status word in other text": {"GOODSIG AAAA\nVALIDSIG BBBB\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkGPGVStatus([]byte(c.status))
			if c.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !c.ok && !errors.Is(err, errBadRelease) {
				t.Fatalf("checkGPGVStatus = %v, want errBadRelease", err)
			}
		})
	}
}

func TestLockRefusesToRunWithoutGPGV(t *testing.T) {
	a := newSignedArchive(t)
	t.Setenv("PATH", t.TempDir())
	out := filepath.Join(t.TempDir(), "debs.lock")
	if err := writeLock(t.Context(), a.options(out)); !errors.Is(err, errNoGPGV) {
		t.Fatalf("writeLock = %v, want errNoGPGV", err)
	}
	if got := a.hits.Load(); got != 0 {
		t.Fatalf("the archive saw %d requests", got)
	}
}

func TestLockRefusesToRunWithoutAKeyring(t *testing.T) {
	requireGPGV(t)
	a := newSignedArchive(t)
	o := a.options(filepath.Join(t.TempDir(), "debs.lock"))
	for _, keyring := range []string{"", filepath.Join(t.TempDir(), "absent.gpg")} {
		o.Keyring = keyring
		if err := writeLock(t.Context(), o); !errors.Is(err, errBadLock) {
			t.Fatalf("writeLock(keyring %q) = %v, want errBadLock", keyring, err)
		}
	}
	if got := a.hits.Load(); got != 0 {
		t.Fatalf("the archive saw %d requests", got)
	}
}

// TestRegistryAnswersAnAnonymousChallenge: Docker Hub answers a first pull
// 401 and names the token service to ask.
func TestRegistryAnswersAnAnonymousChallenge(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/token":
			if req.URL.Query().Get("service") != "registry.test" || req.URL.Query().Get("scope") != "repository:engine:pull" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"token":"anon-token"}`))
		case req.Header.Get("Authorization") == "Bearer anon-token":
			_, _ = w.Write([]byte("manifest"))
		default:
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="registry.test",scope="repository:engine:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()
	reg := &registry{base: srv.URL, repo: "engine"}
	body, err := reg.get(t.Context(), "manifests/x")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil || string(data) != "manifest" {
		t.Fatalf("body = %q, %v", data, err)
	}
}

func requireXZ(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("xz"); err != nil {
		t.Skip("skipped: xz is not installed here (real image builds still need it)")
	}
}

func requireGPGV(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("gpgv"); err != nil {
		t.Skip("skipped: gpgv is not installed here (mediaimage lock still needs it)")
	}
}

func xzBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	cmd := exec.Command("xz", "-c")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if err != nil {
		t.Errorf("xz: %v", err)
	}
	return out
}

func TestBuildIsDeterministic(t *testing.T) {
	f := newFixture(t)
	first := f.build(t)
	second := filepath.Join(t.TempDir(), "again")
	o := f.options()
	o.Out = second
	again, err := buildImage(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if first != again {
		t.Fatalf("image info differs: %+v and %+v", first, again)
	}
	if want := treeDigests(t, f.out); !equalMaps(want, treeDigests(t, second)) {
		t.Fatalf("the two layouts differ:\n%v\n%v", want, treeDigests(t, second))
	}
	o.Created = "2026-11-17T10:00:00Z"
	o.Out = filepath.Join(t.TempDir(), "later")
	later, err := buildImage(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if later.Digest == first.Digest {
		t.Fatal("a different --created gave the same digest")
	}
}

func treeDigests(t *testing.T, root string) map[string]string {
	t.Helper()
	sums := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		sums[rel] = digestOf(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sums
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestBuildRefusesABadDebHash(t *testing.T) {
	t.Run("a cached deb that is not the locked one", func(t *testing.T) {
		f := newFixture(t)
		l := f.write(t)
		if err := os.WriteFile(filepath.Join(f.cache, "blobs", "sha256", l.Entries[0].SHA256), []byte("not the deb"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := buildImage(t.Context(), f.options()); !errors.Is(err, errBadHash) {
			t.Fatalf("build = %v, want errBadHash", err)
		}
		if _, err := os.Stat(f.out); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a refused build left %s", f.out)
		}
	})
	t.Run("a download that is not the locked one", func(t *testing.T) {
		f := newFixture(t)
		l := f.write(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(make([]byte, l.Entries[0].Size))
		}))
		defer srv.Close()
		l.Entries[0].URL = srv.URL + "/ffmpeg.deb"
		path := filepath.Join(f.cache, "blobs", "sha256", l.Entries[0].SHA256)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.lock, l.render(), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := buildImage(t.Context(), f.options()); !errors.Is(err, errBadHash) {
			t.Fatalf("build = %v, want errBadHash", err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("the bad download stayed in the cache")
		}
	})
	t.Run("a base layer that is not the pinned one", func(t *testing.T) {
		f := newFixture(t)
		f.write(t)
		m := baseManifest(t, f)
		if err := os.WriteFile(blobPath(f.cache, m.Layers[0].Digest), []byte("tampered"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := buildImage(t.Context(), f.options()); !errors.Is(err, errBadHash) {
			t.Fatalf("build = %v, want errBadHash", err)
		}
	})
}

func baseManifest(t *testing.T, f *fixture) ociManifest {
	t.Helper()
	data, err := os.ReadFile(f.lock)
	if err != nil {
		t.Fatal(err)
	}
	l, err := parseLock(data)
	if err != nil {
		t.Fatal(err)
	}
	_, digest, _ := strings.Cut(l.Base, "@")
	var index ociIndex
	readJSONFile(t, blobPath(f.cache, digest), &index)
	var m ociManifest
	readJSONFile(t, blobPath(f.cache, index.Manifests[1].Digest), &m)
	return m
}

func TestImageConfig(t *testing.T) {
	f := newFixture(t)
	l := f.write(t)
	info, err := buildImage(t.Context(), f.options())
	if err != nil {
		t.Fatal(err)
	}
	m, c := readLayout(t, f.out)
	if c.Architecture != "arm64" || c.OS != "linux" {
		t.Fatalf("platform = %s/%s", c.OS, c.Architecture)
	}
	if !slices.Equal(c.Config.Entrypoint, []string{media.EngineEntryPoint}) {
		t.Fatalf("entrypoint = %v", c.Config.Entrypoint)
	}
	if len(c.Config.Cmd) != 0 {
		t.Fatalf("cmd = %v, want the base's dropped", c.Config.Cmd)
	}
	if c.Config.User != "65534:65534" {
		t.Fatalf("user = %q", c.Config.User)
	}
	if _, ok := c.Config.Volumes["/scratch"]; !ok || len(c.Config.Volumes) != 1 {
		t.Fatalf("volumes = %v", c.Config.Volumes)
	}
	if !slices.Contains(c.Config.Env, "PATH=/usr/local/bin:/usr/bin") {
		t.Fatalf("env = %v, want the base's PATH", c.Config.Env)
	}
	wantLabels := map[string]string{
		"org.opencontainers.image.created": testCreated,
		"io.carlosframework.ffmpeg":        "7:7.1.5-0+deb13u1",
		"io.carlosframework.debs-lock":     digestOf(l.render()),
	}
	if !equalMaps(c.Config.Labels, wantLabels) {
		t.Fatalf("labels = %v\nwant %v", c.Config.Labels, wantLabels)
	}
	if len(c.RootFS.DiffIDs) != len(m.Layers) {
		t.Fatalf("%d diff ids for %d layers", len(c.RootFS.DiffIDs), len(m.Layers))
	}
	for i, l := range m.Layers {
		blob, err := os.ReadFile(blobPath(f.out, l.Digest))
		if err != nil {
			t.Fatal(err)
		}
		gz, err := gzip.NewReader(bytes.NewReader(blob))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(gz)
		if err != nil {
			t.Fatal(err)
		}
		if got := "sha256:" + digestOf(raw); got != c.RootFS.DiffIDs[i] {
			t.Fatalf("layer %d diff id = %s, config says %s", i, got, c.RootFS.DiffIDs[i])
		}
		if l.MediaType != mediaTypeOCILayer {
			t.Fatalf("layer %d media type = %s", i, l.MediaType)
		}
	}

	debs, top := builtEntries(t, f.out)
	scratch, ok := top["scratch/"]
	if !ok {
		t.Fatalf("no scratch entry in %v", top)
	}
	if scratch.hdr.Typeflag != tar.TypeDir || scratch.hdr.Uid != 65534 || scratch.hdr.Gid != 65534 || scratch.hdr.Mode != 0o700 {
		t.Fatalf("scratch = type %c uid %d gid %d mode %o", scratch.hdr.Typeflag, scratch.hdr.Uid, scratch.hdr.Gid, scratch.hdr.Mode)
	}
	binary, ok := top["usr/local/bin/carlos-media"]
	if !ok {
		t.Fatalf("no binary entry in %v", top)
	}
	if binary.hdr.Mode != 0o755 || binary.hdr.Uid != 0 || binary.hdr.Gid != 0 {
		t.Fatalf("binary = mode %o uid %d gid %d", binary.hdr.Mode, binary.hdr.Uid, binary.hdr.Gid)
	}
	want, err := os.ReadFile(f.binary)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(binary.body, want) {
		t.Fatal("the layer's binary is not the given binary")
	}
	for name, e := range debs {
		if e.hdr.Uid != 0 || e.hdr.Gid != 0 || e.hdr.Uname != "" || e.hdr.Gname != "" {
			t.Fatalf("%s is owned %d:%d %q:%q", name, e.hdr.Uid, e.hdr.Gid, e.hdr.Uname, e.hdr.Gname)
		}
		if got := e.hdr.ModTime.UTC().Format("2006-01-02T15:04:05Z"); got != testCreated {
			t.Fatalf("%s mtime = %s", name, got)
		}
	}
	m2, _ := readLayout(t, f.out)
	var ordered []string
	for _, e := range readLayer(t, f.out, m2.Layers[1].Digest) {
		ordered = append(ordered, e.hdr.Name)
	}
	if !slices.IsSorted(ordered) {
		t.Fatalf("deb layer is not sorted: %v", ordered)
	}

	var saved media.ImageInfo
	readJSONFile(t, filepath.Join(f.out, "image.json"), &saved)
	if saved != info || saved.BuiltAt != testCreated || saved.FFmpeg != "7:7.1.5-0+deb13u1" {
		t.Fatalf("image.json = %+v, build said %+v", saved, info)
	}
	var index ociIndex
	readJSONFile(t, filepath.Join(f.out, "index.json"), &index)
	if saved.Digest != index.Manifests[0].Digest {
		t.Fatalf("image.json digest %s, index %s", saved.Digest, index.Manifests[0].Digest)
	}
	var layout map[string]string
	readJSONFile(t, filepath.Join(f.out, "oci-layout"), &layout)
	if layout["imageLayoutVersion"] != "1.0.0" {
		t.Fatalf("oci-layout = %v", layout)
	}
}

// TestBuildReplacesOnlyALayout: --out may name an earlier build, never a
// directory that holds something else.
func TestBuildReplacesOnlyALayout(t *testing.T) {
	f := newFixture(t)
	f.build(t)
	stale := filepath.Join(f.out, "stale")
	if err := os.WriteFile(stale, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := buildImage(t.Context(), f.options()); err != nil {
		t.Fatalf("a rebuild over a layout: %v", err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the rebuild kept a file of the old layout")
	}

	o := f.options()
	o.Out = t.TempDir()
	keep := filepath.Join(o.Out, "precious")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := buildImage(t.Context(), o); err == nil {
		t.Fatal("a build replaced a directory that is not a layout")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("the directory lost its file: %v", err)
	}
}

func TestBuildRefusesABadCreatedTime(t *testing.T) {
	f := newFixture(t)
	f.write(t)
	o := f.options()
	o.Created = "yesterday"
	if _, err := buildImage(t.Context(), o); err == nil {
		t.Fatal("a build with no valid --created succeeded")
	}
}

func TestBuildMovesMergedUsrEntries(t *testing.T) {
	f := newFixture(t)
	f.debs["libmoved"] = []fx{
		dir("./bin/"), dir("./sbin/"), dir("./lib64/"),
		file("./bin/tool", []byte("tool")),
		file("./sbin/admin", []byte("admin")),
		file("./lib64/extra", []byte("extra")),
		// A relative link that must keep pointing at the same file once
		// its own directory moved.
		symlink("./bin/tool-link", "../usr/share/tool/real"),
		// An alias of the file's own merged path, which would loop.
		file("./usr/bin/same", []byte("same")),
		symlink("./bin/same", "/usr/bin/same"),
	}
	f.build(t)
	debs, _ := builtEntries(t, f.out)
	for _, name := range []string{"usr/bin/tool", "usr/sbin/admin", "usr/lib64/extra", multiarch + "libavcodec.so.61.19.101"} {
		if _, ok := debs[name]; !ok {
			t.Errorf("no %s in the layer", name)
		}
	}
	for name := range debs {
		first, _, _ := strings.Cut(name, "/")
		if first == "bin" || first == "sbin" || strings.HasPrefix(first, "lib") {
			t.Errorf("%s stayed outside /usr", name)
		}
	}
	if got := debs["usr/bin/tool-link"].hdr.Linkname; got != "../share/tool/real" {
		t.Errorf("moved link points at %q, want ../share/tool/real", got)
	}
	if e := debs["usr/bin/same"]; e.hdr.Typeflag != tar.TypeReg || string(e.body) != "same" {
		t.Errorf("usr/bin/same = type %c %q, want the file and not its alias", e.hdr.Typeflag, e.body)
	}
}

func TestBuildNeverWritesADirectoryOverABaseSymlink(t *testing.T) {
	f := newFixture(t)
	f.base = append(f.base, dir("usr/share/real/"), symlink("usr/share/alias", "real"))
	f.debs["libdirs"] = []fx{
		dir("./lib/"), dir("./bin/"), dir("./usr/share/alias/"),
		file("./usr/share/alias/data", []byte("data")),
	}
	f.build(t)
	debs, _ := builtEntries(t, f.out)
	for name, e := range debs {
		if e.hdr.Typeflag != tar.TypeDir {
			continue
		}
		clean := strings.TrimSuffix(name, "/")
		if slices.Contains([]string{"bin", "lib", "sbin", "usr/lib", "usr/bin", "usr/share/alias"}, clean) {
			t.Errorf("the layer holds a directory entry for %s", name)
		}
	}
	if _, ok := debs["usr/share/real/data"]; !ok {
		t.Error("a file under a base symlink did not follow it")
	}
	if _, ok := debs["usr/share/alias/data"]; ok {
		t.Error("a file was written through the alias path")
	}
}

// TestImageHoldsNoPrivilegedPaths: setuid and setgid are gone from the
// image as it runs, in the base's files as well as the packages'.
func TestImageHoldsNoPrivilegedPaths(t *testing.T) {
	f := newFixture(t)
	su := arm(t, "libc.so.6")
	f.base = append(f.base,
		fx{name: "usr/bin/su", typ: tar.TypeReg, mode: 0o4755, body: su},
		fx{name: "usr/bin/su-alias", typ: tar.TypeLink, mode: 0o4755, link: "usr/bin/su"},
		fx{name: "usr/bin/chage", typ: tar.TypeReg, mode: 0o2755, body: []byte("chage")},
		fx{name: "var/mail/", typ: tar.TypeDir, mode: 0o2775},
		fx{name: "tmp/", typ: tar.TypeDir, mode: 0o1777},
	)
	f.debs["libsetuid"] = []fx{{name: "./usr/bin/from-a-package", typ: tar.TypeReg, mode: 0o6755, body: []byte("pkg")}}
	f.build(t)
	debs, top := builtEntries(t, f.out)
	for name, want := range map[string]int64{"usr/bin/su": 0o755, "usr/bin/su-alias": 0o755, "usr/bin/chage": 0o755, "var/mail/": 0o775} {
		e, ok := top[name]
		if !ok {
			t.Errorf("%s has no unprivileged copy", name)
			continue
		}
		if e.hdr.Mode != want || e.hdr.Uid != 1000 || e.hdr.Gid != 1000 {
			t.Errorf("%s = mode %o owner %d:%d", name, e.hdr.Mode, e.hdr.Uid, e.hdr.Gid)
		}
	}
	if !bytes.Equal(top["usr/bin/su"].body, su) {
		t.Error("the copy of su does not hold su's bytes")
	}
	if e := debs["usr/bin/from-a-package"]; e.hdr.Mode != 0o755 {
		t.Errorf("the package's file has mode %o", e.hdr.Mode)
	}
	if _, ok := top["tmp/"]; ok {
		t.Error("the sticky /tmp was rewritten")
	}
}

func TestCheckImageRefusesAPrivilegedPath(t *testing.T) {
	for name, n := range map[string]*node{
		"setuid file": {kind: kindFile, mode: 0o4755},
		"setgid file": {kind: kindFile, mode: 0o2755},
		"setgid dir":  {kind: kindDir, mode: 0o2775},
	} {
		root := newTree()
		root.nodes["usr/bin/left-behind"] = n
		if err := checkImage(root); !errors.Is(err, errPrivilegedMode) {
			t.Errorf("%s: checkImage = %v, want errPrivilegedMode", name, err)
		}
	}
}

// TestStatusRecordsEveryLockedPackage: scanners and dpkg read this file to
// learn what the image holds.
func TestStatusRecordsEveryLockedPackage(t *testing.T) {
	f := newFixture(t)
	f.debs["libc6"] = []fx{file("./usr/share/doc/libc6/copyright", []byte("c"))}
	for i, entry := range f.base {
		if entry.name == "var/lib/dpkg/status" {
			f.base[i].body = []byte("Package: libc6\nStatus: install ok installed\nArchitecture: arm64\nVersion: 2.41-12\n\n" +
				"Package: base-files\nStatus: install ok installed\nArchitecture: arm64\nVersion: 13.8\n\n")
		}
	}
	l := f.write(t)
	if _, err := buildImage(t.Context(), f.options()); err != nil {
		t.Fatal(err)
	}
	debs, _ := builtEntries(t, f.out)
	text := string(debs["var/lib/dpkg/status"].body)
	installed, err := parseStatus(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range l.Entries {
		if installed[e.Package] != e.Version {
			t.Errorf("%s is recorded at %q, want %q", e.Package, installed[e.Package], e.Version)
		}
		for _, field := range []string{"Package: " + e.Package + "\nStatus: install ok installed\n", "Source: src-" + e.Package + "\n"} {
			if !strings.Contains(text, field) {
				t.Errorf("no %q in the status file", field)
			}
		}
	}
	if !strings.Contains(text, "Architecture: arm64\nMaintainer: Debian\nDescription: a fixture\n spread over two lines\n") {
		t.Errorf("the control fields did not survive:\n%s", text)
	}
	if installed["base-files"] != "13.8" {
		t.Error("a base record that nothing replaced is gone")
	}
	if strings.Contains(text, "2.41-12") || strings.Count(text, "Package: libc6\n") != 1 {
		t.Errorf("the superseded base record survived:\n%s", text)
	}
}

func TestBuildRefusesAControlFileThatIsNotTheLockedPackage(t *testing.T) {
	for name, control := range map[string]string{
		"another package":      strings.Replace(fixtureControl("ffmpeg"), "Package: ffmpeg", "Package: evil", 1),
		"another version":      strings.Replace(fixtureControl("ffmpeg"), fixtureVersion, "1.0", 1),
		"another architecture": strings.Replace(fixtureControl("ffmpeg"), "Architecture: arm64", "Architecture: amd64", 1),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.control = map[string]string{"ffmpeg": control}
			if err := f.buildErr(t); !errors.Is(err, errBadDeb) {
				t.Fatalf("build = %v, want errBadDeb", err)
			}
		})
	}
}

func TestBuildEnforcesTheReleaseToolchain(t *testing.T) {
	f := newFixture(t)
	f.write(t)
	saved := toolchain
	t.Cleanup(func() { toolchain = saved })
	toolchain.tool = func() string { return "go1.26.9" }
	if _, err := buildImage(t.Context(), f.options()); !errors.Is(err, errToolchain) {
		t.Fatalf("a build on another Go = %v, want errToolchain", err)
	}
	toolchain.tool = saved.tool
	toolchain.binary = func(string) (string, error) { return "go1.26.11", nil }
	if _, err := buildImage(t.Context(), f.options()); !errors.Is(err, errToolchain) {
		t.Fatalf("a binary from another Go = %v, want errToolchain", err)
	}
	toolchain.binary = binaryGoVersion
	if _, err := buildImage(t.Context(), f.options()); !errors.Is(err, errToolchain) {
		t.Fatalf("a binary with no Go version = %v, want errToolchain", err)
	}
}

// TestBuildRefusesABinaryWithNoTLSRoots (branch review round 1, P1-B):
// the image has no CA bundle, so a carlos-media that embeds no roots could
// verify no transfer; the build stops before writing anything.
func TestBuildRefusesABinaryWithNoTLSRoots(t *testing.T) {
	f := newFixture(t)
	f.write(t)
	t.Cleanup(func() { binaryRoots = func(string) error { return nil } })
	binaryRoots = binaryEmbedsRoots
	if _, err := buildImage(t.Context(), f.options()); !errors.Is(err, errNoTLSRoots) {
		t.Fatalf("a binary with no Go build record = %v, want errNoTLSRoots", err)
	}
	if _, err := os.Stat(f.out); !os.IsNotExist(err) {
		t.Fatalf("a refused build left %s: %v", f.out, err)
	}
}

// TestCarlosMediaEmbedsTLSRoots reads real binaries built for the engine
// (linux/arm64, as make media-image-binary builds carlos-media):
// carlos-media is accepted; rootfswitness, which links another module
// (golang.org/x/sys) and no roots, is refused.
func TestCarlosMediaEmbedsTLSRoots(t *testing.T) {
	if testing.Short() {
		t.Skip("skipped in -short: it cross-compiles two commands")
	}
	build := func(pkg string) string {
		out := filepath.Join(t.TempDir(), filepath.Base(pkg))
		cmd := exec.Command("go", "build", "-o", out, pkg)
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
		if log, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", pkg, err, log)
		}
		return out
	}
	if err := binaryEmbedsRoots(build("../carlos-media")); err != nil {
		t.Fatalf("carlos-media: %v", err)
	}
	other := build("../rootfswitness")
	if info, err := buildinfo.ReadFile(other); err != nil || len(info.Deps) == 0 {
		t.Fatalf("rootfswitness lists no module, so refusing it proves nothing: %v", err)
	}
	if err := binaryEmbedsRoots(other); !errors.Is(err, errNoTLSRoots) {
		t.Fatalf("a binary with no roots = %v, want errNoTLSRoots", err)
	}
}

func TestBinaryGoVersionReadsARealBinary(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	got, err := binaryGoVersion(self)
	if err != nil || got != runtime.Version() {
		t.Fatalf("binaryGoVersion = %q, %v, want %q", got, err, runtime.Version())
	}
}

// TestReleaseGoVersionIsTheCIPin: one Go for CI, releases and this image.
func TestReleaseGoVersionIsTheCIPin(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".amadan", "go-toolchain.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "\nGOTOOLCHAIN="+releaseGoVersion+"+auto\n") {
		t.Fatalf("releaseGoVersion %s is not the pin in .amadan/go-toolchain.sh", releaseGoVersion)
	}
}

// TestCoreAbbrevDoesNotChangeTheBinary builds carlos-media through make
// under two core.abbrev settings and compares the bytes.
func TestCoreAbbrevDoesNotChangeTheBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("skipped in -short: it cross-compiles carlos-media")
	}
	for _, tool := range []string{"make", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("skipped: %s is not installed here", tool)
		}
	}
	root := filepath.Join("..", "..")
	env := func(abbrev string) []string {
		var out []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "MAKE") && !strings.HasPrefix(kv, "GIT_CONFIG") {
				out = append(out, kv)
			}
		}
		return append(out, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.abbrev", "GIT_CONFIG_VALUE_0="+abbrev)
	}
	short := func(abbrev string) string {
		cmd := exec.Command("git", "-C", root, "rev-parse", "--short", "HEAD")
		cmd.Env = env(abbrev)
		out, err := cmd.Output()
		if err != nil {
			t.Skipf("skipped: this is not a git checkout: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	if short("7") == short("20") {
		t.Fatal("core.abbrev did not reach git, so this test proves nothing")
	}
	build := func(abbrev string) []byte {
		out := filepath.Join(t.TempDir(), "carlos-media")
		cmd := exec.Command("make", "-C", root, "media-image-binary", "MEDIA_IMAGE_BINARY="+out)
		cmd.Env = env(abbrev)
		if log, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("make: %v\n%s", err, log)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	if !bytes.Equal(build("7"), build("20")) {
		t.Fatal("core.abbrev changed carlos-media's bytes")
	}
}

func TestBuildMaterialisesHardlinks(t *testing.T) {
	f := newFixture(t)
	f.debs["libhard"] = []fx{
		file("./usr/share/zz-target", []byte("shared")),
		{name: "./usr/share/aa-link", typ: tar.TypeLink, mode: 0o644, link: "./usr/share/zz-target"},
	}
	f.build(t)
	debs, _ := builtEntries(t, f.out)
	e, ok := debs["usr/share/aa-link"]
	if !ok || e.hdr.Typeflag != tar.TypeReg || string(e.body) != "shared" {
		t.Fatalf("aa-link = %+v, want a regular copy of its target", e)
	}
}

func TestBuildRefusesAnUnresolvedLibrary(t *testing.T) {
	cases := map[string]func(t *testing.T, f *fixture){
		"a library no package ships": func(t *testing.T, f *fixture) {
			f.debs["ffmpeg"][2].body = arm(t, "libnowhere.so.1")
		},
		"a dangling soname link": func(t *testing.T, f *fixture) {
			f.debs["libavcodec61"] = []fx{symlink("./usr/lib/aarch64-linux-gnu/libavcodec.so.61", "libavcodec.so.61.19.101")}
		},
		"a library of another architecture": func(t *testing.T, f *fixture) {
			f.debs["libavcodec61"] = []fx{file("./usr/lib/aarch64-linux-gnu/libavcodec.so.61", elfBytes(t, elf.EM_X86_64))}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			mutate(t, f)
			if err := f.buildErr(t); !errors.Is(err, errUnresolvedLibrary) {
				t.Fatalf("build = %v, want errUnresolvedLibrary", err)
			}
		})
	}
}

// TestBuildLeavesOutTheUnloadablePlugin: libcaca0's OpenGL plugin needs
// libraries the package does not depend on. Every other file stays.
func TestBuildLeavesOutTheUnloadablePlugin(t *testing.T) {
	f := newFixture(t)
	f.debs["libcaca0"] = []fx{
		file("./usr/lib/aarch64-linux-gnu/caca/libgl_plugin.so.0.0.0", arm(t, "libGLU.so.1", "libglut.so.3")),
		symlink("./usr/lib/aarch64-linux-gnu/caca/libgl_plugin.so.0", "libgl_plugin.so.0.0.0"),
		symlink("./usr/lib/aarch64-linux-gnu/caca/libgl_plugin.so", "libgl_plugin.so.0.0.0"),
		file("./usr/lib/aarch64-linux-gnu/caca/libx11_plugin.so.0.0.0", arm(t, "libc.so.6")),
	}
	f.build(t)
	debs, _ := builtEntries(t, f.out)
	for name := range debs {
		if strings.Contains(name, "libgl_plugin") {
			t.Errorf("%s is in the image", name)
		}
	}
	if _, ok := debs[multiarch+"caca/libx11_plugin.so.0.0.0"]; !ok {
		t.Error("the plugin that can load was left out")
	}
}

func TestBuildCreatesTheAlternativesLinks(t *testing.T) {
	f := newFixture(t)
	f.debs["ffmpeg"][2].body = arm(t, "libblas.so.3", "liblapack.so.3", "libavcodec.so.61", "libc.so.6")
	// Debian ships each target as a symlink to the versioned file.
	f.debs["libblas3"] = []fx{
		file("./usr/lib/aarch64-linux-gnu/blas/libblas.so.3.12.1", arm(t, "libc.so.6")),
		symlink("./usr/lib/aarch64-linux-gnu/blas/libblas.so.3", "libblas.so.3.12.1"),
	}
	f.debs["liblapack3"] = []fx{
		file("./usr/lib/aarch64-linux-gnu/lapack/liblapack.so.3.12.1", arm(t, "libblas.so.3", "libc.so.6")),
		symlink("./usr/lib/aarch64-linux-gnu/lapack/liblapack.so.3", "liblapack.so.3.12.1"),
	}
	f.build(t)
	debs, _ := builtEntries(t, f.out)
	if got := debs[multiarch+"libblas.so.3"].hdr.Linkname; got != "blas/libblas.so.3" {
		t.Errorf("libblas.so.3 -> %q", got)
	}
	if got := debs[multiarch+"liblapack.so.3"].hdr.Linkname; got != "lapack/liblapack.so.3" {
		t.Errorf("liblapack.so.3 -> %q", got)
	}
}

func TestBuildRefusesAnAlternativeWhoseTargetIsGone(t *testing.T) {
	f := newFixture(t)
	f.debs["libblas3"] = []fx{file("./usr/share/doc/libblas3/copyright", []byte("c"))}
	if err := f.buildErr(t); !errors.Is(err, errUnresolvedLibrary) {
		t.Fatalf("build = %v, want errUnresolvedLibrary", err)
	}
}

func TestBuildRefusesHostileDebEntries(t *testing.T) {
	cases := map[string]struct {
		files []fx
		want  error
	}{
		"parent traversal":           {[]fx{file("./usr/../../etc/passwd", []byte("x"))}, errBadEntry},
		"absolute path":              {[]fx{file("/etc/passwd", []byte("x"))}, errBadEntry},
		"whiteout":                   {[]fx{file("./usr/share/.wh.secret", []byte(""))}, errBadEntry},
		"opaque whiteout":            {[]fx{file("./usr/share/.wh..wh..opq", []byte(""))}, errBadEntry},
		"device node":                {[]fx{{name: "./dev/null", typ: tar.TypeChar, mode: 0o666}}, errBadEntry},
		"hardlink outside":           {[]fx{{name: "./usr/share/l", typ: tar.TypeLink, mode: 0o644, link: "./etc/shadow"}}, errBadEntry},
		"file over a base directory": {[]fx{file("./usr/share", []byte("x"))}, errConflict},
		"link over a base directory": {[]fx{symlink("./usr/local", "share")}, errConflict},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.debs["libhostile"] = c.files
			if err := f.buildErr(t); !errors.Is(err, c.want) {
				t.Fatalf("build = %v, want %v", err, c.want)
			}
		})
	}
}

func TestBuildRefusesTwoPackagesDisagreeingOnAFile(t *testing.T) {
	f := newFixture(t)
	f.debs["libone"] = []fx{file("./usr/share/clash", []byte("one"))}
	f.debs["libtwo"] = []fx{file("./usr/share/clash", []byte("two"))}
	if err := f.buildErr(t); !errors.Is(err, errConflict) {
		t.Fatalf("build = %v, want errConflict", err)
	}

	same := newFixture(t)
	same.debs["libone"] = []fx{file("./usr/share/agree", []byte("same"))}
	same.debs["libtwo"] = []fx{file("./usr/share/agree", []byte("same"))}
	same.build(t)
}

func TestBuildRefusesAnImageThatCannotRun(t *testing.T) {
	t.Run("no ffprobe", func(t *testing.T) {
		f := newFixture(t)
		f.debs["ffmpeg"] = slices.Delete(slices.Clone(f.debs["ffmpeg"]), 3, 4)
		if err := f.buildErr(t); !errors.Is(err, errMissingExecutable) {
			t.Fatalf("build = %v, want errMissingExecutable", err)
		}
	})
	t.Run("ffmpeg for the wrong architecture", func(t *testing.T) {
		f := newFixture(t)
		f.debs["ffmpeg"][2].body = elfBytes(t, elf.EM_X86_64)
		if err := f.buildErr(t); !errors.Is(err, errMissingExecutable) {
			t.Fatalf("build = %v, want errMissingExecutable", err)
		}
	})
	t.Run("a carlos-media for the wrong architecture", func(t *testing.T) {
		f := newFixture(t)
		if err := os.WriteFile(f.binary, elfBytes(t, elf.EM_X86_64), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := f.buildErr(t); !errors.Is(err, errMissingExecutable) {
			t.Fatalf("build = %v, want errMissingExecutable", err)
		}
	})
	t.Run("a lock with no ffmpeg", func(t *testing.T) {
		f := newFixture(t)
		f.debs["libother"] = f.debs["ffmpeg"]
		delete(f.debs, "ffmpeg")
		if err := f.buildErr(t); !errors.Is(err, errBadLock) {
			t.Fatalf("build = %v, want errBadLock", err)
		}
	})
}

func TestBuildUnpacksAnXZDeb(t *testing.T) {
	requireXZ(t)
	data := arBytes(
		fx{name: "debian-binary", body: []byte("2.0\n")},
		fx{name: "control.tar.xz", body: xzBytes(t, tarBytes(t, nil))},
		fx{name: "data.tar.xz", body: xzBytes(t, tarBytes(t, []fx{file("./usr/share/from-xz", []byte("xz"))}))},
	)
	got, err := readDeb(t.Context(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	h, err := tar.NewReader(got).Next()
	if err != nil || h.Name != "./usr/share/from-xz" {
		t.Fatalf("first entry = %+v, %v", h, err)
	}
}

// TestXZReaderReportsADamagedStream: a damaged package must fail the build,
// not end its file list early.
func TestXZReaderReportsADamagedStream(t *testing.T) {
	requireXZ(t)
	data := xzBytes(t, bytes.Repeat([]byte("carlos media "), 4096))
	r, err := xzReader(t.Context(), bytes.NewReader(data[:len(data)/2]))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := io.Copy(io.Discard, r); err == nil {
		t.Fatal("a cut xz stream read to the end without an error")
	}
}

func TestReadDebRefusesAnUnknownCompression(t *testing.T) {
	data := arBytes(fx{name: "debian-binary", body: []byte("2.0\n")}, fx{name: "data.tar.zst", body: []byte("zstd")})
	if _, err := readDeb(t.Context(), bytes.NewReader(data)); !errors.Is(err, errBadDeb) {
		t.Fatalf("readDeb = %v, want errBadDeb", err)
	}
}

func pushOptionsFor(reg *fakeRegistry, layout, tag string) pushOptions {
	return pushOptions{Layout: layout, Repo: reg.host() + "/engine", Tag: tag, Password: "s3cret"}
}

func TestPushUnderTheReleaseTag(t *testing.T) {
	f := newFixture(t)
	info := f.build(t)
	reg := newFakeRegistry(t)
	reg.password = "s3cret"

	digest, err := pushImage(t.Context(), pushOptionsFor(reg, f.out, "v0.40.0"))
	if err != nil {
		t.Fatal(err)
	}
	if digest != info.Digest {
		t.Fatalf("push printed %s, the build made %s", digest, info.Digest)
	}
	if !slices.Equal(reg.puts, []string{"v0.40.0"}) {
		t.Fatalf("manifest pushed as %v, want only the release tag", reg.puts)
	}
	m, _ := readLayout(t, f.out)
	for _, d := range append([]ociDescriptor{m.Config}, m.Layers...) {
		want, err := os.ReadFile(blobPath(f.out, d.Digest))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(reg.blobs[d.Digest], want) {
			t.Fatalf("blob %s did not arrive intact", d.Digest)
		}
	}

	// The same image under the same tag is a repeat of a finished push.
	again, err := pushImage(t.Context(), pushOptionsFor(reg, f.out, "v0.40.0"))
	if err != nil || again != info.Digest {
		t.Fatalf("repeat push = %s, %v", again, err)
	}
	if len(reg.puts) != 1 {
		t.Fatalf("a repeat push wrote the tag again: %v", reg.puts)
	}
}

// TestPushToECR: Amazon ECR answers a blob PATCH with 201 Created, a
// Location and a Range, where the OCI spec says 202. The media spike's
// first push failed on it ("upload: HTTP 201").
func TestPushToECR(t *testing.T) {
	f := newFixture(t)
	info := f.build(t)
	reg := newFakeRegistry(t)
	reg.password = "s3cret"
	reg.ecr = true

	digest, err := pushImage(t.Context(), pushOptionsFor(reg, f.out, "v0.40.0"))
	if err != nil {
		t.Fatalf("push to an ECR-shaped registry: %v", err)
	}
	if digest != info.Digest {
		t.Fatalf("push printed %s, the build made %s", digest, info.Digest)
	}
	m, _ := readLayout(t, f.out)
	for _, d := range append([]ociDescriptor{m.Config}, m.Layers...) {
		want, err := os.ReadFile(blobPath(f.out, d.Digest))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(reg.blobs[d.Digest], want) {
			t.Fatalf("blob %s did not arrive intact", d.Digest)
		}
	}
	if !slices.Equal(reg.puts, []string{"v0.40.0"}) {
		t.Fatalf("manifest pushed as %v, want only the release tag", reg.puts)
	}
}

// TestPushRefusesAnswersTheSpecDoesNotGive: each step accepts the OCI
// distribution spec's status for it (and ECR's 201 on PATCH) and nothing
// else. A success code from the wrong step is still a failure.
func TestPushRefusesAnswersTheSpecDoesNotGive(t *testing.T) {
	f := newFixture(t)
	f.build(t)
	for _, c := range []struct {
		stage string
		code  int
	}{
		{"start", http.StatusOK},
		{"start", http.StatusCreated},
		{"start", http.StatusNoContent},
		{"data", http.StatusOK},
		{"data", http.StatusNoContent},
		{"finish", http.StatusOK},
		{"finish", http.StatusAccepted},
		{"finish", http.StatusNoContent},
		{"manifest", http.StatusOK},
		{"manifest", http.StatusAccepted},
	} {
		t.Run(fmt.Sprintf("%s %d", c.stage, c.code), func(t *testing.T) {
			reg := newFakeRegistry(t)
			reg.status = map[string]int{c.stage: c.code}
			_, err := pushImage(t.Context(), pushOptionsFor(reg, f.out, "v0.40.0"))
			var status *statusError
			if !errors.As(err, &status) || status.Code != c.code {
				t.Fatalf("push = %v, want HTTP %d refused", err, c.code)
			}
		})
	}
}

func TestPushRefusesAReusedTag(t *testing.T) {
	f := newFixture(t)
	f.build(t)
	reg := newFakeRegistry(t)
	reg.manifests["v0.40.0"] = []byte(`{"schemaVersion":2}`)
	_, err := pushImage(t.Context(), pushOptionsFor(reg, f.out, "v0.40.0"))
	if !errors.Is(err, errTagReused) {
		t.Fatalf("push = %v, want errTagReused", err)
	}
	if len(reg.puts) != 0 {
		t.Fatalf("the manifest was written: %v", reg.puts)
	}
}

func TestPushVerifiesTheDigestTheRegistryHolds(t *testing.T) {
	f := newFixture(t)
	f.build(t)
	reg := newFakeRegistry(t)
	reg.tamper = true
	_, err := pushImage(t.Context(), pushOptionsFor(reg, f.out, "v0.40.0"))
	if !errors.Is(err, errDigestMismatch) {
		t.Fatalf("push = %v, want errDigestMismatch", err)
	}
}

// TestRepeatPushVerifiesTheDigest: a tag that already holds this image is
// not taken on trust. The digest must read back too.
func TestRepeatPushVerifiesTheDigest(t *testing.T) {
	f := newFixture(t)
	info := f.build(t)
	reg := newFakeRegistry(t)
	if _, err := pushImage(t.Context(), pushOptionsFor(reg, f.out, "v0.40.0")); err != nil {
		t.Fatal(err)
	}
	reg.failDigest = true
	_, err := pushImage(t.Context(), pushOptionsFor(reg, f.out, "v0.40.0"))
	var status *statusError
	if !errors.As(err, &status) || status.Code != http.StatusInternalServerError {
		t.Fatalf("repeat push with a failing digest lookup = %v", err)
	}
	reg.failDigest = false
	delete(reg.manifests, info.Digest)
	if _, err := pushImage(t.Context(), pushOptionsFor(reg, f.out, "v0.40.0")); !errors.Is(err, errDigestMismatch) {
		t.Fatalf("repeat push with the digest gone = %v, want errDigestMismatch", err)
	}
	if len(reg.puts) != 1 {
		t.Fatalf("a repeat push wrote the tag: %v", reg.puts)
	}
}

// credentialTrap is another origin that records every request it gets.
func credentialTrap(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestPushKeepsCredentialsOnTheRegistry(t *testing.T) {
	f := newFixture(t)
	f.build(t)
	trap, hits := credentialTrap(t)
	for name, arrange := range map[string]func(reg *fakeRegistry){
		"an upload session elsewhere": func(reg *fakeRegistry) {
			reg.location = func(stage string) string {
				if stage == "start" {
					return trap.URL + "/v2/engine/blobs/uploads/1"
				}
				return "/v2/engine/blobs/uploads/1"
			}
		},
		"an upload's next step elsewhere": func(reg *fakeRegistry) {
			reg.location = func(stage string) string {
				if stage == "data" {
					return trap.URL + "/v2/engine/blobs/uploads/1"
				}
				return "/v2/engine/blobs/uploads/1"
			}
		},
		"a location with its own credentials": func(reg *fakeRegistry) {
			reg.location = func(string) string { return "http://user:pass@" + reg.host() + "/v2/engine/blobs/uploads/1" }
		},
		"no location": func(reg *fakeRegistry) {
			reg.location = func(string) string { return "" }
		},
		"an upload redirected elsewhere": func(reg *fakeRegistry) { reg.redirect = trap.URL + "/stolen" },
	} {
		t.Run(name, func(t *testing.T) {
			reg := newFakeRegistry(t)
			arrange(reg)
			_, err := pushImage(t.Context(), pushOptionsFor(reg, f.out, "v0.40.0"))
			if !errors.Is(err, errUnsafeLocation) {
				t.Fatalf("push = %v, want errUnsafeLocation", err)
			}
			if got := hits.Load(); got != 0 {
				t.Fatalf("the other origin got %d requests", got)
			}
			if len(reg.puts) != 0 {
				t.Fatalf("the manifest was written: %v", reg.puts)
			}
		})
	}
}

// TestUploadRefusesADowngradeToHTTP: same host and port, but in the clear.
func TestUploadRefusesADowngradeToHTTP(t *testing.T) {
	f := newFixture(t)
	f.build(t)
	m, _ := readLayout(t, f.out)
	var hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hits.Add(1)
		switch req.Method {
		case http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		default:
			w.Header().Set("Location", "http://"+strings.TrimPrefix(srv.URL, "https://")+"/v2/engine/blobs/uploads/1")
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer srv.Close()
	saved := httpClient
	httpClient = srv.Client()
	t.Cleanup(func() { httpClient = saved })
	reg := &registry{base: srv.URL, repo: "engine", basic: "Basic secret"}
	if err := uploadBlob(t.Context(), reg, f.out, m.Layers[2]); !errors.Is(err, errUnsafeLocation) {
		t.Fatalf("uploadBlob = %v, want errUnsafeLocation", err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("the registry got %d requests, want the check and the session only", got)
	}
}

// hop is one fake HTTPS server in a redirect chain. It records what each
// request brought and answers with next, or 200 when next is empty.
type hop struct {
	srv  *httptest.Server
	mu   sync.Mutex
	auth []string
	refs []string
	seen []string
	next func(path string) string
}

func newHop(t *testing.T) *hop {
	t.Helper()
	h := &hop{}
	h.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		h.mu.Lock()
		h.auth = append(h.auth, req.Header.Get("Authorization"))
		h.refs = append(h.refs, req.Referer())
		h.seen = append(h.seen, req.Method+" "+req.URL.Path)
		next := h.next
		h.mu.Unlock()
		if next != nil {
			if target := next(req.URL.Path); target != "" {
				w.Header().Set("Location", target)
				w.WriteHeader(http.StatusTemporaryRedirect)
				return
			}
		}
		_, _ = w.Write([]byte("stored"))
	}))
	t.Cleanup(h.srv.Close)
	return h
}

// tlsRegistry is a registry client trusting the fake HTTPS servers.
func tlsRegistry(t *testing.T, h *hop) *registry {
	t.Helper()
	saved := httpClient
	httpClient = h.srv.Client()
	t.Cleanup(func() { httpClient = saved })
	return &registry{base: h.srv.URL, repo: "engine", basic: "Basic secret"}
}

func TestReadFollowsStorageWithoutCredentials(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			origin, first, second := newHop(t), newHop(t), newHop(t)
			origin.next = func(string) string { return first.srv.URL + "/presigned" }
			first.next = func(string) string { return second.srv.URL + "/presigned-again" }
			reg := tlsRegistry(t, origin)
			status := 0
			err := send(t.Context(), reg, method, reg.url("blobs/sha256:abc"), "", nil, 0, func(resp *http.Response) error {
				status = resp.StatusCode
				return nil
			})
			if err != nil || status != http.StatusOK {
				t.Fatalf("read = %d, %v", status, err)
			}
			if !slices.Equal(origin.auth, []string{"Basic secret"}) {
				t.Fatalf("the registry saw %q", origin.auth)
			}
			if !slices.Equal(first.auth, []string{""}) || !slices.Equal(second.auth, []string{""}) {
				t.Fatalf("storage saw authorization: %q and %q", first.auth, second.auth)
			}
			if !slices.Equal(second.refs, []string{""}) {
				t.Fatalf("the second hop was told the presigned URL before it: %q", second.refs)
			}
		})
	}
}

// TestCredentialsNeverComeBack: Go's client would restore the header on a
// hop that returns to the registry.
func TestCredentialsNeverComeBack(t *testing.T) {
	origin, storage := newHop(t), newHop(t)
	origin.next = func(path string) string {
		switch path {
		case "/v2/engine/manifests/x":
			return origin.srv.URL + "/same-origin"
		case "/same-origin":
			return storage.srv.URL + "/presigned"
		}
		return ""
	}
	storage.next = func(string) string { return origin.srv.URL + "/back" }
	reg := tlsRegistry(t, origin)
	data, err := fetchManifest(t.Context(), reg, "x")
	if err != nil || string(data) != "stored" {
		t.Fatalf("fetchManifest = %q, %v", data, err)
	}
	if want := []string{"Basic secret", "Basic secret", ""}; !slices.Equal(origin.auth, want) {
		t.Fatalf("the registry saw %q on %q, want %q", origin.auth, origin.seen, want)
	}
	if !slices.Equal(storage.auth, []string{""}) {
		t.Fatalf("storage saw %q", storage.auth)
	}
}

func TestReadRefusesADowngradeToHTTP(t *testing.T) {
	trap, hits := credentialTrap(t)
	t.Run("from the registry", func(t *testing.T) {
		origin := newHop(t)
		origin.next = func(string) string { return trap.URL + "/plain" }
		reg := tlsRegistry(t, origin)
		if _, err := fetchManifest(t.Context(), reg, "x"); !errors.Is(err, errUnsafeLocation) {
			t.Fatalf("fetchManifest = %v, want errUnsafeLocation", err)
		}
	})
	t.Run("from storage", func(t *testing.T) {
		origin, storage := newHop(t), newHop(t)
		origin.next = func(string) string { return storage.srv.URL + "/presigned" }
		storage.next = func(string) string { return trap.URL + "/plain" }
		reg := tlsRegistry(t, origin)
		if _, err := fetchManifest(t.Context(), reg, "x"); !errors.Is(err, errUnsafeLocation) {
			t.Fatalf("fetchManifest = %v, want errUnsafeLocation", err)
		}
	})
	if got := hits.Load(); got != 0 {
		t.Fatalf("the plain http server got %d requests", got)
	}
}

func TestUploadsStayOnTheRegistry(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPatch, http.MethodPut} {
		t.Run(method, func(t *testing.T) {
			origin, storage := newHop(t), newHop(t)
			origin.next = func(string) string { return storage.srv.URL + "/elsewhere" }
			reg := tlsRegistry(t, origin)
			body := []byte("manifest")
			err := send(t.Context(), reg, method, reg.url("manifests/v1"), mediaTypeOCIManifest, bytes.NewReader(body), int64(len(body)), expect("write", http.StatusCreated))
			if !errors.Is(err, errUnsafeLocation) {
				t.Fatalf("send = %v, want errUnsafeLocation", err)
			}
			if len(storage.seen) != 0 {
				t.Fatalf("storage saw %q", storage.seen)
			}
		})
	}
	t.Run("a POST that a 303 turns into a GET", func(t *testing.T) {
		reg := &registry{base: "https://registry.example"}
		next, err := http.NewRequest(http.MethodGet, "https://storage.example/x", nil)
		if err != nil {
			t.Fatal(err)
		}
		first, err := http.NewRequest(http.MethodPost, "https://registry.example/v2/x", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.checkRedirect(next, []*http.Request{first}); !errors.Is(err, errUnsafeLocation) {
			t.Fatalf("checkRedirect = %v, want errUnsafeLocation", err)
		}
	})
}

func TestCheckRedirectRules(t *testing.T) {
	request := func(method, target string) *http.Request {
		req, err := http.NewRequest(method, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		return req
	}
	first := request(http.MethodGet, "https://registry.example/v2/x")
	limit := slices.Repeat([]*http.Request{first}, maxRedirects)
	for name, c := range map[string]struct {
		base, target string
		via          []*http.Request
		ok           bool
	}{
		"https storage":                 {"https://registry.example", "https://storage.example/x", []*http.Request{first}, true},
		"the last hop within the limit": {"https://registry.example", "https://storage.example/x", limit[1:], true},
		"past the limit":                {"https://registry.example", "https://storage.example/x", limit, false},
		"storage with userinfo":         {"https://registry.example", "https://u:p@storage.example/x", []*http.Request{first}, false},
		"http on the registry's host":   {"https://registry.example", "http://registry.example/x", []*http.Request{first}, false},
		"http loopback from https":      {"https://registry.example", "http://127.0.0.1/x", []*http.Request{first}, false},
		"http remote from loopback":     {"http://127.0.0.1:5000", "http://storage.example/x", []*http.Request{request(http.MethodGet, "http://127.0.0.1:5000/v2/x")}, false},
		"http loopback from loopback":   {"http://127.0.0.1:5000", "http://127.0.0.1:6000/x", []*http.Request{request(http.MethodGet, "http://127.0.0.1:5000/v2/x")}, true},
		"another scheme":                {"https://registry.example", "ftp://storage.example/x", []*http.Request{first}, false},
	} {
		t.Run(name, func(t *testing.T) {
			reg := &registry{base: c.base}
			err := reg.checkRedirect(request(http.MethodGet, c.target), c.via)
			if c.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !c.ok && !errors.Is(err, errUnsafeLocation) {
				t.Fatalf("checkRedirect = %v, want errUnsafeLocation", err)
			}
		})
	}
}

func TestCheckOrigin(t *testing.T) {
	reg := &registry{base: "https://registry.example"}
	for target, ok := range map[string]bool{
		"https://registry.example/v2/x":      true,
		"https://registry.example:443/v2/x":  true,
		"https://REGISTRY.example/v2/x":      true,
		"http://registry.example/v2/x":       false,
		"https://registry.example:8443/v2/x": false,
		"https://other.example/v2/x":         false,
		"https://a.registry.example/v2/x":    false,
		"https://user@registry.example/v2/x": false,
		"https://u:p@registry.example/v2/x":  false,
	} {
		u, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		err = reg.checkOrigin(u)
		if ok && err != nil {
			t.Errorf("%s refused: %v", target, err)
		}
		if !ok && !errors.Is(err, errUnsafeLocation) {
			t.Errorf("%s = %v, want errUnsafeLocation", target, err)
		}
	}
}

func TestPushRefusals(t *testing.T) {
	f := newFixture(t)
	f.build(t)
	reg := newFakeRegistry(t)
	for name, mutate := range map[string]func(o *pushOptions){
		"no password":       func(o *pushOptions) { o.Password = "" },
		"no tag":            func(o *pushOptions) { o.Tag = "" },
		"a digest as tag":   func(o *pushOptions) { o.Tag = "sha256:abc" },
		"no repository":     func(o *pushOptions) { o.Repo = "engine" },
		"plain http remote": func(o *pushOptions) { o.Repo = "http://registry.invalid/engine" },
	} {
		t.Run(name, func(t *testing.T) {
			o := pushOptionsFor(reg, f.out, "v0.40.0")
			mutate(&o)
			if _, err := pushImage(t.Context(), o); !errors.Is(err, errBadPush) {
				t.Fatalf("push = %v, want errBadPush", err)
			}
			if len(reg.puts) != 0 || len(reg.blobs) != 0 {
				t.Fatal("a refused push reached the registry")
			}
		})
	}
}

func TestPushRefusesACorruptLayout(t *testing.T) {
	f := newFixture(t)
	f.build(t)
	m, _ := readLayout(t, f.out)
	if err := os.WriteFile(blobPath(f.out, m.Layers[2].Digest), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := newFakeRegistry(t)
	if _, err := pushImage(t.Context(), pushOptionsFor(reg, f.out, "v0.40.0")); !errors.Is(err, errBadHash) {
		t.Fatalf("push = %v, want errBadHash", err)
	}
	if len(reg.puts) != 0 {
		t.Fatalf("the manifest was written: %v", reg.puts)
	}
}

// TestCommandLine drives the commands as make and an operator do.
func TestCommandLine(t *testing.T) {
	f := newFixture(t)
	f.write(t)
	reg := newFakeRegistry(t)
	reg.password = "from-the-environment"
	getenv := func(name string) string {
		if name == "CARLOS_REGISTRY_PASSWORD" {
			return reg.password
		}
		return ""
	}
	var out, errs bytes.Buffer
	err := run(t.Context(), []string{"build", "--lock", f.lock, "--binary", f.binary, "--created", testCreated, "--cache", f.cache, "--out", f.out}, &out, &errs, getenv)
	if err != nil {
		t.Fatalf("build: %v (%s)", err, errs.String())
	}
	digest := strings.TrimSpace(out.String())
	if !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("build printed %q", digest)
	}
	out.Reset()
	err = run(t.Context(), []string{"push", "--layout", f.out, "--repo", reg.host() + "/engine", "--tag", "v0.40.0"}, &out, &errs, getenv)
	if err != nil {
		t.Fatalf("push: %v (%s)", err, errs.String())
	}
	if got := strings.TrimSpace(out.String()); got != digest {
		t.Fatalf("push printed %q, want %q", got, digest)
	}
	for _, args := range [][]string{nil, {"unknown"}, {"build", "stray"}, {"push", "--no-such-flag"}} {
		if err := run(t.Context(), args, &out, &errs, getenv); !errors.Is(err, errUsage) {
			t.Errorf("run(%v) = %v, want errUsage", args, err)
		}
	}
}

func TestPushErrorsCarryNoPassword(t *testing.T) {
	f := newFixture(t)
	f.build(t)
	reg := newFakeRegistry(t)
	reg.password = "the-right-one"
	o := pushOptionsFor(reg, f.out, "v0.40.0")
	o.Password = "wrong-s3cret-value"
	_, err := pushImage(t.Context(), o)
	if err == nil {
		t.Fatal("a push with the wrong password succeeded")
	}
	if strings.Contains(err.Error(), o.Password) {
		t.Fatalf("the error carries the password: %v", err)
	}
}
