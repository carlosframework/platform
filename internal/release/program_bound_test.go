package release

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
)

// boundStore serves the manifests of the versions in huge as endless
// bodies (spaces, which json reads as whitespace forever) and records how
// many bytes were taken from each, and the most bytes taken by readers open
// at the same time.
type boundStore struct {
	Store
	huge map[string]bool

	mu             sync.Mutex
	open, peakOpen int
	inFlight, peak int64
	read           map[string]int64
}

type endless struct{}

func (endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

type countedBody struct {
	r   io.Reader
	s   *boundStore
	key string
	n   int64
}

func (c *countedBody) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.s.mu.Lock()
	c.n += int64(n)
	c.s.read[c.key] += int64(n)
	c.s.inFlight += int64(n)
	c.s.peak = max(c.s.peak, c.s.inFlight)
	c.s.mu.Unlock()
	return n, err
}

func (c *countedBody) Close() error {
	c.s.mu.Lock()
	c.s.inFlight -= c.n
	c.s.open--
	c.s.mu.Unlock()
	return nil
}

func (s *boundStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	var r io.Reader
	for v := range s.huge {
		if key == ManifestKey("bab", "console", v) {
			r = endless{}
		}
	}
	if r == nil {
		rc, _, err := OpenObject(ctx, s.Store, key)
		if err != nil {
			return nil, "", err
		}
		defer rc.Close()
		b, err := io.ReadAll(rc)
		if err != nil {
			return nil, "", err
		}
		r = strings.NewReader(string(b))
	}
	s.mu.Lock()
	s.open++
	s.peakOpen = max(s.peakOpen, s.open)
	s.mu.Unlock()
	return &countedBody{r: r, s: s, key: key}, "", nil
}

func (s *boundStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasSuffix(key, "/manifest.json") {
		panic("PreviousProgram read a whole manifest through Get: " + key)
	}
	return s.Store.Get(ctx, key)
}

// TestPreviousProgramBoundsWhatItHolds: a manifest that never ends is read
// no further than the cap and one byte and fails the check closed, at most
// previousProgramReads are open at once, and the bytes held by open readers
// never pass that many caps.
func TestPreviousProgramBoundsWhatItHolds(t *testing.T) {
	dir := NewDirStore(t.TempDir())
	art := map[string]Artifact{adoptPlatform: {File: adoptPlatform, SHA256: strings.Repeat("a", 64), Size: 1}}
	huge := map[string]bool{}
	for i := 0; i < 20; i++ {
		v := fmt.Sprintf("v%02d", i)
		putManifest(t, dir, v, Manifest{Schema: 1, App: "console", Version: v, Kind: "binary",
			BuiltAt: fmt.Sprintf("2026-01-%02dT00:00:00Z", i+1), Artifacts: art, Program: "example.com/console"})
		if i%2 == 1 {
			huge[v] = true // v01, v03, ... v19: v19 is the newest, and endless
		}
	}
	s := &boundStore{Store: dir, huge: huge, read: map[string]int64{}}
	got, ver, err := PreviousProgram(context.Background(), s, "bab", "console")
	if err == nil || !strings.Contains(err.Error(), "more than the program check reads") {
		t.Fatalf("PreviousProgram = %q %q %v, want the over-cap manifest to fail the check", got, ver, err)
	}
	for v := range huge {
		if n := s.read[ManifestKey("bab", "console", v)]; n > maxProgramManifestBytes+1 {
			t.Errorf("%s: read %d bytes of an endless manifest, want at most %d", v, n, maxProgramManifestBytes+1)
		}
	}
	if s.peakOpen > previousProgramReads {
		t.Errorf("%d manifests open at once, want at most %d", s.peakOpen, previousProgramReads)
	}
	if limit := int64(previousProgramReads) * (maxProgramManifestBytes + 1); s.peak > limit {
		t.Errorf("open readers held %d bytes at once, want at most %d", s.peak, limit)
	}
	if s.open != 0 {
		t.Errorf("%d manifest readers left open", s.open)
	}
}

// TestOversizedValidManifestStillRefusesAProgramChange: the app's only
// previous release declares its program in a manifest that validates but is
// over the cap (a long commit field). A ship of another program without
// --program-change is refused, not let through as if there were no previous
// program (Astra, console-slow-writes round 2, P2).
func TestOversizedValidManifestStillRefusesAProgramChange(t *testing.T) {
	s := NewDirStore(t.TempDir())
	art := map[string]Artifact{adoptPlatform: {File: adoptPlatform, SHA256: strings.Repeat("a", 64), Size: 1}}
	putManifest(t, s, "v1", Manifest{Schema: 1, App: "console", Version: "v1", Kind: "binary",
		BuiltAt: "2026-01-01T00:00:00Z", Artifacts: art, Program: "example.com/console",
		Commit: strings.Repeat("a", maxProgramManifestBytes)})
	if _, err := GetManifest(context.Background(), s, "bab", "console", "v1"); err != nil {
		t.Fatalf("the oversized manifest should still validate: %v", err)
	}
	if err := shipWithProgram(t, s, "v2", tinyProgram(t, "example.com/carlos"), false); err == nil {
		t.Fatal("a ship of another program was let through past an oversized previous manifest")
	}
}
