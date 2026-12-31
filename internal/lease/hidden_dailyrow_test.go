package lease

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// A daily snapshot is followed by one small row of our own. A box that stops or
// is lost around that row, with the app idle, leaves a healthy backup: no start of
// it is refused, on the same box or on another, and allow-start has nothing to stop
// at, also when that box has made its own daily snapshot, written and merged.
func TestADailySnapshotsRowHidesNothing(t *testing.T) {
	defer func(d time.Duration) { hiddenClockSkew = d }(hiddenClockSkew)
	hiddenClockSkew = 5 * time.Millisecond
	for _, tc := range []struct {
		name string
		row  string // how far the row has come: "", "made" or "uploaded"
		lost bool   // the box is lost, or its process killed: nothing more is uploaded
	}{
		{name: "stop before the row is made"},
		{name: "stop with the row made", row: "made"},
		{name: "stop with the row uploaded", row: "uploaded"},
		{name: "lost before the row is made", lost: true},
		{name: "lost with the row made", row: "made", lost: true},
		{name: "lost with the row uploaded", row: "uploaded", lost: true},
	} {
		for _, same := range []bool{true, false} {
			t.Run(tc.name+map[bool]string{true: ", same box", false: ", another box"}[same], func(t *testing.T) {
				defer SetStoreMonitorsOffForTest()()
				ctx := context.Background()
				g := newGapRig(t)
				g.wake("before one")
				before := 1
				fine := func(when string) {
					t.Helper()
					later()
					b, err := ReadRefusedStarts(ctx, lsfile.NewReplicaClient(g.replica))
					if err != nil {
						t.Fatalf("%s: %v\n%s", when, err, listing(t, g.replica))
					}
					if len(b.Starts) != 0 {
						t.Fatalf("%s: a start is refused: %s\n%s", when, b.Starts[0].Why, listing(t, g.replica))
					}
					if f, upload, ahead, err := b.Ahead(ctx); err != nil || ahead {
						t.Fatalf("%s: %v goes further than the newest upload, %s (%v)\n%s", when, f, upload, err, listing(t, g.replica))
					}
					out := filepath.Join(t.TempDir(), "o.db")
					if ok, err := restoreFrom(ctx, lsfile.NewReplicaClient(g.replica), out, 0); err != nil || !ok {
						t.Fatalf("%s: restore: %v %v", when, ok, err)
					}
					has(t, out, "before", before)
				}
				app := openWakeApp(t, g.path)
				r, err := g.held(nil).Replicate(ctx, g.path, 0)
				if err != nil {
					t.Fatal(err)
				}
				if err := r.SyncAndWait(ctx); err != nil {
					t.Fatal(err)
				}
				later()
				if _, err := r.db.Snapshot(ctx); err != nil {
					t.Fatal(err)
				}
				later()
				switch tc.row {
				case "made":
					err = r.db.Sync(ctx)
				case "uploaded":
					err = r.SyncAndWait(ctx)
				}
				if err != nil {
					t.Fatal(err)
				}
				if tc.lost {
					atLoss := filepath.Join(t.TempDir(), "replica")
					copyFinished(t, g.replica, atLoss)
					app.Close()
					r.Abandon(ctx)
					g.replica = atLoss
					g.backend = &lockStore{}
				} else {
					app.Close()
					if err := r.Close(ctx); err != nil {
						t.Fatal(err)
					}
				}
				fine("after the stop")
				if !same {
					useContinuityDir(t)
					g.path = filepath.Join(t.TempDir(), "app.db")
					if ok, err := restoreFrom(ctx, lsfile.NewReplicaClient(g.replica), g.path, 0); err != nil || !ok {
						t.Fatalf("the next box's restore: %v %v", ok, err)
					}
				}
				app = openWakeApp(t, g.path)
				if r, err = g.held(nil).Replicate(ctx, g.path, 0); err != nil {
					t.Fatal(err)
				}
				if err := r.SyncAndWait(ctx); err != nil {
					t.Fatal(err)
				}
				fine("after the start")
				later()
				if _, err := r.db.Snapshot(ctx); err != nil {
					t.Fatal(err)
				}
				fine("after the next box's own snapshot")
				wakeExec(t, app, `INSERT INTO t (body) VALUES ('before two')`)
				before++
				if err := r.SyncAndWait(ctx); err != nil {
					t.Fatal(err)
				}
				fine("after a write")
				mergeUploads(t, lsfile.NewReplicaClient(g.replica))
				fine("after a merge")
				app.Close()
				if err := r.Close(ctx); err != nil {
					t.Fatal(err)
				}
				fine("after the next stop")
			})
		}
	}
}

// copyFinished copies a replica's finished uploads, with their times, while
// the box may still be uploading. An upload that hasn't finished has a name
// ending in .tmp until it's renamed: no listing returns it and no restore
// reads it. The copy holds one, cut short, so the next box meets it.
func copyFinished(t *testing.T, from, to string) {
	t.Helper()
	last := copyLevel(t, from, to, "*")
	unfinished := lsfile.NewReplicaClient(to).LTXFilePath(0, last+1, last+1) + ".tmp"
	if err := os.WriteFile(unfinished, []byte("cut short"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// copyLevel copies the finished uploads of one level, or of all ("*"), and
// returns the highest number among them.
func copyLevel(t *testing.T, from, to, level string) (last ltx.TXID) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(from, "ltx", level, "*.ltx"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(from, f)
		at := filepath.Join(to, rel)
		if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o755), os.WriteFile(at, body, 0o644), os.Chtimes(at, st.ModTime(), st.ModTime())); err != nil {
			t.Fatal(err)
		}
		if _, txid, err := ltx.ParseFilename(filepath.Base(f)); err != nil {
			t.Fatal(err)
		} else if txid > last {
			last = txid
		}
	}
	return last
}
