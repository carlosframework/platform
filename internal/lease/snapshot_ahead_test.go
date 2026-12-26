package lease

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// The replica's own snapshot is written from the local position, whatever
// L0 has reached. On a batched (5m) or daily class the two are apart for
// most of the day, so a box lost after the day's snapshot and before the
// next upload leaves a snapshot ahead of the newest L0. The next box
// restores that snapshot whole, but litestream numbers it on from the
// newest L0 (checkDatabaseBehindReplica), below the snapshot. Everything
// that box then backs up sits at or under a snapshot the restore plan
// starts from.
func TestAColdStartBehindItsNewestSnapshotKeepsWhatItBacksUp(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stream  bool // the default class, its L0 uploads failing for a while
		pending int  // local transactions the snapshot holds and L0 does not
		writes  int  // transactions the next box backs up
	}{
		{"none pending", false, 0, 1},
		{"one pending", false, 1, 1},
		{"two pending", false, 2, 1},
		{"ten pending, one write", false, 10, 1},
		{"ten pending, passed by three", false, 10, 13},
		{"default class, uploads failing", true, 10, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer SetStoreMonitorsOffForTest()()
			ctx := context.Background()
			g := newGapRig(t)
			g.wake("first wake")

			// The first box, on the daily class: a day's writes reach the
			// local L0, the snapshot runs, and the box is lost.
			app := openWakeApp(t, g.path)
			store := &failingL0{ReplicaClient: serialFile(g.replica)}
			class := 24 * time.Hour
			if tc.stream {
				class = 0
			}
			r, err := g.held(store).Replicate(ctx, g.path, class)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.SyncAndWait(ctx); err != nil {
				t.Fatal(err)
			}
			store.failing.Store(tc.stream)
			for i := range tc.pending {
				wakeExec(t, app, fmt.Sprintf(`INSERT INTO t (body) VALUES ('before the loss %d')`, i))
				if err := r.db.Sync(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.db.Snapshot(ctx); err != nil {
				t.Fatal(err)
			}
			// What the bucket holds as the box dies. Abandon's own close
			// would still upload, which a lost box doesn't, so the copy is
			// taken first and the next box gets the copy.
			atLoss := filepath.Join(t.TempDir(), "replica")
			if err := os.CopyFS(atLoss, os.DirFS(g.replica)); err != nil {
				t.Fatal(err)
			}
			store.failing.Store(false)
			app.Close()
			r.Abandon(ctx)
			g.replica, g.backend = atLoss, &lockStore{}
			t.Logf("after the loss: %s", listing(t, g.replica))

			// The next box: nothing local, a restore, a normal life with a
			// clean stop.
			g.path = filepath.Join(t.TempDir(), "app.db")
			if ok, err := restoreFrom(ctx, lsfile.NewReplicaClient(g.replica), g.path, 0); err != nil || !ok {
				t.Fatalf("restore on the next box: %v, %v", ok, err)
			}
			has(t, g.path, "before the loss", tc.pending)
			app = openWakeApp(t, g.path)
			r, err = g.held(nil).Replicate(ctx, g.path, 0)
			if err != nil {
				t.Fatal(err)
			}
			for i := range tc.writes {
				// Each row fills pages of its own, as an app's do.
				wakeExec(t, app, fmt.Sprintf(`INSERT INTO t (body) VALUES ('after the loss %d' || hex(zeroblob(6000)))`, i))
				if err := r.SyncAndWait(ctx); err != nil {
					t.Fatal(err)
				}
			}
			app.Close()
			if err := r.Close(ctx); err != nil {
				t.Fatalf("a clean stop: %v", err)
			}
			t.Logf("after a clean stop: %s", listing(t, g.replica))

			// Any later start from the backup.
			out := filepath.Join(t.TempDir(), "restored.db")
			if ok, err := restoreFrom(ctx, lsfile.NewReplicaClient(g.replica), out, 0); err != nil || !ok {
				t.Fatalf("restore: %v, %v", ok, err)
			}
			has(t, out, "before the loss", tc.pending)
			has(t, out, "after the loss", tc.writes)
		})
	}
}

