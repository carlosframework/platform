package rootfsimage

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func shopLayer(t *testing.T, body string) []byte {
	return layerTar(t,
		tEntry{name: "app/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "app/which", typ: tar.TypeReg, mode: 0o644, body: body},
	)
}

func TestOpenLayoutPicksArm64AndReadsTheConfig(t *testing.T) {
	dir := t.TempDir()
	writeLayout(t, dir, true,
		tImage{platform: "linux/amd64", env: []string{"ARCH=amd64"}, layers: [][]byte{shopLayer(t, "amd64")}},
		tImage{platform: "linux/arm64/v8", env: []string{"PATH=/usr/local/bin:/usr/bin", "RAILS_ENV=production"}, workdir: "/app",
			layers: [][]byte{shopLayer(t, "arm64"), layerTar(t, tEntry{name: "app/second", typ: tar.TypeReg, mode: 0o644, body: "2"})}},
	)
	tr, err := OpenLayout(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, tr, mustLookup(t, tr, "app/which")); got != "arm64" {
		t.Errorf("app/which = %q, want the arm64 image's", got)
	}
	mustLookup(t, tr, "app/second")
	want := ImageConfig{Architecture: "arm64", OS: "linux", Variant: "v8", Env: []string{"PATH=/usr/local/bin:/usr/bin", "RAILS_ENV=production"}, WorkingDir: "/app"}
	if !reflect.DeepEqual(tr.Config, want) {
		t.Errorf("Config = %+v, want %+v", tr.Config, want)
	}
}

func TestOpenLayoutRefusesAnImageWithNoArm64(t *testing.T) {
	dir := t.TempDir()
	writeLayout(t, dir, true, tImage{platform: "linux/amd64", layers: [][]byte{shopLayer(t, "amd64")}})
	_, err := OpenLayout(dir, t.TempDir())
	var ne NoArm64Error
	if !errors.As(err, &ne) || !reflect.DeepEqual(ne.Platforms, []string{"linux/amd64"}) {
		t.Fatalf("err = %v, want NoArm64Error{[linux/amd64]}", err)
	}

	dir = t.TempDir()
	writeLayout(t, dir, false,
		tImage{platform: "linux/amd64", layers: [][]byte{shopLayer(t, "amd64")}},
		tImage{platform: "linux/arm/v7", layers: [][]byte{shopLayer(t, "arm")}},
	)
	_, err = OpenLayout(dir, t.TempDir())
	if !errors.As(err, &ne) || !reflect.DeepEqual(ne.Platforms, []string{"linux/amd64", "linux/arm/v7"}) {
		t.Fatalf("err = %v, want NoArm64Error{[linux/amd64 linux/arm/v7]}", err)
	}

	dir = t.TempDir()
	writeLayout(t, dir, false, tImage{config: "linux/amd64", layers: [][]byte{shopLayer(t, "amd64")}})
	_, err = OpenLayout(dir, t.TempDir())
	var ae ArchError
	if !errors.As(err, &ae) || ae != (ArchError{Platform: "linux/amd64"}) {
		t.Fatalf("err = %v, want ArchError{linux/amd64}", err)
	}

	// The index says arm64 but the config says otherwise: the config wins.
	dir = t.TempDir()
	writeLayout(t, dir, false, tImage{platform: "linux/arm64", config: "linux/amd64", layers: [][]byte{shopLayer(t, "amd64")}})
	if _, err := OpenLayout(dir, t.TempDir()); !errors.As(err, &ae) || ae.Platform != "linux/amd64" {
		t.Fatalf("err = %v, want ArchError{linux/amd64}", err)
	}
}

func TestOpenLayoutRefusesTwoArm64Images(t *testing.T) {
	dir := t.TempDir()
	writeLayout(t, dir, false,
		tImage{platform: "linux/arm64", layers: [][]byte{shopLayer(t, "one")}},
		tImage{platform: "linux/arm64", layers: [][]byte{shopLayer(t, "two")}},
	)
	_, err := OpenLayout(dir, t.TempDir())
	var me ManyImagesError
	if !errors.As(err, &me) || me.N != 2 {
		t.Fatalf("err = %v, want ManyImagesError{2}", err)
	}
	// The same image listed twice (two tags) is one image.
	dir = t.TempDir()
	img := tImage{platform: "linux/arm64", layers: [][]byte{shopLayer(t, "one")}}
	writeLayout(t, dir, false, img, img)
	if _, err := OpenLayout(dir, t.TempDir()); err != nil {
		t.Fatalf("one image under two tags: %v", err)
	}
}

func TestOpenLayoutReadsGzipZstdAndPlainLayers(t *testing.T) {
	dir := t.TempDir()
	writeLayout(t, dir, false, tImage{platform: "linux/arm64", layers: [][]byte{
		gzipped(t, layerTar(t, tEntry{name: "gz", typ: tar.TypeReg, mode: 0o644, body: "gzip"})),
		zstded(t, layerTar(t, tEntry{name: "zst", typ: tar.TypeReg, mode: 0o644, body: "zstd"})),
		layerTar(t, tEntry{name: "plain", typ: tar.TypeReg, mode: 0o644, body: "tar"}),
	}})
	tr, err := OpenLayout(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string]string{"gz": "gzip", "zst": "zstd", "plain": "tar"} {
		if got := readAll(t, tr, mustLookup(t, tr, p)); got != body {
			t.Errorf("%s = %q, want %q", p, got, body)
		}
	}
}

// layerBlob is the path of the image's only layer blob in a writeLayout dir.
func layerBlob(t *testing.T, dir string) string {
	t.Helper()
	var idx struct{ Manifests []tDescriptor }
	readJSONFile(t, filepath.Join(dir, "index.json"), &idx)
	var m struct{ Layers []tDescriptor }
	readJSONFile(t, filepath.Join(dir, "blobs", "sha256", strings.TrimPrefix(idx.Manifests[0].Digest, "sha256:")), &m)
	return filepath.Join(dir, "blobs", "sha256", strings.TrimPrefix(m.Layers[0].Digest, "sha256:"))
}

func readJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

func TestOpenLayoutRefusesABlobThatDoesNotMatchItsDigest(t *testing.T) {
	for _, c := range []struct {
		name  string
		layer []byte
	}{
		{"plain", shopLayer(t, "arm64")},
		{"gzip", gzipped(t, shopLayer(t, "arm64"))},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeLayout(t, dir, false, tImage{platform: "linux/arm64", layers: [][]byte{c.layer}})
			blob := layerBlob(t, dir)
			b, err := os.ReadFile(blob)
			if err != nil {
				t.Fatal(err)
			}
			// The last byte: tar end padding, or the gzip trailer's size.
			b[len(b)-1] ^= 0x01
			if err := os.WriteFile(blob, b, 0o644); err != nil {
				t.Fatal(err)
			}
			_, err = OpenLayout(dir, t.TempDir())
			var de DigestError
			want := "sha256:" + filepath.Base(blob)
			if !errors.As(err, &de) || de.Digest != want {
				t.Fatalf("err = %v, want DigestError{%s}", err, want)
			}
		})
	}
}

