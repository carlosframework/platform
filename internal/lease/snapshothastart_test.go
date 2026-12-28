package lease_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

// A high-availability start waits for its first upload before its write limit
// runs (awaitFirstUpload). A daily snapshot that is due stays held back that
// long too, and none of it may keep the start, or its end, from coming.

// countedSnapshots says when a snapshot is given to the store.
type countedSnapshots struct {
	*heldL0
	n  atomic.Int64
	at chan int64 // each one that was stored
}

func (c *countedSnapshots) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if level != litestream.SnapshotLevel {
		return c.heldL0.WriteLTXFile(ctx, level, lo, hi, r)
	}
	n := c.n.Add(1)
	info, err := c.heldL0.WriteLTXFile(ctx, level, lo, hi, r)
	if err == nil {
		c.at <- n
	}
	return info, err
}

// aDayAgo makes the snapshots that c may hold yesterday's, so today's is due.
func aDayAgo(t *testing.T, c *heldL0) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(c.ReplicaClient.(*lsfile.ReplicaClient).Path(), "ltx", "9", "*.ltx"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-24 * time.Hour)
	for _, f := range files {
		if err := os.Chtimes(f, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

// busyApp writes to a database without waiting for a lock, until it is stopped.
// Between two writes it pauses for as long as the last one took, on a busy machine
// too: one that never does can keep the write lock from a daily snapshot for
// several of its tries, a second each.
type busyApp struct {
	refused, written int
	largest          int64 // the WAL
	stop             func()
}

func writing(t *testing.T, path string) *busyApp {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	a, end, done := &busyApp{}, make(chan struct{}), make(chan struct{})
	a.stop = sync.OnceFunc(func() { close(end); <-done; _ = db.Close() })
	t.Cleanup(a.stop)
	go func() {
		defer close(done)
		took := time.Duration(0)
		for i := 0; ; i++ {
			select {
			case <-end:
				return
			case <-time.After(max(20*time.Millisecond, took)):
			}
			began := time.Now()
			if _, err := db.Exec(`INSERT INTO t (body) VALUES (?)`, fmt.Sprint(i, strings.Repeat("x", 3000))); err == nil {
				a.written++
			} else if strings.Contains(err.Error(), "locked") {
				a.refused++
			} else {
				t.Errorf("the app's write: %v", err)
				return
			}
			took = time.Since(began)
			if fi, err := os.Stat(path + "-wal"); err == nil {
				a.largest = max(a.largest, fi.Size())
			}
		}
	}()
	return a
}

// rowsOf is what t holds.
func rowsOf(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id, body FROM t ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	h, n := sha256.New(), 0
	for ; rows.Next(); n++ {
		var id int
		var body string
		if err := rows.Scan(&id, &body); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(h, id, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d rows, %x", n, h.Sum(nil)[:6])
}

// givesBack restores c and wants what the database at path holds.
func givesBack(t *testing.T, c *heldL0, path string) {
	t.Helper()
	opt := litestream.NewRestoreOptions()
	opt.OutputPath = filepath.Join(t.TempDir(), "restored.db")
	if err := litestream.NewReplicaWithClient(nil, c.ReplicaClient).Restore(ctx, opt); err != nil {
		t.Fatal(err)
	}
	if err := lease.CheckDB(opt.OutputPath); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsOf(t, opt.OutputPath), rowsOf(t, path); got != want {
		t.Errorf("the backup gives %s, the database holds %s", got, want)
	}
}

// refusing has c refuse every upload, and closes what it returns at the first.
func (c *heldL0) refusing() chan struct{} {
	first := make(chan struct{})
	c.onRefuse = func(n int64) {
		if n == 1 {
			close(first)
		}
	}
	c.refuse.Store(1)
	return first
}

// fencedStarts are the two starts that wait for a first upload.
var fencedStarts = map[string]func(t *testing.T) (*leasetest.LockFixture, *heldL0, string){
	"continuous": continuing,
	"not proven": func(t *testing.T) (*leasetest.LockFixture, *heldL0, string) {
		haBox(t)
		fx := leasetest.NewLockFixture(t)
		c := newHeldL0(t)
		path := unproven(t, fx, c)
		c.hold.Store(0)
		return fx, c, path
	},
}

// The store takes the first upload late, or refuses it for a while.
func TestAFencedStartsSlowUploadHoldsTheDailySnapshotBack(t *testing.T) {
	for name := range fencedStarts {
		for _, how := range []string{"late", "refused at first"} {
			t.Run(name+"/"+how, func(t *testing.T) { slowFirstUpload(t, name, how) })
		}
	}
}

func slowFirstUpload(t *testing.T, name, how string) {
	fx, c, path := fencedStarts[name](t)
	aDayAgo(t, c)
	waits, letGo := c.held, func() { close(c.release) }
	if how == "late" {
		c.hold.Store(1)
	} else {
		waits, letGo = c.refusing(), func() { c.refuse.Store(0) }
	}
	seen := &countedSnapshots{heldL0: c, at: make(chan int64, 100)}
	own := int64(0) // what the start itself stores
	if name == "not proven" {
		own = 1
		// The daily one asks a second after Open, later on a busy machine. It is
		// found due before that is in, not after.
		c.snapDelay = 4 * time.Second
	}
	h := haHeld(t, fx, "instances/second")
	lease.SetReplicaClientForTest(h, seen)
	h.SetMonitorInterval(50 * time.Millisecond)
	// The fence is given no tick: this is about what comes before it.
	t.Cleanup(lease.SetFenceTicksForTest(make(chan time.Time), make(chan bool)))
	app := make(chan *busyApp, 1) // it begins once the upload waits
	during := int64(-1)
	go func() {
		<-waits
		app <- writing(t, path)
		<-time.After(c.snapDelay + 3*time.Second) // past the start's own snapshot: the daily one asks each second
		during = seen.n.Load()
		letGo()
	}()
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = r.Close(ctx)
		}
	})
	if during != own {
		t.Errorf("%d snapshots were begun while the start waited for its upload, want %d", during, own)
	}
	for after, n := time.After(15*time.Second), int64(0); n <= own; {
		select {
		case n = <-seen.at:
		case <-after:
			t.Fatal("no daily snapshot after the start")
		}
	}
	(<-app).stop()
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	givesBack(t, c, path)
	closed = true
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	givesBack(t, c, path)
}

// A start whose first upload never comes, or that is told to stop meanwhile,
// ends in its time, with the app writing and a daily snapshot due. The next
// start on the same lease serves, and gets its daily snapshot.
func TestAFencedStartThatEndsWithoutItsUpload(t *testing.T) {
	for name, prepare := range fencedStarts {
		for _, how := range []string{"refused", "hangs", "canceled"} {
			t.Run(name+"/"+how, func(t *testing.T) {
				fx, c, path := prepare(t)
				aDayAgo(t, c)
				lease.SetFirstSyncTimeoutForTest(t, 2*time.Second)
				lease.SetImageBudgetForTest(t, 4*time.Second)
				seen := &countedSnapshots{heldL0: c, at: make(chan int64, 100)}
				h := haHeld(t, fx, "instances/second")
				lease.SetReplicaClientForTest(h, seen)
				h.SetMonitorInterval(50 * time.Millisecond)
				t.Cleanup(lease.SetFenceTicksForTest(make(chan time.Time), make(chan bool)))
				start, cancel := context.WithCancel(ctx)
				defer cancel()
				app, waits := make(chan *busyApp, 1), c.held
				if how == "refused" {
					waits = c.refusing()
				} else {
					c.hold.Store(1)
				}
				go func() {
					<-waits
					app <- writing(t, path)
					if how == "canceled" {
						<-time.After(1500 * time.Millisecond)
						cancel()
					}
				}()
				began := time.Now()
				r, err := h.Replicate(start, path, 0)
				if err == nil {
					_ = r.Close(ctx)
					t.Fatal("the start served without its first upload")
				}
				if how == "canceled" && !errors.Is(err, context.Canceled) {
					t.Errorf("the start ended with %v, want it canceled", err)
				}
				if took := time.Since(began); took > 12*time.Second {
					t.Errorf("the start took %s to end", took)
				}
				c.refuse.Store(0)
				c.hold.Store(0)
				for len(seen.at) > 0 { // the failed start's
					<-seen.at
				}
				aDayAgo(t, c)
				r, err = h.Replicate(ctx, path, 0)
				if err != nil {
					t.Fatalf("the next start: %v", err)
				}
				defer func() { _ = r.Close(ctx) }()
				select {
				case <-seen.at:
				case <-time.After(15 * time.Second):
					t.Error("no snapshot after the next start")
				}
				(<-app).stop()
				if err := r.SyncAndWait(ctx); err != nil {
					t.Fatal(err)
				}
				givesBack(t, c, path)
			})
		}
	}
}

// On a box's own clock: the daily snapshot comes right after the start's first
// upload and leaves a row of ours, and the write fence, with its real limit,
// lets the instance go on. The monitor runs each second, as the activator has it.
func TestTheWriteFenceBesideADailySnapshot(t *testing.T) {
	type start struct {
		name string
		r    *lease.Replicator
		c    *heldL0
		path string
		app  *busyApp
		at   chan bool // the fence's samples
	}
	var starts []start
	for name := range fencedStarts {
		for _, busy := range []bool{false, true} {
			fx, c, path := fencedStarts[name](t)
			aDayAgo(t, c)
			c.hold.Store(1)
			own := int64(0) // what the start itself stores
			if name == "not proven" {
				own = 1
				c.snapDelay = 4 * time.Second
			}
			seen := &countedSnapshots{heldL0: c, at: make(chan int64, 100)}
			h := haHeld(t, fx, "instances/second")
			lease.SetReplicaClientForTest(h, seen)
			h.SetMonitorInterval(time.Second)
			s := start{name: fmt.Sprintf("%s, writing: %v", name, busy), c: c, path: path, at: make(chan bool, 1000)}
			tick := time.NewTicker(time.Second) // a real one: the fixtures leave their own behind
			t.Cleanup(tick.Stop)
			t.Cleanup(lease.SetFenceTicksForTest(tick.C, s.at))
			go func() {
				<-c.held
				<-time.After(c.snapDelay + 1500*time.Millisecond) // the daily one asks by then
				close(c.release)
			}()
			var err error
			if s.r, err = h.Replicate(ctx, path, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.r.Close(ctx) })
			if !s.r.FenceArmed() {
				t.Fatal("the fence is not armed")
			}
			if busy {
				s.app = writing(t, path)
			}
			for after, n := time.After(15*time.Second), int64(0); n <= own; {
				select {
				case n = <-seen.at:
				case <-after:
					t.Fatalf("%s: no daily snapshot after the start", s.name)
				}
			}
			starts = append(starts, s)
		}
	}
	<-time.After(35 * time.Second) // a write may wait 30
	for _, s := range starts {
		if isClosed(s.r.Fenced()) {
			t.Errorf("%s: the fence stopped it", s.name)
			continue
		}
		if len(s.at) < 30 {
			t.Errorf("%s: the fence looked only %d times", s.name, len(s.at))
		}
		if s.app != nil {
			s.app.stop()
			if s.app.written < 100 {
				t.Errorf("%s: the app wrote only %d times", s.name, s.app.written)
			}
		}
		if err := s.r.SyncAndWait(ctx); err != nil {
			t.Errorf("%s: %v", s.name, err)
			continue
		}
		givesBack(t, s.c, s.path)
	}
}
