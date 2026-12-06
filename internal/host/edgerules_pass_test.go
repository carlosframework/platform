package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgerules"
	"github.com/carlosframework/platform/internal/fleetapi"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The host pass and the missing-rules fetcher (#1689, spec
// 2026-12-04-edge-reserved-rules §3, §5): each app's edge-rules object is
// copied into the box registry, and a failed or refused read never clears
// or weakens a row.

// emptyEdgeRules is the row for an app with no rules.
const emptyEdgeRules = `{"schema":1,"headers":[],"paths":[]}`

// realEdgeRules is a stored (normalized) row with something in it.
const realEdgeRules = `{"schema":1,"headers":["X-App-Secret"],"paths":["/__internal"]}`

// edgeRulesGetStore answers Get of the edge-rules keys with err while it is
// set, and counts those Gets; every other call goes to the store.
type edgeRulesGetStore struct {
	release.Store
	mu   sync.Mutex
	err  error
	gets int
}

func (s *edgeRulesGetStore) set(err error) { s.mu.Lock(); s.err = err; s.mu.Unlock() }

func (s *edgeRulesGetStore) count() int { s.mu.Lock(); defer s.mu.Unlock(); return s.gets }

func (s *edgeRulesGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if _, _, ok := edgerules.KeyFor(key); ok {
		s.mu.Lock()
		s.gets++
		err := s.err
		s.mu.Unlock()
		if err != nil {
			return nil, "", err
		}
	}
	return s.Store.Get(ctx, key)
}

func (s *edgeRulesGetStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return getAsOpen(s.Get(ctx, key))
}

func putEdgeRules(t *testing.T, s release.Store, acct, app, body string) {
	t.Helper()
	if _, err := s.Put(context.Background(), edgerules.Key(acct, app), []byte(body), ""); err != nil {
		// Replace an existing object.
		_, etag, gerr := s.Get(context.Background(), edgerules.Key(acct, app))
		if gerr != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(context.Background(), edgerules.Key(acct, app), []byte(body), etag); err != nil {
			t.Fatal(err)
		}
	}
}

func setEdgeRulesRow(t *testing.T, reg *registry.Registry, acct, app, rules string, unconfirmed bool) {
	t.Helper()
	if err := reg.SetEdgeRules(context.Background(), registry.EdgeRulesRow{Account: acct, App: app, Rules: []byte(rules), Unconfirmed: unconfirmed}); err != nil {
		t.Fatal(err)
	}
}

// edgeRulesRowOf is acct/app's row, and whether there is one.
func edgeRulesRowOf(t *testing.T, reg *registry.Registry, acct, app string) (registry.EdgeRulesRow, bool) {
	t.Helper()
	rows, err := reg.ListEdgeRules()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Account == acct && row.App == app {
			return row, true
		}
	}
	return registry.EdgeRulesRow{}, false
}

func wantEdgeRulesRow(t *testing.T, reg *registry.Registry, acct, app, rules string, unconfirmed bool) {
	t.Helper()
	row, ok := edgeRulesRowOf(t, reg, acct, app)
	if !ok {
		t.Fatalf("%s/%s has no row, want %s (unconfirmed %v)", acct, app, rules, unconfirmed)
	}
	if !bytes.Equal(row.Rules, []byte(rules)) || row.Unconfirmed != unconfirmed {
		t.Fatalf("%s/%s row is %s (unconfirmed %v), want %s (unconfirmed %v)", acct, app, row.Rules, row.Unconfirmed, rules, unconfirmed)
	}
}

