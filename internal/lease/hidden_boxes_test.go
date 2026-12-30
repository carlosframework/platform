package lease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
)

type fileAt struct {
	level int
	path  string
}

// later lets the clock move on: a file's time is the clock's.
func later() { time.Sleep(15 * time.Millisecond) }

func filesOf(t *testing.T, replica string) (out []fileAt) {
	t.Helper()
	for level := 0; level <= 9; level++ {
		ents, _ := os.ReadDir(filepath.Join(replica, "ltx", fmt.Sprint(level)))
		for _, e := range ents {
			out = append(out, fileAt{level, filepath.Join(replica, "ltx", fmt.Sprint(level), e.Name())})
		}
	}
	return out
}

// hiddenGot is what a restore of replica gives with nothing checked: the
// rows of the lost box and of the next one.
func hiddenGot(t *testing.T, replica string) string {
	out := filepath.Join(t.TempDir(), "o.db")
	if _, err := restoreUnjudged(context.Background(), lsfile.NewReplicaClient(replica), out, 0); err != nil {
		return "FAILS"
	}
	return rowsOf(out)
}

// rowsOf is how many rows of the lost box and of the next one the database
// at path holds.
func rowsOf(path string) string {
	db, _ := sql.Open("sqlite", path)
	defer db.Close()
	var a, b int
	if err := db.QueryRow(`SELECT count(*) FILTER (WHERE body LIKE 'before%'), count(*) FILTER (WHERE body LIKE 'after%') FROM t`).Scan(&a, &b); err != nil {
		return "CORRUPT"
	}
	var ok string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
		return "CORRUPT"
	}
	return fmt.Sprintf("%d+%d", a, b)
}