func TestOpenLayoutRefusesABlobOutsideTheLayout(t *testing.T) {
	dir := t.TempDir()
	writeLayout(t, dir, false, tImage{platform: "linux/arm64", layers: [][]byte{shopLayer(t, "arm64")}})
	blob := layerBlob(t, dir)
	outside := filepath.Join(t.TempDir(), "elsewhere")
	b, err := os.ReadFile(blob)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(blob); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, blob); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if _, err := OpenLayout(dir, t.TempDir()); err == nil {
		t.Fatal("a blob symlinked out of the layout was read")
	}
}

func TestOpenLayoutRefusesAMalformedDigest(t *testing.T) {
	dir := t.TempDir()
	writeLayout(t, dir, false, tImage{platform: "linux/arm64", layers: [][]byte{shopLayer(t, "arm64")}})
	idx := []byte(`{"schemaVersion":2,"manifests":[{"mediaType":"` + mtOCIManifest + `","digest":"sha256:../../../etc/passwd","size":10,"platform":{"os":"linux","architecture":"arm64"}}]}`)
	if err := os.WriteFile(filepath.Join(dir, "index.json"), idx, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLayout(dir, t.TempDir()); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("err = %v, want a malformed digest", err)
	}
}

func TestOpenArchivePicksTheArm64ImageOverItsAttestation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.tar")
	writeOCIArchive(t, path, true, tImage{platform: "linux/arm64", env: []string{"PORT=3000"}, layers: [][]byte{gzipped(t, shopLayer(t, "arm64"))}})
	tr, err := OpenArchive(path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, tr, mustLookup(t, tr, "app/which")); got != "arm64" {
		t.Errorf("app/which = %q", got)
	}
	if tr.Config.Architecture != "arm64" || !reflect.DeepEqual(tr.Config.Env, []string{"PORT=3000"}) {
		t.Errorf("Config = %+v", tr.Config)
	}

	// A multi-platform save: amd64 and arm64, each with its attestation.
	path = filepath.Join(t.TempDir(), "multi.tar")
	writeOCIArchive(t, path, true,
		tImage{platform: "linux/amd64", layers: [][]byte{shopLayer(t, "amd64")}},
		tImage{platform: "linux/arm64", layers: [][]byte{shopLayer(t, "arm64")}},
	)
	tr, err = Open(path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, tr, mustLookup(t, tr, "app/which")); got != "arm64" {
		t.Errorf("app/which = %q", got)
	}
}