// One subtest per row of the spec §3 table, through the pass.
func TestEdgeRulesPassTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("present", func(t *testing.T) {
		t.Parallel()
		s := release.NewDirStore(t.TempDir())
		reg := telemetryRoutes(t, "bab", "shop")
		putEdgeRules(t, s, "bab", "shop", `{"schema":1,"headers":["x-app-secret"],"paths":["/__Internal"]}`)
		edgeRulesPass(ctx, s, reg)
		wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	})
	t.Run("empty object", func(t *testing.T) {
		t.Parallel()
		s := release.NewDirStore(t.TempDir())
		reg := telemetryRoutes(t, "bab", "shop")
		setEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
		putEdgeRules(t, s, "bab", "shop", `{"schema":1,"headers":[],"paths":[]}`)
		edgeRulesPass(ctx, s, reg)
		wantEdgeRulesRow(t, reg, "bab", "shop", emptyEdgeRules, false)
	})
	t.Run("absent", func(t *testing.T) {
		t.Parallel()
		s := release.NewDirStore(t.TempDir())
		reg := telemetryRoutes(t, "bab", "shop")
		setEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
		edgeRulesPass(ctx, s, reg)
		wantEdgeRulesRow(t, reg, "bab", "shop", emptyEdgeRules, false)
	})
	t.Run("invalid keeps the row", func(t *testing.T) {
		t.Parallel()
		s := release.NewDirStore(t.TempDir())
		reg := telemetryRoutes(t, "bab", "shop", "cafe")
		setEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
		putEdgeRules(t, s, "bab", "shop", `{"schema":1,"headers":["Host"],"paths":[]}`)
		putEdgeRules(t, s, "bab", "cafe", `{"schema":1,"headers":`)
		edgeRulesPass(ctx, s, reg)
		wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
		if row, ok := edgeRulesRowOf(t, reg, "bab", "cafe"); ok {
			t.Fatalf("a garbled object wrote a row %+v", row)
		}
	})
	t.Run("schema 2 keeps the row", func(t *testing.T) {
		t.Parallel()
		s := release.NewDirStore(t.TempDir())
		reg := telemetryRoutes(t, "bab", "shop")
		setEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
		putEdgeRules(t, s, "bab", "shop", `{"schema":2,"headers":[],"paths":[]}`)
		edgeRulesPass(ctx, s, reg)
		wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	})
	t.Run("read error keeps the row", func(t *testing.T) {
		t.Parallel()
		s := &edgeRulesGetStore{Store: release.NewDirStore(t.TempDir())}
		s.set(errors.New("503 slow down"))
		reg := telemetryRoutes(t, "bab", "shop", "cafe")
		setEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
		edgeRulesPass(ctx, s, reg)
		wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
		if row, ok := edgeRulesRowOf(t, reg, "bab", "cafe"); ok {
			t.Fatalf("a failed read wrote a row %+v", row)
		}
	})
	t.Run("no routes deletes the row", func(t *testing.T) {
		t.Parallel()
		s := release.NewDirStore(t.TempDir())
		reg := telemetryRoutes(t, "bab", "shop")
		setEdgeRulesRow(t, reg, "bab", "gone", realEdgeRules, false)
		edgeRulesPass(ctx, s, reg)
		if row, ok := edgeRulesRowOf(t, reg, "bab", "gone"); ok {
			t.Fatalf("an app with no route kept its row %+v", row)
		}
		wantEdgeRulesRow(t, reg, "bab", "shop", emptyEdgeRules, false)
	})
	t.Run("status routes get a row", func(t *testing.T) {
		// Dispatch can put a backend ahead of a status kind, so the edge
		// checks every route with an app, and the pass covers the same
		// routes (Astra R1 P1-6): with no row, the armed edge answers 503.
		t.Parallel()
		s := release.NewDirStore(t.TempDir())
		reg := telemetryRoutes(t, "bab")
		if err := reg.Upsert(registry.Route{Host: "status.example.com", Kind: "status", Account: "bab", App: "status", Status: "ready"}); err != nil {
			t.Fatal(err)
		}
		putEdgeRules(t, s, "bab", "status", realEdgeRules)
		edgeRulesPass(ctx, s, reg)
		wantEdgeRulesRow(t, reg, "bab", "status", realEdgeRules, false)
	})
	t.Run("unknown field keeps the row", func(t *testing.T) {
		t.Parallel()
		s := release.NewDirStore(t.TempDir())
		reg := telemetryRoutes(t, "bab", "shop")
		setEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
		putEdgeRules(t, s, "bab", "shop", `{"schema":1,"header":["X-App-Secret"],"paths":[]}`)
		edgeRulesPass(ctx, s, reg)
		wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	})
	t.Run("invalid once stored keeps the row", func(t *testing.T) {
		// Valid as written, but lower-casing U+023A takes a byte more, so
		// the stored form is over the entry limit (Astra R1 P1-8).
		t.Parallel()
		s := release.NewDirStore(t.TempDir())
		reg := telemetryRoutes(t, "bab", "shop")
		setEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
		putEdgeRules(t, s, "bab", "shop", `{"schema":1,"headers":[],"paths":["/`+strings.Repeat("\u023a", 63)+`"]}`)
		edgeRulesPass(ctx, s, reg)
		wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	})
	t.Run("oversize keeps the row", func(t *testing.T) {
		// Valid JSON once whitespace is skipped, but over the 64 KiB
		// read cap: invalid, so the row stands (Astra R1 P2).
		t.Parallel()
		s := release.NewDirStore(t.TempDir())
		reg := telemetryRoutes(t, "bab", "shop")
		setEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
		putEdgeRules(t, s, "bab", "shop", emptyEdgeRules+strings.Repeat(" ", 64<<10))
		edgeRulesPass(ctx, s, reg)
		wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	})
}

// The pass also covers the apps the far asset catch serves without a
// route (the edge's AssetOwners, as telemetryPass reads them): their rows
// are written and kept, and only a row whose app is neither routed nor an
// owner is deleted (Astra R1 P1-1). Not parallel: it sets the process's
// owners source.
func TestEdgeRulesPassCoversAssetOwners(t *testing.T) {
	ctx := context.Background()
	prev := assetOwnersSource.Load()
	t.Cleanup(func() { assetOwnersSource.Store(prev) })
	setAssetOwnersSource(func() []registry.Route {
		return []registry.Route{{Host: "owner.example.com", Kind: "instance", Account: "bab", App: "owner"}}
	})
	s := release.NewDirStore(t.TempDir())
	reg := telemetryRoutes(t, "bab", "shop")
	putEdgeRules(t, s, "bab", "owner", realEdgeRules)
	setEdgeRulesRow(t, reg, "bab", "gone", realEdgeRules, false)
	edgeRulesPass(ctx, s, reg)
	wantEdgeRulesRow(t, reg, "bab", "owner", realEdgeRules, false)
	wantEdgeRulesRow(t, reg, "bab", "shop", emptyEdgeRules, false)
	if row, ok := edgeRulesRowOf(t, reg, "bab", "gone"); ok {
		t.Fatalf("an app neither routed nor an owner kept its row %+v", row)
	}
	// A second pass keeps the owner's row: it has no route, but it is
	// still an owner.
	edgeRulesPass(ctx, s, reg)
	wantEdgeRulesRow(t, reg, "bab", "owner", realEdgeRules, false)
}

