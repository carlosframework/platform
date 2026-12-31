package edge

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

type staticStreamStore struct {
	release.Store
	artifact   string
	key        string
	gets       int
	opens      int
	read       int64
	closed     bool
	panicRead  bool
	readErr    error
	beforeRead func()
}

func (s *staticStreamStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key != s.key {
		return s.Store.Get(ctx, key)
	}
	s.gets++
	b, err := os.ReadFile(s.artifact)
	return b, "artifact", err
}

func (s *staticStreamStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	if key != s.key {
		return release.OpenObject(ctx, s.Store, key)
	}
	s.opens++
	f, err := os.Open(s.artifact)
	if err != nil {
		return nil, "", err
	}
	return &staticStreamBody{File: f, store: s}, "artifact", nil
}

type staticStreamBody struct {
	*os.File
	store *staticStreamStore
}

func (b *staticStreamBody) Read(p []byte) (int, error) {
	if b.store.beforeRead != nil {
		b.store.beforeRead()
	}
	if b.store.panicRead {
		panic("stream panic")
	}
	if b.store.readErr != nil {
		return 0, b.store.readErr
	}
	n, err := b.File.Read(p)
	b.store.read += int64(n)
	return n, err
}

func (b *staticStreamBody) Close() error {
	b.store.closed = true
	return b.File.Close()
}

type staticZeroReader struct{}

func (staticZeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func staticStreamFixture(t *testing.T, size int64) (*staticSite, *staticStreamStore, release.Manifest) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "artifact")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	gz, err := gzip.NewWriterLevel(io.MultiWriter(f, hash), gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "nested/file.bin", Mode: 0o644, Size: size}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(tw, staticZeroReader{}, size); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	s := &staticStreamStore{Store: release.NewDirStore(filepath.Join(dir, "store")), artifact: file, key: release.ArtifactKey(release.OpsAccount, "site", "v1", siteArtifactFile)}
	m := release.Manifest{Schema: 1, App: "site", Version: "v1", Kind: "static", Artifacts: map[string]release.Artifact{siteArtifactFile: {File: siteArtifactFile, Size: info.Size(), SHA256: hex.EncodeToString(hash.Sum(nil))}}}
	staticStreamManifest(t, s, m)
	site := &staticSite{store: s, acct: release.OpsAccount, app: "site", cacheDir: filepath.Join(dir, "cache")}
	return site, s, m
}

func staticStreamManifest(t *testing.T, s *staticStreamStore, m release.Manifest) {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	key := release.ManifestKey(release.OpsAccount, "site", "v1")
	if err := s.Store.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Put(t.Context(), key, raw, ""); err != nil {
		t.Fatal(err)
	}
}

func staticStreamNoDebris(t *testing.T, site *staticSite) {
	t.Helper()
	entries, err := os.ReadDir(site.appDir())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("stage left files: %v", entries)
	}
}

