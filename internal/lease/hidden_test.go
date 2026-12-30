package lease

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"
)

// hf is one file of a made-up replica: pages 1 to pages of 3 hold fill, its
// box says it was made at made seconds, and the store that it arrived at
// stored (made, when zero).
type hf struct {
	level        int
	lo, hi       ltx.TXID
	made, stored int
	pages        uint32
	fill         byte
}

// day0 is second zero of every made-up replica.
var day0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func sec(n int) time.Time { return day0.Add(time.Duration(n) * time.Second) }

// hfReplica is a file replica that counts what is read from it.
type hfReplica struct {
	*lsfile.ReplicaClient
	mu           sync.Mutex
	lists, opens int
	fail         map[string]error // by span
}

func (r *hfReplica) LTXFiles(ctx context.Context, level int, seek ltx.TXID, m bool) (ltx.FileIterator, error) {
	r.mu.Lock()
	r.lists++
	r.mu.Unlock()
	return r.ReplicaClient.LTXFiles(ctx, level, seek, m)
}

func (r *hfReplica) OpenLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, off, size int64) (io.ReadCloser, error) {
	r.mu.Lock()
	r.opens++
	err := r.fail[fmt.Sprintf("%d-%d", lo, hi)]
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return r.ReplicaClient.OpenLTXFile(ctx, level, lo, hi, off, size)
}

func hfStore(t *testing.T, files []hf) *hfReplica {
	t.Helper()
	r := &hfReplica{ReplicaClient: lsfile.NewReplicaClient(t.TempDir())}
	for _, f := range files {
		pages := map[uint32]byte{}
		for p := uint32(1); p <= max(f.pages, 1); p++ {
			pages[p] = f.fill
		}
		r.put(t, f, pages)
	}
	return r
}