// A refused read with no row (a fleet box whose hub's door is too old to
// mark absence) serves the app without rules, unconfirmed; a later good
// read replaces it.
func TestEdgeRulesRefusedWithoutRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := &edgeRulesGetStore{Store: release.NewDirStore(t.TempDir())}
	s.set(fmt.Errorf("fleetapi: %s: %w", edgerules.Key("bab", "shop"), release.ErrRefused))
	reg := telemetryRoutes(t, "bab", "shop")
	if err := readEdgeRules(ctx, s, reg, "bab", "shop"); !errors.Is(err, release.ErrRefused) {
		t.Fatalf("readEdgeRules = %v, want ErrRefused", err)
	}
	wantEdgeRulesRow(t, reg, "bab", "shop", emptyEdgeRules, true)
	// Unconfirmed, the pass reads it again however the gate stands; still
	// refused, the row stays as it is.
	edgeRulesPass(ctx, s, reg)
	wantEdgeRulesRow(t, reg, "bab", "shop", emptyEdgeRules, true)

	s.set(nil)
	putEdgeRules(t, s, "bab", "shop", `{"schema":1,"headers":["X-App-Secret"],"paths":["/__internal"]}`)
	edgeRulesPass(ctx, s, reg)
	wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
}

// A refused read never touches a real row.
func TestEdgeRulesRefusedKeepsRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := &edgeRulesGetStore{Store: release.NewDirStore(t.TempDir())}
	s.set(fmt.Errorf("fleetapi: %s: %w", edgerules.Key("bab", "shop"), release.ErrRefused))
	reg := telemetryRoutes(t, "bab", "shop")
	setEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	if err := readEdgeRules(ctx, s, reg, "bab", "shop"); !errors.Is(err, release.ErrRefused) {
		t.Fatalf("readEdgeRules = %v, want ErrRefused", err)
	}
	wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	edgeRulesPass(ctx, s, reg)
	wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
}

// Armed, an app's object is read once, then only when its app scope moves
// (spec §5). Not parallel: it arms the process's change watch.
func TestEdgeRulesPassRequestBudget(t *testing.T) {
	ctx := context.Background()
	ci := newCICountingStore(t)
	cs := openCountingStore{ci}
	reg := telemetryRoutes(t, "bab", "shop", "cafe")
	w := release.NewChangeWatch(ci)
	prevW := armedChangeWatch.Load()
	t.Cleanup(func() { armedChangeWatch.Store(prevW) })
	armedChangeWatch.Store(w)
	pollWatch(t, w)
	clock := newGateClock()
	shop, cafe := edgerules.Key("bab", "shop"), edgerules.Key("bab", "cafe")

	cs.reset()
	edgeRulesPassAt(ctx, cs, reg, clock.now())
	if a, b := cs.count("Get", shop), cs.count("Get", cafe); a != 1 || b != 1 {
		t.Fatalf("the first pass read shop %d and cafe %d time(s), want 1 each (%v)", a, b, cs.got())
	}
	wantEdgeRulesRow(t, reg, "bab", "shop", emptyEdgeRules, false)
	wantEdgeRulesRow(t, reg, "bab", "cafe", emptyEdgeRules, false)

	clock.add(time.Minute)
	pollWatch(t, w)
	cs.reset()
	edgeRulesPassAt(ctx, cs, reg, clock.now())
	if n := cs.count("Get", ""); n != 0 {
		t.Fatalf("a quiet pass read %v", cs.got())
	}

	putEdgeRules(t, cs, "bab", "shop", `{"schema":1,"headers":["X-App-Secret"],"paths":["/__internal"]}`)
	clock.add(time.Minute)
	pollWatch(t, w)
	cs.reset()
	edgeRulesPassAt(ctx, cs, reg, clock.now())
	if a, b := cs.count("Get", shop), cs.count("Get", cafe); a != 1 || b != 0 {
		t.Fatalf("after shop's write the pass read shop %d and cafe %d time(s), want 1 and 0 (%v)", a, b, cs.got())
	}
	wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
}

// openCountingStore is a ciCountingStore whose Open is noted as a Get: the
// pass reads the object with a bounded stream when the store can, and on
// S3 that is one GET either way.
type openCountingStore struct{ *ciCountingStore }

func (s openCountingStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	s.note("Get", key)
	return s.DirStore.Open(ctx, key)
}