func TestStaticStreamLargeArtifact(t *testing.T) {
	const payload = 64 << 20
	site, store, _ := staticStreamFixture(t, payload)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	name, _, err := site.ensureExtracted(t.Context(), "v1", "")
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("stage allocated %d bytes for a %d-byte site", allocated, payload)
	if store.gets != 0 || store.opens != 1 || !store.closed {
		t.Errorf("gets=%d opens=%d closed=%v", store.gets, store.opens, store.closed)
	}
	if allocated >= 16<<20 {
		t.Errorf("stage allocated %d bytes, want <16 MiB", allocated)
	}
	f, err := os.Open(filepath.Join(site.dir(name), "nested/file.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	actual := sha256.New()
	n, err := io.Copy(actual, f)
	if err != nil {
		t.Fatal(err)
	}
	expected := sha256.New()
	io.CopyN(expected, staticZeroReader{}, payload)
	if n != payload || !bytes.Equal(actual.Sum(nil), expected.Sum(nil)) {
		t.Fatal("extracted content differs")
	}
	entries, err := os.ReadDir(site.appDir())
	if err != nil || len(entries) != 1 || entries[0].Name() != name {
		t.Fatalf("stage debris: %v, %v", entries, err)
	}
}

func TestStaticStreamRefusals(t *testing.T) {
	for _, tc := range []string{"hash", "overrun", "short", "negative", "overflow", "extract", "read", "panic"} {
		t.Run(tc, func(t *testing.T) {
			site, store, m := staticStreamFixture(t, 1024)
			art := m.Artifacts[siteArtifactFile]
			want := ""
			switch tc {
			case "hash":
				art.SHA256 = strings.Repeat("0", 64)
				want = "sha256 mismatch"
			case "overrun":
				art.Size = 16
				want = "size mismatch (manifest 16, stored more than 16)"
			case "short":
				want = fmt.Sprintf("size mismatch (manifest %d, stored %d)", art.Size+1, art.Size)
				art.Size++
			case "negative":
				art.Size = -1
			case "overflow":
				art.Size = math.MaxInt64
			case "extract":
				data := []byte("not a gzip file")
				if err := os.WriteFile(store.artifact, data, 0o600); err != nil {
					t.Fatal(err)
				}
				sum := sha256.Sum256(data)
				art.Size = int64(len(data))
				art.SHA256 = hex.EncodeToString(sum[:])
				want = "site tar"
			case "read":
				store.readErr = errors.New("broken stream")
				want = "broken stream"
			case "panic":
				store.panicRead = true
			}
			m.Artifacts[siteArtifactFile] = art
			staticStreamManifest(t, store, m)
			var stageErr error
			var panicked any
			func() {
				defer func() { panicked = recover() }()
				_, _, stageErr = site.ensureExtracted(t.Context(), "v1", "")
			}()
			if tc == "panic" {
				if panicked == nil {
					t.Error("expected panic")
				}
			} else if stageErr == nil || !strings.Contains(stageErr.Error(), want) {
				t.Errorf("error=%v, want %q", stageErr, want)
			}
			if store.opens > 0 && !store.closed {
				t.Error("stream not closed")
			}
			if tc == "overrun" && store.read > art.Size+1 {
				t.Errorf("read %d bytes beyond limit %d", store.read, art.Size+1)
			}
			staticStreamNoDebris(t, site)
		})
	}
}

type staticGetFallback struct{ release.Store }

func (s staticGetFallback) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return release.OpenObject(ctx, s.Store, key)
}

func TestStaticStreamGetOnly(t *testing.T) {
	for _, wrapped := range []bool{false, true} {
		label := map[bool]string{false: "direct", true: "wrapped"}[wrapped]
		for _, large := range []bool{false, true} {
			t.Run(label+"/"+map[bool]string{false: "small", true: "above-ceiling"}[large], func(t *testing.T) {
				site, store, m := staticStreamFixture(t, 1024)
				site.store = struct{ release.Store }{store}
				if wrapped {
					site.store = staticGetFallback{site.store}
				}
				if large {
					art := m.Artifacts[siteArtifactFile]
					art.Size = (64 << 20) + 1
					m.Artifacts[siteArtifactFile] = art
					staticStreamManifest(t, store, m)
				}
				_, _, err := site.ensureExtracted(t.Context(), "v1", "")
				if large {
					if err == nil || store.gets != 0 {
						t.Errorf("error=%v, Get calls=%d", err, store.gets)
					}
					staticStreamNoDebris(t, site)
				} else if err != nil || store.gets != 1 {
					t.Errorf("error=%v, Get calls=%d", err, store.gets)
				}
			})
		}
	}
}

func TestExtractSiteBytesCompatibility(t *testing.T) {
	files := map[string]string{"index.html": "home", "nested/page.html": "page"}
	data, err := PackDir(writeTree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := ExtractSite(data, dst); err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(dst, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q, %v", name, got, err)
		}
	}
}

func TestStaticStreamArtifactNameLifetime(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("copy-error=%v", fail), func(t *testing.T) {
			site, store, _ := staticStreamFixture(t, 128<<10)
			checkNames := func() {
				t.Helper()
				entries, err := os.ReadDir(site.appDir())
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), ".artifact-") {
						t.Errorf("artifact name still exists: %s", entry.Name())
					}
				}
			}
			reads := 0
			copyErr := errors.New("forced mid-copy error")
			store.beforeRead = func() {
				reads++
				if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
					checkNames()
				}
				if fail && store.read > 0 {
					store.readErr = copyErr
				}
			}
			_, _, err := site.ensureExtracted(t.Context(), "v1", "")
			if fail {
				if !errors.Is(err, copyErr) || store.read == 0 {
					t.Fatalf("read=%d err=%v", store.read, err)
				}
				staticStreamNoDebris(t, site)
			} else if err != nil {
				t.Fatal(err)
			}
			if reads < 2 || !store.closed {
				t.Errorf("reads=%d closed=%v", reads, store.closed)
			}
			checkNames()
		})
	}
}

func TestStaticStreamMissingArtifactMigrationHint(t *testing.T) {
	for _, getOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("get-only=%v", getOnly), func(t *testing.T) {
			site, store, _ := staticStreamFixture(t, 1024)
			if getOnly {
				site.store = struct{ release.Store }{store}
			}
			if err := os.Remove(store.artifact); err != nil {
				t.Fatal(err)
			}
			_, _, err := site.ensureExtracted(t.Context(), "v1", "")
			if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "files may still be at apps/site/, which nothing reads any more") {
				t.Fatalf("missing migration hint or not-found sentinel: %v", err)
			}
		})
	}
}
