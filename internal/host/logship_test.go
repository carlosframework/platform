package host

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/release"
)

func logshipFixture(t *testing.T) (release.Store, *applog.Sink) {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	return s, applog.NewSink("box1", func() time.Time { return now })
}

func TestLogshipFlushDropsDemoApps(t *testing.T) {
	frozen := logshipFrozen{}
	s, sink := logshipFixture(t)
	for _, app := range []string{"tmp-demo-plucky-coral-60", "tmp-demo-unknown", "web"} {
		sink.Edge("bab", app, "app.example.com", "warn", "not found", nil)
	}
	pending := make(map[applog.AppKey][]applog.Record)
	logshipGather(sink, pending, nil)
	if known := logshipKnownApps(pending, sink); len(known) != 1 || known[0].App != "web" {
		t.Fatalf("prune worklist should hold only the ordinary app: %v", known)
	}
	logshipFlush(t.Context(), failingStore{}, pending, nil, frozen)
	if len(pending) != 1 || len(pending[applog.AppKey{Acct: "bab", App: "web"}]) != 1 {
		t.Fatalf("only ordinary app should remain pending: %v", pending)
	}
	logshipFlush(t.Context(), s, pending, nil, frozen)
	keys, err := s.List(t.Context(), "apps/")
	if err != nil || len(keys) != 1 || !strings.HasPrefix(keys[0], "apps/bab/web/logs/") || len(pending) != 0 {
		t.Fatalf("flush: keys %v, pending %v, err %v", keys, pending, err)
	}
}

// TestLogshipFlushWritesOneChunkPerApp: a drain with two apps lands as two
// immutable chunks, each under its own app prefix, decodable and complete.
func TestLogshipFlushWritesOneChunkPerApp(t *testing.T) {
	frozen := logshipFrozen{}
	s, sink := logshipFixture(t)
	sink.App("bde", "ledgerpay", "ledgerpay.bde.oncarlos.com", "hello")
	sink.Event("bab", "kass", "kass.example.com", applog.LevelInfo, "instance woke")

	pending := make(map[applog.AppKey][]applog.Record)
	logshipGather(sink, pending, nil)
	logshipFlush(context.Background(), s, pending, nil, frozen)
	if len(pending) != 0 {
		t.Fatalf("flushed apps still pending: %v", pending)
	}

	for _, app := range []applog.AppKey{{Acct: "bde", App: "ledgerpay"}, {Acct: "bab", App: "kass"}} {
		keys, err := s.List(context.Background(), mustKey(t)(applog.Prefix(app.Acct, app.App)))
		if err != nil || len(keys) != 1 {
			t.Fatalf("chunks for %v: %v (%v)", app, keys, err)
		}
		body, _, err := s.Get(context.Background(), keys[0])
		if err != nil {
			t.Fatal(err)
		}
		recs, err := applog.DecodeChunk(body)
		if err != nil || len(recs) != 1 {
			t.Fatalf("chunk decode for %v: %d recs, %v", app, len(recs), err)
		}
		// The key carries the real byte size — retention counts with it.
		if n, ok := applog.ChunkKeySize(keys[0]); !ok || n != int64(len(body)) {
			t.Fatalf("key size %d/%v, body %d: %s", n, ok, len(body), keys[0])
		}
	}
}

// TestLogshipFlushKeepsRecordsWhenTheBucketRefuses: a failed Put must hold
// the app's records for the next round, not lose them — and the pending cap
// bounds that holding.
func TestLogshipFlushKeepsRecordsWhenTheBucketRefuses(t *testing.T) {
	frozen := logshipFrozen{}
	_, sink := logshipFixture(t)
	sink.App("bde", "ledgerpay", "h", "precious")
	pending := make(map[applog.AppKey][]applog.Record)
	logshipGather(sink, pending, frozen)
	logshipFlush(context.Background(), failingStore{}, pending, nil, frozen)
	k := applog.AppKey{Acct: "bde", App: "ledgerpay"}
	if len(pending[k]) != 1 || pending[k][0].Msg != "precious" {
		t.Fatalf("records lost on failed flush: %v", pending)
	}
	// Cap: a long outage trims the oldest of what follows the frozen chunk
	// and keeps the freshest tail; the frozen record itself stays at the
	// head, since its PUT may have landed.
	for i := 0; i < logshipMaxPending+10; i++ {
		sink.App("bde", "ledgerpay", "h", "line")
	}
	logshipGather(sink, pending, frozen)
	if len(pending[k]) != 1+logshipMaxPending {
		t.Fatalf("pending cap not enforced: %d", len(pending[k]))
	}
	if pending[k][0].Msg != "precious" {
		t.Fatal("the cap trimmed the frozen record")
	}
}

