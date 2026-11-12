package dbdoor

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/lease"
)

// metaSpy records every useMetadata the listing passes down: the box must
// list LastModified as CreatedAt, exactly as the console's door does
// (listReplicaLevel), never S3 metadata timestamps (spec §6, T6).
type metaSpy struct {
	ReplicaReader
	sawMetadata bool
}

func (m *metaSpy) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	if useMetadata {
		m.sawMetadata = true
	}
	return m.ReplicaReader.LTXFiles(ctx, level, seek, useMetadata)
}

func TestListLevelIsTheDoorsListing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 3)
	spy := &metaSpy{ReplicaReader: lsfile.NewReplicaClient(dir)}
	got, err := ListLevel(context.Background(), spy, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := collect(t, NewClient(newTestDoor(t, dir).do), 0, 0)
	if len(got.Files) != len(want) || spy.sawMetadata {
		t.Fatalf("ListLevel = %d files (metadata %v), the door lists %d", len(got.Files), spy.sawMetadata, len(want))
	}
	for i := range want {
		f := got.Files[i]
		if f.MinTXID != uint64(want[i].MinTXID) || f.MaxTXID != uint64(want[i].MaxTXID) || f.Size != want[i].Size || !f.CreatedAt.Equal(want[i].CreatedAt) {
			t.Fatalf("file %d: %+v, the door lists %+v", i, f, want[i])
		}
	}
	empty, err := ListLevel(context.Background(), spy, 5)
	if err != nil || empty.Files == nil || len(empty.Files) != 0 {
		t.Fatalf("an empty level = %+v, %v; want an empty list", empty, err)
	}
}

// PlanFrom plans what RestoreAsOf through the door restores: the same
// transaction, the same time, the same size, for the newest copy and as of
// a time.
func TestPlanFromMatchesTheDoorsRestore(t *testing.T) {
	dir := t.TempDir()
	src := dbdoortest.Replicate(t, dir, 2)
	at := pause()
	addBatch(t, src, dir, 2)
	for _, when := range []time.Time{{}, at} {
		plan, err := PlanFrom(context.Background(), lsfile.NewReplicaClient(dir), when)
		if err != nil {
			t.Fatal(err)
		}
		got, err := RestoreAsOf(context.Background(), NewClient(newTestDoor(t, dir).do), t.TempDir(), when)
		if err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(got.Path)
		if err != nil {
			t.Fatal(err)
		}
		os.RemoveAll(got.Dir)
		if plan.TXID != got.TXID || !plan.At.Equal(got.At) || plan.RestoredBytes != st.Size() || len(plan.Planned) != plan.Files || plan.Files == 0 {
			t.Fatalf("as of %v: plan %+v; the door restored txid %d at %v, %d bytes", when, plan, got.TXID, got.At, st.Size())
		}
	}
}

func TestPlanFromBeforeHistoryNamesTheOldestPoint(t *testing.T) {
	t.Parallel()
	before := time.Now().Add(-time.Hour)
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 2)
	_, err := PlanFrom(context.Background(), lsfile.NewReplicaClient(dir), before)
	var bh *BeforeHistoryError
	if !errors.As(err, &bh) {
		t.Fatalf("PlanFrom before history = %v", err)
	}
	_, derr := RestoreAsOf(context.Background(), NewClient(newTestDoor(t, dir).do), t.TempDir(), before)
	var dbh *BeforeHistoryError
	if !errors.As(derr, &dbh) || !dbh.Oldest.Equal(bh.Oldest) {
		t.Fatalf("the door says %v, the plan says %v", derr, bh.Oldest)
	}
}

func TestPlanFromAnEmptyReplica(t *testing.T) {
	t.Parallel()
	_, err := PlanFrom(context.Background(), lsfile.NewReplicaClient(t.TempDir()), time.Time{})
	if !errors.Is(err, ErrNothingReplicated) {
		t.Fatalf("PlanFrom on nothing = %v", err)
	}
}