// Armed, a definitive invalid result is remembered for its generation,
// with a row and without one: the pass reads it again only when the app
// scope moves. A transient error is read again every pass (Astra R1 P2).
// Not parallel: it arms the process's change watch.
func TestEdgeRulesPassRequestBudgetInvalid(t *testing.T) {
	ctx := context.Background()
	ci := newCICountingStore(t)
	cs := openCountingStore{ci}
	reg := telemetryRoutes(t, "bab", "shop", "cafe")
	setEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	putEdgeRules(t, cs, "bab", "shop", `{"schema":2,"headers":[],"paths":[]}`)
	putEdgeRules(t, cs, "bab", "cafe", `{"schema":1,"headers":["Host"],"paths":[]}`)
	w := release.NewChangeWatch(ci)
	prevW := armedChangeWatch.Load()
	t.Cleanup(func() { armedChangeWatch.Store(prevW) })
	armedChangeWatch.Store(w)
	pollWatch(t, w)
	clock := newGateClock()
	shop, cafe := edgerules.Key("bab", "shop"), edgerules.Key("bab", "cafe")

	ci.reset()
	edgeRulesPassAt(ctx, cs, reg, clock.now())
	if a, b := ci.count("Get", shop), ci.count("Get", cafe); a != 1 || b != 1 {
		t.Fatalf("the first pass read shop %d and cafe %d time(s), want 1 each (%v)", a, b, ci.got())
	}
	wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	if row, ok := edgeRulesRowOf(t, reg, "bab", "cafe"); ok {
		t.Fatalf("an invalid object wrote a row %+v", row)
	}
	for range 2 {
		clock.add(time.Minute)
		pollWatch(t, w)
		ci.reset()
		edgeRulesPassAt(ctx, cs, reg, clock.now())
		if n := ci.count("Get", "apps/"); n != 0 {
			t.Fatalf("a quiet pass read the unchanged invalid objects again: %v", ci.got())
		}
	}

	// cafe's object moves: read again, and now valid.
	putEdgeRules(t, cs, "bab", "cafe", realEdgeRules)
	clock.add(time.Minute)
	pollWatch(t, w)
	ci.reset()
	edgeRulesPassAt(ctx, cs, reg, clock.now())
	if a, b := ci.count("Get", shop), ci.count("Get", cafe); a != 0 || b != 1 {
		t.Fatalf("after cafe's write the pass read shop %d and cafe %d time(s), want 0 and 1 (%v)", a, b, ci.got())
	}
	wantEdgeRulesRow(t, reg, "bab", "cafe", realEdgeRules, false)
}

// Armed, a successful fetcher read marks the gate, so the next pass does
// not read the object again (Astra R1 P2). Not parallel: it arms the
// process's change watch.
func TestEdgeRulesFetcherMarksTheGate(t *testing.T) {
	ci := newCICountingStore(t)
	cs := openCountingStore{ci}
	reg := telemetryRoutes(t, "bab", "shop")
	putEdgeRules(t, cs, "bab", "shop", realEdgeRules)
	w := release.NewChangeWatch(ci)
	prevW := armedChangeWatch.Load()
	t.Cleanup(func() { armedChangeWatch.Store(prevW) })
	armedChangeWatch.Store(w)
	pollWatch(t, w)
	f, done := testFetcher(t, cs, reg)
	ci.reset()
	f.Missing("bab", "shop")
	if d := awaitFetch(t, done); d.err != nil {
		t.Fatal(d.err)
	}
	wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	edgeRulesPass(t.Context(), cs, reg)
	if n := ci.count("Get", edgerules.Key("bab", "shop")); n != 1 {
		t.Fatalf("the fetcher and the next pass read the object %d time(s), want 1 (%v)", n, ci.got())
	}
}

// A transient read error is not remembered: every pass reads again until a
// read succeeds. Not parallel: it arms the process's change watch.
func TestEdgeRulesPassRetriesTransientErrors(t *testing.T) {
	ctx := context.Background()
	ci := newCICountingStore(t)
	reg := telemetryRoutes(t, "bab", "shop")
	setEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	flaky := &edgeRulesGetStore{Store: openCountingStore{ci}}
	flaky.set(errors.New("503 slow down"))
	w := release.NewChangeWatch(ci)
	prevW := armedChangeWatch.Load()
	t.Cleanup(func() { armedChangeWatch.Store(prevW) })
	armedChangeWatch.Store(w)
	pollWatch(t, w)
	clock := newGateClock()
	for i := range 3 {
		clock.add(time.Minute)
		edgeRulesPassAt(ctx, flaky, reg, clock.now())
		if n := flaky.count(); n != i+1 {
			t.Fatalf("after %d failing pass(es) the store was read %d time(s), want %d", i+1, n, i+1)
		}
	}
	wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	flaky.set(nil)
	clock.add(time.Minute)
	edgeRulesPassAt(ctx, flaky, reg, clock.now())
	wantEdgeRulesRow(t, reg, "bab", "shop", emptyEdgeRules, false)
}

// getOnlyStore is a store that cannot stream (no Open), whose Get counts
// the edge-rules keys it is asked for.
type getOnlyStore struct {
	release.Store
	gets atomic.Int32
}

func (s *getOnlyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if _, _, ok := edgerules.KeyFor(key); ok {
		s.gets.Add(1)
	}
	return s.Store.Get(ctx, key)
}

// The host never buffers a whole rules object (Astra R2 P2 memory bound):
// it reads through Open with the 64 KiB cap, and a store that cannot
// stream is not read through Get instead, whatever the object's size. The
// row stands and the app stays due.
func TestEdgeRulesReadNeverBuffersWholeObject(t *testing.T) {
	t.Parallel()
	s := &getOnlyStore{Store: release.NewDirStore(t.TempDir())}
	putEdgeRules(t, s, "bab", "shop", emptyEdgeRules+strings.Repeat(" ", 4<<20))
	reg := telemetryRoutes(t, "bab", "shop")
	setEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
	edgeRulesPassAt(t.Context(), s, reg, time.Now())
	if n := s.gets.Load(); n != 0 {
		t.Fatalf("the pass read the rules object whole through Get %d time(s), want 0", n)
	}
	wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
}

