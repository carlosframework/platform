package dbdoor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/lease"
)

// chainStartGone is a replica whose later L0 files survive but whose chain
// start does not: every file starting at TXID 1 and every snapshot is
// removed. litestream answers ErrTxNotAvailable for it, as it does for an
// empty replica (#2053).
func chainStartGone(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 4)
	client := lsfile.NewReplicaClient(dir)
	removed := 0
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		itr, err := client.LTXFiles(context.Background(), level, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		for itr.Next() {
			f := itr.Item()
			if level == litestream.SnapshotLevel || f.MinTXID == 1 {
				if err := os.Remove(client.LTXFilePath(level, f.MinTXID, f.MaxTXID)); err != nil {
					t.Fatal(err)
				}
				removed++
			}
		}
		_ = itr.Close()
	}
	if removed == 0 {
		t.Fatal("the fixture removed nothing: it has no chain start to lose")
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*", "*", "*.ltx"))
	if len(matches) == 0 {
		t.Fatalf("the fixture kept no LTX file under %s", dir)
	}
	return dir
}

// A latest-copy read of a replica with files but no chain start is
// lease.ErrNoRestorableBackup, never ErrNothingReplicated: "nothing has
// been replicated" is a claim about absence, and these files are a backup
// that is damaged (#2053, review round 1). A pinned target no chain ends
// at stays ErrHistoryGone, and an empty replica stays ErrNothingReplicated.
func TestLatestCopyTellsABrokenChainFromNothing(t *testing.T) {
	dir := chainStartGone(t)
	ctx := context.Background()
	broken := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, lease.ErrNoRestorableBackup) || errors.Is(err, ErrNothingReplicated) {
			t.Fatalf("%s = %v, want lease.ErrNoRestorableBackup", what, err)
		}
	}
	_, err := PlanRestore(ctx, NewClient(newTestDoor(t, dir).do), 0)
	broken("PlanRestore latest", err)
	_, err = PlanFrom(ctx, lsfile.NewReplicaClient(dir), time.Time{})
	broken("PlanFrom latest", err)
	_, _, err = PlanListed(ctx, lsfile.NewReplicaClient(dir))
	broken("PlanListed", err)
	parent := t.TempDir()
	_, err = RestoreTo(ctx, NewClient(newTestDoor(t, dir).do), parent)
	broken("RestoreTo", err)
	assertEmptyDir(t, parent)

	if _, err := PlanRestore(ctx, NewClient(newTestDoor(t, dir).do), 5); !errors.Is(err, ErrHistoryGone) {
		t.Fatalf("PlanRestore at a pinned target = %v, want ErrHistoryGone", err)
	}
	if _, err := RestoreToTarget(ctx, NewClient(newTestDoor(t, dir).do), t.TempDir(), 5); !errors.Is(err, ErrHistoryGone) {
		t.Fatalf("RestoreToTarget at a pinned target = %v, want ErrHistoryGone", err)
	}
	if _, err := PlanFrom(ctx, lsfile.NewReplicaClient(t.TempDir()), time.Time{}); !errors.Is(err, ErrNothingReplicated) {
		t.Fatalf("PlanFrom of an empty replica = %v, want ErrNothingReplicated", err)
	}
	if _, err := RestoreTo(ctx, NewClient(newTestDoor(t, t.TempDir()).do), t.TempDir()); !errors.Is(err, ErrNothingReplicated) {
		t.Fatalf("RestoreTo of an empty replica = %v, want ErrNothingReplicated", err)
	}
}