// RestoreLocal restores exactly the planned files, copied into a fresh file
// replica the way the worker writes them, to the plan's transaction.
func TestRestoreLocalRestoresThePlan(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 4)
	src := lsfile.NewReplicaClient(dir)
	plan, err := PlanFrom(context.Background(), src, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for _, f := range plan.Planned {
		rc, err := src.OpenLTXFile(context.Background(), f.Level, ltx.TXID(f.MinTXID), ltx.TXID(f.MaxTXID), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		path := litestream.LTXFilePath(root, f.Level, ltx.TXID(f.MinTXID), ltx.TXID(f.MaxTXID))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		out, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(out, rc); err != nil {
			t.Fatal(err)
		}
		rc.Close()
		out.Close()
	}
	db := filepath.Join(t.TempDir(), "copy.db")
	if err := RestoreLocal(context.Background(), lsfile.NewReplicaClient(root), db, plan.TXID); err != nil {
		t.Fatal(err)
	}
	if rows := countRows(t, db); rows != 4*dbdoortest.Rows {
		t.Fatalf("restored %d rows", rows)
	}
	st, _ := os.Stat(db)
	if st.Size() != plan.RestoredBytes {
		t.Fatalf("restored %d bytes, planned %d", st.Size(), plan.RestoredBytes)
	}
}

// countingReads is a litestream.ReplicaClient over a file replica that
// cancels a context on the first byte read and counts every read made after
// it, so a test can see whether a restore keeps reading once cancelled.
type countingReads struct {
	litestream.ReplicaClient
	cancel context.CancelFunc
	mu     sync.Mutex
	reads  int
	after  int
}

func (c *countingReads) OpenLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, off, size int64) (io.ReadCloser, error) {
	rc, err := c.ReplicaClient.OpenLTXFile(ctx, level, lo, hi, off, size)
	if err != nil {
		return nil, err
	}
	return &countedReader{ReadCloser: rc, c: c}, nil
}

type countedReader struct {
	io.ReadCloser
	c *countingReads
}

func (r *countedReader) Read(p []byte) (int, error) {
	r.c.mu.Lock()
	r.c.reads++
	if r.c.reads == 1 {
		r.c.cancel()
	} else {
		r.c.after++
	}
	r.c.mu.Unlock()
	return r.ReadCloser.Read(p)
}

// Astra round 1 on plan 3, finding 2: litestream's local compaction checks
// no context, so RestoreLocal's replica reads must: once the restore is
// cancelled (Ctrl-C, or the read's deadline), no further byte is read and
// nothing is left at out. Mutation: RestoreLocal reads the client without
// its context wrapper (red: reads continue after the cancel).
func TestRestoreLocalStopsReadingOnceCancelled(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &countingReads{ReplicaClient: lsfile.NewReplicaClient(dir), cancel: cancel}
	plan, err := PlanFrom(context.Background(), lsfile.NewReplicaClient(dir), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(t.TempDir(), "copy.db")
	err = RestoreLocal(ctx, c, db, plan.TXID)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled restore answered %v", err)
	}
	if c.after != 0 {
		t.Fatalf("%d replica reads after the cancel", c.after)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("something is at out: %v", err)
	}
}

// countingLists counts every listing of each level a ReplicaReader is asked
// for.
type countingLists struct {
	ReplicaReader
	mu    sync.Mutex
	lists map[int]int
}

func (c *countingLists) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	c.mu.Lock()
	c.lists[level]++
	c.mu.Unlock()
	return c.ReplicaReader.LTXFiles(ctx, level, seek, useMetadata)
}

// timeless lists every file with no time, as the claim-mode door does.
type timeless struct{ ReplicaReader }

func (z timeless) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	itr, err := z.ReplicaReader.LTXFiles(ctx, level, seek, useMetadata)
	if err != nil {
		return nil, err
	}
	defer itr.Close()
	var out []*ltx.FileInfo
	for itr.Next() {
		f := *itr.Item()
		f.CreatedAt = time.Time{}
		out = append(out, &f)
	}
	return ltx.NewFileInfoSliceIterator(out), itr.Err()
}

// beforeHistoryAt asks the CLI's own restore for a copy as of at and
// returns the oldest point its refusal names.
func beforeHistoryAt(t *testing.T, dir string, at time.Time) time.Time {
	t.Helper()
	_, err := restoreAt(context.Background(), NewClient(newTestDoor(t, dir).do), t.TempDir(), 0, at)
	var bh *BeforeHistoryError
	if !errors.As(err, &bh) {
		t.Fatalf("the CLI restore as of %v = %v, want a *BeforeHistoryError", at, err)
	}
	return bh.Oldest
}

