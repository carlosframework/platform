package lease

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// The marker a resumed start leaves is a file name where the app can write.
// These tests hold what it may decide: nothing the replica does not show.

func markerPath(g *gapRig, at uint64) string {
	return filepath.Join(metaPathOf(g.path), "ltx", "0", "resume-"+ltx.TXID(at).String())
}

func (g *gapRig) plant(at uint64) {
	g.t.Helper()
	p := markerPath(g, at)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		g.t.Fatal(err)
	}
}

// snapshotAt lands a snapshot at the position at, holding the first wake.
func (g *gapRig) snapshotAt(at uint64) {
	g.t.Helper()
	raw, err := os.ReadFile(filepath.Join(g.replica, "ltx", "0", ltx.FormatFilename(1, 1)))
	if err != nil {
		g.t.Fatal(err)
	}
	land(g.t, g.replica, map[string][]byte{filepath.Join("ltx", "9", ltx.FormatFilename(1, ltx.TXID(at))): reheadedImage(g.t, raw, ltx.TXID(at))})
}

// files is every file of the replica by its content, and the newest position.
// An upload in progress is a .tmp file, renamed when it is whole: it is not
// in the replica yet, and may be gone before it can be read.
func (g *gapRig) files() (sums map[string]string, newest uint64) {
	g.t.Helper()
	sums = map[string]string{}
	root := filepath.Join(g.replica, "ltx")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(d.Name(), ".tmp") {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		sums[rel] = fmt.Sprintf("%x", sha256.Sum256(raw))
		if _, hi, err := ltx.ParseFilename(d.Name()); err == nil {
			newest = max(newest, uint64(hi))
		}
		return nil
	})
	if err != nil {
		g.t.Fatal(err)
	}
	return sums, newest
}

// kept fails if a file of the replica was replaced or removed.
func (g *gapRig) kept(before map[string]string) {
	g.t.Helper()
	after, _ := g.files()
	for name, sum := range before {
		if after[name] != sum {
			g.t.Errorf("%s was replaced or removed", name)
		}
	}
}

// restores fails unless a restore returns one row for each body.
func (g *gapRig) restores(bodies ...string) {
	g.t.Helper()
	out := filepath.Join(g.t.TempDir(), "restored.db")
	if ok, err := restoreFrom(context.Background(), lsfile.NewReplicaClient(g.replica), out, 0); err != nil || !ok {
		g.t.Fatalf("restore: %v, %v (%s)", ok, err, listing(g.t, g.replica))
	}
	for _, body := range bodies {
		has(g.t, out, body, 1)
	}
}

// fenceHolds fails if what the HA write fence reads as replicated is past what
// the replica holds.
func (g *gapRig) fenceHolds(r *Replicator, when string) {
	g.t.Helper()
	s := r.fenceSample(g.path + "-wal")
	if _, newest := g.files(); !s.lOK || s.R > newest {
		g.t.Errorf("%s: the fence reads %d replicated (local %d, %v), and the replica's newest is %d", when, s.R, s.L, s.lOK, newest)
	}
}

