package authority

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/relay"
	"github.com/carlosframework/platform/internal/release"
)

// testBox is the box every harness Reader runs on.
const testBox = "box-1"

// at is the fixture's signing instant plus d: the tests' clock.
func at(d time.Duration) time.Time { return t0.Add(d) }

// readerObject is the view fixture (shop with two keys, otheracct's
// shop, blog in an owned environment) for testBox.
func readerObject(t *testing.T) Object {
	t.Helper()
	o := viewFixture(t)
	o.GatewayBox = testBox
	mustValid(t, o)
	return o
}

// harness is one Reader on a DirStore bucket, a fake state, a fake
// cutter holding one flight on each live parent, and a publisher. The
// clock starts at at(0).
type harness struct {
	t      *testing.T
	clock  *fakeClock
	bucket *countingStore
	state  *fakeState
	cut    *fakeCutter
	pub    *testPublisher
	obj    Object
	r      *Reader

	logMu sync.Mutex
	logs  []string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	_, priv := testKey(1)
	ds := release.NewDirStore(t.TempDir())
	h := &harness{
		t:      t,
		clock:  newFakeClock(at(0)),
		bucket: newCountingStore(ds),
		state:  newFakeState(),
		cut:    newFakeCutter(shopParent, otherParent),
		pub:    newTestPublisher(t, priv, newDirWriter(ds)),
		obj:    readerObject(t),
	}
	h.r = h.newReader()
	return h
}

// newReader is a second Reader on the harness's bucket, state and clock:
// a restarted gateway.
func (h *harness) newReader() *Reader {
	h.t.Helper()
	pub, _ := testKey(1)
	r, err := NewReader(ReaderConfig{
		Store: h.bucket, Pub: pub, BoxLabel: testBox, State: h.state, Now: h.clock.Now,
		Logf: func(f string, a ...any) {
			h.logMu.Lock()
			defer h.logMu.Unlock()
			h.logs = append(h.logs, fmt.Sprintf(f, a...))
		},
	})
	if err != nil {
		h.t.Fatalf("NewReader: %v", err)
	}
	r.afterFunc = h.clock.AfterFunc // the watchdog runs on the fake clock
	return r
}

// tickAt sets the clock to t and runs one tick with the harness cutter.
func (h *harness) tickAt(t time.Time) error {
	h.clock.Set(t)
	return h.r.tick(context.Background(), h.cut)
}

// accept publishes h.obj at t, ticks at t and requires the install.
func (h *harness) accept(t time.Time) {
	h.t.Helper()
	h.pub.publish(h.obj, t)
	if err := h.tickAt(t); err != nil {
		h.t.Fatalf("tick at %v: %v", t, err)
	}
	if got := h.held(); got != h.pub.rev {
		h.t.Fatalf("held revision %d after accepting %d", got, h.pub.rev)
	}
}

func (h *harness) held() uint64 { return h.r.snap.Load().revision() }

func (h *harness) lastOK() time.Time {
	s := h.r.snap.Load()
	if s == nil {
		return time.Time{}
	}
	return s.lastOK
}

// codes is the last tick's codes.
func codesOf(r *Reader) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.codes {
		out = append(out, c.Code)
	}
	return out
}

func (h *harness) codes() []string { return codesOf(h.r) }

func (h *harness) wantCode(code string) {
	h.t.Helper()
	if got := h.codes(); !slices.Contains(got, code) {
		h.t.Fatalf("tick codes %v, want %s", got, code)
	}
}

func (h *harness) wantServing(want error) {
	h.t.Helper()
	got := h.r.Serving()
	if want == nil && got != nil || want != nil && !errors.Is(got, want) {
		h.t.Fatalf("Serving at %v = %v, want %v", h.clock.Now(), got, want)
	}
}