// put stores f with these pages.
func (r *hfReplica) put(t *testing.T, f hf, pages map[uint32]byte) {
	t.Helper()
	{
		var buf bytes.Buffer
		enc, err := ltx.NewEncoder(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if err := enc.EncodeHeader(ltx.Header{Version: ltx.Version, Flags: ltx.HeaderFlagNoChecksum, PageSize: 4096, Commit: 3,
			MinTXID: f.lo, MaxTXID: f.hi, Timestamp: sec(f.made).UnixMilli()}); err != nil {
			t.Fatal(err)
		}
		for _, p := range slices.Sorted(maps.Keys(pages)) {
			if err := enc.EncodePage(ltx.PageHeader{Pgno: p}, bytes.Repeat([]byte{pages[p]}, 4096)); err != nil {
				t.Fatal(err)
			}
		}
		if err := enc.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := r.WriteLTXFile(context.Background(), f.level, f.lo, f.hi, &buf); err != nil {
			t.Fatal(err)
		}
		at := f.stored
		if at == 0 {
			at = f.made
		}
		if err := os.Chtimes(r.LTXFilePath(f.level, f.lo, f.hi), sec(at), sec(at)); err != nil {
			t.Fatal(err)
		}
	}
}

// one box: a first image, uploads to 40, then a snapshot at 50 with the
// uploads behind it.
var aheadAt50 = []hf{
	{0, 1, 1, 0, 0, 3, 'a'}, {0, 2, 39, 1, 0, 1, 'a'}, {0, 40, 40, 40, 0, 1, 'a'},
	{9, 1, 50, 100, 0, 3, 'S'},
}

func with(base []hf, more ...hf) []hf { return append(append([]hf{}, base...), more...) }

const (
	takeover = 700 // the next box starts, ten minutes after the snapshot
	snap     = litestream.SnapshotLevel
)

func TestHiddenFiles(t *testing.T) {
	next := with(aheadAt50,
		hf{0, 41, 41, takeover, 0, 3, 'n'}, hf{0, 42, 42, takeover + 1, 0, 1, 'n'}, hf{0, 43, 43, takeover + 2, 0, 1, 'n'})
	// A copy of a replica: the store dates each file to when it was copied.
	disordered := []hf{{0, 1, 1, 0, 8000, 3, 'a'}, {0, 2, 48, 48, 8000, 1, 'a'}, {snap, 1, 50, 100, 9000, 3, 'S'},
		{0, 51, 51, takeover + 2, 9001, 1, 'n'}, {0, 49, 49, takeover, 9002, 3, 'n'}, {0, 50, 50, takeover + 1, 9003, 1, 'n'}}
	for _, tc := range []struct {
		name   string
		files  []hf
		txid   uint64
		at     int // seconds, 0 for the newest
		hidden int // how many files are named, 0 for no refusal
		newest string
		gap    string
	}{
		{name: "a box behind its own snapshot", files: aheadAt50},
		{name: "its uploads arrive long after", files: with(aheadAt50,
			hf{0, 41, 45, 60, 5000, 1, 'a'}, hf{0, 46, 50, 99, 9000, 1, 'a'})},
		{name: "merged long after", files: with(aheadAt50,
			hf{0, 41, 50, 99, 0, 1, 'a'}, hf{1, 1, 50, 99, 9000, 3, 'a'}, hf{2, 1, 50, 99, 90000, 3, 'a'})},
		{name: "the next box numbered below it", files: next, hidden: 3, newest: "43-43"},
		{name: "one file only", files: next[:5], hidden: 1, newest: "41-41"},
		{name: "merged", files: with(aheadAt50, hf{1, 41, 43, takeover + 2, 0, 3, 'n'}), hidden: 1, newest: "41-43"},
		{name: "merged with the old uploads", files: with(aheadAt50, hf{2, 1, 43, takeover + 2, 0, 3, 'n'}), hidden: 1, newest: "1-43"},
		{name: "a lower snapshot is a file too", files: with(aheadAt50, hf{snap, 1, 45, takeover + 9, 0, 3, 'n'}), hidden: 1, newest: "1-45"},
		{name: "the snapshot lands last", files: with(aheadAt50[:3],
			hf{0, 41, 41, takeover, 0, 3, 'n'}, hf{snap, 1, 50, 100, takeover + 50, 3, 'S'}), hidden: 1, newest: "41-41"},
		{name: "its files pass the snapshot", files: with(next, hf{0, 44, 50, takeover + 3, 0, 1, 'n'}, hf{0, 51, 51, takeover + 4, 0, 1, 'n'}),
			hidden: 4, newest: "44-50"},
		// A known limit (hidden.go): a merge has the time of its last file alone.
		{name: "merged with the lost box's late uploads after them, its own gone", files: with(aheadAt50, hf{1, 41, 50, 99, takeover + 900, 3, 'x'})},
		{name: "one merged file passes it", files: with(aheadAt50, hf{1, 41, 60, takeover + 9, 0, 3, 'n'})},
		{name: "and the files it was made from are still there", files: with(aheadAt50,
			hf{0, 41, 41, takeover, 0, 3, 'n'}, hf{0, 42, 60, takeover + 9, 0, 1, 'n'}, hf{1, 41, 60, takeover + 9, 0, 1, 'n'}), hidden: 1, newest: "41-41"},
		{name: "a merged file inside a wider one, both across a healthy snapshot", files: []hf{{0, 1, 1, 0, 0, 3, 'a'}, {0, 2, 45, 45, 0, 1, 'a'}, {snap, 1, 50, 100, 0, 3, 'S'},
			{1, 46, 55, 9000, 0, 1, 'a'}, {2, 46, 60, 9100, 0, 1, 'a'}}},
		{name: "a later snapshot ends it", files: with(next, hf{snap, 1, 43 + 20, takeover + 9999, 0, 3, 'n'})},
		{name: "a later upload holds every page", files: with(next, hf{0, 51, 51, takeover + 900, 0, 3, 'w'}, hf{0, 52, 52, takeover + 901, 0, 1, 'w'}), hidden: 3, newest: "43-43"},
		{name: "no snapshot", files: aheadAt50[:3]},
		{name: "no snapshot, and the clock went back while it uploaded", files: []hf{{0, 30, 30, 60, 0, 1, 'a'}, {0, 31, 45, 45, 0, 1, 'a'}, {2, 1, 45, 45, 90, 3, 'a'}}},
		{name: "nothing", files: nil},

		// Two boxes' clocks.
		{name: "within the clocks' difference", files: with(aheadAt50, hf{0, 41, 41, 104, 5000, 3, 'n'})},
		{name: "past it", files: with(aheadAt50, hf{0, 41, 41, 106, 0, 3, 'n'}), hidden: 1, newest: "41-41"},
		{name: "just past it, stored in the same whole second", files: with(aheadAt50, hf{0, 41, 41, 106, 100, 3, 'n'}), hidden: 1, newest: "41-41"},
		{name: "both clocks are fast", files: with(aheadAt50[:3],
			hf{snap, 1, 50, 100 + 5000, 100, 3, 'S'}, hf{0, 41, 41, takeover + 5000, takeover, 3, 'n'}), hidden: 1, newest: "41-41"},
		{name: "both clocks are slow", files: with(aheadAt50[:3],
			hf{snap, 1, 50, 60, 1000, 3, 'S'}, hf{0, 41, 41, takeover, takeover + 940, 3, 'n'}), hidden: 1, newest: "41-41"},

		// A copy a move made: the store dates every file to the copy.
		{name: "a copied replica, healthy", files: []hf{{0, 1, 1, 0, 9000, 3, 'a'}, {0, 2, 50, 99, 9002, 1, 'a'}, {snap, 1, 50, 100, 9001, 3, 'S'}}},
		{name: "a copied replica, hidden files", files: []hf{{0, 1, 1, 0, 9000, 3, 'a'}, {0, 2, 40, 40, 9000, 1, 'a'}, {snap, 1, 50, 100, 9001, 3, 'S'}, {0, 41, 41, takeover, 9000, 3, 'n'}},
			hidden: 1, newest: "41-41"},

		{name: "a copied replica whose mixed merge was listed first", files: []hf{{0, 1, 1, 0, 90, 3, 'a'}, {0, 2, 40, 40, 90, 1, 'a'}, {snap, 1, 50, 100, 100, 3, 'S'},
			{1, 40, 51, takeover + 9, 200, 1, 'x'}, {snap, 1, 40, takeover, 300, 3, 'S'}, {0, 41, 50, takeover + 1, 301, 1, 'n'}, {0, 51, 51, takeover + 9, 302, 1, 'n'}},
			hidden: 2, newest: "41-50"},
		{name: "a merge across a healthy snapshot is no reason", files: []hf{{0, 1, 1, 0, 0, 3, 'a'}, {0, 2, 45, 45, 0, 1, 'a'}, {snap, 1, 50, 100, 0, 3, 'S'},
			{1, 46, 55, 200, 0, 1, 'a'}, {snap, 1, 80, 400, 700, 3, 'S'}, {0, 56, 56, 350, 0, 1, 'a'}, {0, 57, 57, takeover, 0, 3, 'n'}},
			hidden: 1, newest: "57-57"},

		// Any moment, once two boxes used the same numbers.
		{name: "a moment before the next box", files: next, at: takeover - 1, hidden: 3, newest: "43-43"},
		{name: "a moment before the snapshot", files: next, at: 90, hidden: 3, newest: "43-43"},
		{name: "a moment inside", files: next, at: takeover + 2, hidden: 3, newest: "43-43"},
		{name: "a moment after the snapshot that ended it", files: with(next, hf{snap, 1, 63, takeover + 9999, 0, 3, 'n'}), at: takeover + 10005, hidden: 3, newest: "43-43"},
		{name: "a moment in a copy that dates the two boxes' files in another order", files: disordered, at: 9002, hidden: 2, newest: "50-50"},
		{name: "and after the last of them", files: disordered, at: 9005, hidden: 2, newest: "50-50"},
		{name: "and with a later snapshot", files: with(disordered, hf{snap, 1, 63, 9500, 0, 3, 'n'}), at: 9002, hidden: 2, newest: "50-50"},
		{name: "and for the newest copy, which starts at that one", files: with(disordered, hf{snap, 1, 63, 9500, 0, 3, 'n'})},
		{name: "a moment of a box behind its own snapshot", files: with(aheadAt50,
			hf{0, 41, 45, 60, 5000, 1, 'a'}, hf{0, 46, 50, 99, 9000, 1, 'a'}), at: 9001},
		{name: "a moment, its uploads merged long after", files: with(aheadAt50,
			hf{0, 41, 50, 99, 0, 1, 'a'}, hf{1, 1, 50, 99, 9000, 3, 'a'}, hf{snap, 1, 60, 8000, 0, 3, 'a'}), at: 200},

		// A transaction.
		{name: "the snapshot's own transaction", files: next, txid: 50, hidden: 3, newest: "43-43"},
		{name: "a transaction under it", files: next, txid: 43},

		// The clean-up took the snapshot that filled the numbers 41 to 50.
		{name: "a gap before the moment", files: with(aheadAt50[:3],
			hf{0, 51, 51, takeover, 0, 3, 'w'}, hf{0, 52, 52, takeover + 60, 0, 1, 'w'}, hf{snap, 1, 60, 90000, 0, 3, 'w'}), at: takeover + 100, gap: "40 51"},
		{name: "a gap after a snapshot", files: with(aheadAt50, hf{0, 61, 61, takeover, 0, 1, 'a'}), at: takeover + 100, gap: "50 61"},
		{name: "an upload stored since fills no gap", files: with(aheadAt50[:3],
			hf{0, 41, 41, 400, 0, 1, 'a'}, hf{0, 42, 42, 200, 0, 1, 'a'}, hf{0, 51, 51, 300, 0, 1, 'a'}), at: 350, gap: "40 42"},
		{name: "nor does a merge of it", files: with(aheadAt50[:3],
			hf{0, 41, 41, 400, 0, 1, 'a'}, hf{0, 42, 42, 200, 0, 1, 'a'}, hf{0, 51, 51, 300, 0, 1, 'a'}, hf{1, 41, 42, 500, 0, 1, 'a'}), at: 350, gap: "40 42"},
		{name: "nor does a merge of it that arrived since, past uploads that had", files: []hf{{0, 1, 1, 0, 0, 3, 'a'}, {0, 2, 40, 40, 0, 1, 'a'},
			{0, 50, 50, 200, 0, 1, 'a'}, {0, 51, 51, 210, 0, 1, 'a'}, {0, 52, 55, 400, 0, 1, 'a'}, {1, 41, 55, 400, 500, 1, 'a'}}, at: 350, gap: "40 50"},
		{name: "a moment before the gap", files: with(aheadAt50[:3],
			hf{0, 51, 51, takeover, 0, 3, 'w'}, hf{snap, 1, 60, 90000, 0, 3, 'w'}), at: takeover},
		{name: "a gap that clean-up of merged files left", files: []hf{{0, 1, 1, 0, 0, 3, 'a'}, {0, 2, 40, 40, 0, 1, 'a'},
			{0, 49, 52, 52, 0, 1, 'a'}, {1, 41, 55, 55, 85, 1, 'a'}, {snap, 1, 60, 90000, 0, 3, 'a'}}, at: 60, gap: "40 49"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := hfStore(t, tc.files)
			err := CheckRestore(context.Background(), r, tc.txid)
			if tc.at != 0 {
				_, err = atMoment(t, r, sec(tc.at))
			}
			var h *HiddenError
			var g *MomentGapError
			switch {
			case tc.gap != "":
				if !errors.As(err, &g) || !errors.Is(err, ErrChainGap) || !errors.Is(err, ErrNoRestorableBackup) {
					t.Fatalf("got %v, want a gap", err)
				}
				if got := fmt.Sprintf("%d %d", g.Reach, g.Next); got != tc.gap {
					t.Errorf("gap %s, want %s", got, tc.gap)
				}
			case tc.hidden > 0:
				if !errors.As(err, &h) || !errors.Is(err, ErrHiddenFiles) || !errors.Is(err, ErrNoRestorableBackup) {
					t.Fatalf("got %v, want hidden files", err)
				}
				if got := fmt.Sprintf("%d-%d", h.File.MinTXID, h.File.MaxTXID); h.Files != tc.hidden || got != tc.newest {
					t.Errorf("%d files, the newest %s; want %d and %s", h.Files, got, tc.hidden, tc.newest)
				}
				if h.Moment != (tc.at != 0) {
					t.Errorf("for a moment: %v", h.Moment)
				}
			default:
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
		})
	}
}

// atMoment is AtMoment over r's own listing.
func atMoment(t *testing.T, r ReplicaReader, at time.Time) (Moment, error) {
	t.Helper()
	infos, err := listDated(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return AtMoment(context.Background(), r, infos, at)
}

// mergeMeanwhile merges the next box's uploads and removes them once some
// levels have been listed: the uploads' own, or the one the merge goes to.
type mergeMeanwhile struct {
	*hfReplica
	t     *testing.T
	seen  int
	after int
}

func (r *mergeMeanwhile) LTXFiles(ctx context.Context, level int, seek ltx.TXID, m bool) (ltx.FileIterator, error) {
	if r.seen == r.after {
		r.put(r.t, hf{1, 41, 50, takeover + 9, takeover + 3600, 1, 'n'}, map[uint32]byte{1: 'n'})
		var gone []*ltx.FileInfo
		for id := ltx.TXID(41); id <= 50; id++ {
			gone = append(gone, &ltx.FileInfo{MinTXID: id, MaxTXID: id})
		}
		if err := r.DeleteLTXFiles(ctx, gone); err != nil {
			r.t.Fatal(err)
		}
	}
	r.seen++
	return r.hfReplica.LTXFiles(ctx, level, seek, m)
}

// A merge while the levels are listed moves the next box's files from one
// level to another. Whenever it comes, the restore is refused as it is before
// the merge and after it, or fails for a file that has gone, and the next one
// asks again. It is never let through.
func TestAMergeWhileListingHidesNothing(t *testing.T) {
	for after := 0; after <= 10; after++ {
		files := aheadAt50
		for i := range 11 {
			files = with(files, hf{0, ltx.TXID(41 + i), ltx.TXID(41 + i), takeover + i, 0, 1, 'n'})
		}
		r := &mergeMeanwhile{hfReplica: hfStore(t, files), t: t, after: after}
		if err := CheckRestore(context.Background(), r, 0); !errors.Is(err, ErrHiddenFiles) && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("merged after %d levels were listed: %v", after, err)
		}
	}
}