// getAsOpen is Open for a test store that answers through its own Get, so
// its holds, counts and errors apply to the host's streamed read too.
func getAsOpen(b []byte, etag string, err error) (io.ReadCloser, string, error) {
	if err != nil {
		return nil, "", err
	}
	return io.NopCloser(bytes.NewReader(b)), etag, nil
}

// stalledBody is an object body whose first Read blocks until unblock
// closes, whatever its context or Close says: a store body that stalls.
type stalledBody struct{ unblock <-chan struct{} }

func (b stalledBody) Read([]byte) (int, error) { <-b.unblock; return 0, io.ErrUnexpectedEOF }
func (b stalledBody) Close() error             { return nil }

// edgeRulesStallStore opens stall's key with a stalledBody, counting those
// opens, and every other key through its store.
type edgeRulesStallStore struct {
	openCountingStore
	stall   string
	unblock chan struct{}
	once    sync.Once
	opens   atomic.Int32
}

func (s *edgeRulesStallStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	if key == s.stall {
		s.opens.Add(1)
		return stalledBody{s.unblock}, "", nil
	}
	return s.openCountingStore.Open(ctx, key)
}

// release unblocks the stalled body and waits for its reader to exit.
func (s *edgeRulesStallStore) release() {
	s.once.Do(func() { close(s.unblock) })
	<-edgeRulesReaderExited(s.stall)
}

// edgeRulesReaderExited closes when key's outstanding object read, if any,
// has exited.
func edgeRulesReaderExited(key string) <-chan struct{} {
	edgeRulesReads.Lock()
	defer edgeRulesReads.Unlock()
	if ch, ok := edgeRulesReads.m[key]; ok {
		return ch
	}
	ch := make(chan struct{})
	close(ch)
	return ch
}

// edgeRulesStallWorld is an armed pass over apps "aaa" and "shop", both
// with a row and an empty object, whose "aaa" body stalls. "aaa" routes
// first, so the stall comes before shop's read.
type edgeRulesStallWorld struct {
	ci    *ciCountingStore
	st    *edgeRulesStallStore
	reg   *registry.Registry
	w     *release.ChangeWatch
	clock *gateClock
}

// newEdgeRulesStallWorld arms the process's change watch and shortens the
// read deadline, so its callers are not parallel.
func newEdgeRulesStallWorld(t *testing.T) *edgeRulesStallWorld {
	prevTimeout := edgeRulesReadTimeout
	edgeRulesReadTimeout = 100 * time.Millisecond
	t.Cleanup(func() { edgeRulesReadTimeout = prevTimeout })
	sw := &edgeRulesStallWorld{ci: newCICountingStore(t), reg: telemetryRoutes(t, "bab", "aaa", "shop"), clock: newGateClock()}
	for _, app := range []string{"aaa", "shop"} {
		setEdgeRulesRow(t, sw.reg, "bab", app, realEdgeRules, false)
		putEdgeRules(t, sw.ci, "bab", app, emptyEdgeRules)
	}
	sw.st = &edgeRulesStallStore{openCountingStore: openCountingStore{sw.ci}, stall: edgerules.Key("bab", "aaa"), unblock: make(chan struct{})}
	t.Cleanup(sw.st.release)
	sw.w = release.NewChangeWatch(sw.ci)
	prevW := armedChangeWatch.Load()
	t.Cleanup(func() { armedChangeWatch.Store(prevW) })
	armedChangeWatch.Store(sw.w)
	pollWatch(t, sw.w)
	return sw
}

// pass runs one armed pass, failing if it waits on a stalled body.
func (sw *edgeRulesStallWorld) pass(t *testing.T, what string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		edgeRulesPassAt(context.Background(), sw.st, sw.reg, sw.clock.now())
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: the pass is still waiting on a stalled body after 5s", what)
	}
}

// Each object read in a pass has its own deadline (Astra R2 P1-6): an app
// whose body stalls times out, keeps its row and stays due, and the apps
// after it in the same pass are still read. Not parallel: it arms the
// process's change watch and shortens the read deadline.
func TestEdgeRulesPassStalledReadTimesOut(t *testing.T) {
	sw := newEdgeRulesStallWorld(t)
	sw.pass(t, "first pass")
	if n := sw.st.opens.Load(); n != 1 {
		t.Fatalf("the stalled object was opened %d time(s), want 1", n)
	}
	wantEdgeRulesRow(t, sw.reg, "bab", "aaa", realEdgeRules, false)
	wantEdgeRulesRow(t, sw.reg, "bab", "shop", emptyEdgeRules, false)

	// The timed-out app is still due once its reader exits; the one read
	// is not.
	sw.st.release()
	sw.ci.reset()
	sw.clock.add(time.Minute)
	sw.pass(t, "second pass")
	if n := sw.st.opens.Load(); n != 2 {
		t.Fatalf("after a timeout the next pass opened the stalled object %d time(s) in all, want 2: it was not left due", n)
	}
	if n := sw.ci.count("Get", edgerules.Key("bab", "shop")); n != 0 {
		t.Fatalf("the next pass read shop's unchanged object %d time(s), want 0", n)
	}
	wantEdgeRulesRow(t, sw.reg, "bab", "aaa", realEdgeRules, false)
}

