package dbdoor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/lease"
)

// fileGone is a real replica of L0 files 1 to 4 with the third removed.
func fileGone(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 4)
	if err := os.Remove(lsfile.NewReplicaClient(dir).LTXFilePath(0, 3, 3)); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A newest copy with a file missing part way is lease.ErrNoRestorableBackup
// through every planner over a listing, with the planner's words saying where
// it stops: a restore is refused the same way. A moment before the missing
// file can still be restored, and still plans.
func TestAMissingFileIsNoRestorableBackup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rd := lsfile.NewReplicaClient(fileGone(t))
	_, _, listed := PlanListed(ctx, rd)
	_, from := PlanFrom(ctx, rd, time.Time{})
	_, _, _, position := PositionAndHistory(ctx, rd, 1000)
	for what, err := range map[string]error{"PlanListed": listed, "PlanFrom": from, "PositionAndHistory": position} {
		if !errors.Is(err, lease.ErrNoRestorableBackup) || !strings.Contains(err.Error(), "have up to 0000000000000002 but next file starts at 0000000000000004") {
			t.Errorf("%s = %v, want lease.ErrNoRestorableBackup naming where the files stop", what, err)
		}
	}
	for file, at := range map[ltx.TXID]time.Time{1: time.Unix(1000, 0), 2: time.Unix(2000, 0), 4: time.Unix(4000, 0)} {
		if err := os.Chtimes(rd.LTXFilePath(0, file, file), at, at); err != nil {
			t.Fatal(err)
		}
	}
	if p, err := PlanFrom(ctx, rd, time.Unix(3000, 0)); err != nil || p.TXID != 2 {
		t.Errorf("as of before the missing file: %+v, %v, want a plan to 2", p, err)
	}
}

// brokenLevel answers one level with err, at once or after its first file.
type brokenLevel struct {
	ReplicaReader
	level    int
	err      error
	partWay  bool
	attempts int
}

func (b *brokenLevel) LTXFiles(ctx context.Context, level int, seek ltx.TXID, meta bool) (ltx.FileIterator, error) {
	if level != b.level {
		return b.ReplicaReader.LTXFiles(ctx, level, seek, meta)
	}
	b.attempts++
	if !b.partWay {
		return nil, b.err
	}
	itr, err := b.ReplicaReader.LTXFiles(ctx, level, seek, meta)
	return &breaksOff{FileIterator: itr, err: b.err}, err
}

// breaksOff gives one file and then its error, which only Err reports.
type breaksOff struct {
	ltx.FileIterator
	n   int
	err error
}

func (i *breaksOff) Next() bool {
	i.n++
	return i.n == 1 && i.FileIterator.Next()
}
func (i *breaksOff) Err() error   { return i.err }
func (i *breaksOff) Close() error { _ = i.FileIterator.Close(); return nil }

// A listing that fails or breaks off at any level is the storage's error,
// never a word about the copy: not even when that error uses the planner's
// own words, and not when the files listed so far would have had a gap.
func TestAListingThatFailsSaysNothingOfTheCopy(t *testing.T) {
	t.Parallel()
	whole, gone := t.TempDir(), fileGone(t)
	dbdoortest.Replicate(t, whole, 4)
	storage := errors.New("SlowDown: non-contiguous ltx files")
	for name, dir := range map[string]string{"whole": whole, "file gone": gone} {
		for level := 0; level <= litestream.SnapshotLevel; level++ {
			for _, partWay := range []bool{false, true} {
				rd := &brokenLevel{ReplicaReader: lsfile.NewReplicaClient(dir), level: level, err: storage, partWay: partWay}
				_, listed, err := PlanListed(context.Background(), rd)
				if !errors.Is(err, storage) || errors.Is(err, lease.ErrNoRestorableBackup) || listed != nil {
					t.Errorf("%s, level %d, part way %v: %v, want only the storage's error", name, level, partWay, err)
				}
				if rd.attempts != 1 {
					t.Errorf("%s, level %d, part way %v: listed %d times", name, level, partWay, rd.attempts)
				}
			}
		}
	}
}

// mergedMeanwhile runs merge, which writes a file and removes those it covers,
// once the first of two levels has been listed.
type mergedMeanwhile struct {
	ReplicaReader
	of    [2]int
	merge func()
}

func (m *mergedMeanwhile) LTXFiles(ctx context.Context, level int, seek ltx.TXID, meta bool) (ltx.FileIterator, error) {
	itr, err := m.ReplicaReader.LTXFiles(ctx, level, seek, meta)
	if slices.Contains(m.of[:], level) && m.merge != nil {
		m.merge()
		m.merge = nil
	}
	return itr, err
}

