package host

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// fakeMoveMirror: bucket→key→etag plus an op log for ordering assertions.
type fakeMoveMirror struct {
	buckets map[string]map[string]string
	ops     []string
}

func newFakeMoveMirror() *fakeMoveMirror {
	return &fakeMoveMirror{buckets: map[string]map[string]string{}}
}
func (f *fakeMoveMirror) put(bucket, key, etag string) {
	if f.buckets[bucket] == nil {
		f.buckets[bucket] = map[string]string{}
	}
	f.buckets[bucket][key] = etag
}
func (f *fakeMoveMirror) List(_ context.Context, bucket, prefix string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range f.buckets[bucket] {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}
func (f *fakeMoveMirror) Copy(_ context.Context, srcBucket, srcKey, dstBucket, dstKey string) error {
	f.ops = append(f.ops, "copy "+dstBucket+"/"+dstKey)
	f.put(dstBucket, dstKey, f.buckets[srcBucket][srcKey])
	return nil
}
func (f *fakeMoveMirror) Delete(_ context.Context, bucket, key string) error {
	f.ops = append(f.ops, "delete "+bucket+"/"+key)
	delete(f.buckets[bucket], key)
	return nil
}

type moveHarness struct {
	s        release.Store
	f        *fakeMoveMirror
	cfg      moveCfg
	statuses []string
	quiet    bool
}

func newMoveHarness(t *testing.T) *moveHarness {
	t.Helper()
	h := &moveHarness{s: release.NewDirStore(t.TempDir()), f: newFakeMoveMirror(), quiet: true}
	h.cfg = moveCfg{
		Region:    "ie",
		OwnBucket: "data-ie",
		OwnPrefix: "instances",
		DataDir:   t.TempDir(),
		Mirror: func(_ context.Context, dstRegion string) (lease.MirrorStore, error) {
			return h.f, nil
		},
		Quiesced:  func(string) bool { return h.quiet },
		SetStatus: func(host, status string) error { h.statuses = append(h.statuses, host+"="+status); return nil },
		Now:       time.Now,
	}
	// The target's edges file: uk publishes a data bucket.
	if _, err := h.s.Put(context.Background(), "control/edges/uk-box.json",
		[]byte(`{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","data_bucket":"data-uk","data_bucket_region":"eu-west-2","hosts":{}}`), ""); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *moveHarness) record(t *testing.T, host string, mut ...func(*provision.Record) error) provision.Record {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: "s", App: "app", Account: "bab",
		Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(context.Background(), h.s, rec); err != nil {
		t.Fatal(err)
	}
	for _, m := range mut {
		if err := provision.SetRecordMove(context.Background(), h.s, "bab", "app", host, m); err != nil {
			t.Fatal(err)
		}
	}
	got, err := provision.GetRecord(context.Background(), h.s, "bab", "app", host)
	if err != nil {
		t.Fatal(err)
	}
	return *got
}

func (h *moveHarness) read(t *testing.T, host string) provision.Record {
	t.Helper()
	got, err := provision.GetRecord(context.Background(), h.s, "bab", "app", host)
	if err != nil {
		t.Fatal(err)
	}
	return *got
}

func TestMovesPassPrepareAndPromote(t *testing.T) {
	h := newMoveHarness(t)
	host := "a.go.example.com"
	h.record(t, host, provision.MoveRequest("uk", time.Now()))
	h.f.put("data-ie", "instances/"+host+"/generations/g/snapshot", "e1")
	h.f.put("data-ie", "instances/"+host+"/generations/g/wal/000", "e2")

	// Round 1: copies happen; the SAME pass does not promote (the round
	// that copied cannot also claim caught-up — a write may have landed
	// mid-copy; only a round that finds NOTHING to do promotes).
	if err := movesPass(context.Background(), h.s, h.cfg); err != nil {
		t.Fatal(err)
	}
	if got := h.read(t, host); got.Move.State != provision.MovePreparing {
		t.Fatalf("after the copying round: %s, want still preparing", got.Move.State)
	}
	staged, _ := h.f.List(context.Background(), "data-uk", "moves/"+host+"/")
	if len(staged) != 2 {
		t.Fatalf("staging = %v", staged)
	}
	// Round 2: nothing to do → ready.
	if err := movesPass(context.Background(), h.s, h.cfg); err != nil {
		t.Fatal(err)
	}
	got := h.read(t, host)
	if got.Move.State != provision.MoveReady || got.Move.ReadyAt == nil {
		t.Fatalf("after the quiet round: %+v, want ready", got.Move)
	}
	// Ready keeps mirroring: a late write flows on the next round.
	h.f.put("data-ie", "instances/"+host+"/generations/g/wal/001", "e3")
	if err := movesPass(context.Background(), h.s, h.cfg); err != nil {
		t.Fatal(err)
	}
	staged, _ = h.f.List(context.Background(), "data-uk", "moves/"+host+"/")
	if len(staged) != 3 || h.read(t, host).Move.State != provision.MoveReady {
		t.Fatalf("late write did not flow: %v", staged)
	}
}

func TestMovesPassCutSequence(t *testing.T) {
	h := newMoveHarness(t)
	host := "a.go.example.com"
	h.record(t, host, provision.MoveRequest("uk", time.Now()), provision.MovePromoteReady(time.Now()), provision.MoveMarkCutting())
	h.f.put("data-ie", "instances/"+host+"/generations/g/snapshot", "e1")
	// A local warm cache that must be purged.
	db := filepath.Join(h.cfg.DataDir, host+".db")
	if err := writeFileForTest(db, "stale"); err != nil {
		t.Fatal(err)
	}

	// Not quiesced yet: the pass sets the status and stops there.
	h.quiet = false
	if err := movesPass(context.Background(), h.s, h.cfg); err != nil {
		t.Fatal(err)
	}
	if len(h.statuses) != 1 || h.statuses[0] != host+"=moving" {
		t.Fatalf("statuses = %v", h.statuses)
	}
	if got := h.read(t, host); got.Region != "ie" || got.Move.State != provision.MoveCutting {
		t.Fatalf("cut advanced past an un-quiesced child: %+v", got)
	}
	if len(h.f.ops) != 0 {
		t.Fatalf("mirror ran before quiesce: %v", h.f.ops)
	}

	// Quiesced: the whole tail runs, in order.
	h.quiet = true
	if err := movesPass(context.Background(), h.s, h.cfg); err != nil {
		t.Fatal(err)
	}
	got := h.read(t, host)
	if got.Region != "uk" || got.Move != nil {
		t.Fatalf("after cut: region=%q move=%+v", got.Region, got.Move)
	}
	if fileExistsForTest(db) {
		t.Fatal("local DB survived the cut — the warm-cache trap")
	}
	staged, _ := h.f.List(context.Background(), "data-uk", "moves/"+host+"/")
	if len(staged) != 1 {
		t.Fatalf("staging after final round = %v", staged)
	}
	// The pass is now inert for this record (region uk ≠ cfg ie).
	before := len(h.f.ops)
	if err := movesPass(context.Background(), h.s, h.cfg); err != nil {
		t.Fatal(err)
	}
	if len(h.f.ops) != before {
		t.Fatal("a completed move kept mirroring")
	}
}

func TestMovesPassSkipsWithoutTargetCoords(t *testing.T) {
	h := newMoveHarness(t)
	host := "a.go.example.com"
	h.record(t, host, provision.MoveRequest("se", time.Now())) // se publishes nothing
	h.f.put("data-ie", "instances/"+host+"/generations/g/snapshot", "e1")
	if err := movesPass(context.Background(), h.s, h.cfg); err != nil {
		t.Fatal(err)
	}
	if got := h.read(t, host); got.Move.State != provision.MovePreparing {
		t.Fatalf("state advanced with no target coords: %+v", got.Move)
	}
	if len(h.f.ops) != 0 {
		t.Fatalf("mirrored toward an unknown target: %v", h.f.ops)
	}
}

func writeFileForTest(path, content string) error { return os.WriteFile(path, []byte(content), 0o600) }
func fileExistsForTest(path string) bool          { _, err := os.Stat(path); return err == nil }