// At most one object read per app is outstanding (Astra R3 P2 reader
// lifetime): a timed-out read whose body ignores Close keeps its app's
// slot until it exits. Repeated passes start no second reader for that
// app, the app stays due, and the apps after it are still read. Not
// parallel: it arms the change watch and shortens the read deadline.
func TestEdgeRulesOneOutstandingReadPerApp(t *testing.T) {
	sw := newEdgeRulesStallWorld(t)
	sw.pass(t, "pass 1")
	for i, body := range []string{realEdgeRules, emptyEdgeRules, realEdgeRules} {
		putEdgeRules(t, sw.ci, "bab", "shop", body)
		sw.clock.add(time.Minute)
		pollWatch(t, sw.w)
		sw.pass(t, fmt.Sprintf("pass %d", i+2))
		if n := sw.st.opens.Load(); n != 1 {
			t.Fatalf("pass %d: the stalled object was opened %d time(s) while its first reader still ran, want 1", i+2, n)
		}
		wantEdgeRulesRow(t, sw.reg, "bab", "shop", body, false)
	}
	wantEdgeRulesRow(t, sw.reg, "bab", "aaa", realEdgeRules, false)

	sw.st.release()
	sw.clock.add(time.Minute)
	sw.pass(t, "pass after the reader exited")
	if n := sw.st.opens.Load(); n != 2 {
		t.Fatalf("once the reader exited the stalled object was opened %d time(s) in all, want 2: the app was not left due", n)
	}
	wantEdgeRulesRow(t, sw.reg, "bab", "aaa", realEdgeRules, false)
}

// fetchDone is one finished fetch.
type fetchDone struct {
	acct, app string
	err       error
}

// testFetcher is a fetcher over s (nil: no store published) whose finished
// fetches arrive on the returned channel. It never opens a store itself.
func testFetcher(t *testing.T, s release.Store, reg *registry.Registry) (*edgeRulesFetcher, <-chan fetchDone) {
	t.Helper()
	done := make(chan fetchDone, 16)
	f := &edgeRulesFetcher{ctx: t.Context(), store: func() release.Store { return s }, reg: reg,
		fetched: func(acct, app string, err error) { done <- fetchDone{acct, app, err} }}
	return f, done
}

// awaitFetch waits for the fetcher's next finished fetch.
func awaitFetch(t *testing.T, done <-chan fetchDone) fetchDone {
	t.Helper()
	select {
	case d := <-done:
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("the fetch did not finish within 10s")
	}
	return fetchDone{}
}

// countingGetStore counts Gets and holds each one until release closes.
type countingGetStore struct {
	release.Store
	gets    atomic.Int32
	release chan struct{}
}

func (s *countingGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets.Add(1)
	<-s.release
	return s.Store.Get(ctx, key)
}

func (s *countingGetStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return getAsOpen(s.Get(ctx, key))
}

// Missing reads the app's object at once and writes the row; a second call
// while the first is in flight reads nothing.
func TestEdgeRulesFetcherFillsRow(t *testing.T) {
	t.Parallel()
	s := &countingGetStore{Store: release.NewDirStore(t.TempDir()), release: make(chan struct{})}
	putEdgeRules(t, s.Store, "abc", "shop", realEdgeRules)
	reg := edgesTestRegistry(t)
	f, done := testFetcher(t, s, reg)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); f.Missing("abc", "shop") }()
	}
	wg.Wait() // Missing returns at once, the read still held
	close(s.release)
	if d := awaitFetch(t, done); d.err != nil {
		t.Fatal(d.err)
	}
	wantEdgeRulesRow(t, reg, "abc", "shop", realEdgeRules, false)
	if n := s.gets.Load(); n != 1 {
		t.Fatalf("two Missing calls for one app read the store %d time(s), want 1", n)
	}
}

// With no store open and no opener, Missing does nothing: the next pass
// fills the row.
func TestEdgeRulesFetcherNoStore(t *testing.T) {
	t.Parallel()
	reg := edgesTestRegistry(t)
	f, done := testFetcher(t, nil, reg)
	f.Missing("abc", "shop")
	select {
	case d := <-done:
		t.Fatalf("Missing with no store fetched %+v", d)
	default:
	}
	if row, ok := edgeRulesRowOf(t, reg, "abc", "shop"); ok {
		t.Fatalf("Missing with no store wrote %+v", row)
	}
}

