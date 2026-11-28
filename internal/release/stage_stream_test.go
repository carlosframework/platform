package release

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// wholeArtifactRefuser fails the test if anything reads a release artifact
// whole through Get. Manifests and pointers are small and still come through
// Get; a build has to be streamed through Open (#269).
type wholeArtifactRefuser struct {
	Store
	t *testing.T
}

func (w wholeArtifactRefuser) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.Contains(key, "/releases/") && !strings.HasSuffix(key, "manifest.json") {
		w.t.Errorf("artifact %s was read whole into memory; staging must stream it", key)
	}
	return w.Store.Get(ctx, key)
}

func (w wholeArtifactRefuser) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return OpenObject(ctx, w.Store, key)
}

func TestStagingStreamsTheArtifact(t *testing.T) {
	dir := NewDirStore(t.TempDir())
	ctx := context.Background()
	opt := t.TempDir()
	body := []byte("the whole build")
	shipRelease(t, dir, "bab", "km", "v1", adoptPlatform, body)

	if _, err := ensureStagedChecked(ctx, wholeArtifactRefuser{Store: dir, t: t}, opt, "bab", "km", "v1", "h.example.com", stageCheck{}); err != nil {
		t.Fatalf("ensureStaged: %v", err)
	}
	got, err := os.ReadFile(VersionPath(opt, "bab", "v1", "km"))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("staged %q (err %v), want %q", got, err, body)
	}
}

// patternReader yields n bytes of a fixed pattern without holding them.
type patternReader struct{ n int64 }

func (p *patternReader) Read(b []byte) (int, error) {
	if p.n <= 0 {
		return 0, io.EOF
	}
	if int64(len(b)) > p.n {
		b = b[:p.n]
	}
	for i := range b {
		b[i] = byte(i * 31)
	}
	p.n -= int64(len(b))
	return len(b), nil
}

// The regression itself: a ~99 MB build read whole peaked past the stage
// pass's 256 MB cap. Streamed, staging a build allocates a copy buffer, not
// the build.
func TestStageArtifactFromKeepsMemoryFlat(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a 96 MB file")
	}
	const size = 96 << 20
	h := sha256.New()
	if _, err := io.Copy(h, &patternReader{n: size}); err != nil {
		t.Fatal(err)
	}
	want := hex.EncodeToString(h.Sum(nil))
	opt := t.TempDir()

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := stageArtifactFrom(opt, "bab", "v1", "big", want, 0o755, func() (io.ReadCloser, error) {
		return io.NopCloser(&patternReader{n: size}), nil
	})
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("stageArtifactFrom: %v", err)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 8<<20 {
		t.Errorf("staging a %d MB build allocated %d MB; it must stream", size>>20, grew>>20)
	}
	if fi, err := os.Stat(VersionPath(opt, "bab", "v1", "big")); err != nil || fi.Size() != size || fi.Mode().Perm() != 0o755 {
		t.Fatalf("staged file: %v, err %v", fi, err)
	}
}

// failingReader yields some bytes, then fails, like a connection dropped
// partway through a download.
type failingReader struct{ sent bool }

func (f *failingReader) Read(b []byte) (int, error) {
	if f.sent {
		return 0, errors.New("connection reset")
	}
	f.sent = true
	return copy(b, "half a build"), nil
}