// The damage with real boxes: a box is lost with its snapshot ahead of its
// uploads, and the next one, on a release that numbers after the uploads,
// writes below it. The check refuses every replica whose restore is not the
// database the next box had, also when late uploads of the lost box replaced
// files the next one wrote, and none where no box wrote below the snapshot.
// Between the two, a merge that passes the snapshot can restore to the right
// database and still be refused.
func TestHiddenFilesOfRealBoxes(t *testing.T) {
	defer func(d time.Duration) { hiddenClockSkew = d }(hiddenClockSkew)
	hiddenClockSkew = 5 * time.Millisecond
	const pending = 8
	type c struct {
		name         string
		uploadedLate int // of the lost box's L0 files, sent before its snapshot and stored after it
		writes       int
		mergeAt      int // merge and prune L0 after this many of the next box's writes
		snapLate     bool
		past         bool // the next box numbers past the snapshot, as this release does
		sleepMerge   bool // no loss: the same box merges a day later
	}
	cases := []c{
		{name: "uploads stopped, box lost"},
		{name: "uploads stopped, 3 stored late", uploadedLate: 3},
		{name: "healthy, slept, merged later", sleepMerge: true},
		{name: "next box wrote 1", writes: 1},
		{name: "next box wrote 5", writes: 5},
		{name: "next box wrote 1, snapshot stored late", writes: 1, snapLate: true},
		{name: "next box wrote 2, 3 stored late over it", writes: 2, uploadedLate: 3},
	}
	for _, w := range []int{1, 14} {
		cases = append(cases, c{name: fmt.Sprintf("next box, on this release, wrote %d", w), writes: w, past: true, mergeAt: w - 1})
	}
	for _, w := range []int{8, 14} {
		for _, m := range []int{1, 7} {
			cases = append(cases, c{name: fmt.Sprintf("next box wrote %d, merged at %d", w, m), writes: w, mergeAt: m})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer SetStoreMonitorsOffForTest()()
			ctx := context.Background()
			g := newGapRig(t)
			g.wake("first wake")
			app := openWakeApp(t, g.path)
			r, err := g.held(nil).Replicate(ctx, g.path, 24*time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.SyncAndWait(ctx); err != nil {
				t.Fatal(err)
			}
			atLoss := filepath.Join(t.TempDir(), "r")
			copyAll := func() {
				os.RemoveAll(atLoss)
				if err := os.CopyFS(atLoss, os.DirFS(g.replica)); err != nil {
					t.Fatal(err)
				}
			}
			for i := range pending {
				wakeExec(t, app, fmt.Sprintf(`INSERT INTO t (body) VALUES ('before the loss %d')`, i))
				if err := r.db.Sync(ctx); err != nil {
					t.Fatal(err)
				}
			}
			compact := func(replica string) {
				comp := litestream.NewCompactor(lsfile.NewReplicaClient(replica), slog.New(slog.NewTextHandler(io.Discard, nil)))
				if _, err := comp.Compact(ctx, 1); err != nil {
					t.Logf("compact: %v", err)
				}
			}
			if tc.sleepMerge {
				if err := r.SyncAndWait(ctx); err != nil {
					t.Fatal(err)
				}
			}
			copyAll()
			before := filesOf(t, g.replica)
			later()
			if _, err := r.db.Snapshot(ctx); err != nil {
				t.Fatal(err)
			}
			snaps := map[string][]byte{}
			for _, f := range filesOf(t, g.replica) {
				if f.level == 9 {
					raw, _ := os.ReadFile(f.path)
					rel, _ := filepath.Rel(g.replica, f.path)
					snaps[rel] = raw
				}
			}
			app.Close()
			later()
			r.Abandon(ctx) // uploads the rest, which is what "stored late" takes from
			late := map[string][]byte{}
			seen := map[string]bool{}
			for _, f := range before {
				seen[filepath.Base(f.path)] = true
			}
			for _, f := range filesOf(t, g.replica) {
				if f.level == 0 && !seen[filepath.Base(f.path)] && len(late) < tc.uploadedLate {
					raw, _ := os.ReadFile(f.path)
					rel, _ := filepath.Rel(g.replica, f.path)
					late[rel] = raw
				}
			}
			put := func(m map[string][]byte) {
				for rel, raw := range m {
					p := filepath.Join(atLoss, rel)
					os.MkdirAll(filepath.Dir(p), 0o755)
					if err := os.WriteFile(p, raw, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			put(snaps) // the next box always sees it: it restores it
			later()
			g.replica, g.backend = atLoss, &lockStore{}
			if tc.sleepMerge {
				compact(atLoss)
			}
			if tc.writes > 0 {
				g.path = filepath.Join(t.TempDir(), "app.db")
				if ok, err := restoreFrom(ctx, lsfile.NewReplicaClient(g.replica), g.path, 0); err != nil || !ok {
					t.Fatal(ok, err)
				}
				if !tc.past {
					// An earlier release numbers after the uploads
					// whatever snapshot is there: this one does when it
					// sees none.
					for rel := range snaps {
						if err := os.Remove(filepath.Join(atLoss, rel)); err != nil {
							t.Fatal(err)
						}
					}
				}
				app = openWakeApp(t, g.path)
				r, err = g.held(nil).Replicate(ctx, g.path, 0)
				if err != nil {
					t.Fatal(err)
				}
				for i := range tc.writes {
					wakeExec(t, app, fmt.Sprintf(`INSERT INTO t (body) VALUES ('after the loss %d' || hex(zeroblob(6000)))`, i))
					if err := r.SyncAndWait(ctx); err != nil {
						t.Fatal(err)
					}
					if i+1 == tc.mergeAt {
						compact(atLoss)
					}
				}
				app.Close()
				if err := r.Close(ctx); err != nil {
					t.Fatal(err)
				}
				if tc.mergeAt > 0 {
					compact(atLoss)
					for _, f := range filesOf(t, atLoss) {
						if f.level == 0 {
							os.Remove(f.path)
						}
					}
				}
			}
			for rel, raw := range snaps {
				if _, err := os.Stat(filepath.Join(atLoss, rel)); err != nil || tc.snapLate {
					put(map[string][]byte{rel: raw})
				}
			}
			put(late)
			res := hiddenGot(t, atLoss)
			good := res == fmt.Sprintf("%d+%d", pending, tc.writes)
			c := lsfile.NewReplicaClient(atLoss)
			err = CheckRestore(ctx, c, 0)
			if err != nil && !errors.Is(err, ErrHiddenFiles) {
				t.Fatal(err)
			}
			passes := err == nil
			if damaged := tc.writes > 0 && !tc.past; passes && !good || !passes && !damaged {
				t.Errorf("a restore gives %s, and the check says %v", res, err)
			}
			out := filepath.Join(t.TempDir(), "o.db")
			if ok, rerr := restoreFrom(ctx, c, out, 0); ok != passes || (rerr == nil) != passes {
				t.Errorf("restoreFrom: %v, %v", ok, rerr)
			}
			if left, _ := os.ReadDir(filepath.Dir(out)); !passes && len(left) > 0 {
				t.Errorf("a refused restore left %v", left)
			}
			// No earlier moment is given back either, once the next box wrote below
			// the snapshot. One that numbered past it leaves every moment readable.
			_, at := atMoment(t, c, time.Now().Add(time.Minute))
			if errors.Is(at, ErrHiddenFiles) == passes {
				t.Errorf("a restore to a moment: %v, and the newest copy passes: %v", at, passes)
			}
		})
	}
}
