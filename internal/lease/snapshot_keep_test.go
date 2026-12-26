package lease

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// localBytes notes, as each upload begins, how much the local backup files
// take.
type localBytes struct {
	litestream.ReplicaClient
	dir  string
	peak int64
}

func (c *localBytes) WriteLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	var n int64
	_ = filepath.Walk(c.dir, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			n += fi.Size()
		}
		return nil
	})
	c.peak = max(c.peak, n)
	return c.ReplicaClient.WriteLTXFile(ctx, level, lo, hi, r)
}

func (c *localBytes) OpenLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	if level == litestream.SnapshotLevel {
		return nil, errors.New("the start fetched the snapshot again")
	}
	return c.ReplicaClient.OpenLTXFile(ctx, level, lo, hi, offset, size)
}

// A cold start behind a snapshot needs room for one full image, not two,
// and doesn't fetch the snapshot a second time.
func TestAColdStartBehindASnapshotKeepsOneImage(t *testing.T) {
	defer SetStoreMonitorsOffForTest()()
	ctx := context.Background()
	g := newGapRig(t)
	db, err := sql.Open("sqlite", g.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 20) INSERT INTO t (body) SELECT hex(randomblob(50000)) FROM n`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	landSnapshot(t, g.replica, lostBox(t, g, 5))
	g.restoreHere()
	fi, err := os.Stat(g.path)
	if err != nil {
		t.Fatal(err)
	}
	c := &localBytes{ReplicaClient: serialFile(g.replica), dir: metaPathOf(g.path)}
	r, err := g.held(c).Replicate(ctx, g.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if c.peak == 0 || c.peak > fi.Size()*3/2 {
		t.Fatalf("local backup files take %d bytes beside a database of %d", c.peak, fi.Size())
	}
}

// halfListed is a store whose first listing of the snapshots fails after
// its first file.
type halfListed struct {
	litestream.ReplicaClient
	failed bool
}

func (c *halfListed) LTXFiles(ctx context.Context, level int, seek ltx.TXID, meta bool) (ltx.FileIterator, error) {
	itr, err := c.ReplicaClient.LTXFiles(ctx, level, seek, meta)
	if err == nil && level == litestream.SnapshotLevel && !c.failed {
		c.failed = true
		return &halfList{FileIterator: itr}, nil
	}
	return itr, err
}

type halfList struct {
	ltx.FileIterator
	n int
}

func (l *halfList) Next() bool { l.n++; return l.n == 1 && l.FileIterator.Next() }
func (l *halfList) Err() error {
	if l.n > 1 {
		return errors.New("list page 2: 500")
	}
	return nil
}

// A listing of the snapshots that fails part way is not remembered as how
// far they go: the next compaction asks again and goes on past the gap.
func TestAHalfListedSnapshotLevelIsAskedAgain(t *testing.T) {
	ctx := context.Background()
	file := lsfile.NewReplicaClient(t.TempDir())
	put(t, file, 0, 1, 1, 3, 'a')
	put(t, file, litestream.SnapshotLevel, 1, 1, 3, 'S')
	put(t, file, litestream.SnapshotLevel, 1, 9, 3, 'S')
	put(t, file, 0, 10, 10, 1, 'n')
	comp := litestream.NewCompactor(&halfListed{ReplicaClient: file}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	cache := map[int]*ltx.FileInfo{}
	comp.CacheGetter = func(level int) (*ltx.FileInfo, bool) { info, ok := cache[level]; return info, ok }
	comp.CacheSetter = func(level int, info *ltx.FileInfo) { cache[level] = info }
	if _, err := comp.Compact(ctx, 1); err == nil {
		t.Fatalf("compacted on half a listing: %s", ranges(t, file, 1))
	}
	for range 2 {
		if _, err := comp.Compact(ctx, 1); err != nil {
			t.Fatalf("the compaction after: %v", err)
		}
	}
	if got := ranges(t, file, 1); got != "[1-1][10-10]" {
		t.Fatalf("L1 = %s", got)
	}
}
