package lease

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// freeSpaces is what a test says is free on the disk of its directory.
var freeSpaces sync.Map

func init() {
	real := litestream.FreeSpace
	litestream.FreeSpace = func(dir string) (int64, bool) {
		if free, ok := freeSpaces.Load(dir); ok {
			return free.(int64), true
		}
		return real(dir)
	}
}

// The less is free, the earlier a snapshot gives way: before under 1 GB would
// be left, but not before the WAL has grown by 16 MB, or by half of what is
// free where that is less.
func TestSnapshotGivesWayByWhatIsFree(t *testing.T) {
	t.Parallel()
	const mb = int64(1 << 20)
	for name, tc := range map[string]struct {
		free        int64
		stays, ends int64 // how much the WAL grew
	}{
		"plenty":         {100 << 30, 24 * mb, 0},
		"1 GB and 20 MB": {1<<30 + 20*mb, 12 * mb, 21 * mb},
		"under 1 GB":     {500 * mb, 10 * mb, 17 * mb},
		"16 MB":          {16 * mb, 4 * mb, 9 * mb},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := docDB(t)
			dir := filepath.Dir(g.path)
			freeSpaces.Store(dir, tc.free)
			t.Cleanup(func() { freeSpaces.Delete(dir) })
			done := g.hang()
			size := func() int64 {
				fi, err := os.Stat(g.path + "-wal")
				if err != nil {
					t.Fatal(err)
				}
				return fi.Size()
			}
			start := size()
			grow := func(by int64) {
				for i := 0; size()-start < by; i++ {
					g.touchDocs(string(rune('a'+i%26)), 1, 600)
				}
				if err := g.db.Sync(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			grow(tc.stays)
			select {
			case err := <-done:
				t.Fatalf("gave way after %d bytes: %v", size()-start, err)
			case <-time.After(200 * time.Millisecond):
			}
			if tc.ends > 0 {
				grow(tc.ends)
				g.wantStopped(done, "the wal grew too large")
				return
			}
			if err := g.db.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			g.wantStopped(done, "the database is closing")
		})
	}
}

// refusedAt notes when each snapshot was tried, and refuses those in fail.
type refusedAt struct {
	litestream.ReplicaClient
	mu    sync.Mutex
	tries []time.Time
	fail  func(try int) bool
}

func (c *refusedAt) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level == litestream.SnapshotLevel {
		c.mu.Lock()
		c.tries = append(c.tries, time.Now())
		fail := c.fail(len(c.tries))
		c.mu.Unlock()
		if fail {
			return nil, errors.New("refused")
		}
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
}

// A failed snapshot is tried again after 1, 2, 4 and then every 8 hours, and at
// midnight as ever. One that works starts that afresh. The clock is a made-up
// one, which starts at midnight.
func TestFailedSnapshotPauses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db, client := limitsDB(t)
		// The one at the second midnight works, and the one at the third does not.
		fails := &refusedAt{ReplicaClient: client, fail: func(try int) bool { return try != 10 }}
		db.Replica.Client = fails
		store := litestream.NewStore([]*litestream.DB{db}, litestream.CompactionLevels{{Level: 0}})
		quietStoreLogs(store, db)
		store.L0RetentionCheckInterval = 0
		start := time.Now()
		if err := store.Open(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer store.Close(context.Background())
		<-time.After(3*24*time.Hour + 4*time.Hour)
		synctest.Wait()
		fails.mu.Lock()
		defer fails.mu.Unlock()
		var hours []float64
		for _, at := range fails.tries {
			hours = append(hours, at.Sub(start).Round(time.Minute).Hours())
		}
		want := []float64{0, 1, 3, 7, 15, 23, 24, 32, 40, 48, 72, 73, 75}
		if !slices.Equal(hours, want) {
			t.Errorf("tried at hours %v, want %v", hours, want)
		}
	})
}

// An upload that hangs ends after an hour, or after a second for each MB of a
// larger database.
func TestHungSnapshotEndsByTheClock(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		size int64
		want time.Duration
	}{"small": {0, time.Hour}, "8 GB": {8 << 30, 8192 * time.Second}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				db, client := limitsDB(t)
				if tc.size > 0 { // the rest is a hole in the file
					if err := os.Truncate(db.Path(), tc.size); err != nil {
						t.Fatal(err)
					}
				}
				db.Replica.Client = &hungSnapshots{client, make(chan struct{})}
				start := time.Now()
				_, err := db.Snapshot(t.Context())
				if took := time.Since(start).Round(time.Second); took != tc.want {
					t.Errorf("ended after %v, want %v", took, tc.want)
				}
				if err == nil || !strings.Contains(err.Error(), "the upload took over") {
					t.Errorf("snapshot = %v, want that it took too long", err)
				}
			})
		})
	}
}

// limitsDB is a small database, synced once, for a test with a made-up clock.
func limitsDB(t *testing.T) (*litestream.DB, litestream.ReplicaClient) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.db")
	seedDB(t, path)
	db := litestream.NewDB(path)
	db.MonitorInterval = 0
	client := lsfile.NewReplicaClient(t.TempDir())
	db.Replica = litestream.NewReplicaWithClient(db, client)
	db.Replica.MonitorEnabled = false
	if err := db.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	if err := db.SyncAndWait(t.Context()); err != nil {
		t.Fatal(err)
	}
	return db, client
}
