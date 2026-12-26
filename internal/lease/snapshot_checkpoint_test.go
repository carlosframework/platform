package lease

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// A start behind its newest snapshot (#2137) has no local file of the WAL it
// goes on from, only a number, and the checkpoint rules (#2140) ask that file
// what was copied. So the app commits, and restarts the WAL, at every step of
// such a start's first copy and of a checkpoint that comes before or after
// it. What is backed up is the database, above the snapshot.
func TestCommitDuringAResumedStartIsCopied(t *testing.T) {
	apps := map[string]func(g *gapDB){
		"commits": func(g *gapDB) { g.touch(50); g.touch(60) },
		"commits and checkpoints": func(g *gapDB) {
			for id := 50; id < 54; id++ {
				g.touch(id)
				_, _ = g.app.Exec(`PRAGMA wal_checkpoint(PASSIVE)`)
			}
		},
	}
	steps := append([]string{"verified", "opened", "mapped"}, gapSteps...)
	for _, first := range []string{"sync", "checkpoint"} {
		for _, mode := range gapModes {
			for _, step := range steps {
				for name, app := range apps {
					t.Run(first+"/"+mode+"/"+step+"/"+name, func(t *testing.T) {
						t.Parallel()
						g, snapshot := resumedGapDB(t)
						g.exec(`PRAGMA busy_timeout = 50`)
						for id := range 20 {
							g.touch(id)
						}
						ran := false
						g.hook = func(s string) error {
							if s == step && !ran {
								ran = true
								app(g)
							}
							return nil
						}
						ctx := context.Background()
						if first == "sync" {
							_ = g.db.Sync(ctx) // may keep nothing: the WAL restarted
							g.touch(30)
						}
						_ = g.db.Checkpoint(ctx, mode) // the same
						g.hook = nil
						if !ran {
							t.Fatalf("no step %q", step)
						}
						g.touch(90)
						g.sync()
						g.wantWhole()
						pos, err := g.db.Pos()
						if err != nil {
							t.Fatal(err)
						}
						if pos.TXID <= snapshot {
							t.Errorf("at %d, not past the snapshot at %d", pos.TXID, snapshot)
						}
					})
				}
			}
		}
	}
}

// resumedGapDB is a gapDB on a new box, restored from a snapshot five
// transactions ahead of the uploads, and that snapshot's number.
func resumedGapDB(t *testing.T) (*gapDB, ltx.TXID) {
	t.Helper()
	ctx := context.Background()
	g := newGapDB(t, "")
	for id := range 5 {
		g.touch(id)
		if err := g.db.Sync(ctx); err != nil { // to the local files alone
			t.Fatal(err)
		}
	}
	snapshot, err := g.db.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	atLoss := filepath.Join(t.TempDir(), "replica")
	if err := os.CopyFS(atLoss, os.DirFS(g.replica)); err != nil { // before a close uploads the rest
		t.Fatal(err)
	}
	if err := g.app.Close(); err != nil {
		t.Fatal(err)
	}
	gapDBs.Delete(g.path)

	n := &gapDB{T: t, path: filepath.Join(t.TempDir(), "app.db"), replica: atLoss}
	if ok, err := restoreFrom(ctx, lsfile.NewReplicaClient(atLoss), n.path, 0); err != nil || !ok {
		t.Fatalf("restore: %v, %v", ok, err)
	}
	n.app = n.connect("busy_timeout(5000)")
	n.open()
	gapDBs.Store(n.path, n)
	t.Cleanup(func() { gapDBs.Delete(n.path) })
	return n, snapshot.MaxTXID
}
