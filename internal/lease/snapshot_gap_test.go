package lease

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// put stores a file of level lo-hi whose pages 1 to n hold fill.
func put(t *testing.T, c litestream.ReplicaClient, level int, lo, hi ltx.TXID, n uint32, fill byte) {
	t.Helper()
	var buf bytes.Buffer
	enc, err := ltx.NewEncoder(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.EncodeHeader(ltx.Header{Version: ltx.Version, Flags: ltx.HeaderFlagNoChecksum, PageSize: 4096, Commit: 3,
		MinTXID: lo, MaxTXID: hi, Timestamp: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	for p := uint32(1); p <= n; p++ {
		if err := enc.EncodePage(ltx.PageHeader{Pgno: p}, bytes.Repeat([]byte{fill}, 4096)); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.WriteLTXFile(context.Background(), level, lo, hi, &buf); err != nil {
		t.Fatal(err)
	}
}

// ranges is the files of a level in listing order.
func ranges(t *testing.T, c litestream.ReplicaClient, level int) string {
	t.Helper()
	itr, err := c.LTXFiles(context.Background(), level, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer itr.Close()
	var out string
	for itr.Next() {
		out += fmt.Sprintf("[%d-%d]", itr.Item().MinTXID, itr.Item().MaxTXID)
	}
	return out
}

// A database resumed from a snapshot ahead of level 0 leaves a gap in the
// numbers. Compaction goes on at every level on both sides of it, and a
// restore from any of them is whole. A gap no snapshot covers stops it, as
// it always has: a file is missing.
func TestCompactionGoesOnPastAGapTheSnapshotCovers(t *testing.T) {
	ctx := context.Background()
	for _, covered := range []bool{true, false} {
		t.Run(fmt.Sprintf("covered %v", covered), func(t *testing.T) {
			c := lsfile.NewReplicaClient(t.TempDir())
			comp := litestream.NewCompactor(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
			put(t, c, 0, 1, 1, 3, 'a')
			put(t, c, 0, 2, 2, 1, 'b')
			put(t, c, litestream.SnapshotLevel, 1, 9, 3, 'S')
			put(t, c, 0, 10, 10, 1, 'n')
			put(t, c, 0, 11, 11, 1, 'z')
			if !covered {
				if err := c.DeleteLTXFiles(ctx, []*ltx.FileInfo{{Level: litestream.SnapshotLevel, MinTXID: 1, MaxTXID: 9}}); err != nil {
					t.Fatal(err)
				}
				if _, err := comp.Compact(ctx, 1); err == nil {
					t.Fatalf("compacted over a missing file: %s", ranges(t, c, 1))
				}
				return
			}
			for _, level := range []int{1, 2, 3} {
				for range 2 {
					if _, err := comp.Compact(ctx, level); err != nil {
						t.Fatalf("L%d: %v", level, err)
					}
				}
				if got := ranges(t, c, level); got != "[1-2][10-11]" {
					t.Fatalf("L%d = %s, want [1-2][10-11]", level, got)
				}
				if err := os.RemoveAll(filepath.Join(c.Path(), "ltx", fmt.Sprint(level-1))); err != nil {
					t.Fatal(err)
				}
				out := filepath.Join(t.TempDir(), "out")
				opt := litestream.NewRestoreOptions()
				opt.OutputPath = out
				if err := litestream.NewReplicaWithClient(nil, c).Restore(ctx, opt); err != nil {
					t.Fatalf("restore from L%d up: %v", level, err)
				}
				raw, err := os.ReadFile(out)
				if err != nil || len(raw) != 3*4096 {
					t.Fatalf("restore from L%d up: %d bytes, %v", level, len(raw), err)
				}
				if got := string([]byte{raw[100], raw[4096+100], raw[2*4096+100]}); got != "zSS" {
					t.Fatalf("restore from L%d up holds pages %q, want zSS", level, got)
				}
			}
		})
	}
}

// With the store's own monitors on, as in production, a cold start behind
// a snapshot goes through and what it backs up is what a restore returns.
func TestAColdStartBehindASnapshotWithTheMonitorsOn(t *testing.T) {
	g := newGapRig(t)
	late := func() map[string][]byte {
		defer SetStoreMonitorsOffForTest()()
		late := lostBox(t, g, 5)
		landSnapshot(t, g.replica, late)
		g.restoreHere()
		return late
	}()
	h := g.held(nil)
	h.monitor = 20 * time.Millisecond
	app := openWakeApp(t, g.path)
	r, err := h.Replicate(context.Background(), g.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		wakeExec(t, app, fmt.Sprintf(`INSERT INTO t (body) VALUES ('after the loss %d')`, i))
		if i == 1 {
			land(t, g.replica, late)
		}
		if err := r.SyncAndWait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	app.Close()
	if err := r.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n, err := restoredRows(t, g.replica, "after the loss"); err != nil || n != 4 {
		t.Fatalf("restore: %d rows, %v (%s)", n, err, listing(t, g.replica))
	}
}