// TestLogshipPrune: hours past the age floor go; then oldest-first until
// the key-embedded sizes fit the byte cap; the box only touches its own
// subtree.
func TestLogshipPrune(t *testing.T) {
	t.Parallel()
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	k := applog.AppKey{Acct: "bde", App: "ledgerpay"}

	put := func(box, hour string, seq uint64, size int) string {
		key := mustKey(t)(applog.ChunkKey(k.Acct, k.App, box, hour, seq, size))
		if _, err := s.Put(ctx, key, make([]byte, size), ""); err != nil {
			t.Fatal(err)
		}
		return key
	}
	oldKey := put("box1", "2026-08-01-10", 1, 10)     // over the 7d floor
	bigKey := put("box1", "2026-08-10-10", 2, 60<<20) // pushes total over the byte cap
	liveKey := put("box1", "2026-08-10-11", 3, 10)
	otherBox := put("box2", "2026-08-01-10", 4, 10) // NOT ours to prune

	newPruneLedger(applog.FamilyLogs, "box1", defaultLogRetention).prune(ctx, s, k, now)

	for key, want := range map[string]bool{oldKey: false, bigKey: false, liveKey: true, otherBox: true} {
		_, _, err := s.Get(ctx, key)
		if got := err == nil; got != want {
			t.Errorf("%s survived=%v, want %v", key, got, want)
		}
	}
}

// failingStore refuses writes — the bucket-outage fixture.
type failingStore struct{ release.Store }

func (failingStore) Put(context.Context, string, []byte, string) (string, error) {
	return "", context.DeadlineExceeded
}

// TestLogshipPruneKeepsRecentUnderCap: nothing under both limits is touched.
func TestLogshipPruneKeepsRecentUnderCap(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	k := applog.AppKey{Acct: "bde", App: "ledgerpay"}
	key := mustKey(t)(applog.ChunkKey(k.Acct, k.App, "box1", "2026-08-10-11", 1, 10))
	if _, err := s.Put(ctx, key, make([]byte, 10), ""); err != nil {
		t.Fatal(err)
	}
	newPruneLedger(applog.FamilyLogs, "box1", defaultLogRetention).prune(ctx, s, k, now)
	if _, _, err := s.Get(ctx, key); err != nil {
		t.Fatalf("live chunk pruned: %v", err)
	}
	if !strings.HasPrefix(key, "apps/bde/ledgerpay/logs/") {
		t.Fatalf("key layout drifted: %s", key)
	}
}