// The history start PositionAndHistory reports is exactly the boundary the
// CLI restore names: the earliest --at that restores. One second earlier
// is before the history, and the plan is the newest copy PlanFrom makes
// (spec §1 history_from, R1-7).
func TestPositionAndHistoryMatchesRestoreBoundary(t *testing.T) {
	t.Parallel()
	before := time.Now().Add(-time.Hour)
	dir := t.TempDir()
	src := dbdoortest.Replicate(t, dir, 2)
	pause()
	addBatch(t, src, dir, 2)
	files := collect(t, NewClient(newTestDoor(t, dir).do), 0, 0)
	if len(files) < 3 {
		t.Fatalf("want one L0 file per batch, got %d", len(files))
	}
	snap := snapshotThrough(t, dir, files[:2])
	for _, f := range files[:2] {
		if err := os.Remove(litestream.LTXFilePath(dir, 0, f.MinTXID, f.MaxTXID)); err != nil {
			t.Fatal(err)
		}
	}
	rd := lsfile.NewReplicaClient(dir)

	plan, from, known, err := PositionAndHistory(context.Background(), rd, 1000)
	if err != nil || !known {
		t.Fatalf("PositionAndHistory = %v, known %v", err, known)
	}
	if want := snap.CreatedAt.Truncate(time.Second).Add(time.Second); !from.Equal(want) {
		t.Fatalf("history from %v, want the second after the snapshot, %v", from, want)
	}
	if oldest := beforeHistoryAt(t, dir, before); !from.Equal(oldest) {
		t.Fatalf("history from %v, the CLI restore names %v", from, oldest)
	}
	if _, err := PlanFrom(context.Background(), rd, from); err != nil {
		t.Fatalf("PlanFrom at the history start %v = %v", from, err)
	}
	var bh *BeforeHistoryError
	if _, err := PlanFrom(context.Background(), rd, from.Add(-time.Second)); !errors.As(err, &bh) || !bh.Oldest.Equal(from) {
		t.Fatalf("PlanFrom a second before the history start = %v, want before history at %v", err, from)
	}
	newest, err := PlanFrom(context.Background(), rd, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plan, newest) {
		t.Fatalf("plan %+v, PlanFrom's newest %+v", plan, newest)
	}
}

// A file beginning at transaction 1 that is older than every snapshot is
// where the history starts, as the CLI restore admits it.
func TestPositionAndHistoryTxidOneFileBeforeSnapshot(t *testing.T) {
	t.Parallel()
	before := time.Now().Add(-time.Hour)
	dir := t.TempDir()
	src := dbdoortest.Replicate(t, dir, 1)
	pause()
	addBatch(t, src, dir, 1)
	addBatch(t, src, dir, 2)
	files := collect(t, NewClient(newTestDoor(t, dir).do), 0, 0)
	if len(files) < 3 || files[0].MinTXID != 1 {
		t.Fatalf("want one L0 file per batch from transaction 1, got %d", len(files))
	}
	snap := snapshotThrough(t, dir, files[:2])
	first := files[0].CreatedAt.Truncate(time.Second)
	if !snap.CreatedAt.Truncate(time.Second).After(first) {
		t.Fatalf("the snapshot (%v) must list in a later second than the first file (%v)", snap.CreatedAt, files[0].CreatedAt)
	}
	rd := lsfile.NewReplicaClient(dir)

	_, from, known, err := PositionAndHistory(context.Background(), rd, 1000)
	if err != nil || !known {
		t.Fatalf("PositionAndHistory = %v, known %v", err, known)
	}
	if want := first.Add(time.Second); !from.Equal(want) {
		t.Fatalf("history from %v, want the second after the transaction-1 file, %v", from, want)
	}
	if oldest := beforeHistoryAt(t, dir, before); !from.Equal(oldest) {
		t.Fatalf("history from %v, the CLI restore names %v", from, oldest)
	}
	if _, err := PlanFrom(context.Background(), rd, from); err != nil {
		t.Fatalf("PlanFrom at the history start %v = %v", from, err)
	}
}

