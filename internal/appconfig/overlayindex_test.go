package appconfig

import (
	"context"
	"crypto/ecdh"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/release/requestwitness"
)

// ixWorld is one box over a bucket with the change index on. bumping writes
// through the store whose mutations advance the index; lost writes the same
// bucket through a store that never bumps, which is a bump lost.
type ixWorld struct {
	ctx      context.Context
	bumping  *release.DirStore
	lost     *release.DirStore
	count    *countingStore
	failList atomic.Bool
	watch    *release.ChangeWatch
	reg      *registry.Registry
	priv     *ecdh.PrivateKey
	dd       string
	rt       registry.Route
	clock    time.Time
}

const ixHost = "book.example.com"

func newIXWorld(t *testing.T) *ixWorld {
	t.Helper()
	root := t.TempDir()
	w := &ixWorld{ctx: context.Background(), bumping: release.NewDirStore(root), lost: release.NewDirStore(root),
		reg: testRegistry(t), dd: t.TempDir(), clock: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	w.bumping.EnableChangeIndex()
	w.count = newCountingStore(&ixFailingList{Store: w.bumping, fail: &w.failList})
	w.watch = release.NewChangeWatch(w.bumping)
	privText, _, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if w.priv, err = ParsePrivateKey(privText, "test"); err != nil {
		t.Fatal(err)
	}
	if err := SetEnv(w.ctx, w.bumping, "bab", "titogo", map[string]string{"APP_WIDE": "yes"}); err != nil {
		t.Fatal(err)
	}
	w.rt = registry.Route{Host: ixHost, Kind: "instance", App: "titogo", Account: "bab",
		Status: "ready", Socket: "/run/carlos/book.sock"}
	if err := w.reg.Upsert(w.rt); err != nil {
		t.Fatal(err)
	}
	w.poll(t)
	return w
}

// ixFailingList fails the app's instances-config/ listing while fail is set.
type ixFailingList struct {
	release.Store
	fail *atomic.Bool
}

func (f *ixFailingList) List(ctx context.Context, prefix string) ([]string, error) {
	if f.fail.Load() && prefix == InstancesConfigPrefix("bab", "titogo") {
		return nil, errors.New("s3: transient 503 SlowDown")
	}
	return f.Store.List(ctx, prefix)
}

func (w *ixWorld) poll(t *testing.T) {
	t.Helper()
	if _, err := w.watch.Poll(w.ctx); err != nil {
		t.Fatal(err)
	}
}

func (w *ixWorld) index() *OverlayIndex {
	ix := NewOverlayIndex(w.watch, release.ChangeIndexBackstop)
	ix.now = func() time.Time { return w.clock }
	return ix
}

func (w *ixWorld) lists() int {
	return w.count.n(w.count.lists, InstancesConfigPrefix("bab", "titogo"))
}

type ixPass struct {
	restarts []string
	acks     []ConfigAck
	out      string
}

// pass runs one SyncExec pass over dd (the world's own when ""), with ix
// when not nil.
func (w *ixWorld) pass(t *testing.T, ix *OverlayIndex, dd string) ixPass {
	t.Helper()
	if dd == "" {
		dd = w.dd
	}
	var p ixPass
	var opts []SyncOption
	if ix != nil {
		opts = append(opts, WithOverlayIndex(ix))
	}
	p.out = captureStdout(t, func() {
		if err := SyncExec(w.ctx, w.reg, w.count, testKeys(t, w.priv, nil), dd, func(h string) error { p.restarts = append(p.restarts, h); return nil }, "",
			func(a ConfigAck) { p.acks = append(p.acks, a) }, opts...); err != nil {
			t.Fatalf("SyncExec: %v", err)
		}
	})
	return p
}

func (w *ixWorld) file(t *testing.T, dd string) string {
	t.Helper()
	if dd == "" {
		dd = w.dd
	}
	b, err := os.ReadFile(ConfigEnvPath(dd, w.rt))
	if err != nil {
		t.Fatalf("read config file: %v", err)
	}
	return string(b)
}

func (w *ixWorld) applyOverlay(t *testing.T, s release.Store) string {
	t.Helper()
	_, etag, err := ApplyInstance(w.ctx, s, "bab", "titogo", ixHost, map[string]Var{"TENANT": {Kind: "env", Value: "book"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return etag
}

const (
	ixMerge   = "APP_WIDE=yes\n"
	ixOverlay = "APP_WIDE=yes\nTENANT=book\n"
)

// Warm idle: the second pass over an unchanged app lists nothing.
func TestOverlayIndexWarmIdleNoList(t *testing.T) {
	w := newIXWorld(t)
	ix := w.index()
	w.pass(t, ix, "")
	if got := w.lists(); got != 1 {
		t.Fatalf("first pass listed %d times, want 1", got)
	}
	p := w.pass(t, ix, "")
	if got := w.lists(); got != 1 {
		t.Fatalf("second pass listed instances-config/ (%d total), want 0 more", got)
	}
	if len(p.restarts) != 0 || len(p.acks) != 0 || w.file(t, "") != ixMerge {
		t.Fatalf("idle pass acted: restarts %v acks %v file %q", p.restarts, p.acks, w.file(t, ""))
	}
}

// A write anywhere in the app's scope, once polled, makes the next pass list.
func TestOverlayIndexScopeMoveLists(t *testing.T) {
	w := newIXWorld(t)
	ix := w.index()
	w.pass(t, ix, "")
	if _, err := w.bumping.Put(w.ctx, "apps/bab/titogo/x", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	w.poll(t)
	w.pass(t, ix, "")
	if got := w.lists(); got != 2 {
		t.Fatalf("lists after a scope move = %d, want 2", got)
	}
	w.pass(t, ix, "")
	if got := w.lists(); got != 2 {
		t.Fatalf("lists after an idle pass = %d, want still 2", got)
	}
}

// Past the max age the next pass lists, with the watch quiet.
func TestOverlayIndexMaxAgeLists(t *testing.T) {
	w := newIXWorld(t)
	ix := w.index()
	w.pass(t, ix, "")
	w.clock = w.clock.Add(release.ChangeIndexBackstop - time.Second)
	w.pass(t, ix, "")
	if got := w.lists(); got != 1 {
		t.Fatalf("lists short of max age = %d, want 1", got)
	}
	w.clock = w.clock.Add(time.Second)
	w.pass(t, ix, "")
	if got := w.lists(); got != 2 {
		t.Fatalf("lists past max age = %d, want 2", got)
	}
}

// A failed listing is not cached: the file stays, the next pass lists again.
func TestOverlayIndexListFailureNotCached(t *testing.T) {
	w := newIXWorld(t)
	ix := w.index()
	if err := os.WriteFile(ConfigEnvPath(w.dd, w.rt), []byte("APP_WIDE=stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.failList.Store(true)
	p := w.pass(t, ix, "")
	if w.file(t, "") != "APP_WIDE=stale\n" || len(p.restarts) != 0 {
		t.Fatalf("a failed listing moved the file: %q restarts %v", w.file(t, ""), p.restarts)
	}
	w.failList.Store(false)
	w.pass(t, ix, "")
	if got := w.lists(); got != 2 {
		t.Fatalf("lists after a failed one = %d, want 2", got)
	}
	if w.file(t, "") != ixMerge {
		t.Fatalf("file after the retry = %q, want %q", w.file(t, ""), ixMerge)
	}
	w.pass(t, ix, "")
	if got := w.lists(); got != 2 {
		t.Fatalf("the good listing was not cached: lists = %d, want 2", got)
	}
}

// A route whose render from the cached host set would change its file is
// confirmed against a live listing first and rendered from it: the file,
// the restart and the ack are those of a pass with no index.
func TestSyncExecCachedRenderConfirmsBeforeWrite(t *testing.T) {
	w := newIXWorld(t)
	ix := w.index()
	plain := t.TempDir()
	w.pass(t, ix, "")
	w.pass(t, nil, plain)
	// Both bumps lost: an overlay created and the base changed.
	etag := w.applyOverlay(t, w.lost)
	if err := SetEnv(w.ctx, w.lost, "bab", "titogo", map[string]string{"APP_WIDE": "no"}); err != nil {
		t.Fatal(err)
	}
	before := w.lists()
	got := w.pass(t, ix, "")
	if n := w.lists() - before; n != 1 {
		t.Fatalf("the cached pass listed %d times, want 1 (the confirmation)", n)
	}
	want := w.pass(t, nil, plain)
	if w.file(t, "") != w.file(t, plain) || w.file(t, "") != "APP_WIDE=no\nTENANT=book\n" {
		t.Fatalf("file = %q, a pass with no index wrote %q", w.file(t, ""), w.file(t, plain))
	}
	if strings.Join(got.restarts, ",") != strings.Join(want.restarts, ",") || len(got.restarts) != 1 {
		t.Fatalf("restarts = %v, a pass with no index made %v", got.restarts, want.restarts)
	}
	if len(got.acks) != 1 || len(want.acks) != 1 || got.acks[0].InstanceConfigETag != etag || want.acks[0].InstanceConfigETag != etag ||
		got.acks[0].Restarted != want.acks[0].Restarted {
		t.Fatalf("acks = %+v, a pass with no index acked %+v (overlay etag %q)", got.acks, want.acks, etag)
	}
}

// An overlay created with its bump lost renders as the group merge, which
// the file already holds: nothing moves until the max age, which delivers it.
func TestSyncExecOverlayLostBumpDeliveredAtMaxAge(t *testing.T) {
	w := newIXWorld(t)
	ix := w.index()
	w.pass(t, ix, "")
	etag := w.applyOverlay(t, w.lost)
	p := w.pass(t, ix, "")
	if w.file(t, "") != ixMerge || len(p.restarts) != 0 || len(p.acks) != 0 {
		t.Fatalf("before max age: file %q restarts %v acks %v", w.file(t, ""), p.restarts, p.acks)
	}
	w.clock = w.clock.Add(release.ChangeIndexBackstop)
	p = w.pass(t, ix, "")
	if w.file(t, "") != ixOverlay {
		t.Fatalf("at max age the file = %q, want %q", w.file(t, ""), ixOverlay)
	}
	if len(p.acks) != 1 || p.acks[0].InstanceConfigETag != etag {
		t.Fatalf("acks = %+v, want one naming %q", p.acks, etag)
	}
}

// An overlay deleted renders the group merge on the next pass, whether its
// bump was delivered (the scope moved) or lost (the live GET finds nothing,
// the render differs, the pass confirms).
func TestSyncExecOverlayDeletedRendersMerge(t *testing.T) {
	for _, delivered := range []bool{true, false} {
		w := newIXWorld(t)
		ix := w.index()
		w.applyOverlay(t, w.bumping)
		w.poll(t)
		w.pass(t, ix, "")
		if w.file(t, "") != ixOverlay {
			t.Fatalf("overlay not delivered: %q", w.file(t, ""))
		}
		s := release.Store(w.lost)
		if delivered {
			s = w.bumping
		}
		if err := DeleteInstanceConfig(w.ctx, s, "bab", "titogo", ixHost); err != nil {
			t.Fatal(err)
		}
		if delivered {
			w.poll(t)
		}
		w.pass(t, ix, "")
		if w.file(t, "") != ixMerge {
			t.Fatalf("bump delivered %v: file after the delete = %q, want %q", delivered, w.file(t, ""), ixMerge)
		}
	}
}

// A confirmation that fails leaves the route's file and unit alone.
func TestSyncExecConfirmReadFailureSkips(t *testing.T) {
	w := newIXWorld(t)
	ix := w.index()
	w.pass(t, ix, "")
	if err := SetEnv(w.ctx, w.lost, "bab", "titogo", map[string]string{"APP_WIDE": "no"}); err != nil {
		t.Fatal(err)
	}
	w.failList.Store(true)
	p := w.pass(t, ix, "")
	if w.file(t, "") != ixMerge || len(p.restarts) != 0 || len(p.acks) != 0 {
		t.Fatalf("a failed confirmation acted: file %q restarts %v acks %v", w.file(t, ""), p.restarts, p.acks)
	}
	if !strings.Contains(p.out, "  "+ixHost+": overlay listing failed; leaving the file\n") {
		t.Fatalf("the pass did not say so:\n%s", p.out)
	}
	if !strings.Contains(p.out, "bab/titogo: instance config listing failed: s3: transient 503 SlowDown") {
		t.Fatalf("the pass did not log the listing's error:\n%s", p.out)
	}
	w.failList.Store(false)
	w.pass(t, ix, "")
	if w.file(t, "") != "APP_WIDE=no\n" {
		t.Fatalf("the next pass did not converge: %q", w.file(t, ""))
	}
}

// Spec codex 1: overlay delivered; deleted with its bump delivered while
// the file write fails; recreated with its bump lost. The cached host set
// (empty) renders the group merge, which differs from the file, so the
// pass confirms, finds the overlay, and the file keeps it.
func TestSyncExecDeleteFailedWriteRecreateLostBump(t *testing.T) {
	w := newIXWorld(t)
	ix := w.index()
	w.applyOverlay(t, w.bumping)
	w.poll(t)
	w.pass(t, ix, "")
	if w.file(t, "") != ixOverlay {
		t.Fatalf("overlay not delivered: %q", w.file(t, ""))
	}
	if err := DeleteInstanceConfig(w.ctx, w.bumping, "bab", "titogo", ixHost); err != nil {
		t.Fatal(err)
	}
	w.poll(t)
	tmp := ConfigEnvPath(w.dd, w.rt) + ".tmp"
	if err := os.Mkdir(tmp, 0o700); err != nil { // the write's temp file cannot be made
		t.Fatal(err)
	}
	w.pass(t, ix, "")
	if w.file(t, "") != ixOverlay {
		t.Fatalf("the failed write moved the file: %q", w.file(t, ""))
	}
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	w.applyOverlay(t, w.lost)
	p := w.pass(t, ix, "")
	if w.file(t, "") != ixOverlay || len(p.restarts) != 0 {
		t.Fatalf("file = %q restarts %v, want the overlay kept and no restart", w.file(t, ""), p.restarts)
	}
}

// Without the option every pass lists, as before the index.
func TestSyncExecDisarmedListsEveryPass(t *testing.T) {
	w := newIXWorld(t)
	for i := 0; i < 3; i++ {
		w.pass(t, nil, "")
	}
	if got := w.lists(); got != 3 {
		t.Fatalf("disarmed lists = %d, want 3", got)
	}
}

// The boundary itself (review finding 1): with a cached answer the write
// path stops at its first write, replace or removal and touches nothing:
// no file, no restart, no ack. A file that is absent with nothing to remove,
// or that already holds the render, never reaches it.
func TestSyncExecHostCachedAnswerStopsAtTheMutation(t *testing.T) {
	w := newIXWorld(t)
	m := &Manifest{Schema: 1, Vars: map[string]Var{"APP_WIDE": {Kind: "env", Value: "yes"}}}
	path := ConfigEnvPath(w.dd, w.rt)
	cases := []struct {
		name     string
		file     *string // nil: absent
		m        *Manifest
		wantStop bool
	}{
		{"absent file, a render to write", nil, m, true},
		{"stale file, a render to replace it", ptr("APP_WIDE=stale\n"), m, true},
		{"file already holds the render", ptr(ixMerge), m, false},
		{"file there, nothing to render: a removal", ptr(ixMerge), nil, true},
		{"absent file, nothing to render", nil, nil, false},
	}
	for _, c := range cases {
		_ = os.Remove(path)
		if c.file != nil {
			if err := os.WriteFile(path, []byte(*c.file), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		asked, restarted, acked := 0, 0, 0
		cb := Callbacks{Restart: func(string) error { restarted++; return nil }, Ack: func(ConfigAck) { acked++ },
			beforeMutate: func() error { asked++; return errOverlayUnconfirmed }}
		err := syncExecHostClaimed(w.ctx, legacyHostWork{}, w.rt, c.m, Key("bab", "titogo"), testKeys(t, w.priv, nil), w.dd,
			cb.Restart, "", "", cb.Ack, cb)
		stopped := errors.Is(err, errOverlayUnconfirmed)
		if stopped != c.wantStop || (asked == 1) != c.wantStop {
			t.Fatalf("%s: stopped %v (err %v, asked %d), want %v", c.name, stopped, err, asked, c.wantStop)
		}
		if restarted != 0 || acked != 0 {
			t.Fatalf("%s: restarts %d acks %d from a cached answer", c.name, restarted, acked)
		}
		cur, rerr := os.ReadFile(path)
		switch {
		case c.file == nil && !os.IsNotExist(rerr):
			t.Fatalf("%s: a file appeared: %q %v", c.name, cur, rerr)
		case c.file != nil && string(cur) != *c.file:
			t.Fatalf("%s: the file moved: %q, want %q", c.name, cur, *c.file)
		}
	}
}

// Review finding 1's scenario through a whole pass: an overlay created with
// its bump lost, and the local file removed (then, in the second case,
// recreated holding only the group config's old value). The cached host set
// renders the group merge, which would be written; the live listing decides
// instead, so the file holds the overlay and the ack names it.
func TestSyncExecLocalFileMovedLiveAnswerDecides(t *testing.T) {
	for _, local := range []string{"", "APP_WIDE=old\n"} {
		w := newIXWorld(t)
		ix := w.index()
		w.pass(t, ix, "")
		etag := w.applyOverlay(t, w.lost)
		path := ConfigEnvPath(w.dd, w.rt)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if local != "" {
			if err := os.WriteFile(path, []byte(local), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		p := w.pass(t, ix, "")
		if w.file(t, "") != ixOverlay {
			t.Fatalf("local %q: file = %q, want the live answer %q", local, w.file(t, ""), ixOverlay)
		}
		if len(p.restarts) != 1 || len(p.acks) != 1 || p.acks[0].InstanceConfigETag != etag {
			t.Fatalf("local %q: restarts %v acks %+v, want one of each naming %q", local, p.restarts, p.acks, etag)
		}
	}
}

// Request witnesses (review finding 2): SyncExec cold then warm, every
// request pinned per operation and key class, so an extra GET or write
// fails here as well as an extra listing.
func TestSyncExecOverlayIndexRequestWitness(t *testing.T) {
	run := func(t *testing.T, armed bool) (*ixWorld, *OverlayIndex, *requestwitness.Witness) {
		w := newIXWorld(t)
		w.bumping.Requests = &release.RequestCounter{}
		var ix *OverlayIndex
		if armed {
			ix = w.index()
		}
		return w, ix, requestwitness.New(w.bumping.Requests)
	}
	coldWarm := func(t *testing.T, w *ixWorld, ix *OverlayIndex, wit *requestwitness.Witness) (cold, warm map[string]int) {
		wit.Reset()
		w.pass(t, ix, "")
		cold = wit.Counts()
		wit.Reset()
		w.pass(t, ix, "")
		return cold, wit.Counts()
	}
	// Disarmed: the instances-config/ listing every pass, as before.
	w, ix, wit := run(t, false)
	cold, warm := coldWarm(t, w, ix, wit)
	today := map[string]int{"GetObject apps": 1, "ListObjectsV2 apps": 1}
	requestwitness.Require(t, "SyncExec disarmed cold", cold, today)
	requestwitness.Require(t, "SyncExec disarmed warm", warm, today)

	// Armed: the cold pass lists, the warm one lists nothing.
	w, ix, wit = run(t, true)
	cold, warm = coldWarm(t, w, ix, wit)
	requestwitness.Require(t, "SyncExec armed cold", cold, today)
	requestwitness.Require(t, "SyncExec armed warm", warm, map[string]int{"GetObject apps": 1})

	// A scope move, polled: the next pass lists once, then idles again.
	if _, err := w.bumping.Put(w.ctx, "apps/bab/titogo/x", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	w.poll(t)
	cold, warm = coldWarm(t, w, ix, wit)
	requestwitness.Require(t, "SyncExec armed after a scope move", cold, today)
	requestwitness.Require(t, "SyncExec armed warm again", warm, map[string]int{"GetObject apps": 1})
}

// Churn: an app whose routes left the box is dropped from the index, host set
// and gate mark, by the next full pass, and never by a filtered one (a wake's
// pass sees a subset of the routes, so it cannot tell departed from out of
// its scope). An app still routed keeps its entry.
func TestOverlayIndexEvictsDepartedAppsOnFullPassOnly(t *testing.T) {
	w := newIXWorld(t)
	stay := registry.Route{Host: "cafe.example.com", Kind: "instance", App: "cafe", Account: "bab",
		Status: "ready", Socket: "/run/carlos/cafe.sock"}
	if err := w.reg.Upsert(stay); err != nil {
		t.Fatal(err)
	}
	ix := w.index()
	w.pass(t, ix, "")
	for _, app := range []string{"titogo", "cafe"} {
		if _, _, ok := ix.stored("bab", app); !ok {
			t.Fatalf("first pass stored no listing for %s", app)
		}
	}

	if err := w.reg.Delete(ixHost); err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() {
		if err := SyncExec(w.ctx, w.reg, w.count, testKeys(t, w.priv, nil), w.dd, nil, "", nil, WithOverlayIndex(ix),
			WithRouteFilter(func(rt registry.Route) bool { return rt.App == "cafe" })); err != nil {
			t.Fatalf("filtered SyncExec: %v", err)
		}
	})
	if _, _, ok := ix.stored("bab", "titogo"); !ok {
		t.Fatal("a filtered pass evicted titogo")
	}
	if _, due := ix.gate.Due(overlayScope("bab", "titogo"), w.clock); due {
		t.Fatal("a filtered pass forgot titogo's gate mark")
	}

	w.pass(t, ix, "")
	if _, _, ok := ix.stored("bab", "titogo"); ok {
		t.Fatal("a full pass kept titogo, which no route names")
	}
	if _, due := ix.gate.Due(overlayScope("bab", "titogo"), w.clock); !due {
		t.Fatal("a full pass kept titogo's gate mark")
	}
	if _, _, ok := ix.stored("bab", "cafe"); !ok {
		t.Fatal("a full pass evicted cafe, which is still routed")
	}

	// Back on the box, the app is listed live again, never served stale.
	if err := w.reg.Upsert(w.rt); err != nil {
		t.Fatal(err)
	}
	before := w.lists()
	w.pass(t, ix, "")
	if got := w.lists(); got != before+1 {
		t.Fatalf("returning app listed %d times, want 1", got-before)
	}
}

// ixMarksInHosts fails t when the gate holds a mark for a scope the host map
// has no entry for: retain walks the host map, so such a mark would never be
// freed.
func ixMarksInHosts(t *testing.T, ix *OverlayIndex, step string) {
	t.Helper()
	ix.mu.Lock()
	defer ix.mu.Unlock()
	scopes := map[string]bool{}
	for k := range ix.hosts {
		scopes[overlayScope(k[0], k[1])] = true
	}
	for _, scope := range ix.gate.Marked() {
		if !scopes[scope] {
			t.Fatalf("%s: the gate holds a mark for %s, which the host map does not", step, scope)
		}
	}
}

// The index's one lifetime rule: through successes, failures, departures and
// filtered passes, every gate mark has a host-map entry, and an app that
// left after its listing failed holds nothing after the next full pass.
func TestOverlayIndexGateMarksNeverOutliveHostSets(t *testing.T) {
	w := newIXWorld(t)
	cafe := registry.Route{Host: "cafe.example.com", Kind: "instance", App: "cafe", Account: "bab",
		Status: "ready", Socket: "/run/carlos/cafe.sock"}
	ix := w.index()
	bump := func() {
		t.Helper()
		if _, err := w.bumping.Put(w.ctx, "apps/bab/titogo/x", []byte("{}"), ""); err != nil {
			t.Fatal(err)
		}
		w.poll(t)
	}
	filtered := func() {
		t.Helper()
		captureStdout(t, func() {
			if err := SyncExec(w.ctx, w.reg, w.count, testKeys(t, w.priv, nil), w.dd, nil, "", nil, WithOverlayIndex(ix),
				WithRouteFilter(func(rt registry.Route) bool { return rt.App == "cafe" })); err != nil {
				t.Fatalf("filtered SyncExec: %v", err)
			}
		})
	}

	w.failList.Store(true)
	w.pass(t, ix, "")
	ixMarksInHosts(t, ix, "first listing failed")
	if _, _, ok := ix.stored("bab", "titogo"); ok {
		t.Fatal("a failed first listing was stored")
	}
	if err := w.reg.Upsert(cafe); err != nil {
		t.Fatal(err)
	}
	w.pass(t, ix, "")
	ixMarksInHosts(t, ix, "second app listed, first failing")
	w.failList.Store(false)
	w.pass(t, ix, "")
	ixMarksInHosts(t, ix, "both listed")
	w.failList.Store(true)
	bump()
	w.pass(t, ix, "")
	ixMarksInHosts(t, ix, "relisting after a scope move failed")
	if _, due := ix.gate.Due(overlayScope("bab", "titogo"), w.clock); !due {
		t.Fatal("a failed relisting left the scope not due")
	}
	if err := w.reg.Delete(ixHost); err != nil {
		t.Fatal(err)
	}
	filtered()
	ixMarksInHosts(t, ix, "departed, filtered pass")
	w.pass(t, ix, "")
	ixMarksInHosts(t, ix, "departed, full pass")
	if _, _, ok := ix.stored("bab", "titogo"); ok {
		t.Fatal("the departed app kept its host set")
	}
	for _, scope := range ix.gate.Marked() {
		if scope == overlayScope("bab", "titogo") {
			t.Fatal("the departed app kept its gate mark")
		}
	}

	// A departed app whose only listing failed: nothing after the full pass.
	w2 := newIXWorld(t)
	ix2 := w2.index()
	w2.failList.Store(true)
	w2.pass(t, ix2, "")
	if err := w2.reg.Delete(ixHost); err != nil {
		t.Fatal(err)
	}
	w2.pass(t, ix2, "")
	if _, _, ok := ix2.stored("bab", "titogo"); ok || len(ix2.gate.Marked()) != 0 {
		t.Fatalf("departed app with a failed first listing holds host set %v, marks %v", ok, ix2.gate.Marked())
	}
}