func (h *harness) logged(sub string) bool {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	for _, l := range h.logs {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

// lastCut is the last CutWhere call with reason; the test fails if there
// is none.
func (h *harness) lastCut(reason string) cutRecord {
	h.t.Helper()
	cuts := h.cut.calls(reason)
	if len(cuts) == 0 {
		h.t.Fatalf("no %q cut", reason)
	}
	return cuts[len(cuts)-1]
}

func minutes(n int) time.Duration { return time.Duration(n) * time.Minute }

func TestNewReaderRefuses(t *testing.T) {
	pub, _ := testKey(1)
	good := func() ReaderConfig {
		return ReaderConfig{Store: newCountingStore(release.NewDirStore(t.TempDir())), Pub: pub, BoxLabel: testBox, State: newFakeState()}
	}
	if _, err := NewReader(good()); err != nil {
		t.Fatalf("good config refused: %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*ReaderConfig)
	}{
		{"nil store", func(c *ReaderConfig) { c.Store = nil }},
		{"nil state", func(c *ReaderConfig) { c.State = nil }},
		{"short key", func(c *ReaderConfig) { c.Pub = pub[:31] }},
		{"no key", func(c *ReaderConfig) { c.Pub = nil }},
		{"empty label", func(c *ReaderConfig) { c.BoxLabel = "" }},
		{"label a/b", func(c *ReaderConfig) { c.BoxLabel = "a/b" }},
		{"label ..", func(c *ReaderConfig) { c.BoxLabel = "a..b" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := good()
			tc.edit(&c)
			if r, err := NewReader(c); err == nil {
				t.Fatalf("NewReader accepted it: %v", r)
			}
		})
	}
}

func TestLeaseMaxAgeMatchesRelay(t *testing.T) {
	if LeaseMaxAge != relay.LeaseMaxAge {
		t.Fatalf("LeaseMaxAge %v, relay.LeaseMaxAge %v", LeaseMaxAge, relay.LeaseMaxAge)
	}
	if ReadInterval != time.Minute {
		t.Fatalf("ReadInterval %v, want 1m", ReadInterval)
	}
}

func TestServingBeforeFirstRead(t *testing.T) {
	h := newHarness(t)
	h.pub.publish(h.obj, at(0)) // in the bucket, but never read
	h.wantServing(ErrNoAuthority)
	r := h.r
	if _, ok := r.AppCredential(shopParent.Account, shopParent.App, genA); ok {
		t.Error("AppCredential found a key")
	}
	if r.ParentLive(shopParent) {
		t.Error("ParentLive true")
	}
	if _, ok := r.Alias("fast"); ok {
		t.Error("Alias found fast")
	}
	if n := r.AliasNames(); len(n) != 0 {
		t.Errorf("AliasNames %v", n)
	}
	if _, ok := r.SellPrice("fast", "eur"); ok {
		t.Error("SellPrice found fast")
	}
	if _, _, ok := r.VendorPrice("fast"); ok {
		t.Error("VendorPrice found fast")
	}
	if _, ok := r.Offer("fast", "eur"); ok {
		t.Error("Offer found fast")
	}
}

func TestAcceptAndServe(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	h.wantServing(nil)
	c, ok := h.r.AppCredential(shopParent.Account, shopParent.App, genA)
	if !ok || c.Parent != shopParent || c.HashHex != strings.Repeat("a", 64) {
		t.Fatalf("AppCredential = %+v, %v", c, ok)
	}
	if !h.r.ParentLive(shopParent) {
		t.Fatal("ParentLive(shop) false")
	}
	of, ok := h.r.Offer("fast", "eur")
	if !ok || !of.Sold || !of.Priced || of.Alias.Name != "fast" {
		t.Fatalf("Offer = %+v, %v", of, ok)
	}
	if got := h.r.AliasNames(); !reflect.DeepEqual(got, []string{"fast", "think"}) {
		t.Fatalf("AliasNames %v", got)
	}
	if h.state.seenRev() != h.pub.rev {
		t.Fatalf("seen %d, want %d", h.state.seenRev(), h.pub.rev)
	}
	if got := h.cut.parentsCut(); got != 0 {
		t.Fatalf("accepting cut %d flights", got)
	}
}

// TestLeaseBoundaries (Review Focus 1): a last good read exactly 15 min
// ago is live; 15 min + 1 ns is lapsed, and the next tick cuts all.
func TestLeaseBoundaries(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	h.bucket.failNextN("get", 100)
	h.clock.Set(at(LeaseMaxAge))
	h.wantServing(nil)
	if err := h.tickAt(at(LeaseMaxAge)); err == nil {
		t.Fatal("failed read returned nil")
	}
	if n := len(h.cut.calls("lease")); n != 0 {
		t.Fatalf("a tick at exactly 15 min cut %d times", n)
	}
	h.clock.Set(at(LeaseMaxAge + time.Nanosecond))
	h.wantServing(ErrLeaseLapsed)
	_ = h.tickAt(at(LeaseMaxAge + time.Nanosecond))
	if n := len(h.cut.calls("lease")); n != 1 {
		t.Fatalf("lease cuts %d, want 1", n)
	}
	if live := h.cut.live(); len(live) != 0 {
		t.Fatalf("flights left after the lease cut: %v", live)
	}
}

func TestExpiryBoundary(t *testing.T) {
	h := newHarness(t)
	life := 5 * time.Minute
	h.pub.publishFor(h.obj, at(0), life)
	for m := 0; m < 5; m++ {
		if err := h.tickAt(at(minutes(m))); err != nil {
			t.Fatalf("tick %d: %v", m, err)
		}
	}
	exp := at(life)
	if err := h.tickAt(exp.Add(-time.Nanosecond)); err != nil {
		t.Fatalf("tick before expiry: %v", err)
	}
	if h.bucket.lastAnswer() != "304" {
		t.Fatalf("answer %q, want 304", h.bucket.lastAnswer())
	}
	h.wantServing(nil)
	h.clock.Set(exp)
	h.wantServing(ErrExpired)
	_ = h.tickAt(exp)
	if n := len(h.cut.calls("expired")); n != 1 {
		t.Fatalf("expired cuts %d, want 1", n)
	}
	if live := h.cut.live(); len(live) != 0 {
		t.Fatalf("flights left: %v", live)
	}
	h.wantCode(CodeExpired)
	h.wantServing(ErrExpired)
}

// TestResignedObjectKeepsLeasePast16Min (§17).
func TestResignedObjectKeepsLeasePast16Min(t *testing.T) {
	h := newHarness(t)
	for m := 0; m < 40; m++ {
		if m%15 == 0 {
			h.pub.publish(h.obj, at(minutes(m)))
		}
		if err := h.tickAt(at(minutes(m))); err != nil {
			t.Fatalf("tick %d: %v", m, err)
		}
		h.wantServing(nil)
	}
	if n := h.bucket.count("get", Key); n != 40 {
		t.Fatalf("GETs %d, want 40", n)
	}
	if n := h.cut.parentsCut(); n != 0 {
		t.Fatalf("cut %d flights", n)
	}
	for _, reason := range []string{"lease", "expired", "box"} {
		if n := len(h.cut.calls(reason)); n != 0 {
			t.Fatalf("%d %q cuts", n, reason)
		}
	}
	if h.held() != 3 {
		t.Fatalf("held %d, want 3", h.held())
	}
}

// TestFailedReadKeepsPreviousMap (§17).
func TestFailedReadKeepsPreviousMap(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	h.bucket.failNextN("get", 10)
	for m := 1; m <= 10; m++ {
		if err := h.tickAt(at(minutes(m))); err == nil || !strings.Contains(err.Error(), CodeReadFailed) {
			t.Fatalf("tick %d: %v, want read_failed", m, err)
		}
		h.wantCode(CodeReadFailed)
		h.wantServing(nil)
		if _, ok := h.r.AppCredential(shopParent.Account, shopParent.App, genA); !ok {
			t.Fatalf("key lost at minute %d", m)
		}
	}
	h.clock.Set(at(LeaseMaxAge))
	h.wantServing(nil)
	h.clock.Set(at(LeaseMaxAge + time.Nanosecond))
	h.wantServing(ErrLeaseLapsed)
	if h.lastOK() != at(0) {
		t.Fatalf("lastOK %v, want %v", h.lastOK(), at(0))
	}
}

// TestRefusedObjectRenewsNothing (Review Focus 2).
func TestRefusedObjectRenewsNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		bad  func(h *harness, wire4 []byte) []byte
		code string
	}{
		{"wrong key", func(h *harness, _ []byte) []byte {
			_, other := testKey(2)
			p := newTestPublisher(h.t, other, newDirWriter(release.NewDirStore(h.t.TempDir())))
			p.rev = 5
			return p.sign(h.obj, at(minutes(1)), Lifetime)
		}, CodeUnverifiable},
		{"other domain", func(h *harness, _ []byte) []byte {
			o := h.obj
			o.Revision, o.SignedAt, o.ExpiresAt = 6, at(minutes(1)), at(minutes(1)+Lifetime)
			payload, err := encodePayload(o)
			if err != nil {
				h.t.Fatal(err)
			}
			return sealUnder(h.t, h.pub.priv, "carlos door key v1\n", payload)
		}, CodeUnverifiable},
		{"replayed rev 4", func(_ *harness, wire4 []byte) []byte { return wire4 }, CodeRollback},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.pub.rev = 3
			wire4 := h.pub.publish(h.obj, at(0))
			h.accept(at(0)) // revision 5
			etag5 := h.r.etag
			h.pub.replay(tc.bad(h, wire4))
			for m := 1; m <= 15; m++ {
				_ = h.tickAt(at(minutes(m)))
				if got := h.bucket.lastETagSent(); got != etag5 {
					t.Fatalf("minute %d: sent ETag %q, want revision 5's", m, got)
				}
				if got := h.bucket.lastAnswer(); got != "200" {
					t.Fatalf("minute %d: answer %q, want 200", m, got)
				}
				if h.held() != 5 || h.r.etag != etag5 || h.lastOK() != at(0) {
					t.Fatalf("minute %d: held %d, lastOK %v; the refused object renewed or replaced", m, h.held(), h.lastOK())
				}
				h.wantCode(tc.code)
			}
			h.wantServing(nil)
			h.clock.Set(at(LeaseMaxAge + time.Nanosecond))
			h.wantServing(ErrLeaseLapsed)
		})
	}
}