func TestPositionAndHistoryEmpty(t *testing.T) {
	t.Parallel()
	_, _, known, err := PositionAndHistory(context.Background(), lsfile.NewReplicaClient(t.TempDir()), 1000)
	if !errors.Is(err, ErrNothingReplicated) || known {
		t.Fatalf("PositionAndHistory on nothing = %v, known %v; want ErrNothingReplicated", err, known)
	}
}

// A listing without times still plans the newest copy; the history start
// is then not known, never guessed.
func TestPositionAndHistoryWithoutTimes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 2)
	plan, from, known, err := PositionAndHistory(context.Background(), timeless{lsfile.NewReplicaClient(dir)}, 1000)
	if err != nil || known || !from.IsZero() || plan.Files == 0 {
		t.Fatalf("PositionAndHistory without times = %+v, %v, known %v, %v; want the plan and no history start", plan, from, known, err)
	}
}

// One call lists each level once: the plan and the history start read the
// same listing (R1-13).
func TestPositionAndHistoryListsEachLevelOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 3)
	files := collect(t, NewClient(newTestDoor(t, dir).do), 0, 0)
	snapshotThrough(t, dir, files[:2])
	rd := &countingLists{ReplicaReader: lsfile.NewReplicaClient(dir), lists: map[int]int{}}
	if _, _, known, err := PositionAndHistory(context.Background(), rd, 1000); err != nil || !known {
		t.Fatalf("PositionAndHistory = %v, known %v", err, known)
	}
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		if n := rd.lists[level]; n != 1 {
			t.Errorf("level %d listed %d times, want once", level, n)
		}
	}
	if len(rd.lists) != litestream.SnapshotLevel+1 {
		t.Errorf("listed levels %v, want 0 to %d", rd.lists, litestream.SnapshotLevel)
	}
}

// Past maxFiles listed files the planner stops: exactly maxFiles is
// planned, one more is ErrTooManyFiles.
func TestPositionAndHistoryFileCap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 3)
	files := collect(t, NewClient(newTestDoor(t, dir).do), 0, 0)
	snapshotThrough(t, dir, files[:2])
	n := len(files) + 1 // the L0 files and the snapshot
	rd := lsfile.NewReplicaClient(dir)
	if _, _, _, err := PositionAndHistory(context.Background(), rd, n); err != nil {
		t.Fatalf("PositionAndHistory over exactly %d files = %v", n, err)
	}
	_, _, known, err := PositionAndHistory(context.Background(), rd, n-1)
	if !errors.Is(err, ErrTooManyFiles) || known {
		t.Fatalf("PositionAndHistory over %d files capped at %d = %v, known %v; want ErrTooManyFiles", n, n-1, err, known)
	}
}

// PlanListed plans what PlanFrom plans and hands back the listing it
// planned from as a reader: a restore pinned to the plan's TXID through it
// lists nothing again (each level once in all, member backups 2a R2), and
// the reader has no method that writes, not even by type assertion.
func TestPlanListedRestoresThroughItsListing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 3)
	want, err := PlanFrom(context.Background(), lsfile.NewReplicaClient(dir), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	rd := &countingLists{ReplicaReader: lsfile.NewReplicaClient(dir), lists: map[int]int{}}
	plan, listed, err := PlanListed(context.Background(), rd)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plan, want) {
		t.Fatalf("PlanListed planned %+v, PlanFrom %+v", plan, want)
	}
	if _, ok := listed.(litestream.ReplicaClient); ok {
		t.Fatal("the listed reader is a full replica client: its holder can reach write methods")
	}
	if _, err := lease.VerifyReaderAt(context.Background(), listed, "hib/x.example.com", t.TempDir(), plan.TXID); err != nil {
		t.Fatalf("restore through the listing: %v", err)
	}
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		if n := rd.lists[level]; n != 1 {
			t.Errorf("level %d listed %d times by the plan and the restore, want once", level, n)
		}
	}
}

// An empty replica is ErrNothingReplicated, with no reader.
func TestPlanListedAnEmptyReplica(t *testing.T) {
	t.Parallel()
	_, listed, err := PlanListed(context.Background(), lsfile.NewReplicaClient(t.TempDir()))
	if !errors.Is(err, ErrNothingReplicated) || listed != nil {
		t.Fatalf("PlanListed on an empty replica = %v, %v; want ErrNothingReplicated and no reader", listed, err)
	}
}