// A forged marker of any number, low or high, beside real local files or
// without them, with no snapshot, one behind the uploads or one ahead: the
// start replaces nothing in the replica, loses nothing, and the fence never
// reads a position the replica does not hold.
func TestAForgedResumeMarker(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	ctx := context.Background()
	for _, local := range []bool{true, false} {
		for _, snap := range []string{"none", "behind", "ahead"} {
			for _, marker := range []string{"below the uploads", "the uploads", "past the uploads", "below the snapshot", "the snapshot", "past the snapshot", "far past"} {
				if snap == "none" && strings.Contains(marker, "snapshot") {
					continue
				}
				t.Run(fmt.Sprintf("local files %v, snapshot %s, marker %s", local, snap, marker), func(t *testing.T) {
					g := newGapRig(t)
					g.wake("first wake")
					g.wake("second wake")
					_, uploads := g.files()
					if uploads < 3 {
						t.Fatalf("fixture: uploads reach %d", uploads)
					}
					snapshot := uint64(0)
					switch snap {
					case "behind":
						snapshot = uploads - 1
					case "ahead":
						snapshot = uploads + 500
					}
					if !local {
						if err := os.RemoveAll(metaPathOf(g.path)); err != nil {
							t.Fatal(err)
						}
					}
					if snapshot > 0 {
						g.snapshotAt(snapshot)
					}
					at := map[string]uint64{"below the uploads": uploads - 2, "the uploads": uploads, "past the uploads": uploads + 1,
						"below the snapshot": snapshot - 1, "the snapshot": snapshot, "past the snapshot": snapshot + 1, "far past": 1 << 40}[marker]
					g.plant(at)
					before, _ := g.files()

					app := openWakeApp(t, g.path)
					r, err := g.held(nil).Replicate(ctx, g.path, 0)
					if err != nil {
						t.Fatal(err)
					}
					g.fenceHolds(r, "after the start")
					wakeExec(t, app, `INSERT INTO t (body) VALUES ('third wake')`)
					if err := r.SyncAndWait(ctx); err != nil {
						t.Fatal(err)
					}
					g.fenceHolds(r, "after a write")
					app.Close()
					if err := r.Close(ctx); err != nil {
						t.Fatal(err)
					}
					g.kept(before)
					g.restores("first wake", "second wake", "third wake")

					before, _ = g.files()
					g.wake("fourth wake")
					g.kept(before)
					g.restores("first wake", "second wake", "third wake", "fourth wake")
				})
			}
		}
	}
}

// A marker put there while the instance runs decides nothing in that run,
// and the next start checks it like any other.
func TestAForgedResumeMarkerWhileItRuns(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	ctx := context.Background()
	for _, by := range []int64{-1, 0, 1, 1 << 40} {
		t.Run(fmt.Sprint(by), func(t *testing.T) {
			g := newGapRig(t)
			g.wake("first wake")
			app := openWakeApp(t, g.path)
			r, err := g.held(nil).Replicate(ctx, g.path, 0)
			if err != nil {
				t.Fatal(err)
			}
			wakeExec(t, app, `INSERT INTO t (body) VALUES ('before it')`)
			if err := r.SyncAndWait(ctx); err != nil {
				t.Fatal(err)
			}
			before, newest := g.files()
			g.plant(uint64(int64(newest) + by))
			wakeExec(t, app, `INSERT INTO t (body) VALUES ('after it')`)
			if err := r.SyncAndWait(ctx); err != nil {
				t.Fatal(err)
			}
			if s := r.fenceSample(g.path + "-wal"); s.L != newest+1 || s.R != newest+1 {
				t.Errorf("the run went on at %d, replicated %d, want %d", s.L, s.R, newest+1)
			}
			app.Close()
			if err := r.Close(ctx); err != nil {
				t.Fatal(err)
			}
			g.wake("next wake")
			g.kept(before)
			g.restores("first wake", "before it", "after it", "next wake")
		})
	}
}