// must unwraps a key builder's (key, error) for fixtures whose names are
// known good: mustKey(t)(ChunkKey(...)).
func mustKey(t testing.TB) func(string, error) string {
	return func(k string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
}

// worstCaseRecords is logshipMaxPending records of 8 KiB app lines made of
// NULs, each byte six on the wire (\u0000): about 192 MiB of JSONL.
func worstCaseRecords() []applog.Record {
	ts := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	msg := strings.Repeat("\x00", 8<<10)
	recs := make([]applog.Record, logshipMaxPending)
	for i := range recs {
		recs[i] = applog.Record{TS: ts, Box: "box1", Seq: uint64(1 + i), Stream: applog.StreamApp, Host: "h", Msg: msg}
	}
	return recs
}

// H5-M7 review 1: whatever the writer legitimately holds, every chunk it
// writes is one the console's bounded decoder reads in full. A full pending
// buffer of worst-case escaping goes out as several chunks, and the reader
// gets every record back with nothing trimmed.
func TestLogshipWorstCaseEscapingReadsBackWhole(t *testing.T) {
	frozen := logshipFrozen{}
	s := release.NewDirStore(t.TempDir())
	app := applog.AppKey{Acct: "bde", App: "ledgerpay"}
	recs := worstCaseRecords()
	pending := map[applog.AppKey][]applog.Record{app: recs}
	logshipFlush(context.Background(), s, pending, nil, frozen)
	if len(pending) != 0 {
		t.Fatalf("%d records still pending after a flush to a working bucket", len(pending[app]))
	}
	keys, err := s.List(context.Background(), mustKey(t)(applog.Prefix(app.Acct, app.App)))
	if err != nil || len(keys) < 2 {
		t.Fatalf("chunks %v (%v); want the batch cut into several", keys, err)
	}
	perBox, trimmed, err := applog.ReadChunks[applog.Record](context.Background(), s, mustKey(t)(applog.Prefix(app.Acct, app.App)),
		time.Time{}, time.Time{}, func(applog.Record) bool { return true }, 2*logshipMaxPending)
	if err != nil || trimmed {
		t.Fatalf("read back: %v trimmed=%v; want every chunk readable", err, trimmed)
	}
	if len(perBox) != 1 || len(perBox[0]) != len(recs) {
		t.Fatalf("read back %d boxes, %d records; want 1 box, %d", len(perBox), len(perBox[0]), len(recs))
	}
	for i, r := range perBox[0] {
		if r.Seq != recs[i].Seq || r.Msg != recs[i].Msg {
			t.Fatalf("record %d came back as seq %d with a %d-byte message", i, r.Seq, len(r.Msg))
		}
	}
}

// putOnce lets the first n Puts through and refuses the rest.
type putOnce struct {
	release.Store
	n int
}

func (p *putOnce) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if p.n == 0 {
		return "", context.DeadlineExceeded
	}
	p.n--
	return p.Store.Put(ctx, key, body, ifMatch)
}

// A flush that fails part-way keeps exactly the records from the first
// unwritten chunk on; the next flush writes them under their own first seq.
func TestLogshipFlushHoldsFromTheFirstUnwrittenChunk(t *testing.T) {
	frozen := logshipFrozen{}
	dir := release.NewDirStore(t.TempDir())
	app := applog.AppKey{Acct: "bde", App: "ledgerpay"}
	recs := worstCaseRecords()
	runs, _, err := applog.EncodeChunks(recs)
	if err != nil || len(runs) < 2 {
		t.Fatalf("EncodeChunks: %d runs, %v", len(runs), err)
	}
	pending := map[applog.AppKey][]applog.Record{app: recs}
	logshipFlush(context.Background(), &putOnce{Store: dir, n: 1}, pending, nil, frozen)
	held := pending[app]
	if len(held) != len(recs)-len(runs[0]) || held[0].Seq != runs[1][0].Seq {
		t.Fatalf("held %d records from seq %d; want %d from seq %d", len(held), held[0].Seq, len(recs)-len(runs[0]), runs[1][0].Seq)
	}
	logshipFlush(context.Background(), dir, pending, nil, frozen)
	if len(pending) != 0 {
		t.Fatal("records still pending after the retry")
	}
	perBox, trimmed, err := applog.ReadChunks[applog.Record](context.Background(), dir, mustKey(t)(applog.Prefix(app.Acct, app.App)),
		time.Time{}, time.Time{}, func(applog.Record) bool { return true }, 2*logshipMaxPending)
	if err != nil || trimmed || len(perBox) != 1 || len(perBox[0]) != len(recs) {
		t.Fatalf("read back after retry: %v trimmed=%v", err, trimmed)
	}
}

// lostAckStore commits each of the first lost Puts and then reports a
// timeout, as a store whose acknowledgement was lost does.
type lostAckStore struct {
	release.Store
	lost int
}

func (l *lostAckStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := l.Store.Put(ctx, key, body, ifMatch)
	if err == nil && l.lost > 0 {
		l.lost--
		return "", context.DeadlineExceeded
	}
	return etag, err
}