func TestOpenArchiveReadsTheLegacyForm(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.tar")
	writeLegacyArchive(t, path, tImage{env: []string{"A=1"}, workdir: "/srv", layers: [][]byte{
		shopLayer(t, "legacy"),
		layerTar(t, tEntry{name: "app/.wh.which", typ: tar.TypeReg}, tEntry{name: "app/next", typ: tar.TypeReg, mode: 0o644, body: "n"}),
	}})
	tr, err := OpenArchive(path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tr.Lookup("app/which"); ok {
		t.Error("the second layer's whiteout was not applied")
	}
	mustLookup(t, tr, "app/next")
	want := ImageConfig{Architecture: "arm64", OS: "linux", Env: []string{"A=1"}, WorkingDir: "/srv"}
	if !reflect.DeepEqual(tr.Config, want) {
		t.Errorf("Config = %+v, want %+v", tr.Config, want)
	}

	path = filepath.Join(t.TempDir(), "two.tar")
	writeLegacyArchive(t, path,
		tImage{layers: [][]byte{shopLayer(t, "one")}},
		tImage{layers: [][]byte{shopLayer(t, "two")}},
	)
	_, err = OpenArchive(path, t.TempDir())
	var me ManyImagesError
	if !errors.As(err, &me) || me != (ManyImagesError{N: 2}) {
		t.Fatalf("err = %v, want ManyImagesError{2}", err)
	}

	path = filepath.Join(t.TempDir(), "amd64.tar")
	writeLegacyArchive(t, path, tImage{config: "linux/amd64", layers: [][]byte{shopLayer(t, "amd64")}})
	var ae ArchError
	if _, err := OpenArchive(path, t.TempDir()); !errors.As(err, &ae) || ae.Platform != "linux/amd64" {
		t.Fatalf("err = %v, want ArchError{linux/amd64}", err)
	}
}

func TestOpenRefusesWhatIsNotAnImage(t *testing.T) {
	dir := t.TempDir()
	text := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(text, []byte(strings.Repeat("not an image\n", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	short := filepath.Join(dir, "short.txt")
	if err := os.WriteFile(short, []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty.tar")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other.tar")
	writeTarFile(t, other, []tarFile{{"README", []byte("hello"), false}})
	for _, src := range []string{text, short, empty, other} {
		_, err := Open(src, t.TempDir())
		var ne NotAnImageError
		if !errors.As(err, &ne) || ne.Source != src {
			t.Errorf("%s: err = %v, want NotAnImageError", src, err)
		}
	}
}

func TestOpenArchiveRefusesALayerOutsideTheArchive(t *testing.T) {
	// A legacy manifest naming a path that is not an entry is refused, never
	// read from the disk beside the archive.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "layer.tar"), shopLayer(t, "beside"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := []byte(`{"architecture":"arm64","os":"linux"}`)
	mj := []byte(`[{"Config":"c.json","Layers":["../layer.tar"]}]`)
	path := filepath.Join(dir, "sub", "evil.tar")
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTarFile(t, path, []tarFile{{"c.json", cfg, false}, {"manifest.json", mj, false}})
	if _, err := OpenArchive(path, t.TempDir()); err == nil {
		t.Fatal("a layer outside the archive was read")
	}
}

func TestErrorsSpeakTheDeck(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{ArchError{"linux/amd64"}, "this image is built for linux/amd64, and boxes run linux/arm64. rebuild it for linux/arm64, for example with docker buildx build --platform linux/arm64"},
		{NoArm64Error{[]string{"linux/amd64", "linux/arm/v7"}}, "this image has no linux/arm64 variant (it has linux/amd64, linux/arm/v7). rebuild it for linux/arm64, for example with docker buildx build --platform linux/arm64"},
		{NotAnImageError{"shop.tar"}, "shop.tar is not an OCI image, a docker save archive or a directory"},
		{UnsafePathError{"../x"}, "the image has an entry outside its root (../x), so it was not shipped"},
		{LinkError{"usr/bin/ruby2", "usr/bin/ruby"}, "the image links usr/bin/ruby2 to usr/bin/ruby, which is not a file in the image"},
		{ManyImagesError{2}, "the source holds 2 images. keep one image and ship that"},
		{DigestError{"sha256:ab"}, "the image data sha256:ab does not match its digest, so it was not shipped"},
		{SymlinkChainError{"l0/x"}, "the image path l0/x follows more than 40 symlinks, so it was not shipped"},
		{tooManyEntriesError(5), "the image has more than 5 entries, so it was not shipped"},
		{layersTooLargeError(), "the image's layers are too large, so it was not shipped"},
		{filesTooLargeError(7), "the image's files are over 7 bytes, so it was not shipped"},
		{tooManyIndexEntriesError(1024), "the image lists more than 1024 index entries, so it was not shipped"},
		{blobTooLargeError("sha256:ab", 9, 8), "the image data sha256:ab is 9 bytes, over the 8-byte limit"},
		{jsonTooLargeError("index.json", 9, 8), "the image file index.json is 9 bytes, over the 8-byte limit"},
		{archiveTooManyEntriesError(3), "the archive has more than 3 entries, so it was not shipped"},
		// A name with control bytes is quoted, so it cannot drive the terminal.
		{UnsafePathError{"../\x1b[2Jx"}, `the image has an entry outside its root ("../\x1b[2Jx"), so it was not shipped`},
	} {
		if got := c.err.Error(); got != c.want {
			t.Errorf("%T: %q\nwant %q", c.err, got, c.want)
		}
		// The size refusals are still errTooLarge to their callers.
		if _, ok := c.err.(tooLargeError); ok && !errors.Is(c.err, errTooLarge) {
			t.Errorf("%q is not errTooLarge", c.err)
		}
	}
}

func TestOpenLayoutRefusesAnOversizedManifest(t *testing.T) {
	dir := t.TempDir()
	writeLayout(t, dir, false, tImage{platform: "linux/arm64", layers: [][]byte{shopLayer(t, "arm64")}})
	var idx struct{ Manifests []tDescriptor }
	readJSONFile(t, filepath.Join(dir, "index.json"), &idx)
	idx.Manifests[0].Size = 1 << 40
	if err := os.WriteFile(filepath.Join(dir, "index.json"), indexJSON(t, idx.Manifests), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLayout(dir, t.TempDir()); !errors.Is(err, errTooLarge) {
		t.Fatalf("err = %v, want errTooLarge", err)
	}
}

func TestOpenLayoutRefusesIndexesNestedTooDeep(t *testing.T) {
	for _, c := range []struct {
		depth int
		ok    bool
	}{{maxIndexDepth, true}, {maxIndexDepth + 1, false}} {
		dir := t.TempDir()
		w := newBlobWriter(t)
		ds, _ := w.manifests(false, []tImage{{platform: "linux/arm64", layers: [][]byte{shopLayer(t, "deep")}}})
		for i := 0; i < c.depth; i++ {
			ds = []tDescriptor{w.add(mtOCIIndex, indexJSON(t, ds))}
		}
		files := map[string][]byte{"oci-layout": []byte(ociLayoutFile), "index.json": indexJSON(t, ds)}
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
		_, err := OpenLayout(dir, t.TempDir())
		if (err == nil) != c.ok {
			t.Errorf("%d nested indexes: err = %v, want ok %v", c.depth, err, c.ok)
		}
	}
}
