package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/rootfsimage"
)

// The tests never need Docker or Podman: the runtime is a stub script on a
// scratch PATH (the stub exercises the production runner end to end) or a
// recording runnerFunc.

// stubRuntime writes an executable shell script called name into dir.
func stubRuntime(t *testing.T, dir, name, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("runtime stubs are shell scripts")
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nPATH=/usr/bin:/bin\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// onlyPath makes dir the whole PATH and leaves the runtime choice unset.
func onlyPath(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("PATH", dir)
	t.Setenv("CARLOS_CONTAINER_RUNTIME", "")
}

func TestFindContainerRuntime(t *testing.T) {
	dir := t.TempDir()
	onlyPath(t, dir)
	if _, err := findContainerRuntime(); !errors.Is(err, errNoRuntime) {
		t.Fatalf("with neither: err = %v, want errNoRuntime", err)
	}
	if got, want := errNoRuntime.Error(), "--check runs the image with Docker or Podman, and neither is installed here"; got != want {
		t.Errorf("errNoRuntime = %q", got)
	}

	stubRuntime(t, dir, "podman", "exit 0\n")
	rt, err := findContainerRuntime()
	if err != nil || rt.name != "podman" || rt.run == nil {
		t.Fatalf("podman only: %+v, %v", rt, err)
	}

	stubRuntime(t, dir, "docker", "exit 0\n")
	if rt, err = findContainerRuntime(); err != nil || rt.name != "docker" {
		t.Fatalf("both: %+v, %v", rt, err)
	}

	t.Setenv("CARLOS_CONTAINER_RUNTIME", "podman")
	if rt, err = findContainerRuntime(); err != nil || rt.name != "podman" {
		t.Fatalf("CARLOS_CONTAINER_RUNTIME=podman with both: %+v, %v", rt, err)
	}

	// A named runtime that is not installed is not replaced by the other.
	only := t.TempDir()
	stubRuntime(t, only, "podman", "exit 0\n")
	t.Setenv("PATH", only)
	t.Setenv("CARLOS_CONTAINER_RUNTIME", "docker")
	if _, err = findContainerRuntime(); !errors.Is(err, errNoRuntime) {
		t.Fatalf("docker named, podman only: err = %v, want errNoRuntime", err)
	}

	t.Setenv("CARLOS_CONTAINER_RUNTIME", "nerdctl")
	if _, err = findContainerRuntime(); err == nil || err.Error() != "the CARLOS_CONTAINER_RUNTIME value must be docker or podman" {
		t.Fatalf("nerdctl: err = %v", err)
	}
}

func TestLooksLikeImageRef(t *testing.T) {
	digest := "sha256:" + strings.Repeat("ab12", 16)
	for _, ok := range []string{
		"shop", "shop:latest", "example.com:5000/team/shop:1.2", "shop@" + digest,
		"team/shop", "localhost/shop:v1", "ghcr.io/team/my-shop_2.x:1.0-rc1", "shop:1.2@" + digest,
	} {
		if !looksLikeImageRef(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{
		"", "./shop", "../shop", "Shop", "shop:", "/abs", "a//b", "shop/", "-shop", "shop:-1",
		"shop@sha256:abc", "shop@" + strings.ToUpper(digest), "shop:" + strings.Repeat("a", 129),
		"team/Shop", "shop name", "shop\n",
	} {
		if looksLikeImageRef(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

// legacyArchive writes the pre-OCI docker save form with one layer holding
// app/hello (the minimal builder of rootfsimage's tests, which this package
// cannot import: preflight 1.23).
func legacyArchive(t *testing.T, path string) {
	t.Helper()
	legacyArchiveWith(t, path, []legacyFile{{"app/hello", "hi\n", 0o644}}, nil)
}

// legacyFile is one regular file of legacyArchiveWith's layer.
type legacyFile struct {
	name, body string
	mode       int64
}

// legacyArchiveWith writes the legacy form for arm64 with one layer holding
// files (and their parent directories) and env as the image config's Env.
func legacyArchiveWith(t *testing.T, path string, files []legacyFile, env []string) {
	t.Helper()
	var layer bytes.Buffer
	lw := tar.NewWriter(&layer)
	mt := time.Unix(1_700_000_000, 0)
	dirs := map[string]bool{}
	for _, f := range files {
		for d := filepath.Dir(f.name); d != "."; d = filepath.Dir(d) {
			if !dirs[d] {
				dirs[d] = true
				if err := lw.WriteHeader(&tar.Header{Name: d + "/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: mt}); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := lw.WriteHeader(&tar.Header{Name: f.name, Typeflag: tar.TypeReg, Mode: f.mode, Size: int64(len(f.body)), ModTime: mt}); err != nil {
			t.Fatal(err)
		}
		if _, err := lw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := lw.Close(); err != nil {
		t.Fatal(err)
	}
	config := map[string]any{}
	if env != nil {
		config["Env"] = env
	}
	cfg, err := json.Marshal(map[string]any{"architecture": "arm64", "os": "linux", "config": config})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(cfg)
	cfgName := hex.EncodeToString(sum[:]) + ".json"
	mj, err := json.Marshal([]map[string]any{{"Config": cfgName, "RepoTags": []string{"shop:latest"}, "Layers": []string{"l1/layer.tar"}}})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	for _, f := range []struct {
		name string
		body []byte
	}{{cfgName, cfg}, {"l1/layer.tar", layer.Bytes()}, {"manifest.json", mj}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(f.body)), ModTime: mt}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// saveStub is a docker that logs its arguments to $FAKE_LOG and, for save,
// copies $FAKE_ARCHIVE to the -o path.
const saveStub = `echo "$@" >> "$FAKE_LOG"
out=
prev=
for a in "$@"; do
  if [ "$prev" = -o ]; then out=$a; fi
  prev=$a
done
cat "$FAKE_ARCHIVE" > "$out"
`

func TestOpenRootfsSourceSavesAnImageName(t *testing.T) {
	bin, work := t.TempDir(), t.TempDir()
	stubRuntime(t, bin, "docker", saveStub)
	onlyPath(t, bin)
	archive, log := filepath.Join(work, "fixture.tar"), filepath.Join(work, "log")
	legacyArchive(t, archive)
	t.Setenv("FAKE_ARCHIVE", archive)
	t.Setenv("FAKE_LOG", log)

	scratch := t.TempDir()
	tree, err := openRootfsSource(context.Background(), "shop:latest", scratch)
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := tree.Lookup("app/hello"); !ok || e.Type != rootfsimage.TypeFile || e.Size != 3 {
		t.Errorf("app/hello = %+v, %v", e, ok)
	}
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if want := "save -o " + filepath.Join(scratch, "image.tar") + " shop:latest\n"; string(got) != want {
		t.Errorf("runtime saw %q, want %q", got, want)
	}
	// Everything it wrote is under the scratch the ship removes.
	for _, name := range []string{"image.tar", "spool"} {
		if _, err := os.Stat(filepath.Join(scratch, name)); err != nil {
			t.Errorf("scratch lacks %s: %v", name, err)
		}
	}
}

func TestOpenRootfsSourceSavesWithPodman(t *testing.T) {
	bin, work := t.TempDir(), t.TempDir()
	stubRuntime(t, bin, "podman", saveStub)
	onlyPath(t, bin)
	archive, log := filepath.Join(work, "fixture.tar"), filepath.Join(work, "log")
	legacyArchive(t, archive)
	t.Setenv("FAKE_ARCHIVE", archive)
	t.Setenv("FAKE_LOG", log)

	scratch := t.TempDir()
	if _, err := openRootfsSource(context.Background(), "shop", scratch); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(log)
	if want := "save --format oci-archive -o " + filepath.Join(scratch, "image.tar") + " shop\n"; string(got) != want {
		t.Errorf("runtime saw %q, want %q", got, want)
	}
}

func TestOpenRootfsSourceTakesAPathBeforeAName(t *testing.T) {
	// No runtime at all: a directory named like an image is the directory.
	onlyPath(t, t.TempDir())
	dir := filepath.Join(t.TempDir(), "shop")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	if err := os.Chdir(filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)

	scratch := t.TempDir()
	for _, src := range []string{dir, "shop"} {
		if err := os.RemoveAll(filepath.Join(scratch, "spool")); err != nil {
			t.Fatal(err)
		}
		tree, err := openRootfsSource(context.Background(), src, scratch)
		if err != nil {
			if runtime.GOOS == "windows" {
				t.Skip("a directory source needs Linux or macOS")
			}
			t.Fatalf("%s: %v", src, err)
		}
		if _, ok := tree.Lookup("f"); !ok {
			t.Errorf("%s: f missing", src)
		}
	}
}

func TestOpenRootfsSourceSaveFailure(t *testing.T) {
	bin := t.TempDir()
	stubRuntime(t, bin, "docker", "echo 'Error response from daemon: No such image: shop:latest' >&2\nexit 1\n")
	onlyPath(t, bin)
	_, err := openRootfsSource(context.Background(), "shop:latest", t.TempDir())
	want := "could not export shop:latest with docker: Error response from daemon: No such image: shop:latest"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

func TestOpenRootfsSourceWithNoRuntime(t *testing.T) {
	onlyPath(t, t.TempDir())
	_, err := openRootfsSource(context.Background(), "shop:latest", t.TempDir())
	want := "shop:latest is not a file or a directory, and there is no Docker or Podman here to export it as an image"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

func TestOpenRootfsSourceWithNeitherPathNorName(t *testing.T) {
	// A runtime is there; it must not be asked.
	bin, work := t.TempDir(), t.TempDir()
	stubRuntime(t, bin, "docker", saveStub)
	onlyPath(t, bin)
	t.Setenv("FAKE_LOG", filepath.Join(work, "log"))
	for _, src := range []string{"./no-such-dir", "/no/such/path", "Shop"} {
		_, err := openRootfsSource(context.Background(), src, t.TempDir())
		if want := src + " is not a file, a directory or a local image"; err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", src, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(work, "log")); err == nil {
		t.Error("the runtime was run for something that is not an image name")
	}
}

func TestImportTreeArgs(t *testing.T) {
	for _, c := range []struct {
		name string
		want []string
	}{
		{"docker", []string{"import", "--platform", "linux/arm64", "-", "carlos-check:1"}},
		{"podman", []string{"import", "--os", "linux", "--arch", "arm64", "-", "carlos-check:1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tree := rootfsimage.NewTree(t.TempDir())
			if err := tree.ApplyLayer(bytes.NewReader(smallLayer(t))); err != nil {
				t.Fatal(err)
			}
			var gotArgs []string
			var names []string
			rt := containerRuntime{name: c.name, run: func(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
				gotArgs = args
				tr := tar.NewReader(stdin)
				for {
					h, err := tr.Next()
					if err == io.EOF {
						return nil, nil
					}
					if err != nil {
						return nil, err
					}
					names = append(names, h.Name)
				}
			}}
			if err := rt.importTree(context.Background(), tree, "carlos-check:1"); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotArgs, c.want) {
				t.Errorf("argv = %q, want %q", gotArgs, c.want)
			}
			if want := []string{"app/", "app/hello"}; !reflect.DeepEqual(names, want) {
				t.Errorf("tar entries = %q, want %q", names, want)
			}
		})
	}
}

// A runtime that fails without reading its input must not leave the tar
// writer blocked, and its error is the one returned.
func TestImportTreeRuntimeFailsEarly(t *testing.T) {
	tree := rootfsimage.NewTree(t.TempDir())
	if err := tree.ApplyLayer(bytes.NewReader(smallLayer(t))); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	rt := containerRuntime{name: "docker", run: func(context.Context, io.Reader, ...string) ([]byte, error) { return nil, boom }}
	done := make(chan error, 1)
	go func() { done <- rt.importTree(context.Background(), tree, "x") }()
	select {
	case err := <-done:
		if !errors.Is(err, boom) {
			t.Errorf("err = %v, want boom", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("importTree is stuck")
	}
}

// Through the production runner: the tar reaches the binary's stdin.
func TestImportTreeThroughTheProductionRunner(t *testing.T) {
	bin, work := t.TempDir(), t.TempDir()
	stubRuntime(t, bin, "docker", "echo \"$@\" > \"$FAKE_LOG\"\ncat > \"$FAKE_STDIN\"\n")
	onlyPath(t, bin)
	t.Setenv("FAKE_LOG", filepath.Join(work, "log"))
	t.Setenv("FAKE_STDIN", filepath.Join(work, "stdin.tar"))
	tree := rootfsimage.NewTree(t.TempDir())
	if err := tree.ApplyLayer(bytes.NewReader(smallLayer(t))); err != nil {
		t.Fatal(err)
	}
	rt, err := findContainerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.importTree(context.Background(), tree, "carlos-check:1"); err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(filepath.Join(work, "log"))
	if want := "import --platform linux/arm64 - carlos-check:1\n"; string(log) != want {
		t.Errorf("runtime saw %q, want %q", log, want)
	}
	f, err := os.Open(filepath.Join(work, "stdin.tar"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	back := rootfsimage.NewTree(t.TempDir())
	if err := back.ApplyLayer(f); err != nil {
		t.Fatalf("what the runtime read is not a layer: %v", err)
	}
	if e, ok := back.Lookup("app/hello"); !ok || e.UID != 0 || e.Mode != 0o644 {
		t.Errorf("app/hello = %+v, %v", e, ok)
	}
}

// smallLayer is one layer with app/hello, owned by an unprivileged user so
// the import's normalisation shows.
func smallLayer(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	mt := time.Unix(1_700_000_000, 0)
	for _, h := range []*tar.Header{
		{Name: "app/", Typeflag: tar.TypeDir, Mode: 0o700, Uid: 1000, Gid: 1000, ModTime: mt},
		{Name: "app/hello", Typeflag: tar.TypeReg, Mode: 0o640, Uid: 1000, Gid: 1000, Size: 3, ModTime: mt},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte("hi\n")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