// lostBox is a box lost with pending transactions in its snapshot that L0
// lacks, and the next box's restore. late holds the files the lost box had
// sent and the store has not taken yet, by their path in the replica.
func lostBox(t *testing.T, g *gapRig, pending int) (late map[string][]byte) {
	t.Helper()
	ctx := context.Background()
	g.wake("first wake")
	app := openWakeApp(t, g.path)
	r, err := g.held(nil).Replicate(ctx, g.path, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	atLoss := filepath.Join(t.TempDir(), "replica")
	if err := os.CopyFS(atLoss, os.DirFS(g.replica)); err != nil {
		t.Fatal(err)
	}
	for i := range pending {
		wakeExec(t, app, fmt.Sprintf(`INSERT INTO t (body) VALUES ('before the loss %d')`, i))
		if err := r.db.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.db.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	app.Close()
	r.Abandon(ctx) // its close uploads the pending L0 files too
	late = map[string][]byte{}
	for _, lvl := range []string{"0", "9"} {
		ents, err := os.ReadDir(filepath.Join(g.replica, "ltx", lvl))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			rel := filepath.Join("ltx", lvl, e.Name())
			if _, err := os.Stat(filepath.Join(atLoss, rel)); err == nil {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(g.replica, rel))
			if err != nil {
				t.Fatal(err)
			}
			late[rel] = raw
		}
	}
	if len(late) < pending+1 {
		t.Fatalf("fixture: %d late files, want %d L0 and a snapshot", len(late), pending)
	}
	g.replica, g.backend = atLoss, &lockStore{}
	g.path = filepath.Join(t.TempDir(), "app.db")
	return late
}

func (g *gapRig) restoreHere() {
	g.t.Helper()
	if ok, err := restoreFrom(context.Background(), lsfile.NewReplicaClient(g.replica), g.path, 0); err != nil || !ok {
		g.t.Fatalf("restore on the next box: %v, %v", ok, err)
	}
}

// landSnapshot stores the snapshot among late, and leaves the rest late.
func landSnapshot(t *testing.T, replica string, late map[string][]byte) {
	t.Helper()
	for rel, raw := range late {
		if filepath.Dir(rel) == filepath.Join("ltx", "9") {
			land(t, replica, map[string][]byte{rel: raw})
			delete(late, rel)
		}
	}
}

func land(t *testing.T, replica string, late map[string][]byte) {
	t.Helper()
	for rel, raw := range late {
		p := filepath.Join(replica, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The last L0 uploads the lost box had sent can be stored after the next
// box listed the replica. They are numbered up to the snapshot, and the next
// box's from past it. Wherever they land, what it backs up is what a
// restore returns, and compaction and retention go on over them.
func TestWhatALostBoxSentLandsLate(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	for _, when := range []string{"as the first sync ends", "after the first writes", "after an L1 compaction"} {
		t.Run(when, func(t *testing.T) {
			ctx := context.Background()
			g := newGapRig(t)
			late := lostBox(t, g, 5)
			landSnapshot(t, g.replica, late)
			g.restoreHere()
			app := openWakeApp(t, g.path)
			if when == "as the first sync ends" {
				beforeImageSync = func() { land(t, g.replica, late) }
				defer func() { beforeImageSync = nil }()
			}
			r, err := g.held(nil).Replicate(ctx, g.path, 0)
			if err != nil {
				t.Fatal(err)
			}
			write := func(i int) {
				wakeExec(t, app, fmt.Sprintf(`INSERT INTO t (body) VALUES ('after the loss %d' || hex(zeroblob(6000)))`, i))
				if err := r.SyncAndWait(ctx); err != nil {
					t.Fatal(err)
				}
			}
			compact := func() {
				if err := CompactForTest(r, 1); err != nil {
					t.Fatalf("L1: %v", err)
				}
				if err := EnforceL0RetentionForTest(r); err != nil {
					t.Fatalf("L0 retention: %v", err)
				}
			}
			write(0)
			if when == "after an L1 compaction" {
				compact()
			}
			if when != "as the first sync ends" {
				land(t, g.replica, late)
			}
			write(1)
			compact()
			write(2)
			compact()
			write(3)
			app.Close()
			if err := r.Close(ctx); err != nil {
				t.Fatal(err)
			}
			t.Logf("at the end: %s", listing(t, g.replica))
			out := filepath.Join(t.TempDir(), "restored.db")
			if ok, err := restoreFrom(ctx, lsfile.NewReplicaClient(g.replica), out, 0); err != nil || !ok {
				t.Fatalf("restore: %v, %v", ok, err)
			}
			has(t, out, "after the loss", 4)
			has(t, out, "before the loss", 5)
		})
	}
}

// An instance hit before this was fixed numbered on below an old snapshot,
// or has since reached or passed it, and is still running on its own,
// newest, copy. While the snapshot shows ahead, its next start numbers a
// full image of that copy past it, whatever its clean record proves. Once the numbers have
// reached it a listing shows nothing, and the next daily snapshot is what
// mends the backup.
func TestAHitInstanceIsRepairedWhileItsCopyIsThere(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	wake := func(h *Held, path string) error {
		r, err := h.Replicate(context.Background(), path, 0)
		if err != nil {
			return err
		}
		return r.Close(context.Background())
	}
	daily := func(h *Held, path string) error {
		r, err := h.Replicate(context.Background(), path, 0)
		if err != nil {
			return err
		}
		_, err = r.db.Snapshot(context.Background())
		return errors.Join(err, r.Close(context.Background()))
	}
	checkpoint := func(h *Held, path string) error {
		_, err := h.Checkpoint(context.Background(), path)
		return errors.Join(err, h.Release(context.Background()))
	}
	for _, tc := range []struct {
		name  string
		at    string // where its numbers are against the old snapshot's
		clean bool   // the record of a clean close is there
		start func(h *Held, path string) error
	}{
		{"below, a wake", "below", true, wake},
		{"below, a wake, no record", "below", false, wake},
		{"below, a move's checkpoint", "below", true, checkpoint},
		{"level with it, the daily snapshot", "level", true, daily},
		{"past it, the daily snapshot", "past", true, daily},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGapRig(t)
			g.wake("first wake")
			old, err := os.ReadFile(filepath.Join(g.replica, "ltx", "0", ltx.FormatFilename(1, 1)))
			if err != nil {
				t.Fatal(err)
			}
			g.wake("newest work " + strings.Repeat("x", 9000)) // on pages the next write leaves alone
			to := ltx.TXID(newestOf(t, g.path))
			if tc.at == "below" {
				to += 40
			}
			land(t, g.replica, map[string][]byte{filepath.Join("ltx", "9", ltx.FormatFilename(1, to)): reheadedImage(t, old, to)})
			if tc.at == "past" {
				g.wake("past it")
				if at := newestOf(t, g.path); at <= uint64(to) || at > uint64(to)+20 {
					t.Fatalf("fixture: at %d, the old snapshot at %d", at, to)
				}
			}
			if !tc.clean {
				if err := clearClean(g.path); err != nil {
					t.Fatal(err)
				}
			}
			if n, err := restoredRows(t, g.replica, "newest work"); err == nil && n != 0 {
				t.Fatal("fixture: a restore still holds the newest work")
			}
			if err := tc.start(g.held(nil), g.path); err != nil {
				t.Fatal(err)
			}
			if n, err := restoredRows(t, g.replica, "newest work"); err != nil || n != 1 {
				t.Fatalf("restore after the start: %d of the newest work, %v (%s)", n, err, listing(t, g.replica))
			}
		})
	}
}

func newestOf(t *testing.T, dbPath string) uint64 {
	t.Helper()
	st, ok := currentState(dbPath)
	if !ok {
		t.Fatal("fixture: no local history")
	}
	return st.TXID
}

// restoredRows restores the replica and counts the rows whose body starts
// with prefix.
func restoredRows(t *testing.T, replica, prefix string) (int, error) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "restored.db")
	if ok, err := restoreFrom(context.Background(), lsfile.NewReplicaClient(replica), out, 0); err != nil || !ok {
		return 0, fmt.Errorf("restore: %v, %w", ok, err)
	}
	db, err := sql.Open("sqlite", out)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var ok string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
		return 0, fmt.Errorf("integrity %s: %w", ok, err)
	}
	var n int
	err = db.QueryRow(`SELECT count(*) FROM t WHERE body LIKE ? || '%'`, prefix).Scan(&n)
	return n, err
}