// With no store published, the fetcher opens the deploy store itself,
// after at least 30 s and backing off while it fails, publishes it, and
// reads every app that waited (Astra R1 P1-9).
func TestEdgeRulesFetcherOpensTheStore(t *testing.T) {
	t.Parallel()
	ds := release.NewDirStore(t.TempDir())
	putEdgeRules(t, ds, "abc", "shop", realEdgeRules)
	reg := edgesTestRegistry(t)
	var published atomic.Pointer[release.Store]
	waits := make(chan time.Duration, 8)
	ticks := make(chan chan time.Time, 8)
	opens := make(chan struct{}, 8)
	var fail atomic.Bool
	fail.Store(true)
	f, done := testFetcher(t, nil, reg)
	f.store = func() release.Store {
		if p := published.Load(); p != nil {
			return *p
		}
		return nil
	}
	f.publish = func(s release.Store) { published.CompareAndSwap(nil, &s) }
	f.after = func(d time.Duration) <-chan time.Time {
		c := make(chan time.Time, 1)
		waits <- d
		ticks <- c
		return c
	}
	f.open = func(context.Context) (release.Store, error) {
		opens <- struct{}{}
		if fail.Load() {
			return nil, errors.New("no route to the store")
		}
		return ds, nil
	}
	tick := func(want time.Duration) {
		t.Helper()
		select {
		case d := <-waits:
			if d != want {
				t.Fatalf("the retry waited %s, want %s", d, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no retry to open the store within 10s")
		}
		(<-ticks) <- time.Time{}
		<-opens
	}

	f.Missing("abc", "shop")
	f.Missing("abc", "cafe")
	tick(30 * time.Second) // fails
	tick(60 * time.Second) // fails
	if published.Load() != nil {
		t.Fatal("a failed open published a store")
	}
	fail.Store(false)
	tick(120 * time.Second) // opens
	got := map[string]bool{}
	for range 2 {
		d := awaitFetch(t, done)
		got[d.app] = true
	}
	if !got["shop"] || !got["cafe"] {
		t.Fatalf("after the store opened the fetcher read %v, want shop and cafe", got)
	}
	if published.Load() == nil {
		t.Fatal("the opened store was not published")
	}
	wantEdgeRulesRow(t, reg, "abc", "shop", realEdgeRules, false)
	wantEdgeRulesRow(t, reg, "abc", "cafe", emptyEdgeRules, false)
	// A store is open now: the next miss reads at once.
	f.Missing("abc", "deli")
	if d := awaitFetch(t, done); d.app != "deli" {
		t.Fatalf("fetched %+v, want deli", d)
	}
}

// The backoff is bounded: it doubles from 30 s to at most 5 minutes.
func TestEdgeRulesFetcherOpenBackoffIsBounded(t *testing.T) {
	t.Parallel()
	waits := make(chan time.Duration, 16)
	reg := edgesTestRegistry(t)
	f, _ := testFetcher(t, nil, reg)
	ctx, cancel := context.WithCancel(t.Context())
	f.ctx = ctx
	n := 0
	f.after = func(d time.Duration) <-chan time.Time {
		waits <- d
		c := make(chan time.Time, 1)
		if n++; n < 8 {
			c <- time.Time{}
		} else {
			cancel()
		}
		return c
	}
	f.open = func(context.Context) (release.Store, error) { return nil, errors.New("down") }
	f.Missing("abc", "shop")
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute, 5 * time.Minute, 5 * time.Minute}
	for i, w := range want {
		select {
		case d := <-waits:
			if d != w {
				t.Fatalf("wait %d = %s, want %s", i, d, w)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no wait %d within 10s", i)
		}
	}
}

// heldGetStore holds chosen edge-rules Gets until the test lets them go.
// Each Get reads the store when it is called, so a held Get returns what
// the object was then, as a slow S3 GET would. plan's error, when set,
// replaces the read's answer.
type heldGetStore struct {
	release.Store
	mu      sync.Mutex
	n       int
	plan    map[int]heldGet
	started chan int
}

type heldGet struct {
	err     error
	release chan struct{}
}

func (s *heldGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if _, _, ok := edgerules.KeyFor(key); !ok {
		return s.Store.Get(ctx, key)
	}
	s.mu.Lock()
	s.n++
	n, h := s.n, s.plan[s.n]
	s.mu.Unlock()
	body, etag, err := s.Store.Get(ctx, key)
	if h.err != nil {
		body, etag, err = nil, "", h.err
	}
	s.started <- n
	if h.release != nil {
		<-h.release
	}
	return body, etag, err
}

func (s *heldGetStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return getAsOpen(s.Get(ctx, key))
}

// lockWaits reports, for one test, each time a caller finds an app's lock
// held. Tests that call it stay serial.
func lockWaits(t *testing.T) <-chan edgeRulesPair {
	t.Helper()
	c := make(chan edgeRulesPair, 8)
	edgeRulesAppLockWait = func(p edgeRulesPair) { c <- p }
	t.Cleanup(func() { edgeRulesAppLockWait = nil })
	return c
}

// The pass and the fetcher share one per-app operation, under the app's
// lock across the read, the row write and the gate mark (Astra R1 P1-3).
// The first reader's read is held while the object changes; the second
// must wait for it and then read the new object, so the stricter rules
// win in both completion orders. Without the lock the second reader writes
// first and the held, older read lands last. Not parallel: lockWaits.
func TestEdgeRulesPassAndFetcherSerialize(t *testing.T) {
	for _, order := range []string{"fetcher first", "pass first"} {
		t.Run(order, func(t *testing.T) {
			waits := lockWaits(t)
			ctx := context.Background()
			hold := make(chan struct{})
			s := &heldGetStore{Store: release.NewDirStore(t.TempDir()), plan: map[int]heldGet{1: {release: hold}}, started: make(chan int, 8)}
			putEdgeRules(t, s.Store, "bab", "shop", emptyEdgeRules)
			reg := telemetryRoutes(t, "bab", "shop")
			f, fetched := testFetcher(t, s, reg)
			passDone := make(chan struct{})
			pass := func() { defer close(passDone); edgeRulesPass(ctx, s, reg) }

			if order == "fetcher first" {
				f.Missing("bab", "shop")
			} else {
				go pass()
			}
			<-s.started // the first read is held, holding the old object
			putEdgeRules(t, s.Store, "bab", "shop", realEdgeRules)
			if order == "fetcher first" {
				go pass()
			} else {
				f.Missing("bab", "shop")
			}
			select {
			case <-waits: // the second reader waits for the first
			case n := <-s.started:
				t.Errorf("read %d started while read 1 was held", n)
			}
			close(hold)
			<-passDone
			awaitFetch(t, fetched)
			wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
		})
	}
}

// A refusal's "no row yet" check and its unconfirmed insert are one step
// with the other reader's write, in both completion orders: an old hub's
// refusal never replaces the rules a good read wrote, and the rules a good
// read finds replace the unconfirmed row. Not parallel: lockWaits.
func TestEdgeRulesRefusalAndGoodReadSerialize(t *testing.T) {
	refused := fmt.Errorf("fleetapi: %s: %w", edgerules.Key("bab", "shop"), release.ErrRefused)
	for _, order := range []string{"refusal first", "good read first"} {
		t.Run(order, func(t *testing.T) {
			waits := lockWaits(t)
			ctx := context.Background()
			hold := make(chan struct{})
			first := heldGet{release: hold}
			if order == "refusal first" {
				first.err = refused
			}
			plan := map[int]heldGet{1: first}
			if order == "good read first" {
				plan[2] = heldGet{err: refused}
			}
			s := &heldGetStore{Store: release.NewDirStore(t.TempDir()), plan: plan, started: make(chan int, 8)}
			putEdgeRules(t, s.Store, "bab", "shop", realEdgeRules)
			reg := telemetryRoutes(t, "bab", "shop")
			f, fetched := testFetcher(t, s, reg)
			passDone := make(chan struct{})
			go func() { defer close(passDone); edgeRulesPass(ctx, s, reg) }()
			<-s.started
			f.Missing("bab", "shop")
			select {
			case <-waits:
			case n := <-s.started:
				t.Errorf("read %d started while read 1 was held", n)
			}
			close(hold)
			<-passDone
			awaitFetch(t, fetched)
			wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)
		})
	}
}

// fakeHubDoor is a hub's store door for one fleet box: every key but an
// edge-rules key answers 200, and an edge-rules key answers the bare,
// unmarked 404 (a refusal on a current door, or an old door's absence).
// current adds the door's capability header to each 200.
func fakeHubDoor(t *testing.T, current bool) release.Store {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := edgerules.KeyFor(strings.TrimPrefix(r.URL.Path, "/store/o/")); ok {
			http.NotFound(w, r)
			return
		}
		if current {
			w.Header().Set("Carlos-Store-Marks", "edge-rules")
		}
		w.Write([]byte("{}"))
	}))
	t.Cleanup(srv.Close)
	s, err := fleetapi.New(srv.URL, "pi/box-a", "token")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(t.Context(), "control/serial"); err != nil {
		t.Fatal(err)
	}
	return s
}