// resumedNotUploaded is a start that resumed from the snapshot at the position
// it returns, wrote its full image and could not upload it.
func resumedNotUploaded(t *testing.T) (g *gapRig, at uint64) {
	t.Helper()
	ctx := context.Background()
	g = newGapRig(t)
	g.wake("first wake")
	g.wake("second wake")
	_, uploads := g.files()
	at = uploads + 500
	g.snapshotAt(at)
	store := &failingL0{ReplicaClient: serialFile(g.replica)}
	store.failing.Store(true)
	defer SetShutdownSyncTimeoutForTest(0)()
	r, err := g.held(store).Replicate(ctx, g.path, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	r.Abandon(ctx)
	g.backend = &lockStore{}
	if _, err := os.Lstat(markerPath(g, at)); err != nil {
		t.Fatalf("fixture: no marker: %v", err)
	}
	if _, err := os.Stat(filepath.Join(metaPathOf(g.path), "ltx", "0", ltx.FormatFilename(ltx.TXID(at+1), ltx.TXID(at+1)))); err != nil {
		t.Fatalf("fixture: no image after it: %v", err)
	}
	return g, at
}

// A real marker outlives its snapshot, or a newer one lands before the next
// start: it starts, replaces nothing and loses nothing.
func TestAResumeMarkerWhoseSnapshotMoved(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	for _, tc := range []struct {
		name  string
		gone  bool   // its own snapshot is cleaned up
		newer uint64 // another lands this far past it
	}{
		{"its snapshot is there", false, 0},
		{"a newer one landed", false, 1},
		{"a newer one landed and its own is cleaned up", true, 1},
		{"one far past it landed", true, 700},
		{"no snapshot is left", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, at := resumedNotUploaded(t)
			if tc.newer > 0 {
				g.snapshotAt(at + tc.newer)
			}
			if tc.gone {
				if err := os.Remove(filepath.Join(g.replica, "ltx", "9", ltx.FormatFilename(1, ltx.TXID(at)))); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := g.files()
			g.wake("third wake")
			g.kept(before)
			g.restores("first wake", "second wake", "third wake")
			g.wake("fourth wake")
			g.kept(before)
			g.restores("first wake", "second wake", "third wake", "fourth wake")
		})
	}
}

// A start that can't list the replica fails as it does without a marker, and
// leaves the marker and the local files as they are for the next one.
func TestAResumeMarkerAndAFailedListing(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	for _, level := range []int{0, litestream.SnapshotLevel} {
		t.Run(fmt.Sprintf("level %d", level), func(t *testing.T) {
			g, _ := resumedNotUploaded(t)
			dir := filepath.Join(metaPathOf(g.path), "ltx", "0")
			before, _ := g.files()
			held := names(t, dir)
			h := g.held(&unlistable{ReplicaClient: serialFile(g.replica), level: level})
			if _, err := h.Replicate(context.Background(), g.path, 0); err == nil || !strings.Contains(err.Error(), "list page 1: 500") {
				t.Fatalf("Replicate: %v", err)
			}
			_ = h.Release(context.Background())
			g.backend = &lockStore{}
			if after := names(t, dir); after != held {
				t.Fatalf("the local files changed: %s, were %s", after, held)
			}
			g.wake("third wake")
			g.kept(before)
			g.restores("first wake", "second wake", "third wake")
		})
	}
}

// What the fence reads across a real resume: the snapshot's position until the
// image is up, and never past what the replica holds.
func TestTheFenceAcrossAResume(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	ctx := context.Background()
	g := newGapRig(t)
	g.wake("first wake")
	_, uploads := g.files()
	at := uploads + 500
	g.snapshotAt(at)
	store := &waitingL0{ReplicaClient: serialFile(g.replica), up: make(chan struct{}), held: make(chan struct{})}
	r, err := g.held(store).Replicate(ctx, g.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close(ctx)
	letUp := sync.OnceFunc(func() { close(store.up) })
	defer letUp() // before the close, which waits for the upload
	// Before the image is up, the snapshot is what is replicated. The replica
	// has looked by the time its upload is held.
	select {
	case <-store.held:
	case <-time.After(10 * time.Second):
		t.Fatal("no upload began")
	}
	s := r.fenceSample(g.path + "-wal")
	if s.L != at+1 || s.R != at {
		t.Fatalf("after the start the fence reads local %d, replicated %d, snapshot %d", s.L, s.R, at)
	}
	letUp()
	g.fenceHolds(r, "after the resume")
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	if s := r.fenceSample(g.path + "-wal"); s.L != at+1 || s.R != at+1 {
		t.Fatalf("with the image up the fence reads local %d, replicated %d, want %d", s.L, s.R, at+1)
	}
	if _, err := os.Lstat(markerPath(g, at)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the marker is still there: %v", err)
	}
}

// waitingL0 takes no L0 upload until up is closed, and closes held when the
// first one waits.
type waitingL0 struct {
	litestream.ReplicaClient
	up, held chan struct{}
	first    sync.Once
}

func (c *waitingL0) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level == 0 {
		c.first.Do(func() { close(c.held) })
		select {
		case <-c.up:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
}