// TestRollbackRefusedAcrossRestart (Review Focus 3).
func TestRollbackRefusedAcrossRestart(t *testing.T) {
	h := newHarness(t)
	h.pub.rev = 5
	wire6 := h.pub.sign(h.obj, at(0), Lifetime)
	h.accept(at(0)) // revision 7
	wire7 := h.pub.wires[7]
	if h.state.seenRev() != 7 {
		t.Fatalf("seen %d, want 7", h.state.seenRev())
	}
	b := h.newReader()
	cutB := newFakeCutter()
	h.pub.replay(wire6)
	h.clock.Set(at(minutes(1)))
	err := b.tick(context.Background(), cutB)
	if !errors.Is(err, ErrRollback) {
		t.Fatalf("B's tick on revision 6: %v, want ErrRollback", err)
	}
	if !errors.Is(b.Serving(), ErrNoAuthority) {
		t.Fatalf("B serving %v, want ErrNoAuthority", b.Serving())
	}
	if got := codesOf(b); !slices.Contains(got, CodeRollback) {
		t.Fatalf("codes %v", got)
	}
	h.pub.replay(wire7)
	h.clock.Set(at(minutes(2)))
	if err := b.tick(context.Background(), cutB); err != nil {
		t.Fatalf("B's tick on revision 7: %v", err)
	}
	if b.snap.Load().revision() != 7 || b.Serving() != nil {
		t.Fatalf("B holds %d, serving %v", b.snap.Load().revision(), b.Serving())
	}
}

// TestRollbackRefusedBelowHeldRevision (Review Focus 3): the witness for
// the held floor.
func TestRollbackRefusedBelowHeldRevision(t *testing.T) {
	h := newHarness(t)
	h.pub.rev = 5
	wire6 := h.pub.sign(h.obj, at(minutes(1)), Lifetime)
	h.accept(at(0)) // revision 7
	etag7, records := h.r.etag, h.state.count("RecordRevision")
	h.state.setSeen(5)
	h.pub.replay(wire6)
	err := h.tickAt(at(minutes(1)))
	if !errors.Is(err, ErrRollback) {
		t.Fatalf("tick: %v, want ErrRollback", err)
	}
	if h.held() != 7 || h.r.etag != etag7 || h.lastOK() != at(0) {
		t.Fatalf("held %d, lastOK %v; revision 6 renewed or replaced 7", h.held(), h.lastOK())
	}
	if n := h.state.count("RecordRevision"); n != records {
		t.Fatalf("RecordRevision called %d more times", n-records)
	}
	h.wantCode(CodeRollback)
}

func TestRecordRevisionFailureRefuses(t *testing.T) {
	testStateFailureRefuses(t, "RecordRevision")
}

func TestSeenRevisionFailureRefuses(t *testing.T) {
	testStateFailureRefuses(t, "SeenRevision")
}

// testStateFailureRefuses: method fails on revision 8; nothing is
// swapped or renewed, the ETag stays, and the next tick accepts.
func testStateFailureRefuses(t *testing.T, method string) {
	h := newHarness(t)
	h.pub.rev = 6
	h.accept(at(0)) // revision 7
	etag7 := h.r.etag
	h.pub.publish(h.obj, at(minutes(1))) // revision 8
	h.state.fail(method, errors.New("disk full"))
	if err := h.tickAt(at(minutes(1))); err == nil || !strings.Contains(err.Error(), CodeStateFailed) {
		t.Fatalf("tick: %v, want state_failed", err)
	}
	if h.held() != 7 || h.r.etag != etag7 || h.lastOK() != at(0) {
		t.Fatalf("held %d, lastOK %v; a %s failure swapped or renewed", h.held(), h.lastOK(), method)
	}
	h.wantCode(CodeStateFailed)
	if err := h.tickAt(at(minutes(2))); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if h.held() != 8 || h.r.etag == etag7 || h.lastOK() != at(minutes(2)) {
		t.Fatalf("retry: held %d, lastOK %v", h.held(), h.lastOK())
	}
}

// TestRemovedKeyStopsWithinLeaseBound (§18.2, plan 2's finish line).
func TestRemovedKeyStopsWithinLeaseBound(t *testing.T) {
	withoutShop := func(o Object) Object {
		o.Apps = slices.DeleteFunc(slices.Clone(o.Apps), func(a App) bool {
			return a.Account == shopParent.Account && a.App == shopParent.App
		})
		return o
	}
	t.Run("bucket readable", func(t *testing.T) {
		h := newHarness(t)
		h.accept(at(0))
		h.pub.publish(withoutShop(h.obj), at(minutes(1)))
		if err := h.tickAt(at(minutes(1))); err != nil {
			t.Fatal(err)
		}
		if _, ok := h.r.AppCredential(shopParent.Account, shopParent.App, genA); ok {
			t.Fatal("removed key still resolves")
		}
		if h.r.ParentLive(shopParent) {
			t.Fatal("removed parent still live")
		}
		if last := h.lastCut("authority"); !reflect.DeepEqual(last.parents, []inference.Parent{shopParent}) {
			t.Fatalf("authority cut %v, want shop's parent only", last.parents)
		}
		if live := h.cut.live(); !reflect.DeepEqual(live, []inference.Parent{otherParent}) {
			t.Fatalf("live %v", live)
		}
	})
	t.Run("bucket failing", func(t *testing.T) {
		h := newHarness(t)
		h.accept(at(0))
		h.pub.publish(withoutShop(h.obj), at(minutes(1)))
		h.bucket.failNextN("get", 100)
		for m := 1; m <= 15; m++ {
			_ = h.tickAt(at(minutes(m)))
			h.wantServing(nil)
			if _, ok := h.r.AppCredential(shopParent.Account, shopParent.App, genA); !ok {
				t.Fatalf("minute %d: the key stopped before the lease", m)
			}
		}
		h.clock.Set(at(LeaseMaxAge + time.Nanosecond))
		h.wantServing(ErrLeaseLapsed)
		_ = h.tickAt(at(minutes(16)))
		if len(h.cut.calls("lease")) != 1 || len(h.cut.live()) != 0 {
			t.Fatalf("lease cuts %v, live %v", h.cut.calls("lease"), h.cut.live())
		}
	})
}

func TestGenerationRemovedCutsParent(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	o := h.obj
	o.Apps = slices.Clone(o.Apps)
	for i, a := range o.Apps {
		if a.Account == shopParent.Account && a.App == shopParent.App {
			a.Credentials = a.Credentials[:1] // genA only
			o.Apps[i] = a
		}
	}
	h.pub.publish(o, at(minutes(1)))
	if err := h.tickAt(at(minutes(1))); err != nil {
		t.Fatal(err)
	}
	if last := h.lastCut("authority"); !reflect.DeepEqual(last.parents, []inference.Parent{shopParent}) {
		t.Fatalf("authority cut %v, want shop's parent", last.parents)
	}
	if _, ok := h.r.AppCredential(shopParent.Account, shopParent.App, genA); !ok {
		t.Fatal("genA lost")
	}
	if _, ok := h.r.AppCredential(shopParent.Account, shopParent.App, genB); ok {
		t.Fatal("genB still resolves")
	}
	if !h.r.ParentLive(shopParent) {
		t.Fatal("shop not live")
	}
}