// pendingAnswer is what the armed edge answers for host: whether it held
// the route pending (503, edge-rules-pending).
func pendingAnswer(t *testing.T, e *edge.Edge, host string) bool {
	t.Helper()
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("GET", "http://"+host+"/", nil))
	return w.Code == http.StatusServiceUnavailable && w.Header().Get("X-Carlos-Answer") == "edge-rules-pending"
}

// A current hub's refusal of an app's edge-rules object, with no row yet,
// is fail-closed: the fetcher the armed edge calls writes nothing, a pass
// (through the first pass's counting wrapper too) writes nothing, and the
// route stays pending. An old hub, which has never said it marks absence,
// keeps the bounded exception: an empty row marked unconfirmed, served
// (Astra R1 P1-7).
func TestEdgeRulesRefusalByHubVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		current bool
	}{{"current hub", true}, {"old hub", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := fakeHubDoor(t, tc.current)
			reg := edgesTestRegistry(t)
			if err := reg.Upsert(registry.Route{Host: "shop.example.com", Kind: "instance", Account: "bab", App: "shop",
				Status: "ready", Socket: filepath.Join(t.TempDir(), "shop.sock")}); err != nil {
				t.Fatal(err)
			}
			e, err := edge.New(reg, nil)
			if err != nil {
				t.Fatal(err)
			}
			f, fetched := testFetcher(t, s, reg)
			e.EnableEdgeRules(f.Missing)
			if d := awaitFetch(t, fetched); !errors.Is(d.err, release.ErrRefused) {
				t.Fatalf("the fetch = %+v, want ErrRefused", d)
			}
			counted, _ := countStore(s)
			edgeRulesPass(t.Context(), counted, reg)
			if err := e.Reload(); err != nil {
				t.Fatal(err)
			}
			row, ok := edgeRulesRowOf(t, reg, "bab", "shop")
			if tc.current {
				if ok {
					t.Fatalf("a current hub's refusal wrote %+v", row)
				}
				if !pendingAnswer(t, e, "shop.example.com") {
					t.Fatal("the route is served after a current hub's refusal, want pending")
				}
				return
			}
			wantEdgeRulesRow(t, reg, "bab", "shop", emptyEdgeRules, true)
			if pendingAnswer(t, e, "shop.example.com") {
				t.Fatal("an old hub's app stayed pending, want served unconfirmed")
			}
		})
	}
}