// The box isn't lost: its process dies with the snapshot ahead of the
// uploads and newer transactions still local, and starts again on the same
// copy. It sends those, and is numbered past them.
func TestAStartOnACopyPastItsOwnSnapshot(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	shutdownSyncTimeout.Store(int64(50 * time.Millisecond))
	defer shutdownSyncTimeout.Store(int64(litestream.DefaultShutdownSyncTimeout))
	ctx := context.Background()
	g := newGapRig(t)
	g.wake("first wake")
	app := openWakeApp(t, g.path)
	store := &failingL0{ReplicaClient: serialFile(g.replica)}
	r, err := g.held(store).Replicate(ctx, g.path, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	store.failing.Store(true)
	for i := range 6 {
		wakeExec(t, app, fmt.Sprintf(`INSERT INTO t (body) VALUES ('never uploaded %d')`, i))
		if err := r.db.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			if _, err := r.db.Snapshot(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	app.Close()
	r.Abandon(ctx)
	g.backend = &lockStore{}
	g.wake("after the crash")
	if got := listing(t, g.replica); strings.Count(got, "L9[") != 1 {
		t.Fatalf("the start waited for a snapshot, not for its image: %s", got)
	}
	for body, want := range map[string]int{"never uploaded": 6, "after the crash": 1} {
		if n, err := restoredRows(t, g.replica, body); err != nil || n != want {
			t.Fatalf("restore: %d of %d %q, %v (%s)", n, want, body, err, listing(t, g.replica))
		}
	}
}

// The note of the snapshot a start resumed from is created where the app can
// write, and never through a link.
func TestTheResumeNoteFollowsNoLink(t *testing.T) {
	dir := t.TempDir()
	db := litestream.NewDB(filepath.Join(dir, "app.db"))
	if err := os.MkdirAll(db.LTXLevelDir(0), 0o755); err != nil {
		t.Fatal(err)
	}
	const at = ltx.TXID(7)
	note := filepath.Join(db.LTXLevelDir(0), "resume-"+at.String())
	kept, missing := filepath.Join(dir, "kept"), filepath.Join(dir, "missing")
	if err := os.WriteFile(kept, []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{kept, missing} {
		if err := os.Symlink(target, note); err != nil {
			t.Fatal(err)
		}
		if err := db.SetResumePoint(at); !errors.Is(err, os.ErrExist) {
			t.Fatalf("over a link to %s: %v", filepath.Base(target), err)
		}
		if err := os.Remove(note); err != nil {
			t.Fatal(err)
		}
	}
	if raw, err := os.ReadFile(kept); err != nil || string(raw) != "kept" {
		t.Fatalf("the link's target: %q %v", raw, err)
	}
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the link's missing target: %v", err)
	}
	if err := db.SetResumePoint(at); err != nil {
		t.Fatalf("with the name free: %v", err)
	}
	if pos, err := db.Pos(); err != nil || pos.TXID != at {
		t.Fatalf("position %v %v, want %d", pos, err, at)
	}
}

// A start that died after it noted the snapshot, before its image was
// written, does not keep the next one from starting: whether the snapshot is
// still the newest, a newer one has landed since, or something else has a
// note's name.
func TestAStartAfterOneThatDiedAtItsNote(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	const at = 3 << 24
	for _, tc := range []struct {
		name  string
		newer uint64 // a snapshot that landed after the note
		plant func(t *testing.T, l0 string)
	}{
		{"the same snapshot", 0, nil},
		{"a newer snapshot", at + 5, nil},
		{"a newer snapshot, and a link with a note's name", at + 5, func(t *testing.T, l0 string) {
			target := filepath.Join(t.TempDir(), "target")
			if err := os.WriteFile(target, []byte("kept"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if raw, err := os.ReadFile(target); err != nil || string(raw) != "kept" {
					t.Errorf("the link's target: %q %v", raw, err)
				}
			})
			// The start empties the directory before it notes anything, so the
			// link goes and its target stays. That the note itself follows no
			// link is TestTheResumeNoteFollowsNoLink's.
			if err := os.Remove(filepath.Join(l0, "resume-"+ltx.TXID(at).String())); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(l0, "resume-"+ltx.TXID(at+4).String())); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGapRig(t)
			g.wake("first wake")
			raw, err := os.ReadFile(filepath.Join(g.replica, "ltx", "0", ltx.FormatFilename(1, 1)))
			if err != nil {
				t.Fatal(err)
			}
			snapshot := func(n uint64) {
				land(t, g.replica, map[string][]byte{filepath.Join("ltx", "9", ltx.FormatFilename(1, ltx.TXID(n))): reheadedImage(t, raw, ltx.TXID(n))})
			}
			snapshot(at)
			g.path = filepath.Join(t.TempDir(), "app.db")
			g.restoreHere()
			// What the start that died left: its note, and no level 0 file.
			l0 := filepath.Join(metaPathOf(g.path), "ltx", "0")
			if err := os.RemoveAll(l0); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(l0, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(l0, "resume-"+ltx.TXID(at).String()), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.plant != nil {
				tc.plant(t, l0)
			}
			if tc.newer != 0 {
				snapshot(tc.newer)
			}
			g.wake("after the crash")
			if n, err := restoredRows(t, g.replica, "after the crash"); err != nil || n != 1 {
				t.Fatalf("restore: %d rows, %v (%s)", n, err, listing(t, g.replica))
			}
		})
	}
}

// A snapshot can be any distance past the uploads. The next start numbers
// past it whatever that is.
func TestAStartNumbersPastASnapshotFarAhead(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	g := newGapRig(t)
	g.wake("first wake")
	raw, err := os.ReadFile(filepath.Join(g.replica, "ltx", "0", ltx.FormatFilename(1, 1)))
	if err != nil {
		t.Fatal(err)
	}
	const at = 3 << 24
	land(t, g.replica, map[string][]byte{filepath.Join("ltx", "9", ltx.FormatFilename(1, at)): reheadedImage(t, raw, at)})
	g.path = filepath.Join(t.TempDir(), "app.db")
	g.restoreHere()
	g.wake("after the loss")
	if n, err := restoredRows(t, g.replica, "after the loss"); err != nil || n != 1 {
		t.Fatalf("restore: %d rows, %v (%s)", n, err, listing(t, g.replica))
	}
}

// A start whose replica shows nothing wrong waits on no upload: with the
// store refusing every one it serves, and what it could not send goes
// later, as single transactions.
func TestAHealthyStartWaitsOnNoUpload(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	ctx := context.Background()
	g := newGapRig(t)
	g.wake("first wake")
	at := newestOf(t, g.path)
	store := &failingL0{ReplicaClient: serialFile(g.replica), all: true}
	store.failing.Store(true)
	app := openWakeApp(t, g.path)
	r, err := g.held(store).Replicate(ctx, g.path, 0)
	if err != nil {
		t.Fatalf("a healthy start waited on an upload: %v", err)
	}
	wakeExec(t, app, `INSERT INTO t (body) VALUES ('served')`)
	store.failing.Store(false)
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	app.Close()
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for tx := ltx.TXID(at) + 1; tx <= ltx.TXID(newestOf(t, g.path)); tx++ {
		p := filepath.Join(g.replica, "ltx", "0", ltx.FormatFilename(tx, tx))
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("what the start could not send did not go later: %v", err)
		}
		if fullImage(p) {
			t.Fatalf("a full image was sent: %s", p)
		}
	}
	if n, err := restoredRows(t, g.replica, "served"); err != nil || n != 1 {
		t.Fatalf("restore: %d, %v", n, err)
	}
}

// The first upload past the snapshot fails, for a start that waits for it
// and for one that doesn't, or the process is killed first. Nothing is
// skipped and nothing stays stuck: what was numbered goes up later, and the
// snapshot the numbers went on from is then no longer kept on disk.
func TestAFailedUploadPastTheSnapshotGoesUpLater(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	shutdownSyncTimeout.Store(int64(50 * time.Millisecond))
	defer shutdownSyncTimeout.Store(int64(litestream.DefaultShutdownSyncTimeout))
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		sameBox   bool // a box whose copy is whole and proven: its start waits on no upload
		straggler bool // the last transaction before the snapshot lands before the retry
	}{{"a new box", false, false}, {"a new box, level 0 catches up", false, true}, {"the same box", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGapRig(t)
			var late map[string][]byte
			if tc.sameBox {
				g.wake("before the loss")
				old, err := os.ReadFile(filepath.Join(g.replica, "ltx", "0", ltx.FormatFilename(1, 1)))
				if err != nil {
					t.Fatal(err)
				}
				land(t, g.replica, map[string][]byte{filepath.Join("ltx", "9", ltx.FormatFilename(1, 40)): reheadedImage(t, old, 40)})
			} else {
				late = lostBox(t, g, 1)
				landSnapshot(t, g.replica, late)
				g.restoreHere()
			}
			store := &failingL0{ReplicaClient: serialFile(g.replica)}
			store.failing.Store(true)
			app := openWakeApp(t, g.path)
			defer app.Close()
			h := g.held(store)
			r, err := h.Replicate(ctx, g.path, 0)
			if (err == nil) != tc.sameBox {
				t.Fatalf("a start with no upload getting through: %v", err)
			}
			if err != nil {
				_ = h.Release(ctx)
				if tc.straggler {
					land(t, g.replica, late)
				}
				g.backend = &lockStore{}
				store.failing.Store(false)
				if r, err = g.held(store).Replicate(ctx, g.path, 0); err != nil {
					t.Fatalf("the start after: %v (%s)", err, listing(t, g.replica))
				}
			}
			wakeExec(t, app, `INSERT INTO t (body) VALUES ('after it')`)
			if err := r.db.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if tc.sameBox {
				if err := r.db.Replica.Sync(ctx); err == nil {
					t.Fatal("fixture: an upload got through")
				}
				store.failing.Store(false)
			}
			if err := r.SyncAndWait(ctx); err != nil {
				t.Fatal(err)
			}
			if err := CompactForTest(r, 1); err != nil {
				t.Fatal(err)
			}
			for body, want := range map[string]int{"before the loss": 1, "after it": 1} {
				if n, err := restoredRows(t, g.replica, body); err != nil || n != want {
					t.Errorf("restore: %d of %d %q, %v (%s)", n, want, body, err, listing(t, g.replica))
				}
			}
			if left := names(t, filepath.Join(metaPathOf(g.path), "ltx", "0")); strings.Contains(left, "resume-") {
				t.Errorf("the note of the snapshot is still there: %s", left)
			}
			app.Close()
			if err := r.Close(ctx); err != nil {
				t.Fatal(err)
			}

			// A process killed between the upload and that leaves it there.
			kept := filepath.Join(metaPathOf(g.path), "ltx", "0", "resume-"+ltx.TXID(3).String())
			if err := os.WriteFile(kept, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			g.backend = &lockStore{}
			g.wake("after a kill")
			if _, err := os.Stat(kept); !os.IsNotExist(err) {
				t.Errorf("the note a killed process left is still there: %v", err)
			}
		})
	}
}

func names(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return strings.Join(out, " ")
}

// reheadedImage is the full image raw as a snapshot of 1 to max.
func reheadedImage(t *testing.T, raw []byte, max ltx.TXID) []byte {
	t.Helper()
	return reheaded(t, raw, 1, max)
}

// reheaded is the file raw numbered min to max.
func reheaded(t *testing.T, raw []byte, min, max ltx.TXID) []byte {
	t.Helper()
	return rewritten(t, raw, func(h *ltx.Header) { h.MinTXID, h.MaxTXID = min, max })
}

// rewritten is the file raw with its header changed.
func rewritten(t *testing.T, raw []byte, change func(*ltx.Header)) []byte {
	t.Helper()
	dec := ltx.NewDecoder(bytes.NewReader(raw))
	if err := dec.DecodeHeader(); err != nil {
		t.Fatal(err)
	}
	h := dec.Header()
	change(&h)
	var out bytes.Buffer
	enc, err := ltx.NewEncoder(&out)
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.EncodeHeader(h); err != nil {
		t.Fatal(err)
	}
	page := make([]byte, h.PageSize)
	for {
		var ph ltx.PageHeader
		if err := dec.DecodePage(&ph, page); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if err := enc.EncodePage(ltx.PageHeader{Pgno: ph.Pgno}, page); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// A start that cannot read how far the snapshots go does not serve: it
// would number on blind. It leaves the replica as it was, and the next
// start goes through.
func TestAStartThatCannotReadTheSnapshotsRefuses(t *testing.T) {
	for name, half := range map[string]bool{"none of them": false, "only the first": true} {
		t.Run(name, func(t *testing.T) { cannotReadTheSnapshots(t, half) })
	}
}

func cannotReadTheSnapshots(t *testing.T, half bool) {
	defer SetStoreMonitorsOffForTest()()
	g := newGapRig(t)
	lostBox(t, g, 3)
	g.restoreHere()
	if half {
		_, uploads := g.files()
		g.snapshotAt(1)
		g.snapshotAt(uploads + 500)
	}
	before := listing(t, g.replica)
	h := g.held(&unlistable{ReplicaClient: serialFile(g.replica), level: litestream.SnapshotLevel, half: half})
	_, err := h.Replicate(context.Background(), g.path, 0)
	if err == nil || !strings.Contains(err.Error(), "max snapshot ltx file") {
		t.Fatalf("Replicate with the snapshots unreadable: %v", err)
	}
	_ = h.Release(context.Background())
	if after := listing(t, g.replica); after != before {
		t.Fatalf("the refused start wrote: %s, was %s", after, before)
	}
	g.wake("after the refusal")
	out := filepath.Join(t.TempDir(), "restored.db")
	if ok, err := restoreFrom(context.Background(), lsfile.NewReplicaClient(g.replica), out, 0); err != nil || !ok {
		t.Fatal(ok, err)
	}
	has(t, out, "after the refusal", 1)
}

// unlistable is a store whose listing of one level fails part way, as a
// failed page does: the iterator ends as if the level were empty.
type unlistable struct {
	litestream.ReplicaClient
	level int
	half  bool // after its first file
}

func (c *unlistable) LTXFiles(ctx context.Context, level int, seek ltx.TXID, meta bool) (ltx.FileIterator, error) {
	if level == c.level && c.half {
		itr, err := c.ReplicaClient.LTXFiles(ctx, level, seek, meta)
		return &halfList{FileIterator: itr}, err
	}
	if level == c.level {
		return &failedList{}, nil
	}
	return c.ReplicaClient.LTXFiles(ctx, level, seek, meta)
}

type failedList struct{}

func (*failedList) Next() bool          { return false }
func (*failedList) Item() *ltx.FileInfo { return nil }
func (*failedList) Err() error          { return errors.New("list page 1: 500") }
func (*failedList) Close() error        { return nil }

// failingL0 is a store that refuses L0 uploads while failing is set and
// takes everything else, as one that throttles or times out does in part.
type failingL0 struct {
	litestream.ReplicaClient
	failing atomic.Bool
	all     bool // every level, not only the uploads
}

func (c *failingL0) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if (level == 0 || c.all) && c.failing.Load() {
		return nil, errors.New("503 slow down")
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
}

func has(t *testing.T, path, prefix string, want int) {
	t.Helper()
	d, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var ok string
	if err := d.QueryRow(`PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
		t.Errorf("integrity_check: %q, %v", ok, err)
	}
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM t WHERE body LIKE ? || '%'`, prefix).Scan(&n); err != nil {
		t.Errorf("%s: %v", prefix, err)
	} else if n != want {
		t.Errorf("rows %q: %d, want %d", prefix, n, want)
	}
}

func listing(t *testing.T, replica string) string {
	t.Helper()
	var s string
	for _, lvl := range []int{0, 1, 2, litestream.SnapshotLevel} {
		ents, _ := os.ReadDir(filepath.Join(replica, "ltx", fmt.Sprint(lvl)))
		for _, e := range ents {
			if lo, hi, err := ltx.ParseFilename(e.Name()); err == nil {
				s += fmt.Sprintf(" L%d[%d-%d]", lvl, lo, hi)
			}
		}
	}
	return s
}