func TestUnchangedRenewsWithoutRebuild(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	v := h.r.snap.Load().v
	if err := h.tickAt(at(minutes(1))); err != nil {
		t.Fatal(err)
	}
	if h.bucket.lastAnswer() != "304" {
		t.Fatalf("answer %q, want 304", h.bucket.lastAnswer())
	}
	if s := h.r.snap.Load(); s.v != v || s.lastOK != at(minutes(1)) {
		t.Fatalf("view rebuilt (%v) or lease not renewed (%v)", s.v != v, s.lastOK)
	}
}

// TestReadOnce (preflight F5, F12): it reads and installs as a tick,
// cuts nothing, and returns the read error.
func TestReadOnce(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	err := h.r.ReadOnce(ctx)
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), CodeNoObject) {
		t.Fatalf("empty bucket: %v, want no_object wrapping os.ErrNotExist", err)
	}
	h.wantCode(CodeNoObject)
	h.pub.publish(h.obj, at(0))
	if err := h.r.ReadOnce(ctx); err != nil {
		t.Fatalf("ReadOnce: %v", err)
	}
	h.wantServing(nil)
	if h.held() != 1 || h.bucket.count("get", Key) != 2 {
		t.Fatalf("held %d, GETs %d", h.held(), h.bucket.count("get", Key))
	}
	// A lapse seen by ReadOnce goes through commit's judgment with a nil
	// cutter and does not panic. (ReadOnce never receives h.cut, so the
	// cutter staying untouched is only a sanity check.)
	h.bucket.failNextN("get", 1)
	h.clock.Set(at(minutes(20)))
	if err := h.r.ReadOnce(ctx); err == nil || !strings.Contains(err.Error(), CodeReadFailed) {
		t.Fatalf("failed read: %v, want read_failed", err)
	}
	if len(h.cut.cuts) != 0 || len(h.cut.live()) != 2 {
		t.Fatalf("ReadOnce cut: %v", h.cut.cuts)
	}
	h.wantServing(ErrLeaseLapsed)
	t.Run("folds", func(t *testing.T) {
		h := newHarness(t)
		h.pub.publish(h.obj, at(0))
		if err := h.r.ReadOnce(ctx); err != nil {
			t.Fatal(err)
		}
		h.wantBalance("shopacct", fixShop)
		h.wantBalance("blogacct", fixBlog)
		if h.r.foldedRev != 1 {
			t.Fatalf("foldedRev %d, want 1", h.r.foldedRev)
		}
	})
	t.Run("heartbeats", func(t *testing.T) {
		h := newHarness(t)
		_ = h.r.ReadOnce(ctx)
		hb := readHeartbeat(t, h)
		if hb.Box != testBox || hb.AuthorityError != CodeNoObject+": "+codeDetail[CodeNoObject] || !hb.WrittenAt.Equal(at(0)) {
			t.Fatalf("heartbeat after ReadOnce %+v", hb)
		}
	})
}

func TestRunNilCutterFailsClosed(t *testing.T) {
	h := newHarness(t)
	h.pub.publish(h.obj, at(0))
	h.r.Run(context.Background(), nil) // returns at once
	h.wantServing(ErrNoAuthority)
	if n := h.bucket.count("get", Key); n != 0 {
		t.Fatalf("GETs %d, want 0", n)
	}
	if !h.logged("no cutter") {
		t.Fatalf("not logged: %v", h.logs)
	}
	// A nil *inference.Server in the interface is nil too (Fable M6).
	var srv *inference.Server
	h.r.Run(context.Background(), srv)
	if n := h.bucket.count("get", Key); n != 0 {
		t.Fatalf("GETs %d after a typed-nil cutter, want 0", n)
	}
}

func recv[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting on a seam")
	}
	var zero T
	return zero
}

func TestRunTicksUntilCancel(t *testing.T) {
	h := newHarness(t)
	h.pub.publish(h.obj, at(0))
	ticks := make(chan time.Time)
	acks := make(chan struct{})
	h.r.ticks = ticks
	h.r.afterTick = func() { acks <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		h.r.Run(ctx, h.cut)
		close(done)
	}()
	recv(t, acks) // the first tick, at once
	for range 2 {
		ticks <- at(0)
		recv(t, acks)
	}
	cancel()
	recv(t, done)
	if n := h.bucket.count("get", Key); n != 3 {
		t.Fatalf("GETs %d, want 3", n)
	}
	h.wantServing(nil)
}

// TestTickOrder (Review Focus 6): one row per ordering rule, in
// tickOrderRows. Rows marked (fold) also assert the fold's calls.
func TestTickOrder(t *testing.T) {
	for _, row := range tickOrderRows {
		t.Run(row.name, func(t *testing.T) { row.run(t, newHarness(t)) })
	}
}

// The helpers of TestTickOrder's rows.

// failFor makes the reads at minutes from..to fail, ticking each.
func failFor(h *harness, from, to int) {
	h.t.Helper()
	h.bucket.failNextN("get", to-from+1)
	for m := from; m <= to; m++ {
		if err := h.tickAt(at(minutes(m))); err == nil {
			h.t.Fatalf("minute %d: read did not fail", m)
		}
	}
}

// cutSeen is the held state as a cut began.
type cutSeen struct {
	rev    uint64
	lastOK time.Time
}

// seeAtCut records the held state as each cut with reason begins.
func seeAtCut(h *harness, reason string) *[]cutSeen {
	var out []cutSeen
	h.cut.setHook(func(r string) {
		if r == reason {
			s := h.r.snap.Load()
			out = append(out, cutSeen{s.revision(), s.lastOK})
		}
	})
	return &out
}

// wantOneCut: exactly one cut, which saw rev held with lastOK, and no
// flight left.
func wantOneCut(h *harness, got *[]cutSeen, rev uint64, lastOK time.Time) {
	h.t.Helper()
	if len(*got) != 1 {
		h.t.Fatalf("cuts %v, want one", *got)
	}
	if g := (*got)[0]; g.rev != rev || !g.lastOK.Equal(lastOK) {
		h.t.Fatalf("the cut saw revision %d, lastOK %v; want %d, %v", g.rev, g.lastOK, rev, lastOK)
	}
	if live := h.cut.live(); len(live) != 0 {
		h.t.Fatalf("flights left: %v", live)
	}
}

// newIDs are the two new shop credits withCredits adds.
var newIDs = []string{strings.Repeat("4", 32), strings.Repeat("5", 32)}