// Bytes that fail to arrive whole, or arrive wrong, never replace what was
// staged under the name and leave no temp file behind, exactly as verifying
// in memory first did.
func TestStageArtifactFromLeavesTheStagedCopyOnFailure(t *testing.T) {
	good := []byte("new build")
	sum := sha256.Sum256(good)
	for _, tc := range []struct {
		name     string
		want     string
		r        func() io.Reader
		mismatch bool
	}{
		{"wrong bytes", hex.EncodeToString(sum[:]), func() io.Reader { return strings.NewReader("not the build") }, true},
		{"read fails partway", hex.EncodeToString(sum[:]), func() io.Reader { return &failingReader{} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := t.TempDir()
			if err := StageArtifact(opt, "bab", "v1", "km", []byte("old build")); err != nil {
				t.Fatal(err)
			}
			err := stageArtifactFrom(opt, "bab", "v1", "km", tc.want, 0o755, func() (io.ReadCloser, error) {
				return io.NopCloser(tc.r()), nil
			})
			if err == nil || !strings.Contains(err.Error(), "download v1") {
				t.Fatalf("err = %v, want a download error", err)
			}
			if errors.Is(err, errArtifactMismatch) != tc.mismatch {
				t.Errorf("errors.Is(err, errArtifactMismatch) = %v, want %v", !tc.mismatch, tc.mismatch)
			}
			path := VersionPath(opt, "bab", "v1", "km")
			if got, _ := os.ReadFile(path); string(got) != "old build" {
				t.Errorf("staged copy is %q, want the old build untouched", got)
			}
			if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".carlos-write-*")); len(left) != 0 {
				t.Errorf("temp files left behind: %v", left)
			}
		})
	}
}

// A box that cannot write the version store (the sandboxed agent) fails on
// the directory before it opens the build, so it never downloads one only to
// relay the stage to root.
func TestStageArtifactFromChecksTheStoreBeforeOpening(t *testing.T) {
	opt := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(opt, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err := stageArtifactFrom(opt, "bab", "v1", "km", "", 0o755, func() (io.ReadCloser, error) {
		t.Error("the build was opened though the version store cannot be written")
		return io.NopCloser(strings.NewReader("")), nil
	})
	if err == nil {
		t.Fatal("staging into an unwritable store succeeded")
	}
}

// Two writers of one version overlap (Astra, stage-stream-artifact review):
// A has written and hashed the whole build when B, a download that later
// fails, starts writing. With a shared temp file B's truncate-and-write lands
// in A's file before A renames it, and A publishes B's partial bytes under a
// passing hash. Each writer's own temp file keeps A's bytes A's.
func TestStageArtifactFromOverlappingWriters(t *testing.T) {
	opt := t.TempDir()
	good := []byte("the good build, whole")
	sum := sha256.Sum256(good)
	want := hex.EncodeToString(sum[:])

	bWrote, release, bDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	a := &overlapReader{body: good, atEOF: func() {
		go func() {
			bDone <- stageArtifactFrom(opt, "bab", "v1", "km", want, 0o755, func() (io.ReadCloser, error) {
				return io.NopCloser(&stallingReader{wrote: bWrote, release: release}), nil
			})
		}()
		<-bWrote
	}}
	if err := stageArtifactFrom(opt, "bab", "v1", "km", want, 0o755, func() (io.ReadCloser, error) {
		return io.NopCloser(a), nil
	}); err != nil {
		t.Fatalf("writer A: %v", err)
	}
	close(release)
	if err := <-bDone; err == nil {
		t.Fatal("writer B's failed download reported success")
	}
	path := VersionPath(opt, "bab", "v1", "km")
	if got, _ := os.ReadFile(path); !bytes.Equal(got, good) {
		t.Fatalf("staged %q, want writer A's verified bytes %q", got, good)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".carlos-write-*")); len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}
}

// overlapReader yields body, then runs atEOF once before reporting EOF.
type overlapReader struct {
	body  []byte
	atEOF func()
}

func (o *overlapReader) Read(b []byte) (int, error) {
	if len(o.body) > 0 {
		n := copy(b, o.body)
		o.body = o.body[n:]
		return n, nil
	}
	if o.atEOF != nil {
		o.atEOF()
		o.atEOF = nil
	}
	return 0, io.EOF
}

// stallingReader yields a partial build, signals once it has been written
// (the second Read only comes after the first chunk's write), then waits for
// release and fails.
type stallingReader struct {
	n       int
	wrote   chan struct{}
	release chan struct{}
}

func (s *stallingReader) Read(b []byte) (int, error) {
	s.n++
	if s.n == 1 {
		return copy(b, "partial"), nil
	}
	close(s.wrote)
	<-s.release
	return 0, errors.New("connection reset")
}
