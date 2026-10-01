package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fakeMoveMirror: bucket→key→object plus an op log for ordering assertions.
type fakeMoveMirror struct {
	buckets map[string]map[string]lease.MirrorObject
	ops     []string
}

func newFakeMoveMirror() *fakeMoveMirror {
	return &fakeMoveMirror{buckets: map[string]map[string]lease.MirrorObject{}}
}
func (f *fakeMoveMirror) put(bucket, key, etag string) { f.putSized(bucket, key, etag, 0) }
func (f *fakeMoveMirror) putSized(bucket, key, etag string, size int64) {
	if f.buckets[bucket] == nil {
		f.buckets[bucket] = map[string]lease.MirrorObject{}
	}
	f.buckets[bucket][key] = lease.MirrorObject{ETag: etag, Size: size}
}
func (f *fakeMoveMirror) List(_ context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	out := map[string]lease.MirrorObject{}
	for k, v := range f.buckets[bucket] {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}
func (f *fakeMoveMirror) Copy(_ context.Context, srcBucket, srcKey, dstBucket, dstKey string) error {
	f.ops = append(f.ops, "copy "+dstBucket+"/"+dstKey)
	o := f.buckets[srcBucket][srcKey]
	f.putSized(dstBucket, dstKey, o.ETag, o.Size)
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
	owns     bool
}

func newMoveHarness(t *testing.T) *moveHarness {
	t.Helper()
	h := &moveHarness{s: release.NewDirStore(t.TempDir()), f: newFakeMoveMirror(), quiet: true, owns: true}
	h.cfg = moveCfg{
		Region:          "ie",
		OwnBucket:       "data-ie",
		OwnBucketRegion: "eu-west-1",
		OwnPrefix:       "instances",
		DataDir:         t.TempDir(),
		Mirror: func(_ context.Context, dstRegion string) (lease.MirrorStore, error) {
			return h.f, nil
		},
		Quiesced:  func(string) bool { return h.quiet },
		SetStatus: func(host, status string) error { h.statuses = append(h.statuses, host+"="+status); return nil },
		OwnsRoute: func(host string) bool { return h.owns },
		Checkpoint: func(_ context.Context, dbPath string) error {
			h.f.ops = append(h.f.ops, "checkpoint "+filepath.Base(dbPath))
			return nil
		},
		Now: time.Now,
	}
	// The target's edges file: uk publishes a data bucket.
	if _, err := h.s.Put(context.Background(), "control/edges/uk-box.json",
		[]byte(`{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","data_bucket":"data-uk","data_bucket_region":"eu-west-2","hosts":{}}`), ""); err != nil {
		t.Fatal(err)
	}
	return h
}

// worker wraps the harness cfg the way armMovesPass does in production —
// a fresh worker per call, so memoized mirrors/nudges never leak between
// the table's cases.
func (h *moveHarness) worker() *movesWorker {
	return &movesWorker{cfg: h.cfg, mirrors: map[string]lease.MirrorStore{}}
}

func (h *moveHarness) record(t *testing.T, host string, mut ...func(*provision.Record) error) provision.Record {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: "s", App: "app", Account: "bab",
		Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(context.Background(), h.s, rec); err != nil {
		t.Fatal(err)
	}
	for _, m := range mut {
		if _, err := provision.SetRecordMove(context.Background(), h.s, "bab", "app", host, m); err != nil {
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
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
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
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
		t.Fatal(err)
	}
	got := h.read(t, host)
	if got.Move.State != provision.MoveReady || got.Move.ReadyAt == nil {
		t.Fatalf("after the quiet round: %+v, want ready", got.Move)
	}
	// Ready keeps mirroring: a late write flows on the next round.
	h.f.put("data-ie", "instances/"+host+"/generations/g/wal/001", "e3")
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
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
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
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

	// Quiesced: the whole tail runs, in order — the final own-bucket
	// checkpoint strictly BEFORE the mirror round (the mirror of a stale
	// replica is faithful and useless).
	h.quiet = true
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
		t.Fatal(err)
	}
	ckIdx, cpIdx := -1, -1
	for i, op := range h.f.ops {
		if strings.HasPrefix(op, "checkpoint ") && ckIdx == -1 {
			ckIdx = i
		}
		if strings.HasPrefix(op, "copy ") && cpIdx == -1 {
			cpIdx = i
		}
	}
	if ckIdx == -1 || cpIdx == -1 || ckIdx > cpIdx {
		t.Fatalf("cut op order = %v, want checkpoint before the mirror copy", h.f.ops)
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
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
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
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
		t.Fatal(err)
	}
	if got := h.read(t, host); got.Move.State != provision.MovePreparing {
		t.Fatalf("state advanced with no target coords: %+v", got.Move)
	}
	if len(h.f.ops) != 0 {
		t.Fatalf("mirrored toward an unknown target: %v", h.f.ops)
	}
}

// A cutting move for a host whose layout migration is in flight (the
// journal at provision.LayoutJournalPath) does nothing this round: its DB
// may be mid-copy between the flat and nested paths, so neither checkpoint
// nor the warm-cache purge is safe until the journal clears. It is the same
// fence Classify applies to a wake, applied here to a cut.
func TestMovesPassCutFencedByLayoutJournal(t *testing.T) {
	h := newMoveHarness(t)
	host := "a.go.example.com"
	h.record(t, host, provision.MoveRequest("uk", time.Now()), provision.MovePromoteReady(time.Now()), provision.MoveMarkCutting())
	h.f.put("data-ie", "instances/"+host+"/generations/g/snapshot", "e1")
	journal := provision.LayoutJournalPath(h.cfg.DataDir, host)
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFileForTest(journal, "{}"); err != nil {
		t.Fatal(err)
	}
	h.quiet = true
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
		t.Fatal(err)
	}
	if len(h.f.ops) != 0 {
		t.Fatalf("cut proceeded past the layout fence: %v", h.f.ops)
	}
	if got := h.read(t, host); got.Region != "ie" || got.Move.State != provision.MoveCutting {
		t.Fatalf("cut state advanced past the layout fence: %+v", got)
	}
}