// withCredits is h.obj plus the newIDs credits.
func withCredits(h *harness) Object {
	o := h.obj
	o.Credits = slices.Clone(o.Credits)
	for _, id := range newIDs {
		o.Credits = append(o.Credits, Credit{ID: id, Account: shopParent.Account, Currency: "eur", Amount: 1_000_000, At: at(-time.Minute)})
	}
	return o
}

// noApply fails if any of ids reached ApplyCredit.
func noApply(h *harness, ids ...string) {
	h.t.Helper()
	for _, l := range h.state.callLog() {
		for _, id := range ids {
			if l == "ApplyCredit("+id+")" {
				h.t.Fatalf("%s while it must not fold", l)
			}
		}
	}
}

// noFold fails on any fold call.
func noFold(h *harness) {
	h.t.Helper()
	if n := h.state.count("EnsureAccountCurrency") + h.state.count("ApplyCredit"); n != 0 {
		h.t.Fatalf("%d fold calls", n)
	}
}

// pendingHeld: revision 5 held, restore pending, revision 6 in the
// bucket, one tick. It returns revision 5's ETag.
func pendingHeld(h *harness) string {
	h.pub.rev = 4
	h.accept(at(0))
	etag5, records := h.r.etag, h.state.count("RecordRevision")
	h.state.setPending()
	h.pub.publish(h.obj, at(minutes(1)))
	h.r.foldedRev = 0 // revision 5 would fold again but for the pending gate (R7)
	folds := h.foldCalls()
	_ = h.tickAt(at(minutes(1)))
	if n := h.state.count("RecordRevision"); n != records {
		h.t.Fatalf("RecordRevision called while pending")
	}
	if n := h.foldCalls() - folds; n != 0 {
		h.t.Fatalf("%d fold calls while pending", n)
	}
	if h.held() != 5 || h.r.etag != etag5 || h.lastOK() != at(0) {
		h.t.Fatalf("held %d, lastOK %v; a pending revision was accepted or renewed", h.held(), h.lastOK())
	}
	h.wantCode(CodeRestorePending)
	return etag5
}

