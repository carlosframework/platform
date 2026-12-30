package dbdoor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/lease"
)

// A replica whose newest snapshot hides newer uploads gives no copy, by any
// way of reading it, nor as of any time (#2137). Its place and history are
// still shown.
func TestReadsRefuseHiddenFiles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 2)
	lost := time.Now().Add(-time.Hour).Truncate(time.Second)
	dbdoortest.HideUploads(t, dir, lost)
	c := NewClient(newTestDoor(t, dir).do)
	rd := lsfile.NewReplicaClient(dir)

	for name, read := range map[string]func() error{
		"RestoreTo":     func() error { _, err := RestoreTo(ctx, c, t.TempDir()); return err },
		"RestoreAsOf":   func() error { _, err := RestoreAsOf(ctx, c, t.TempDir(), time.Now().Add(time.Minute)); return err },
		"just after it": func() error { _, err := RestoreAsOf(ctx, c, t.TempDir(), lost.Add(time.Minute)); return err },
		"PlanRestore":   func() error { _, err := PlanRestore(ctx, c, 0); return err },
		"at the last":   func() error { _, err := PlanRestore(ctx, c, 0x32); return err },
		"PlanFrom":      func() error { _, err := PlanFrom(ctx, rd, time.Time{}); return err },
		"PlanFrom then": func() error { _, err := PlanFrom(ctx, rd, time.Now().Add(time.Minute)); return err },
		"PlanListed":    func() error { _, _, err := PlanListed(ctx, rd); return err },
	} {
		err := read()
		if !errors.Is(err, lease.ErrHiddenFiles) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if _, _, _, err := PositionAndHistory(ctx, rd, 100); err != nil {
		t.Errorf("its position: %v", err)
	}
}

// levelOrder is a replica that notes the levels it is asked for.
type levelOrder struct {
	ReplicaReader
	asked []int
}

func (r *levelOrder) LTXFiles(ctx context.Context, level int, seek ltx.TXID, m bool) (ltx.FileIterator, error) {
	r.asked = append(r.asked, level)
	return r.ReplicaReader.LTXFiles(ctx, level, seek, m)
}

// A merge puts its file one level up before it removes what it was made
// from, so the levels are listed from the uploads up, each once
// (lease.TestAMergeWhileListingHidesNothing).
func TestThePlannerListsUploadsFirst(t *testing.T) {
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 2)
	for name, plan := range map[string]func(ReplicaReader) error{
		"the newest": func(rd ReplicaReader) error { _, err := PlanFrom(t.Context(), rd, time.Time{}); return err },
		"a moment": func(rd ReplicaReader) error {
			_, err := PlanFrom(t.Context(), rd, time.Now().Add(time.Minute))
			return err
		},
		"the drill":   func(rd ReplicaReader) error { _, _, err := PlanListed(t.Context(), rd); return err },
		"its history": func(rd ReplicaReader) error { _, _, _, err := PositionAndHistory(t.Context(), rd, 100); return err },
	} {
		rd := &levelOrder{ReplicaReader: lsfile.NewReplicaClient(dir)}
		if err := plan(rd); err != nil {
			t.Fatal(name, err)
		}
		if want := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}; !slices.Equal(rd.asked, want) {
			t.Errorf("%s listed %v, want %v", name, rd.asked, want)
		}
	}
}

// The check asks for only a snapshot's header, so what came is not held to
// the checksum a pinned listing gives for the whole file. The restore's own
// read of it still is.
func TestRestoreToChecksAPinnedSnapshotOnceItIsWhole(t *testing.T) {
	src := t.TempDir()
	dbdoortest.Replicate(t, src, 3)
	files := collect(t, NewClient(newTestDoor(t, src).do), 0, 0)
	snap := snapshotThrough(t, src, files[:1]) // it covers an upload, so its header is asked for
	rc, err := lsfile.NewReplicaClient(src).OpenLTXFile(t.Context(), snap.Level, snap.MinTXID, snap.MaxTXID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	dec := ltx.NewDecoder(rc)
	if err := dec.Verify(); err != nil {
		t.Fatal(err)
	}
	sum := uint64(dec.Trailer().FileChecksum)
	for _, tc := range []struct {
		name string
		crc  uint64
		want error
	}{{"the listing's checksum", sum, nil}, {"another one", sum + 1, ErrCheckFailed}} {
		t.Run(tc.name, func(t *testing.T) {
			door := newTestDoor(t, src)
			listed := relist(door, func(f *LTXFile) {
				f.Handle = GetTail(f.Level, f.MinTXID, f.MaxTXID)
				if f.Level == snap.Level {
					f.SnapshotCRC64 = &tc.crc
				}
			})
			headers := 0
			do := func(ctx context.Context, tail string, h http.Header) (*http.Response, error) {
				res, err := listed(ctx, tail, h)
				if err != nil || res.StatusCode >= 300 {
					return res, err
				}
				if h.Get("Range") == "" {
					var list ListResponse
					if err := json.NewDecoder(res.Body).Decode(&list); err != nil {
						return nil, err
					}
					list.Protocol = 2
					rec := httptest.NewRecorder()
					json.NewEncoder(rec).Encode(list)
					return rec.Result(), nil
				}
				if h.Get("Range") == RangeHeader(0, ltx.HeaderSize) {
					headers++
				}
				res.Header.Set(HandleHeader, h.Get(HandleHeader))
				return res, nil
			}
			got, err := RestoreTo(context.Background(), NewClient(do), t.TempDir())
			if !errors.Is(err, tc.want) {
				t.Fatalf("RestoreTo = %v, want %v", err, tc.want)
			}
			if headers == 0 {
				t.Fatal("no header was read, so this proves nothing")
			}
			if tc.want != nil {
				return
			}
			defer os.RemoveAll(got.Dir)
			if rows := countRows(t, got.Path); rows != 3*dbdoortest.Rows {
				t.Fatalf("restored %d rows, want %d", rows, 3*dbdoortest.Rows)
			}
		})
	}
}

// The check reads several headers at once, and the door counts streams, so
// they go through it one at a time like the restore's own reads.
func TestTheCheckHoldsOneStreamAtATime(t *testing.T) {
	src := t.TempDir()
	dbdoortest.Replicate(t, src, 4)
	dbdoortest.HideUploads(t, src, time.Now().Add(-time.Hour))
	door := newTestDoor(t, src)
	var open, peak, asked atomic.Int32
	met := make(chan struct{})
	do := func(ctx context.Context, tail string, h http.Header) (*http.Response, error) {
		if h.Get("Range") == "" {
			return door.do(ctx, tail, h)
		}
		asked.Add(1)
		n := open.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		select { // two open at once meet here
		case met <- struct{}{}:
		case <-met:
		case <-time.After(20 * time.Millisecond):
		}
		res, err := door.do(ctx, tail, h)
		if err != nil {
			open.Add(-1)
			return nil, err
		}
		res.Body = &countingBody{ReadCloser: res.Body, open: &open}
		return res, nil
	}
	if _, err := RestoreTo(context.Background(), NewClient(do), t.TempDir()); !errors.Is(err, lease.ErrHiddenFiles) {
		t.Fatalf("RestoreTo = %v, want the refusal", err)
	}
	if asked.Load() < 4 || peak.Load() != 1 {
		t.Fatalf("%d headers read, %d at once; want at least 4, 1 at once", asked.Load(), peak.Load())
	}
}