// H5-M7 review 2: storage commits chunk A but the flush sees a timeout, so
// the whole batch stays held. The retry finds A already there, byte for
// byte, counts it delivered and goes on to B. Nothing is lost or written
// twice.
func TestLogshipLostAckDoesNotStrandLaterChunks(t *testing.T) {
	frozen := logshipFrozen{}
	dir := release.NewDirStore(t.TempDir())
	app := applog.AppKey{Acct: "bde", App: "ledgerpay"}
	recs := worstCaseRecords()
	runs, _, err := applog.EncodeChunks(recs)
	if err != nil || len(runs) < 2 {
		t.Fatalf("EncodeChunks: %d runs, %v", len(runs), err)
	}
	s := &lostAckStore{Store: dir, lost: 1}
	pending := map[applog.AppKey][]applog.Record{app: recs}
	logshipFlush(context.Background(), s, pending, nil, frozen)
	if len(pending[app]) != len(recs) {
		t.Fatalf("after the lost acknowledgement %d records held, want all %d", len(pending[app]), len(recs))
	}
	logshipFlush(context.Background(), s, pending, nil, frozen)
	if len(pending) != 0 {
		t.Fatalf("%d records still held after the retry; later chunks stranded", len(pending[app]))
	}
	prefix := mustKey(t)(applog.Prefix(app.Acct, app.App))
	keys, err := dir.List(context.Background(), prefix)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	for _, k := range keys {
		if strings.HasSuffix(k, ".jsonl.gz") {
			n++
		}
	}
	if n != len(runs) {
		t.Fatalf("%d chunks written, want %d", n, len(runs))
	}
	perBox, trimmed, err := applog.ReadChunks[applog.Record](context.Background(), dir, prefix,
		time.Time{}, time.Time{}, func(applog.Record) bool { return true }, 2*logshipMaxPending)
	if err != nil || trimmed || len(perBox) != 1 || len(perBox[0]) != len(recs) {
		t.Fatalf("read back: %v trimmed=%v, %d records; want %d once each", err, trimmed, len(perBox[0]), len(recs))
	}
	for i, r := range perBox[0] {
		if r.Seq != recs[i].Seq {
			t.Fatalf("record %d has seq %d, want %d", i, r.Seq, recs[i].Seq)
		}
	}
}

// A conflict on a chunk whose existing body differs is still a refusal: the
// records stay held and the other object is not overwritten.
func TestLogshipConflictWithOtherContentHolds(t *testing.T) {
	frozen := logshipFrozen{}
	dir := release.NewDirStore(t.TempDir())
	app := applog.AppKey{Acct: "bde", App: "ledgerpay"}
	recs := worstCaseRecords()
	runs, bodies, err := applog.EncodeChunks(recs)
	if err != nil || len(runs) < 2 {
		t.Fatalf("EncodeChunks: %d runs, %v", len(runs), err)
	}
	r := runs[0]
	key := mustKey(t)(applog.ChunkKey(app.Acct, app.App, r[0].Box, applog.HourOf(r[0].TS), r[0].Seq, len(bodies[0])))
	other := append([]byte(nil), bodies[0]...)
	other[len(other)-1] ^= 0xff
	if _, err := dir.Put(context.Background(), key, other, ""); err != nil {
		t.Fatal(err)
	}
	pending := map[applog.AppKey][]applog.Record{app: recs}
	logshipFlush(context.Background(), dir, pending, nil, frozen)
	if len(pending[app]) != len(recs) {
		t.Fatalf("%d records held after a conflict with other content, want all %d", len(pending[app]), len(recs))
	}
	if got, _, _ := dir.Get(context.Background(), key); !bytes.Equal(got, other) {
		t.Fatal("the existing object was overwritten")
	}
}

// TestLogshipUploadErrorForgetsLedger: see requireUploadErrorForgetsLedger.
func TestLogshipUploadErrorForgetsLedger(t *testing.T) {
	frozen := logshipFrozen{}
	t.Parallel()
	requireUploadErrorForgetsLedger(t, applog.FamilyLogs, func(ctx context.Context, s release.Store, f *pruneFixture, l *pruneLedger, at time.Time) {
		logshipFlush(ctx, s, map[applog.AppKey][]applog.Record{f.k: {{TS: at, Box: "box1", Seq: 99, Msg: "hello"}}}, l, frozen)
	})
}