// tickOrderRows are TestTickOrder's rows; each runs on a new harness.
var tickOrderRows = []struct {
	name string
	run  func(t *testing.T, h *harness)
}{
	{"lapse-then-304", func(t *testing.T, h *harness) {
		h.accept(at(0))
		failFor(h, 1, 15)
		if n := len(h.cut.calls("lease")); n != 0 {
			t.Fatalf("cut before the lapse: %d", n)
		}
		got := seeAtCut(h, "lease")
		if err := h.tickAt(at(minutes(16))); err != nil {
			t.Fatal(err)
		}
		if h.bucket.lastAnswer() != "304" {
			t.Fatalf("answer %s", h.bucket.lastAnswer())
		}
		wantOneCut(h, got, 1, at(0))
		h.wantServing(nil)
		if h.lastOK() != at(minutes(16)) {
			t.Fatalf("lastOK %v", h.lastOK())
		}
	}},
	{"lapse-then-200", func(t *testing.T, h *harness) {
		h.accept(at(0))
		failFor(h, 1, 15)
		h.pub.publish(h.obj, at(minutes(16)))
		got := seeAtCut(h, "lease")
		if err := h.tickAt(at(minutes(16))); err != nil {
			t.Fatal(err)
		}
		wantOneCut(h, got, 1, at(0))
		if h.held() != 2 {
			t.Fatalf("held %d, want 2", h.held())
		}
		h.wantServing(nil)
	}},
	{"lapse-during-record", func(t *testing.T, h *harness) {
		h.accept(at(0))
		failFor(h, 1, 14)
		h.pub.publish(h.obj, at(minutes(15)))
		h.state.setHook(func(m string) {
			if m == "RecordRevision" {
				h.clock.Set(at(minutes(15) + time.Second))
			}
		})
		got := seeAtCut(h, "lease")
		if err := h.tickAt(at(minutes(15))); err != nil {
			t.Fatal(err)
		}
		wantOneCut(h, got, 1, at(0))
		if h.held() != 2 {
			t.Fatalf("held %d, want 2", h.held())
		}
		h.wantServing(nil)
	}},
	{"lapse-during-restore-check-304", func(t *testing.T, h *harness) {
		h.accept(at(0))
		failFor(h, 1, 14)
		h.state.setHook(func(m string) {
			if m == "RestorePending" {
				h.clock.Set(at(minutes(15) + time.Second))
			}
		})
		got := seeAtCut(h, "lease")
		if err := h.tickAt(at(minutes(15))); err != nil {
			t.Fatal(err)
		}
		if h.bucket.lastAnswer() != "304" {
			t.Fatalf("answer %s", h.bucket.lastAnswer())
		}
		wantOneCut(h, got, 1, at(0))
		if h.held() != 1 || h.lastOK() != at(minutes(15)) {
			t.Fatalf("held %d, lastOK %v", h.held(), h.lastOK())
		}
		h.wantServing(nil)
	}},
	{"expired-then-200", func(t *testing.T, h *harness) {
		h.pub.publishFor(h.obj, at(0), 5*time.Minute+30*time.Second)
		for m := 0; m <= 5; m++ {
			if err := h.tickAt(at(minutes(m))); err != nil {
				t.Fatal(err)
			}
		}
		h.pub.publish(h.obj, at(minutes(6)))
		got := seeAtCut(h, "expired")
		if err := h.tickAt(at(minutes(6))); err != nil {
			t.Fatal(err)
		}
		wantOneCut(h, got, 1, at(minutes(5)))
		if h.held() != 2 {
			t.Fatalf("held %d, want 2", h.held())
		}
		h.wantServing(nil)
	}},
	{"expires-during-get (fold)", func(t *testing.T, h *harness) {
		h.accept(at(-time.Minute))
		etag1, records := h.r.etag, h.state.count("RecordRevision")
		h.pub.publishFor(withCredits(h), at(0), 30*time.Second)
		h.bucket.setOnGet(func() { h.clock.Set(at(30 * time.Second)) })
		if err := h.tickAt(at(0)); !errors.Is(err, ErrExpired) {
			t.Fatalf("tick: %v, want ErrExpired", err)
		}
		if h.held() != 1 || h.r.etag != etag1 {
			t.Fatalf("held %d; an object that expired during the GET was accepted", h.held())
		}
		if n := h.state.count("RecordRevision"); n != records {
			t.Fatal("RecordRevision called for an object that expired during the GET")
		}
		h.wantCode(CodeExpired)
		noApply(h, newIDs...)
	}},
	{"expires-during-record (fold)", func(t *testing.T, h *harness) {
		h.accept(at(-time.Minute))
		etag1 := h.r.etag
		h.pub.publishFor(withCredits(h), at(0), 30*time.Second)
		h.state.setHook(func(m string) {
			if m == "RecordRevision" {
				h.clock.Set(at(30 * time.Second))
			}
		})
		if err := h.tickAt(at(0)); !errors.Is(err, ErrExpired) {
			t.Fatalf("tick: %v, want ErrExpired", err)
		}
		if h.held() != 1 || h.r.etag != etag1 {
			t.Fatalf("held %d; an object that expired during RecordRevision was installed", h.held())
		}
		h.wantCode(CodeExpired)
		noApply(h, newIDs...)
	}},
	{"expires-during-fold (fold)", func(t *testing.T, h *harness) {
		h.accept(at(-time.Minute)) // revision 1: the fixture's three credits, folded
		h.pub.publishFor(withCredits(h), at(0), 30*time.Minute)
		// Revision 2's pass replays the three, then a = newIDs[0]; the
		// clock passes ExpiresAt inside ApplyCredit(a).
		base := h.state.count("ApplyCredit")
		h.state.setHook(func(m string) {
			if m == "ApplyCredit" && h.state.count("ApplyCredit")-base == 3 {
				h.clock.Set(at(30 * time.Minute))
			}
		})
		if err := h.tickAt(at(0)); err != nil || h.held() != 2 {
			t.Fatalf("tick: %v, held %d", err, h.held())
		}
		log := h.state.callLog()
		if !slices.Contains(log, "ApplyCredit("+newIDs[0]+")") {
			t.Fatalf("a never reached ApplyCredit: %v", log)
		}
		noApply(h, newIDs[1])
		if h.r.foldedRev != 1 {
			t.Fatalf("foldedRev %d, want 1: the pass stopped", h.r.foldedRev)
		}
		h.wantNoCode(CodeFoldFailed)
	}},
	{"pending-nothing-held (fold)", func(t *testing.T, h *harness) {
		h.state.setPending()
		h.pub.rev = 2
		h.pub.publish(h.obj, at(0))
		if err := h.tickAt(at(0)); !errors.Is(err, store.ErrRestorePending) {
			t.Fatalf("tick: %v, want ErrRestorePending", err)
		}
		if n := h.state.count("RecordRevision"); n != 0 {
			t.Fatal("RecordRevision called while pending")
		}
		h.wantServing(ErrNoAuthority)
		h.wantCode(CodeRestorePending)
		noFold(h)
	}},
	{"pending-check-fails (fold)", func(t *testing.T, h *harness) {
		h.state.fail("RestorePending", errors.New("database is locked"))
		h.pub.rev = 2
		h.pub.publish(h.obj, at(0))
		_ = h.tickAt(at(0))
		if n := h.state.count("RecordRevision"); n != 0 {
			t.Fatal("RecordRevision called when the restore check failed")
		}
		h.wantServing(ErrNoAuthority)
		h.wantCode(CodeRestorePending)
		noFold(h)
	}},
	{"pending-check-fails-held (fold)", func(t *testing.T, h *harness) {
		// A held revision not yet folded, and a 304: only the failed
		// restore check stands between it and the fold.
		h.accept(at(0))
		h.r.foldedRev = 0
		folds := h.foldCalls()
		h.state.fail("RestorePending", errors.New("database is locked"))
		if err := h.tickAt(at(minutes(1))); err != nil {
			t.Fatal(err)
		}
		h.wantCode(CodeRestorePending)
		if n := h.foldCalls() - folds; n != 0 || h.r.foldedRev != 0 {
			t.Fatalf("%d fold calls when the restore check failed", n)
		}
	}},
	{"pending-held", func(t *testing.T, h *harness) {
		pendingHeld(h)
	}},
	{"confirm-then-tick (fold)", func(t *testing.T, h *harness) {
		pendingHeld(h)
		h.state.confirm()
		before := len(h.state.callLog())
		var heldAtRecord []uint64
		h.state.setHook(func(m string) {
			if m == "RecordRevision" {
				heldAtRecord = append(heldAtRecord, h.held())
			}
		})
		if err := h.tickAt(at(minutes(2))); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(heldAtRecord, []uint64{5}) {
			t.Fatalf("RecordRevision saw held %v, want [5]: acceptance before persistence", heldAtRecord)
		}
		if !slices.Contains(h.state.callLog(), "RecordRevision(6)") || h.held() != 6 {
			t.Fatalf("held %d, log %v", h.held(), h.state.callLog())
		}
		// Record, then accept, then fold (R7): in this tick's calls,
		// RecordRevision(6) comes before the first EnsureAccountCurrency.
		log := h.state.callLog()[before:]
		rec := slices.Index(log, "RecordRevision(6)")
		ensure := slices.IndexFunc(log, func(l string) bool { return strings.HasPrefix(l, "EnsureAccountCurrency(") })
		if rec < 0 || ensure < rec || !slices.Contains(log[rec:], "ApplyCredit("+fixID1+")") || h.r.foldedRev != 6 {
			t.Fatalf("tick calls %v, foldedRev %d: want RecordRevision(6), then the fold", log, h.r.foldedRev)
		}
	}},
	{"pending-races-record", func(t *testing.T, h *harness) {
		h.accept(at(0))
		h.pub.publish(h.obj, at(minutes(1)))
		h.state.fail("RecordRevision", fmt.Errorf("fake: record revision: %w", store.ErrRestorePending))
		if err := h.tickAt(at(minutes(1))); !errors.Is(err, store.ErrRestorePending) {
			t.Fatalf("tick: %v", err)
		}
		h.wantCode(CodeRestorePending)
		if slices.Contains(h.codes(), CodeStateFailed) {
			t.Fatalf("codes %v: a racing flag read as a state failure", h.codes())
		}
		if h.held() != 1 || h.lastOK() != at(0) {
			t.Fatalf("held %d, lastOK %v", h.held(), h.lastOK())
		}
		if err := h.tickAt(at(minutes(2))); err != nil || h.held() != 2 {
			t.Fatalf("retry: %v, held %d", err, h.held())
		}
	}},
	{"pending-equal-revision", func(t *testing.T, h *harness) {
		// A restarted Reader with seen 7 and the flag set: revision 7
		// needs no persist, so it is accepted while pending (Fable M4).
		h.pub.rev = 6
		h.pub.publish(h.obj, at(0))
		h.state.setSeen(7)
		h.state.setPending()
		if err := h.tickAt(at(0)); err != nil {
			t.Fatalf("tick: %v", err)
		}
		if h.held() != 7 || h.state.count("RecordRevision") != 0 {
			t.Fatalf("held %d, RecordRevision %d", h.held(), h.state.count("RecordRevision"))
		}
		h.wantCode(CodeRestorePending) // the sample still says so
		h.wantServing(nil)
		noFold(h) // installed, but never folded while pending (R7)
	}},
	{"floor-raced", func(t *testing.T, h *harness) {
		h.accept(at(0))
		h.pub.publish(h.obj, at(minutes(1)))
		h.state.fail("RecordRevision", fmt.Errorf("fake: %w: revision 2, seen 3", store.ErrRevisionRollback))
		if err := h.tickAt(at(minutes(1))); !errors.Is(err, ErrRollback) {
			t.Fatalf("tick: %v", err)
		}
		h.wantCode(CodeRollback)
		if h.held() != 1 || h.lastOK() != at(0) {
			t.Fatalf("held %d, lastOK %v", h.held(), h.lastOK())
		}
	}},
	{"wrong-box-install", func(t *testing.T, h *harness) {
		h.accept(at(0))
		o := h.obj
		o.GatewayBox = "box-2"
		h.pub.publish(o, at(minutes(1)))
		if err := h.tickAt(at(minutes(1))); err != nil {
			t.Fatal(err)
		}
		if h.held() != 2 || len(h.cut.calls("box")) != 1 || len(h.cut.live()) != 0 {
			t.Fatalf("held %d, box cuts %v, live %v", h.held(), h.cut.calls("box"), h.cut.live())
		}
		h.wantServing(ErrWrongBox)
	}},
}

