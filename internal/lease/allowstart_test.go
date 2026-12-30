package lease

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// logBox is a database and the litestream that uploads it to path-replica.
type logBox struct {
	t    *testing.T
	path string
	app  *sql.DB
	db   *litestream.DB
}

func startLogBox(t *testing.T, path string) *logBox {
	t.Helper()
	app, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	app.SetMaxOpenConns(1)
	if _, err := app.Exec(`CREATE TABLE IF NOT EXISTS t (id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
		t.Fatal(err)
	}
	b := &logBox{t: t, path: path, app: app, db: litestream.NewDB(path)}
	b.db.MonitorInterval, b.db.CheckpointInterval = 0, 0
	b.db.Replica = litestream.NewReplicaWithClient(b.db, b.replica())
	b.db.Replica.MonitorEnabled = false
	if err := b.db.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.stop)
	return b
}

func (b *logBox) replica() *lsfile.ReplicaClient { return lsfile.NewReplicaClient(b.path + "-replica") }

func (b *logBox) stop() {
	if b.db != nil {
		b.db.Close(context.Background())
		b.app.Close()
		b.db = nil
	}
}

// write is n rows, each its own upload.
func (b *logBox) write(n int, body string) {
	b.t.Helper()
	for range n {
		later()
		if _, err := b.app.Exec(`INSERT INTO t (body) VALUES (?)`, body); err != nil {
			b.t.Fatal(err)
		}
		if err := b.db.Sync(b.t.Context()); err != nil {
			b.t.Fatal(err)
		}
	}
	if err := b.db.Replica.Sync(b.t.Context()); err != nil {
		b.t.Fatal(err)
	}
}

func (b *logBox) snapshot() ltx.TXID {
	b.t.Helper()
	later()
	info, err := b.db.Snapshot(b.t.Context())
	if err != nil {
		b.t.Fatal(err)
	}
	// A snapshot writes its own row: upload it, as a running box does.
	if err := b.db.Sync(b.t.Context()); err != nil {
		b.t.Fatal(err)
	}
	if err := b.db.Replica.Sync(b.t.Context()); err != nil {
		b.t.Fatal(err)
	}
	later()
	return info.MaxTXID
}

func (b *logBox) restartLog() {
	b.t.Helper()
	if err := b.db.Checkpoint(b.t.Context(), "RESTART"); err != nil {
		b.t.Fatal(err)
	}
}

// next is another box, started from what this one has uploaded so far.
func (b *logBox) next(path string) *logBox {
	b.t.Helper()
	if err := os.CopyFS(path+"-replica", os.DirFS(b.path+"-replica")); err != nil {
		b.t.Fatal(err)
	}
	if ok, err := restoreUnjudged(b.t.Context(), lsfile.NewReplicaClient(path+"-replica"), path, 0); !ok || err != nil {
		b.t.Fatal(ok, err)
	}
	return startLogBox(b.t, path)
}

func (b *logBox) last() ltx.TXID {
	b.t.Helper()
	pos, err := b.db.Pos()
	if err != nil {
		b.t.Fatal(err)
	}
	return pos.TXID
}

func mergeUploads(t *testing.T, r *lsfile.ReplicaClient) ltx.FileInfo {
	t.Helper()
	later()
	info, err := litestream.NewCompactor(r, slog.New(slog.NewTextHandler(io.Discard, nil))).Compact(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	// The file store gives it the time of its last upload. A bucket gives the
	// time that it was stored.
	at := time.Now().Add(time.Second)
	if err := os.Chtimes(r.LTXFilePath(1, info.MinTXID, info.MaxTXID), at, at); err != nil {
		t.Fatal(err)
	}
	return *info
}

// take puts one file of from into to, stored at.
func take(t *testing.T, to, from *lsfile.ReplicaClient, level int, lo, hi ltx.TXID, at time.Time) {
	t.Helper()
	body, err := os.ReadFile(from.LTXFilePath(level, lo, hi))
	if err != nil {
		t.Fatal(err)
	}
	p := to.LTXFilePath(level, lo, hi)
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, body, 0o644), os.Chtimes(p, at, at)); err != nil {
		t.Fatal(err)
	}
}

// arrived stores every upload in r again now, as when they arrived late: the
// check reads no file that was there before the snapshot.
func arrived(t *testing.T, r *lsfile.ReplicaClient) *lsfile.ReplicaClient {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(filepath.Dir(r.LTXFilePath(0, 1, 1)), "*.ltx"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		if err := os.Chtimes(f, time.Now(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func withSkew(t *testing.T, d time.Duration) {
	old := hiddenClockSkew
	t.Cleanup(func() { hiddenClockSkew = old })
	hiddenClockSkew = d
}

func refusedStart(t *testing.T, r litestream.ReplicaClient) *RefusedStart {
	t.Helper()
	b, err := ReadRefusedStarts(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Starts) == 0 {
		t.Fatal("the start is not refused")
	}
	return &b.Starts[0]
}

// One database wrote everything, and its clock was set back before the
// snapshot: uploads from before it say they were made after it. (Here every
// clock is right, and the check counts files of the hour before the snapshot
// as newer.) What is found shows no break, and a start that is allowed holds
// every row.
func TestWhatOneRunningDatabaseShows(t *testing.T) {
	withSkew(t, -time.Hour)
	for name, more := range map[string]func(b *logBox){
		"in one log":                 func(b *logBox) { b.write(3, "row"); b.snapshot() },
		"the log began again":        func(b *logBox) { b.restartLog(); b.write(3, "row"); b.snapshot() },
		"uploads after the snapshot": func(b *logBox) { b.write(3, "row"); b.snapshot(); b.write(2, "row") },
		"a merge from before the snapshot": func(b *logBox) {
			m := mergeUploads(b.t, b.replica())
			old := time.Now().Add(-time.Minute)
			if err := os.Chtimes(b.replica().LTXFilePath(1, m.MinTXID, m.MaxTXID), old, old); err != nil {
				b.t.Fatal(err)
			}
			b.write(3, "row")
			b.snapshot()
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := startLogBox(t, filepath.Join(t.TempDir(), "a.db"))
			b.write(4, "row")
			more(b)
			var rows int
			if err := b.app.QueryRow(`SELECT count(*) FROM t`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			s := refusedStart(t, arrived(t, b.replica()))
			found := strings.Join(s.Found, "\n")
			if strings.Contains(found, "NOT") || strings.Contains(found, "gap") || strings.Contains(found, "merged") || !strings.Contains(found, "that is where the upload of its number ends") {
				t.Errorf("it shows a break:\n%s", found)
			}
			if again := strings.Contains(found, "the log began again"); !again {
				t.Errorf("the log began again: %v\n%s", again, found)
			}
			if s.Why.Files != len(s.LeftOut) || len(s.LeftOut) == 0 {
				t.Errorf("%d files left out, %d named", s.Why.Files, len(s.LeftOut))
			}
			out := filepath.Join(t.TempDir(), "o.db")
			if ok, err := restoreUnjudged(t.Context(), b.replica(), out, 0); !ok || err != nil {
				t.Fatal(ok, err)
			}
			db, err := sql.Open("sqlite", out)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var got int
			if err := db.QueryRow(`SELECT count(*) FROM t`).Scan(&got); err != nil || got != rows {
				t.Errorf("%d rows of %d, %v", got, rows, err)
			}
		})
	}
}

// Two boxes wrote under the same numbers, or files are missing or odd: what is
// found says where. In the first four a start without the files left out loses
// the next box's rows. The third is why this is no proof: its uploads and its
// snapshot are one unbroken log.
func TestWhatTwoBoxesShow(t *testing.T) {
	type boxes struct {
		a, b *logBox
		from ltx.TXID // the first number both used
		upTo ltx.TXID // the snapshot's
	}
	// both: a uploads, is lost with a snapshot ahead of its uploads, and b
	// starts from those and writes. Then a's late uploads land, the first late
	// of b's numbers excepted.
	both := func(t *testing.T, writes, keep int) boxes {
		dir := t.TempDir()
		a := startLogBox(t, filepath.Join(dir, "a.db"))
		a.write(4, "before")
		seen := a.last()
		b := a.next(filepath.Join(dir, "b.db"))
		a.write(4, "before")
		upTo := a.snapshot()
		b.write(writes, "after")
		x := boxes{a: a, b: b, from: seen + 1, upTo: upTo}
		at := time.Now()
		for n := x.from + ltx.TXID(keep); n <= x.upTo; n++ {
			take(t, b.replica(), a.replica(), 0, n, n, at)
		}
		take(t, b.replica(), a.replica(), 9, 1, x.upTo, at)
		return x
	}
	for _, tc := range []struct {
		name string
		make func(t *testing.T) *lsfile.ReplicaClient
		skew time.Duration
		says string
		lost bool
	}{
		{name: "as uploads", says: "DOES NOT GO ON", lost: true, make: func(t *testing.T) *lsfile.ReplicaClient {
			return both(t, 2, 2).b.replica()
		}},
		{name: "as a merge of both", says: "a merged file: ", lost: true, make: func(t *testing.T) *lsfile.ReplicaClient {
			x := both(t, 2, 2)
			// b's upload is the last in it, so its time is after the snapshot's.
			mergeUploads(t, x.b.replica())
			return x.b.replica()
		}},
		{name: "the next box's merge beside late uploads that replaced its own", says: "a merged file: ", lost: true, make: func(t *testing.T) *lsfile.ReplicaClient {
			x := both(t, 4, 4)
			mergeUploads(t, x.b.replica())
			for n := x.from; n <= x.upTo; n++ {
				take(t, x.b.replica(), x.a.replica(), 0, n, n, time.Now())
			}
			return x.b.replica()
		}},
		{name: "the next box wrote only the snapshot's number", says: "that is NOT where the upload of its number ends", lost: true, make: func(t *testing.T) *lsfile.ReplicaClient {
			dir := t.TempDir()
			a := startLogBox(t, filepath.Join(dir, "a.db"))
			a.write(4, "before")
			b := a.next(filepath.Join(dir, "b.db"))
			a.write(1, "before")
			upTo := a.snapshot()
			b.write(1, "after")
			take(t, b.replica(), a.replica(), 9, 1, upTo, time.Now())
			return b.replica()
		}},
		{name: "an upload is missing", skew: -time.Hour, says: "after a gap in the numbers", make: func(t *testing.T) *lsfile.ReplicaClient {
			b := startLogBox(t, filepath.Join(t.TempDir(), "a.db"))
			b.write(6, "row")
			b.snapshot()
			if err := os.Remove(b.replica().LTXFilePath(0, b.last()-1, b.last()-1)); err != nil {
				t.Fatal(err)
			}
			return arrived(t, b.replica())
		}},
		{name: "the app was started again between them", skew: -time.Hour, says: "DOES NOT GO ON", make: func(t *testing.T) *lsfile.ReplicaClient {
			b := startLogBox(t, filepath.Join(t.TempDir(), "a.db"))
			b.write(4, "row")
			b.stop()
			b = startLogBox(t, b.path)
			b.write(3, "row")
			b.snapshot()
			return arrived(t, b.replica())
		}},
		{name: "an upload after the snapshot does not go on", skew: -time.Hour, says: "DOES NOT GO ON", make: func(t *testing.T) *lsfile.ReplicaClient {
			b := startLogBox(t, filepath.Join(t.TempDir(), "a.db"))
			b.write(4, "row")
			b.snapshot()
			b.stop()
			b = startLogBox(t, b.path)
			b.write(2, "row")
			return arrived(t, b.replica())
		}},
		{name: "files that name no log", says: "names no log", make: func(t *testing.T) *lsfile.ReplicaClient {
			return hfStore(t, []hf{{0, 1, 1, 0, 0, 3, 'a'}, {0, 2, 2, 700, 0, 1, 'b'}, {9, 1, 2, 100, 0, 3, 'S'}}).ReplicaClient
		}},
		{name: "the next box's snapshot is there too", says: "another snapshot, 0000000000000001-0000000000000032, made ", make: func(t *testing.T) *lsfile.ReplicaClient {
			return hfStore(t, []hf{{9, 1, 60, 100, 0, 3, 'S'}, {9, 1, 50, 700, 0, 3, 'T'}, {0, 41, 50, 700, 0, 1, 'b'}}).ReplicaClient
		}},
		{name: "one of its numbers overlaps the one before", says: "OVERLAPS", make: func(t *testing.T) *lsfile.ReplicaClient {
			return hfStore(t, with(aheadAt50, hf{0, 41, 46, 700, 0, 1, 'b'}, hf{0, 45, 50, 701, 0, 1, 'b'})).ReplicaClient
		}},
		{name: "a snapshot that names no log", says: "nothing says whether that is where", make: func(t *testing.T) *lsfile.ReplicaClient {
			return hfStore(t, with(aheadAt50, hf{0, 41, 50, 700, 0, 1, 'b'})).ReplicaClient
		}},
		{name: "no upload is left", says: "is there\nthe snapshot", make: func(t *testing.T) *lsfile.ReplicaClient {
			return hfStore(t, with(aheadAt50, hf{1, 41, 50, 700, 0, 1, 'b'})).ReplicaClient
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skew == 0 {
				tc.skew = 5 * time.Millisecond
			}
			withSkew(t, tc.skew)
			r := tc.make(t)
			s := refusedStart(t, r)
			if found := strings.Join(s.Found, "\n"); !strings.Contains(found, tc.says) {
				t.Errorf("it doesn't show %q:\n%s", tc.says, found)
			}
			if !tc.lost {
				return
			}
			out := filepath.Join(t.TempDir(), "o.db")
			if ok, err := restoreUnjudged(t.Context(), r, out, 0); !ok || err != nil {
				t.Fatal(ok, err)
			}
			if got := rowsOf(out); !strings.HasSuffix(got, "+0") {
				t.Errorf("the restore holds %s rows (lost box+next box), so nothing was at stake", got)
			}
		})
	}
}