// TestMovesPassCutFencedWhenTheJournalCannotBeRead pins the fail-closed
// fix: a journal directory os.Stat cannot even resolve (ENOTDIR here, a
// plain file sitting where "layout" should be a directory) is not proof
// there is no journal, and must fence the cut exactly as a readable
// journal does, not fail open and let it proceed.
func TestMovesPassCutFencedWhenTheJournalCannotBeRead(t *testing.T) {
	h := newMoveHarness(t)
	host := "a.go.example.com"
	h.record(t, host, provision.MoveRequest("uk", time.Now()), provision.MovePromoteReady(time.Now()), provision.MoveMarkCutting())
	h.f.put("data-ie", "instances/"+host+"/generations/g/snapshot", "e1")
	// A file where the journal's own parent directory should be: any stat
	// under it fails with ENOTDIR, never ENOENT.
	if err := writeFileForTest(filepath.Join(h.cfg.DataDir, "layout"), "not a directory"); err != nil {
		t.Fatal(err)
	}
	h.quiet = true
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
		t.Fatal(err)
	}
	if len(h.f.ops) != 0 {
		t.Fatalf("cut proceeded past an unreadable layout fence: %v", h.f.ops)
	}
	if got := h.read(t, host); got.Region != "ie" || got.Move.State != provision.MoveCutting {
		t.Fatalf("cut state advanced past an unreadable layout fence: %+v", got)
	}
}