// TestSnapWrittenOnlyByCommit is the source guard for the lease
// invariant: in the package's non-test files, every use of the snap field
// is a Load, except exactly one Store, inside commit. A second writer, or
// a pointer to the field that could become one, fails here whatever
// scenario it slips through. The gate (a snapshot's open flag) is opened
// in one place too, in commit: the watchdog only cuts.
func TestSnapWrittenOnlyByCommit(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var writes, opens []string
	refs, calls := 0, 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn := ""
			if fd, ok := decl.(*ast.FuncDecl); ok {
				fn = fd.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if n.Sel.Name == "snap" {
						refs++
					}
				case *ast.CallExpr:
					m, ok := n.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					x, ok := m.X.(*ast.SelectorExpr)
					if ok && x.Sel.Name == "open" && m.Sel.Name != "Load" {
						opens = append(opens, fmt.Sprintf("%s in %s", m.Sel.Name, fn))
					}
					if !ok || x.Sel.Name != "snap" {
						return true
					}
					calls++
					switch m.Sel.Name {
					case "Load":
					case "Store", "Swap", "CompareAndSwap":
						writes = append(writes, fmt.Sprintf("%s in %s (%s)", m.Sel.Name, fn, fset.Position(n.Pos())))
					default:
						t.Errorf("snap.%s at %s", m.Sel.Name, fset.Position(n.Pos()))
					}
				}
				return true
			})
		}
	}
	if refs != calls {
		t.Errorf("%d uses of snap, %d of them method calls: snap is used other than through Load and commit's Store", refs, calls)
	}
	if len(writes) != 1 || !strings.HasPrefix(writes[0], "Store in commit ") {
		t.Fatalf("snap writes %v, want exactly one Store, in commit", writes)
	}
	if calls < 2 {
		t.Fatalf("found %d snap calls; the guard is not seeing the code", calls)
	}
	if !reflect.DeepEqual(opens, []string{"Store in commit"}) {
		t.Fatalf("open writes %v, want one Store, in commit", opens)
	}
}

// ---- Fix round 1: the lapse watchdog, the swap gap, deadlines ----

func TestLapseAtMatchesLeaseLive(t *testing.T) {
	for _, tc := range []struct {
		name string
		life time.Duration
	}{
		{"lease first", Lifetime},
		{"expiry first", 5 * time.Minute},
		{"expiry on the lease edge", LeaseMaxAge},
		{"expiry a nanosecond past the edge", LeaseMaxAge + time.Nanosecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &snapshot{v: &view{obj: Object{ExpiresAt: at(tc.life)}}, lastOK: at(0)}
			l := lapseAt(s)
			if leaseLive(s, l) == nil {
				t.Fatalf("live at its lapse instant %v", l)
			}
			if err := leaseLive(s, l.Add(-time.Nanosecond)); err != nil {
				t.Fatalf("lapsed a nanosecond before its lapse instant: %v", err)
			}
		})
	}
}

// TestTimeoutsFitTheInterval: a tick's own calls and the heartbeat PUT
// fit inside one ReadInterval.
func TestTimeoutsFitTheInterval(t *testing.T) {
	if sum := readTimeout + writeTimeout + 3*stateTimeout; sum >= ReadInterval {
		t.Fatalf("a tick's I/O bounds sum to %v, not under %v", sum, ReadInterval)
	}
}

// TestTickCallsCarryDeadlines: every bucket and store call a tick makes
// has a deadline no further than its bound (Fable I1).
func TestTickCallsCarryDeadlines(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	h.pub.publish(h.obj, at(minutes(1)))
	if err := h.tickAt(at(minutes(1))); err != nil {
		t.Fatal(err)
	}
	check := func(what string, ds []time.Duration, bound time.Duration) {
		t.Helper()
		if len(ds) == 0 {
			t.Fatalf("%s: no calls", what)
		}
		for _, d := range ds {
			if d <= 0 || d > bound {
				t.Fatalf("%s: deadline %v away, want within (0, %v]", what, d, bound)
			}
		}
	}
	check("GetIfChanged", h.bucket.deadlinesOf("get"), readTimeout)
	for _, m := range []string{"RestorePending", "SeenRevision", "RecordRevision"} {
		check(m, h.state.deadlinesOf(m), stateTimeout)
	}
}

// hungTick starts a tick at the harness clock in a goroutine. The caller
// makes one call hang first; cancel ends the hang.
func hungTick(t *testing.T, h *harness) (done chan error, cancel func()) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done = make(chan error, 1)
	go func() { done <- h.r.tick(ctx, h.cut) }()
	return done, cancel
}

// testWatchdogCutsDuringHang: with a tick hung in a call, the cut happens
// at the lapse instant, while the tick is still hung, and the tick's own
// commit does not cut again once the call returns.
func testWatchdogCutsDuringHang(t *testing.T, h *harness, entered func()) error {
	t.Helper()
	h.r.startWatch(h.cut)
	defer h.r.stopWatch()
	done, cancel := hungTick(t, h)
	entered()
	h.clock.Set(at(LeaseMaxAge))
	if n := len(h.cut.calls("lease")); n != 0 {
		t.Fatalf("cut %d times before the lapse", n)
	}
	h.clock.Set(at(LeaseMaxAge + time.Nanosecond)) // the lapse instant
	if n := len(h.cut.calls("lease")); n != 1 {
		t.Fatalf("lease cuts at the lapse instant: %d, want 1 (the cut waited for the tick)", n)
	}
	if live := h.cut.live(); len(live) != 0 {
		t.Fatalf("flights left at the lapse instant: %v", live)
	}
	select {
	case err := <-done:
		t.Fatalf("the tick returned (%v) before its call did", err)
	default:
	}
	cancel()
	err := recv(t, done)
	if n := len(h.cut.calls("lease")); n != 1 {
		t.Fatalf("lease cuts %d after the tick, want 1: commit cut again", n)
	}
	h.r.heldMu.Lock()
	defer h.r.heldMu.Unlock()
	if h.r.watchCuts != 1 {
		t.Fatalf("watchdog cuts %d, want 1", h.r.watchCuts)
	}
	return err
}

