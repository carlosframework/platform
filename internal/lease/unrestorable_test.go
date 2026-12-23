package lease

import (
	"context"
	"errors"
	"log/slog"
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

// litestreamRestoreErr is what litestream's own restore of the newest copy
// answers over client, with nothing of ours in between: the evidence for
// which of its two "nothing to restore" errors each replica shape gives.
func litestreamRestoreErr(t *testing.T, client litestream.ReplicaClient) error {
	t.Helper()
	opt := litestream.NewRestoreOptions()
	opt.OutputPath = filepath.Join(t.TempDir(), "evidence.db")
	return litestream.NewReplicaWithClient(nil, client).Restore(context.Background(), opt)
}

// chainStartGone is a replica whose newer LTX files survive but whose
// chain start does not: the first L0 file (the one starting at TXID 1,
// which holds the whole database as it first replicated) is deleted, and
// there is no snapshot to start from instead. It is what a replica looks
// like after its snapshot and early files are lost, or when a recovery
// copies back only part of a prefix.
func chainStartGone(t *testing.T) *lsfile.ReplicaClient {
	t.Helper()
	replica, _ := replicatedBatches(t)
	client := lsfile.NewReplicaClient(replica)
	itr, err := client.LTXFiles(context.Background(), litestream.SnapshotLevel, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if itr.Next() {
		t.Fatalf("the fixture has a snapshot (%s); it must have none", ltx.FormatFilename(itr.Item().MinTXID, itr.Item().MaxTXID))
	}
	_ = itr.Close()
	infos := listLevel(t, client, 0)
	if len(infos) < 2 || infos[0].MinTXID != 1 {
		t.Fatalf("the fixture's L0 files = %d, the first starting at %v; want at least two, the first at TXID 1", len(infos), infos)
	}
	if err := os.Remove(client.LTXFilePath(0, infos[0].MinTXID, infos[0].MaxTXID)); err != nil {
		t.Fatal(err)
	}
	return client
}

func listLevel(t *testing.T, client litestream.ReplicaClient, level int) []*ltx.FileInfo {
	t.Helper()
	itr, err := client.LTXFiles(context.Background(), level, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer itr.Close()
	var out []*ltx.FileInfo
	for itr.Next() {
		out = append(out, itr.Item())
	}
	if err := itr.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// v3WALWithoutSnapshot is a replica in litestream v0.3's layout holding a
// WAL segment and no snapshot: v0.3's chain start is gone.
func v3WALWithoutSnapshot(t *testing.T) *lsfile.ReplicaClient {
	t.Helper()
	root := t.TempDir()
	wal := filepath.Join(root, litestream.GenerationsDirV3, "0123456789abcdef", litestream.WALDirV3)
	if err := os.MkdirAll(wal, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wal, litestream.FormatWALSegmentFilenameV3(1, 0)), []byte("segment"), 0o600); err != nil {
		t.Fatal(err)
	}
	return lsfile.NewReplicaClient(root)
}

// TestRestoreTellsAnEmptyReplicaFromABrokenOne is the wake restore's one
// fresh-boot rule: only a replica that holds nothing at all boots fresh. A
// replica that holds files but no chain a restore can start from must
// refuse, or the instance boots EMPTY over a backup that still exists, and
// once that empty database replicates, it is the newest state there is.
//
// litestream cannot tell the two apart for us: its restore of the newest
// copy answers ErrTxNotAvailable for an empty replica and for one whose
// chain start is gone alike (CalcRestorePlan finds no file starting at
// TXID 1 either way), and ErrNoSnapshots only from its v0.3 path, which it
// takes only when v0.3 files exist. Each case asserts litestream's own
// answer first, so a litestream bump that changes it fails here, by name.
func TestRestoreTellsAnEmptyReplicaFromABrokenOne(t *testing.T) {
	cases := []struct {
		name       string
		client     func(t *testing.T) *lsfile.ReplicaClient
		litestream error // what litestream's own restore answers
		refuse     bool  // restoreFrom must refuse, not boot fresh
	}{
		{"never replicated", func(t *testing.T) *lsfile.ReplicaClient { return lsfile.NewReplicaClient(t.TempDir()) }, litestream.ErrTxNotAvailable, false},
		{"LTX files without their chain start", chainStartGone, litestream.ErrTxNotAvailable, true},
		{"v0.3 WAL without a snapshot", v3WALWithoutSnapshot, litestream.ErrNoSnapshots, true},
		{"only objects that are not backup files", junkOnly, litestream.ErrTxNotAvailable, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := tc.client(t)
			if err := litestreamRestoreErr(t, client); !errors.Is(err, tc.litestream) {
				t.Fatalf("litestream's own restore = %v, want %v", err, tc.litestream)
			}
			out := filepath.Join(t.TempDir(), "app.db")
			restored, err := restoreFrom(context.Background(), client, out, 0)
			if restored {
				t.Fatal("restored = true, want false")
			}
			if _, serr := os.Stat(out); !os.IsNotExist(serr) {
				t.Fatalf("the restore left a file at the database path (stat: %v)", serr)
			}
			if !tc.refuse {
				if err != nil {
					t.Fatalf("restore of an empty replica = %v, want nil (boot fresh)", err)
				}
				return
			}
			if !errors.Is(err, ErrNoChainStart) || !errors.Is(err, ErrNoRestorableBackup) {
				t.Fatalf("restore = %v, want ErrNoChainStart, an ErrNoRestorableBackup: a replica with files must never boot fresh", err)
			}
		})
	}
}

// Every caller of restoreFrom reaches the refusal: the cold wake's Restore
// (a resolved replica) and a generations take's RestoreTake both restore
// through it, and so does a verify restore, which must report the broken
// replica as a failure rather than ErrNoReplica ("nothing yet").
func TestVerifyReportsABrokenReplicaAsAFailure(t *testing.T) {
	client := chainStartGone(t)
	_, err := VerifyClientAt(context.Background(), client, "hib/shop.example.com", t.TempDir(), 0)
	if errors.Is(err, ErrNoReplica) || !errors.Is(err, ErrNoRestorableBackup) {
		t.Fatalf("verify of a replica without its chain start = %v, want ErrNoRestorableBackup, never ErrNoReplica", err)
	}
}

// listFailsAfter is a replica client whose LTX listings succeed n times and
// then fail.
type listFailsAfter struct {
	litestream.ReplicaClient
	n     int64
	calls atomic.Int64
}

var errListing = errors.New("listing unavailable")

func (c *listFailsAfter) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	if c.calls.Add(1) > c.n {
		return nil, errListing
	}
	return c.ReplicaClient.LTXFiles(ctx, level, seek, useMetadata)
}

// "We could not tell" is never "there was nothing there": when the
// listing that tells an empty replica from a broken one fails, the restore
// fails with that error, and neither boots fresh nor names the replica
// broken.
func TestRestoreThatCannotTellFails(t *testing.T) {
	// How many listings litestream's restore makes over an empty replica
	// (a plain litestream.ReplicaClient, so never its v0.3 path): the
	// listings after those are ours.
	counter := &listFailsAfter{ReplicaClient: lsfile.NewReplicaClient(t.TempDir()), n: 1 << 30}
	if err := litestreamRestoreErr(t, counter); !errors.Is(err, litestream.ErrTxNotAvailable) {
		t.Fatalf("litestream's own restore = %v, want ErrTxNotAvailable", err)
	}
	client := &listFailsAfter{ReplicaClient: lsfile.NewReplicaClient(t.TempDir()), n: counter.calls.Load()}
	restored, err := restoreFrom(context.Background(), client, filepath.Join(t.TempDir(), "app.db"), 0)
	if restored || !errors.Is(err, errListing) || errors.Is(err, ErrNoRestorableBackup) {
		t.Fatalf("restore whose check listing fails = (%v, %v), want (false, the listing's error)", restored, err)
	}
}

// junkOnly is a replica prefix holding objects but no recognised backup
// file: the lease's own lock.json, a stray object, names litestream does
// not parse in the level directory the file client scans (ltx/0/), and
// generations/ entries that are not v0.3 snapshots or WAL segments (one
// under a generation id litestream would not accept). "Empty" means no recognised
// backup files, not no objects: this boots fresh (review round 1, P3).
func junkOnly(t *testing.T) *lsfile.ReplicaClient {
	t.Helper()
	root := t.TempDir()
	for _, rel := range []string{"lock.json", "notes.txt", "ltx/0/notltx.txt", "ltx/0/zz.ltx", "ltx/0/1-2.ltx", "generations/x", "generations/not-a-generation/wal/00000001_00000000.wal.lz4"} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return lsfile.NewReplicaClient(root)
}

// ClassifyListing and Restorable judge a listed copy (a staged move's)
// without reading a file: refused when it holds backup files and no chain
// a restore can start from, a file too short to be one, or two formats
// side by side (#2053, review rounds 1 and 2).
func TestListingRestorable(t *testing.T) {
	const pre = "moves/shop.example.com/"
	const whole = 4096
	l0 := func(min, max ltx.TXID) string { return pre + "0000/" + ltx.FormatFilename(min, max) }
	wal := pre + "generations/0123456789abcdef/wal/" + litestream.FormatWALSegmentFilenameV3(1, 0)
	snap := pre + "generations/0123456789abcdef/snapshots/" + litestream.FormatSnapshotFilenameV3(1)
	sized := func(size int64, keys ...string) map[string]MirrorObject {
		m := map[string]MirrorObject{}
		for _, k := range keys {
			m[k] = MirrorObject{ETag: k, Size: size}
		}
		return m
	}
	with := func(m map[string]MirrorObject, k string, size int64) map[string]MirrorObject {
		m[k] = MirrorObject{ETag: k, Size: size}
		return m
	}
	cases := []struct {
		name   string
		objs   map[string]MirrorObject
		backup bool
		want   error // nil: restorable or empty
	}{
		{"nothing recognised", sized(1, pre+"lock.json", pre+"build-state.json", pre+"generations/x", pre+"0000/zz.ltx", pre+"generations/zz/wal/"+litestream.FormatWALSegmentFilenameV3(1, 0)), false, nil},
		{"a chain from TXID 1", sized(whole, l0(1, 4), l0(5, 5)), true, nil},
		{"a snapshot and later files", sized(whole, pre+"0009/"+ltx.FormatFilename(1, 9), l0(10, 12)), true, nil},
		{"L0 files without their chain start", sized(whole, l0(5, 6), l0(7, 7)), true, ErrNoChainStart},
		{"the first file shorter than a header", with(sized(whole, l0(5, 5)), l0(1, 4), ltx.HeaderSize-1), true, ErrShortBackupFile},
		{"a v0.3 WAL segment without a snapshot", sized(whole, wal), true, ErrNoChainStart},
		{"a v0.3 snapshot and WAL", sized(whole, snap, wal), true, nil},
		{"an LTX chain beside a v0.3 WAL segment", sized(whole, l0(1, 4), wal), true, ErrMixedBackupFormats},
		// Review round 3: what a listing alone proves cannot restore.
		{"a first file exactly a header long", with(sized(whole, l0(5, 5)), l0(1, 4), ltx.HeaderSize), true, ErrShortBackupFile},
		{"a snapshot that does not start at TXID 1", sized(whole, pre+"0009/"+ltx.FormatFilename(6, 7), l0(8, 8)), true, ErrNoChainStart},
		{"a zero-byte v0.3 snapshot", with(sized(whole, wal), snap, 0), true, ErrShortBackupFile},
		{"a gap between its files", sized(whole, l0(1, 4), l0(7, 8)), true, ErrChainGap},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := ClassifyListing(pre, tc.objs)
			if c.HasBackup() != tc.backup {
				t.Fatalf("HasBackup = %v, want %v", c.HasBackup(), tc.backup)
			}
			err := c.Restorable(context.Background())
			switch {
			case tc.want == nil && err != nil:
				t.Fatalf("Restorable = %v, want nil", err)
			case tc.want != nil && (!errors.Is(err, tc.want) || !errors.Is(err, ErrNoRestorableBackup)):
				t.Fatalf("Restorable = %v, want %v", err, tc.want)
			}
		})
	}
}

// litestream's own answer for a gapped chain, which Restorable reads by its
// words (litestream has no sentinel for it): a bump that changes them
// fails here, by name.
func TestLitestreamNamesAGapAsRestorableReadsIt(t *testing.T) {
	c := &pinnedLTX{infos: []ltx.FileInfo{{Level: 0, MinTXID: 1, MaxTXID: 4}, {Level: 0, MinTXID: 7, MaxTXID: 8}}}
	_, err := litestream.CalcRestorePlan(context.Background(), c, 0, time.Time{}, slog.Default())
	if err == nil || !strings.Contains(err.Error(), litestreamGapWords) {
		t.Fatalf("litestream's plan over a gap = %v, want an error saying %q", err, litestreamGapWords)
	}
}