// A cutting move for a nested row checkpoints the row's OWN DBPath, not the
// legacy <DataDir>/<host>.db guess: a nested row's DB lives under
// provision.InstanceDir and the flat guess names a file that was never
// written for it.
func TestMovesPassCutUsesRouteDBPath(t *testing.T) {
	h := newMoveHarness(t)
	host := "a.go.example.com"
	h.record(t, host, provision.MoveRequest("uk", time.Now()), provision.MovePromoteReady(time.Now()), provision.MoveMarkCutting())
	h.f.put("data-ie", "instances/"+host+"/generations/g/snapshot", "e1")
	nested := provision.NestedDBPath(h.cfg.DataDir, host)
	if err := os.MkdirAll(filepath.Dir(nested), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFileForTest(nested, "stale"); err != nil {
		t.Fatal(err)
	}
	h.cfg.Route = func(string) (*registry.Route, error) {
		return &registry.Route{Host: host, DBPath: nested}, nil
	}
	h.quiet = true
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, op := range h.f.ops {
		if op == "checkpoint "+filepath.Base(nested) {
			found = true
		}
	}
	if !found {
		t.Fatalf("checkpoint did not use the route's own DBPath: %v", h.f.ops)
	}
	if fileExistsForTest(nested) {
		t.Fatal("the route's own DB survived the cut. The warm-cache trap did not follow DBPath")
	}
	if got := h.read(t, host); got.Region != "uk" || got.Move != nil {
		t.Fatalf("after cut: region=%q move=%+v", got.Region, got.Move)
	}
}

// The cut fences the host against wakes before it trusts Quiesced (G12),
// holds the fence through the flip while this box still has the row, and
// lifts it once the row is retired.
func TestMovesPassCutFencesWakesUntilTheRouteRetires(t *testing.T) {
	h := newMoveHarness(t)
	host := "a.go.example.com"
	rec := h.record(t, host, provision.MoveRequest("uk", time.Now()), provision.MovePromoteReady(time.Now()), provision.MoveMarkCutting())
	h.f.put("data-ie", "instances/"+host+"/generations/g/snapshot", "e1")
	fences := map[string]uint64{}
	h.cfg.Fence = func(_ context.Context, host string, gen uint64) error {
		fences[host] = gen
		return nil
	}
	h.cfg.LiftFence = func(host string, gen uint64) bool {
		if fences[host] != gen {
			return false
		}
		delete(fences, host)
		return true
	}
	routeHeld := true
	h.cfg.Route = func(string) (*registry.Route, error) {
		if !routeHeld {
			return nil, nil
		}
		return &registry.Route{Host: host, Status: "moving"}, nil
	}
	h.cfg.Quiesced = func(string) bool {
		if fences[host] == 0 {
			t.Fatal("Quiesced was asked before the wake fence was installed")
		}
		return h.quiet
	}
	w := h.worker()

	// Not quiesced: fenced, nothing else.
	h.quiet = false
	if err := movesPass(context.Background(), h.s, w); err != nil {
		t.Fatal(err)
	}
	want := uint64(rec.Move.RequestedAt.UnixNano())
	if fences[host] != want {
		t.Fatalf("fence generation = %d, want the move's request time %d", fences[host], want)
	}
	if len(h.f.ops) != 0 {
		t.Fatalf("mirror ran before quiesce: %v", h.f.ops)
	}

	// Quiesced: the cut completes and the fence stays, since the row is
	// still here waiting for reconcile to retire it.
	h.quiet = true
	if err := movesPass(context.Background(), h.s, w); err != nil {
		t.Fatal(err)
	}
	if got := h.read(t, host); got.Region != "uk" || got.Move != nil {
		t.Fatalf("after cut: region=%q move=%+v", got.Region, got.Move)
	}
	if fences[host] != want {
		t.Fatal("the fence was lifted while this box still held the moving row")
	}

	// Reconcile retires the row: the next pass lifts the fence.
	routeHeld = false
	if err := movesPass(context.Background(), h.s, w); err != nil {
		t.Fatal(err)
	}
	if _, ok := fences[host]; ok {
		t.Fatal("the fence outlived the route")
	}
}

// A fence on a host whose record is at rest here again (a move back landed)
// is lifted even though this box holds the row: the row serves now.
func TestMovesPassLiftsTheFenceOfARecordAtRestHere(t *testing.T) {
	h := newMoveHarness(t)
	host := "a.go.example.com"
	h.record(t, host) // region ie, no move: at rest on this box
	lifted := uint64(0)
	h.cfg.LiftFence = func(_ string, gen uint64) bool { lifted = gen; return true }
	h.cfg.Route = func(string) (*registry.Route, error) { return &registry.Route{Host: host, Status: "ready"}, nil }
	w := h.worker()
	w.fenced.Store(host, uint64(42))
	if err := movesPass(context.Background(), h.s, w); err != nil {
		t.Fatal(err)
	}
	if lifted != 42 {
		t.Fatalf("lifted generation %d, want 42", lifted)
	}
	if _, ok := w.fenced.Load(host); ok {
		t.Fatal("the worker still remembers a lifted fence")
	}
}

// Passes run one at a time: the fast converge and the instances loop both
// call runMovesPass, and a pass that lifted fences from a record list read
// before another pass's cut would reopen wakes mid-cut.
func TestMovesPassRunsOneAtATime(t *testing.T) {
	h := newMoveHarness(t)
	w := h.worker()
	w.pass.Lock()
	done := make(chan error, 1)
	go func() { done <- movesPass(context.Background(), h.s, w) }()
	select {
	case <-done:
		t.Fatal("a second pass ran while the first held the worker")
	case <-time.After(50 * time.Millisecond):
	}
	w.pass.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A fence that cannot be installed stops the cut before it looks at the
// child: nothing is mirrored, purged or flipped.
func TestMovesPassCutStopsWhenTheFenceFails(t *testing.T) {
	h := newMoveHarness(t)
	host := "a.go.example.com"
	h.record(t, host, provision.MoveRequest("uk", time.Now()), provision.MovePromoteReady(time.Now()), provision.MoveMarkCutting())
	h.f.put("data-ie", "instances/"+host+"/generations/g/snapshot", "e1")
	h.cfg.Fence = func(context.Context, string, uint64) error { return errors.New("fence not installed") }
	h.cfg.Quiesced = func(string) bool {
		t.Fatal("Quiesced was asked with no fence in place")
		return true
	}
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
		t.Fatal(err)
	}
	if len(h.f.ops) != 0 {
		t.Fatalf("the cut ran without a fence: %v", h.f.ops)
	}
	if got := h.read(t, host); got.Region != "ie" || got.Move == nil || got.Move.State != provision.MoveCutting {
		t.Fatalf("after a failed fence: region=%q move=%+v, want still cutting in ie", got.Region, got.Move)
	}
}

func writeFileForTest(path, content string) error { return os.WriteFile(path, []byte(content), 0o600) }
func fileExistsForTest(path string) bool          { _, err := os.Stat(path); return err == nil }

// The rails and the ownership gate (review round 1): pooled, non-hibernate,
// non-instance, and not-my-route records are skipped untouched.
func TestMovesPassRailsAndOwnership(t *testing.T) {
	h := newMoveHarness(t)
	host := "a.go.example.com"
	h.record(t, host, provision.MoveRequest("uk", time.Now()))
	h.f.put("data-ie", "instances/"+host+"/generations/g/snapshot", "e1")

	// Not this box's route (a standby sharing the region): untouched.
	h.owns = false
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
		t.Fatal(err)
	}
	if len(h.f.ops) != 0 || h.read(t, host).Move.State != provision.MovePreparing {
		t.Fatalf("a non-owning box acted: ops=%v", h.f.ops)
	}
	h.owns = true

	// A pooled sibling with a move field: skipped (the platform box holds
	// none of its data — a round here would promote ready over nothing).
	pooled := "p.go.example.com"
	rec := provision.Record{Schema: 1, Host: pooled, Slug: "p", App: "app", Account: "bab",
		Region: "ie", Pool: "dedicated-x", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(context.Background(), h.s, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := provision.SetRecordMove(context.Background(), h.s, "bab", "app", pooled, provision.MoveRequest("uk", time.Now())); err != nil {
		t.Fatal(err)
	}
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
		t.Fatal(err)
	}
	if h.read(t, pooled).Move.State != provision.MovePreparing {
		t.Fatal("a pooled record's move advanced on the platform box")
	}
}

// Abort's box half: staging deleted, then the field cleared.
func TestMovesPassAbortPhase(t *testing.T) {
	h := newMoveHarness(t)
	host := "a.go.example.com"
	h.record(t, host, provision.MoveRequest("uk", time.Now()), provision.MoveAbort())
	h.f.put("data-uk", "moves/"+host+"/generations/g/snapshot", "e1")
	if err := movesPass(context.Background(), h.s, h.worker()); err != nil {
		t.Fatal(err)
	}
	staged, _ := h.f.List(context.Background(), "data-uk", "moves/"+host+"/")
	if len(staged) != 0 {
		t.Fatalf("staging survived the abort: %v", staged)
	}
	if got := h.read(t, host); got.Move != nil || got.Region != "ie" {
		t.Fatalf("after abort phase: %+v region=%q", got.Move, got.Region)
	}
}
