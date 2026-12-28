package lease

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// While a checkpoint of the app's runs, SQLite doesn't say where the WAL ends.
// The snapshot asks again, for longer than one try if need be.
func TestSnapshotWaitsForAnAppsCheckpoint(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]time.Duration{"shorter than a try": 5 * time.Millisecond, "longer than a try": 300 * time.Millisecond, "longer than two": 1500 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := docDB(t)
			g.keepReading()
			g.touchDocs("2", 1, 600)
			shm, err := os.OpenFile(g.path+"-shm", os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer shm.Close()
			// Byte 121 is SQLite's lock for checkpoints, and this kind of lock
			// also holds against the process that took it.
			lock := func(kind int16) error {
				return unix.FcntlFlock(shm.Fd(), unix.F_OFD_SETLK, &unix.Flock_t{Type: kind, Start: 121, Len: 1})
			}
			done := false
			g.hook = func(step string) error {
				if step != "snapshot copied" || done {
					return nil
				}
				done = true
				time.AfterFunc(held, func() {
					if err := lock(unix.F_UNLCK); err != nil {
						t.Error(err)
					}
				})
				return lock(unix.F_WRLCK)
			}
			info, err := g.db.Snapshot(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !done {
				t.Fatal("the checkpoint lock was never held")
			}
			g.wantDocs(info.MaxTXID, "2")
		})
	}
}

// The app's own checkpoint can wait for the write lock, and its commits do. So
// the snapshot lets go of that between its tries, however long the checkpoint
// takes. Here it never ends, and one try more would be a minute later. The app
// waits for half a second, so the snapshot has let go well before that.
func TestNoWriteWaitsForAnAppsCheckpointWithTheSnapshot(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	shm, err := os.OpenFile(g.path+"-shm", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer shm.Close()
	g.db.BusyTimeout = time.Minute
	app := g.connect("busy_timeout(500)")
	if err := app.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	held := make(chan struct{})
	g.hook = func(step string) error {
		if step != "snapshot copied" {
			return nil
		}
		defer close(held)
		return unix.FcntlFlock(shm.Fd(), unix.F_OFD_SETLK, &unix.Flock_t{Type: unix.F_WRLCK, Start: 121, Len: 1})
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := g.db.Snapshot(ctx); done <- err }()
	select {
	case <-held:
	case err := <-done:
		t.Fatalf("case not reached: %v", err)
	}
	if _, err := app.ExecContext(t.Context(), `UPDATE doc SET body = body WHERE id = 1`); err != nil {
		t.Errorf("the app's write: %v", err)
	}
	stop()
	if err := <-done; err == nil {
		t.Error("a snapshot although the WAL's end was never known")
	}
}

// A snapshot that could not begin has lost nothing, so no full image follows it.
// No reader is open here: the WAL starts again.
func TestARefusedSnapshotCostsNoFullImage(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	images := g.images()
	shm, err := os.OpenFile(g.path+"-shm", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer shm.Close()
	lock := func(kind int16) error {
		return unix.FcntlFlock(shm.Fd(), unix.F_OFD_SETLK, &unix.Flock_t{Type: kind, Start: 121, Len: 1})
	}
	g.hook = func(step string) error {
		if step == "snapshot copied" {
			return lock(unix.F_WRLCK)
		}
		return nil
	}
	g.db.BusyTimeout = 50 * time.Millisecond // for each of its tries
	if _, err := g.db.Snapshot(t.Context()); err == nil || !strings.Contains(err.Error(), "another checkpoint runs") {
		t.Fatalf("snapshot = %v, want it refused while the app's checkpoint runs", err)
	}
	g.hook = nil
	if err := lock(unix.F_UNLCK); err != nil {
		t.Fatal(err)
	}
	g.touch(1)
	g.sync()
	if n := g.images() - images; n != 0 {
		t.Errorf("%d full images after it, want none", n)
	}
	g.wantWhole()
}

// An app can cut its WAL to nothing once all of it is backfilled, and then
// there is no WAL to copy from until something commits.
func TestSnapshotAsksAgainWhereTheAppCutTheWAL(t *testing.T) {
	t.Parallel()
	g := docDB(t)
	images := g.images()
	app := g.connect("busy_timeout(5000)")
	tries := 0
	g.hook = func(step string) error {
		if step != "snapshot backfilled" {
			return nil
		}
		// The first try backfills all of the WAL and finds the app writing.
		// The second takes its read lock on the database file alone, and
		// nothing holds the WAL then.
		if tries++; tries == 1 {
			return errors.New("database is locked")
		} else if tries > 2 {
			return nil
		}
		var busy, log, done int
		if err := app.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &log, &done); err != nil {
			return err
		}
		fi, err := os.Stat(g.path + "-wal")
		if err != nil {
			return err
		}
		if busy != 0 || fi.Size() != 0 {
			t.Errorf("case not reached: busy %d, the wal holds %d bytes", busy, fi.Size())
		}
		return nil
	}
	if _, err := g.db.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	if tries != 3 {
		t.Errorf("%d tries, want 3: a busy one, a cut one and one that is made", tries)
	}
	if files, _ := filepath.Glob(filepath.Join(g.replica, "ltx", "9", "*.ltx")); len(files) != 1 {
		t.Errorf("%d snapshots, want 1", len(files))
	}
	g.touch(1)
	g.sync()
	if n := g.images() - images; n != 0 {
		t.Errorf("%d full images, want none", n)
	}
	g.wantDocs(0, "1")
	g.wantWhole()
}

// The row that starts the WAL again after a damaged one can be a second late, as
// when the app has the write lock. What follows the damaged frame is in no backup, so
// a full image is owed however late the row is.
func TestADamagedWALIsFollowedByAFullImageHoweverLateTheRow(t *testing.T) {
	t.Parallel()
	for late := 2 * time.Second; ; late *= 2 {
		g := newGapDB(t, "")
		g.touch(1)
		// The row fails until then, with no lock that could come too late.
		until := time.Now().Add(late)
		g.exec(fmt.Sprintf(`CREATE TRIGGER no_row BEFORE INSERT ON _litestream_seq WHEN (julianday('now') - 2440587.5) * 86400000 < %d BEGIN SELECT RAISE(ABORT, 'no row yet'); END`, until.UnixMilli()))
		g.sync()
		g.touch(11)
		g.damageLastFrame()
		g.touch(12)
		images, rows := g.images(), g.ownRows()
		if _, err := g.db.Snapshot(t.Context()); err == nil {
			t.Fatal("a snapshot past a damaged frame")
		}
		if err := g.db.Sync(t.Context()); err != nil { // a second or so later
			t.Fatal(err)
		}
		if g.ownRows() != rows {
			if late > 20*time.Second {
				t.Fatal("case not reached: the row got in")
			}
			continue // on a slow machine
		}
		<-time.After(time.Until(until) + 10*time.Millisecond)
		for range 3 {
			g.db.WriteOwedRow(t.Context())
			g.sync()
		}
		if n := g.images() - images; n != 1 {
			t.Errorf("%d full images, want 1", n)
		}
		g.wantWhole()
		return
	}
}