// TestWatchdogCutsDuringHungGet (Fable I1): a GET that blocks until its
// ctx is done, across the lapse instant.
func TestWatchdogCutsDuringHungGet(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	h.clock.Set(at(minutes(5)))
	h.bucket.hangNextGet()
	err := testWatchdogCutsDuringHang(t, h, func() { recv(t, (<-chan struct{})(h.bucket.entered)) })
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), CodeReadFailed) {
		t.Fatalf("tick: %v, want read_failed", err)
	}
	h.wantServing(ErrLeaseLapsed)
}

// TestWatchdogCutsDuringHungStoreCall (Fable I1): the same with
// RestorePending hung after a 304.
func TestWatchdogCutsDuringHungStoreCall(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	h.clock.Set(at(minutes(5)))
	h.state.hangNext("RestorePending")
	if err := testWatchdogCutsDuringHang(t, h, func() { recv(t, (<-chan string)(h.state.entered)) }); err != nil {
		t.Fatalf("tick: %v", err)
	}
	// The 304 at minute 5 renewed the lease after the cut: its read is
	// 10 min old, and every flight from before the lapse is gone.
	if h.lastOK() != at(minutes(5)) {
		t.Fatalf("lastOK %v", h.lastOK())
	}
	h.wantServing(nil)
}

// TestWatchdogRearmsOnRenewal: commit moves the watchdog to the new
// state's lapse instant, and the watchdog also fires on expiry.
func TestWatchdogRearmsOnRenewal(t *testing.T) {
	t.Run("renewal", func(t *testing.T) {
		h := newHarness(t)
		h.accept(at(0))
		h.r.startWatch(h.cut)
		defer h.r.stopWatch()
		if err := h.tickAt(at(minutes(10))); err != nil { // a 304
			t.Fatal(err)
		}
		h.clock.Set(at(LeaseMaxAge + time.Nanosecond))
		if n := len(h.cut.calls("lease")); n != 0 {
			t.Fatalf("the old state's timer cut %d times after the renewal", n)
		}
		h.clock.Set(at(minutes(10) + LeaseMaxAge))
		if n := len(h.cut.calls("lease")); n != 0 {
			t.Fatalf("cut %d times on the lease edge", n)
		}
		h.clock.Set(at(minutes(10) + LeaseMaxAge + time.Nanosecond))
		if n := len(h.cut.calls("lease")); n != 1 || len(h.cut.live()) != 0 {
			t.Fatalf("lease cuts %d, live %v", n, h.cut.live())
		}
	})
	t.Run("expiry", func(t *testing.T) {
		h := newHarness(t)
		h.pub.publishFor(h.obj, at(0), 5*time.Minute)
		if err := h.tickAt(at(0)); err != nil {
			t.Fatal(err)
		}
		h.r.startWatch(h.cut)
		defer h.r.stopWatch()
		h.clock.Set(at(5*time.Minute - time.Nanosecond))
		if n := len(h.cut.calls("expired")); n != 0 {
			t.Fatalf("cut %d times before expiry", n)
		}
		h.clock.Set(at(5 * time.Minute))
		if n := len(h.cut.calls("expired")); n != 1 || len(h.cut.live()) != 0 {
			t.Fatalf("expired cuts %d, live %v", n, h.cut.live())
		}
	})
}

// TestSwapGapIsCut (Astra I1): the old state lapses between commit's
// last clock sample and the swap. The lapse is still cut, and no
// renewed lease is exposed while the cut runs.
func TestSwapGapIsCut(t *testing.T) {
	for _, watchdog := range []bool{false, true} {
		t.Run(fmt.Sprintf("watchdog=%v", watchdog), func(t *testing.T) {
			h := newHarness(t)
			h.accept(at(0))
			if watchdog {
				h.r.startWatch(h.cut)
				defer h.r.stopWatch()
			}
			failFor(h, 1, 14)
			h.pub.publish(h.obj, at(minutes(15))) // revision 2, parents unchanged
			var servingAtCut []error
			h.cut.setHook(func(reason string) {
				if reason == "lease" {
					servingAtCut = append(servingAtCut, h.r.Serving())
				}
			})
			h.r.beforeSwap = func() {
				h.clock.holdTimers() // commit holds heldMu here
				h.clock.Set(at(LeaseMaxAge + time.Second))
				h.clock.releaseTimers()
			}
			if err := h.tickAt(at(minutes(15))); err != nil {
				t.Fatal(err)
			}
			h.clock.runDue()
			if len(servingAtCut) != 1 {
				t.Fatalf("lease cuts %d, want 1", len(servingAtCut))
			}
			if servingAtCut[0] == nil {
				t.Fatal("a renewed lease was exposed while the lapse's cut ran")
			}
			if live := h.cut.live(); len(live) != 0 {
				t.Fatalf("flights left: %v", live)
			}
			if h.held() != 2 {
				t.Fatalf("held %d, want 2", h.held())
			}
			h.wantServing(nil)
		})
	}
}

// TestCandidateExpiresDuringCut (Astra M2, preflight F19): the candidate
// expires while step 2's cut walks, so it is refused after the walk.
func TestCandidateExpiresDuringCut(t *testing.T) {
	h := newHarness(t)
	h.accept(at(0))
	etag1 := h.r.etag
	failFor(h, 1, 15)
	h.pub.publishFor(h.obj, at(minutes(16)), 30*time.Second)
	h.cut.setHook(func(reason string) {
		if reason == "lease" {
			h.clock.holdTimers()
			h.clock.Set(at(minutes(16) + 30*time.Second))
			h.clock.releaseTimers()
		}
	})
	if err := h.tickAt(at(minutes(16))); !errors.Is(err, ErrExpired) {
		t.Fatalf("tick: %v, want ErrExpired", err)
	}
	if h.held() != 1 || h.r.etag != etag1 || h.lastOK() != at(0) {
		t.Fatalf("held %d, lastOK %v: a candidate that expired during the cut was installed", h.held(), h.lastOK())
	}
	h.wantCode(CodeExpired)
	if n := len(h.cut.calls("lease")); n != 1 {
		t.Fatalf("lease cuts %d", n)
	}
}

// notModifiedBucket answers every read with a 304, even with no ETag.
type notModifiedBucket struct{}

func (notModifiedBucket) GetIfChanged(context.Context, string, string) ([]byte, string, bool, error) {
	return nil, "x", false, nil
}
func (notModifiedBucket) Put(context.Context, string, []byte, string) (string, error) {
	return "", errors.New("read only")
}

// TestNotModifiedWithNothingHeld (Fable M5): a 304 to a plain read is a
// failed read, recorded as one.
func TestNotModifiedWithNothingHeld(t *testing.T) {
	pub, _ := testKey(1)
	r, err := NewReader(ReaderConfig{Store: notModifiedBucket{}, Pub: pub, BoxLabel: testBox, State: newFakeState()})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.ReadOnce(context.Background()); err == nil || !strings.Contains(err.Error(), CodeReadFailed) {
		t.Fatalf("ReadOnce: %v, want read_failed", err)
	}
	if !errors.Is(r.Serving(), ErrNoAuthority) {
		t.Fatalf("Serving %v", r.Serving())
	}
}