// A compaction that runs between two levels' listings does not make a whole
// copy look as if a file were missing. A planner that reads a listed file may
// find it gone (os.ErrNotExist), its caller's cue to plan again.
func TestACompactionWhileListingIsNotAMissingFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 5)
	client := lsfile.NewReplicaClient(dir)
	// A snapshot of 1, so a false gap would be one after a file to start at.
	files := collect(t, NewClient(newTestDoor(t, dir).do), 0, 0)
	snapshotThrough(t, dir, files[:1])
	rd := &mergedMeanwhile{ReplicaReader: client, of: [2]int{0, 1}, merge: func() {
		var rdrs []io.Reader
		for tx := ltx.TXID(2); tx <= 4; tx++ {
			r, err := client.OpenLTXFile(ctx, 0, tx, tx, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			rdrs = append(rdrs, r)
		}
		pr, pw := io.Pipe()
		go func() {
			c, err := ltx.NewCompactor(pw, rdrs)
			if err == nil {
				c.HeaderFlags = ltx.HeaderFlagNoChecksum
				err = c.Compact(ctx)
			}
			pw.CloseWithError(err)
		}()
		if _, err := client.WriteLTXFile(ctx, 1, 2, 4, pr); err != nil {
			t.Fatal(err)
		}
		for tx := ltx.TXID(1); tx <= 4; tx++ {
			if err := os.Remove(client.LTXFilePath(0, tx, tx)); err != nil {
				t.Fatal(err)
			}
		}
	}}
	plan, _, err := PlanListed(ctx, rd)
	if !errors.Is(err, os.ErrNotExist) && (err != nil || plan.TXID != 5) {
		t.Fatalf("PlanListed = %+v, %v, want a plan to 5", plan, err)
	}
	if rd.merge != nil {
		t.Fatal("the compaction never ran")
	}
	if plan, _, err = PlanListed(ctx, client); err != nil || plan.TXID != 5 {
		t.Fatalf("after the compaction: %+v, %v, want a plan to 5", plan, err)
	}
}

// A last file whose header is some other file's is damage in the copy
// (ltx.ErrInvalidFile), as one that is no LTX file is.
func TestAWrongLastHeaderIsAnInvalidFile(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(client *lsfile.ReplicaClient) error{
		"another file's": func(c *lsfile.ReplicaClient) error {
			b, err := os.ReadFile(c.LTXFilePath(0, 2, 2))
			if err != nil {
				return err
			}
			return os.WriteFile(c.LTXFilePath(0, 3, 3), b, 0o600)
		},
		"flags no decoder takes": func(c *lsfile.ReplicaClient) error {
			b, err := os.ReadFile(c.LTXFilePath(0, 3, 3))
			if err != nil {
				return err
			}
			b[4] = 0x80
			return os.WriteFile(c.LTXFilePath(0, 3, 3), b, 0o600)
		},
		"not an LTX file": func(c *lsfile.ReplicaClient) error {
			return os.WriteFile(c.LTXFilePath(0, 3, 3), []byte(fmt.Sprintf("%0200d", 0)), 0o600)
		},
	} {
		dir := t.TempDir()
		dbdoortest.Replicate(t, dir, 3)
		client := lsfile.NewReplicaClient(dir)
		if err := edit(client); err != nil {
			t.Fatal(err)
		}
		if _, _, err := PlanListed(context.Background(), client); !errors.Is(err, ltx.ErrInvalidFile) {
			t.Errorf("%s: %v, want ltx.ErrInvalidFile", name, err)
		}
	}
}

// Nor does a snapshot taken between two levels' listings, with the clean-up of
// the merged files under it.
func TestASnapshotWhileListingIsNotAMissingFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 5)
	client := lsfile.NewReplicaClient(dir)
	files := collect(t, NewClient(newTestDoor(t, dir).do), 0, 0)
	snapshotThrough(t, dir, files[:1])
	next := snapshotThrough(t, dir, files[:4])
	path := client.LTXFilePath(litestream.SnapshotLevel, next.MinTXID, next.MaxTXID)
	later := path + ".later" // the snapshot still to come
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Rename(path, later))
	// Uploads 2 to 4 are in level 1 files of their own; only 5 is still at 0.
	must(os.Remove(client.LTXFilePath(0, 1, 1)))
	must(os.MkdirAll(filepath.Dir(client.LTXFilePath(1, 2, 2)), 0o700))
	for tx := ltx.TXID(2); tx <= 4; tx++ {
		must(os.Rename(client.LTXFilePath(0, tx, tx), client.LTXFilePath(1, tx, tx)))
	}
	rd := &mergedMeanwhile{ReplicaReader: client, of: [2]int{1, litestream.SnapshotLevel}, merge: func() {
		must(os.Rename(later, path))
		for tx := ltx.TXID(2); tx <= 4; tx++ {
			must(os.Remove(client.LTXFilePath(1, tx, tx)))
		}
	}}
	plan, _, err := PlanListed(ctx, rd)
	if errors.Is(err, os.ErrNotExist) {
		// The hidden-files check reads the files a restore leaves out, and
		// those went with the clean-up. Every caller plans once more.
		plan, _, err = PlanListed(ctx, rd)
	}
	if err != nil || plan.TXID != 5 || plan.Files != 2 {
		t.Fatalf("PlanListed = %+v, %v, want a plan to 5: the snapshot through 4, then 5", plan, err)
	}
	if rd.merge != nil {
		t.Fatal("the snapshot never ran")
	}
}
