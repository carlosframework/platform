package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/release"
)

var hourCutApp = applog.AppKey{Acct: "bde", App: "ledgerpay"}

var turn = time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)

func hourCutRec(ts time.Time, seq uint64, msg string) applog.Record {
	return applog.Record{TS: ts, Box: "box1", Host: "h.example", Stream: applog.StreamApp, Level: applog.LevelError, Msg: msg, Seq: seq}
}

// hourCutChunks decodes every logs/ chunk of the app and checks I1: each
// record lies in the hour its chunk's directory names.
func hourCutChunks(t *testing.T, s release.Store) map[string][]applog.Record {
	t.Helper()
	ctx := context.Background()
	keys, err := s.List(ctx, mustKey(t)(applog.Prefix(hourCutApp.Acct, hourCutApp.App)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]applog.Record{}
	for _, k := range keys {
		body, _, err := s.Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		recs, err := applog.DecodeChunk(body)
		if err != nil {
			t.Fatal(err)
		}
		dir := k[:strings.LastIndexByte(k, '/')]
		hour := dir[strings.LastIndexByte(dir, '/')+1:]
		for _, r := range recs {
			if applog.HourOf(r.TS) != hour {
				t.Fatalf("I1: chunk %s holds a record at %s", k, r.TS)
			}
		}
		out[k] = recs
	}
	return out
}

// linesOnce checks that every message in want is in exactly one chunk.
func linesOnce(t *testing.T, s release.Store, want ...string) {
	t.Helper()
	seen := map[string]int{}
	for _, recs := range hourCutChunks(t, s) {
		for _, r := range recs {
			seen[r.Msg]++
		}
	}
	for _, m := range want {
		if seen[m] != 1 {
			t.Fatalf("line %q in %d chunks (all: %v)", m, seen[m], seen)
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("lines %v, want %v", seen, want)
	}
}

// TestLogshipCutsAtTheHourTurn: I1. A batch spanning an hour turn ships as
// one chunk per hour, each in its own hour's directory; a clock stepped
// back across the turn makes a chunk of its own.
func TestLogshipCutsAtTheHourTurn(t *testing.T) {
	frozen := logshipFrozen{}
	s := release.NewDirStore(t.TempDir())
	pending := map[applog.AppKey][]applog.Record{hourCutApp: {
		hourCutRec(turn.Add(-10*time.Second), 1, "a"),
		hourCutRec(turn.Add(-time.Second), 2, "b"),
		hourCutRec(turn.Add(time.Second), 3, "c"),
		hourCutRec(turn.Add(-2*time.Second), 4, "clock stepped back"),
	}}
	logshipFlush(context.Background(), s, pending, nil, frozen)
	if len(pending) != 0 {
		t.Fatalf("still pending: %v", pending)
	}
	if chunks := hourCutChunks(t, s); len(chunks) != 3 {
		t.Fatalf("want 3 chunks (12, 13, 12 again), got %d: %v", len(chunks), chunks)
	}
}

// TestLogshipHourCutHoldsAcrossFailedFlushes: records held through an
// outage that spans the turn, with more arriving after it, still ship one
// hour per chunk, whether the retry lands whole or in part.
func TestLogshipHourCutHoldsAcrossFailedFlushes(t *testing.T) {
	frozen := logshipFrozen{}
	dir := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	pending := map[applog.AppKey][]applog.Record{hourCutApp: {hourCutRec(turn.Add(-30*time.Second), 1, "before")}}
	logshipFlush(ctx, failingStore{}, pending, nil, frozen)
	pending[hourCutApp] = append(pending[hourCutApp], hourCutRec(turn.Add(20*time.Second), 2, "after"))
	logshipFlush(ctx, failingStore{}, pending, nil, frozen)
	pending[hourCutApp] = append(pending[hourCutApp], hourCutRec(turn.Add(80*time.Second), 3, "later"))
	// The first chunk lands and the second does not: what is held is the
	// next hour's records only.
	logshipFlush(ctx, &putOnce{Store: dir, n: 1}, pending, nil, frozen)
	if got := pending[hourCutApp]; len(got) != 2 || got[0].Seq != 2 {
		t.Fatalf("held after a partial flush: %v", got)
	}
	logshipFlush(ctx, dir, pending, nil, frozen)
	if len(pending) != 0 {
		t.Fatal("still pending")
	}
	if chunks := hourCutChunks(t, dir); len(chunks) != 2 {
		t.Fatalf("chunks %v", chunks)
	}
	linesOnce(t, dir, "before", "after", "later")
}

// TestLogshipLostAckWithANewLineCountsOnce: the first chunk lands
// unacknowledged, a new line arrives, and the retry ships the first chunk
// exactly as it was and the new line on its own: each line is in one chunk.
func TestLogshipLostAckWithANewLineCountsOnce(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	s := &lostAckStore{Store: dir, lost: 1}
	frozen := logshipFrozen{}
	at := turn.Add(5 * time.Minute)
	pending := map[applog.AppKey][]applog.Record{hourCutApp: {hourCutRec(at, 1, "A")}}
	logshipFlush(ctx, s, pending, nil, frozen)
	if frozen[hourCutApp] == nil || len(pending[hourCutApp]) != 1 {
		t.Fatalf("not frozen: %v %v", frozen, pending)
	}
	pending[hourCutApp] = append(pending[hourCutApp], hourCutRec(at.Add(time.Second), 2, "B"))
	logshipFlush(ctx, s, pending, nil, frozen)
	if len(pending) != 0 || len(frozen) != 0 {
		t.Fatalf("still held: %v %v", pending, frozen)
	}
	linesOnce(t, dir, "A", "B")
}

// readBackFails is a store whose PUT lands unacknowledged once, and whose
// read-back of a chunk fails the first readFails times.
type readBackFails struct {
	release.Store
	lost, readFails int
}

func (r *readBackFails) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := r.Store.Put(ctx, key, body, ifMatch)
	if err == nil && r.lost > 0 {
		r.lost--
		return "", context.DeadlineExceeded
	}
	return etag, err
}

func (r *readBackFails) Get(ctx context.Context, key string) ([]byte, string, error) {
	if r.readFails > 0 {
		r.readFails--
		return nil, "", context.DeadlineExceeded
	}
	return r.Store.Get(ctx, key)
}

// TestLogshipInconclusiveReadBackStaysFrozen (#1830 B review round 2,
// Fable P2-2 and Astra P1-2, which this branch answers): the PUT lands
// unacknowledged, the retry meets the object
// and cannot read it back, and a new line arrives meanwhile. The chunk
// stays frozen (no second copy under another key) and nothing is dropped;
// once the read-back works, each line is in exactly one chunk.
func TestLogshipInconclusiveReadBackStaysFrozen(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	s := &readBackFails{Store: dir, lost: 1, readFails: 1}
	frozen := logshipFrozen{}
	at := turn.Add(5 * time.Minute)
	pending := map[applog.AppKey][]applog.Record{hourCutApp: {hourCutRec(at, 1, "A")}}
	logshipFlush(ctx, s, pending, nil, frozen) // lands, unacknowledged
	pending[hourCutApp] = append(pending[hourCutApp], hourCutRec(at.Add(time.Second), 2, "B"))
	logshipFlush(ctx, s, pending, nil, frozen) // conflict, read-back fails
	if frozen[hourCutApp] == nil || len(pending[hourCutApp]) != 2 {
		t.Fatalf("an inconclusive read-back thawed or dropped: frozen %v, pending %v", frozen, pending)
	}
	if chunks := hourCutChunks(t, dir); len(chunks) != 1 {
		t.Fatalf("a second copy was written: %v", chunks)
	}
	logshipFlush(ctx, s, pending, nil, frozen) // conflict, read back: delivered
	if len(pending) != 0 || len(frozen) != 0 {
		t.Fatalf("still held: %v %v", pending, frozen)
	}
	linesOnce(t, dir, "A", "B")
}

// TestLogshipFrozenChunkOverOtherContentIsReshipped: this fixture's PUT
// fails outright, so the frozen chunk never landed; other bytes then
// appear at its key. Its records are shipped again under a new key, never
// dropped. (In general other bytes at the key do not show the first PUT
// failed: another box of the account may have replaced a landed chunk.)
func TestLogshipFrozenChunkOverOtherContentIsReshipped(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	at := turn.Add(5 * time.Minute)
	pending := map[applog.AppKey][]applog.Record{hourCutApp: {hourCutRec(at, 1, "A")}}
	frozen := logshipFrozen{}
	logshipFlush(ctx, failingStore{}, pending, nil, frozen)
	f := frozen[hourCutApp]
	if f == nil {
		t.Fatal("a timed-out PUT did not freeze")
	}
	if _, err := dir.Put(ctx, f.key, otherOfKeySize(t, f.key), ""); err != nil {
		t.Fatal(err)
	}
	pending[hourCutApp] = append(pending[hourCutApp], hourCutRec(at.Add(time.Second), 2, "B"))
	logshipFlush(ctx, dir, pending, nil, frozen)
	if len(pending) != 0 || len(frozen) != 0 {
		t.Fatalf("still held: %v %v", pending, frozen)
	}
	if err := dir.Delete(ctx, f.key); err != nil { // the other content is not ours to count
		t.Fatal(err)
	}
	linesOnce(t, dir, "A", "B")
}

// TestLogshipGatherKeepsTheFrozenHead: the pending cap trims after a frozen
// chunk's records, never them.
func TestLogshipGatherKeepsTheFrozenHead(t *testing.T) {
	_, sink := logshipFixture(t)
	pending := map[applog.AppKey][]applog.Record{hourCutApp: {{Seq: 1, Msg: "frozen"}}}
	frozen := logshipFrozen{hourCutApp: {key: "k", n: 1, first: 1, last: 1}}
	for i := 0; i < logshipMaxPending+10; i++ {
		sink.App(hourCutApp.Acct, hourCutApp.App, "h", "line")
	}
	logshipGather(sink, pending, frozen)
	if got := pending[hourCutApp]; len(got) != 1+logshipMaxPending || got[0].Msg != "frozen" {
		t.Fatalf("held %d, head %q", len(got), got[0].Msg)
	}
}

// TestLogshipCapKeepsFreshRecordsBehindAFullFrozenHead (round 1, Fable
// P2-1): a frozen chunk as large as the cap does not crowd out what
// arrives after it: the cap applies to the tail on its own, freshest
// first.
func TestLogshipCapKeepsFreshRecordsBehindAFullFrozenHead(t *testing.T) {
	_, sink := logshipFixture(t)
	head := make([]applog.Record, logshipMaxPending)
	for i := range head {
		head[i] = applog.Record{Seq: uint64(i + 1), Msg: "frozen"}
	}
	pending := map[applog.AppKey][]applog.Record{hourCutApp: head}
	frozen := logshipFrozen{hourCutApp: {key: "k", n: logshipMaxPending, first: 1, last: logshipMaxPending}}
	for i := 0; i < 10; i++ {
		sink.App(hourCutApp.Acct, hourCutApp.App, "h", fmt.Sprint("fresh ", i))
	}
	logshipGather(sink, pending, frozen)
	got := pending[hourCutApp]
	if len(got) != logshipMaxPending+10 || got[logshipMaxPending-1].Msg != "frozen" || got[len(got)-1].Msg != "fresh 9" {
		t.Fatalf("held %d, last %q", len(got), got[len(got)-1].Msg)
	}
	for i := 0; i < logshipMaxPending+5; i++ {
		sink.App(hourCutApp.Acct, hourCutApp.App, "h", fmt.Sprint("later ", i))
	}
	logshipGather(sink, pending, frozen)
	got = pending[hourCutApp]
	if len(got) != 2*logshipMaxPending || got[0].Seq != 1 || got[len(got)-1].Msg != fmt.Sprint("later ", logshipMaxPending+4) {
		t.Fatalf("held %d, head seq %d, last %q", len(got), got[0].Seq, got[len(got)-1].Msg)
	}
}

// TestLogshipCollisionInAClosedHourShips (round 1, Astra P1-1, Fable
// P2-2): one record frozen in hour 12, other content at its key, and only
// hour-13 records after it. The hour cut isolates the record, so it would
// encode to the same body and the same taken key for ever; re-encoded
// under a new key it ships, and nothing stalls.
func TestLogshipCollisionInAClosedHourShips(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	frozen := logshipFrozen{}
	pending := map[applog.AppKey][]applog.Record{hourCutApp: {hourCutRec(turn.Add(-time.Minute), 1, "A")}}
	logshipFlush(ctx, failingStore{}, pending, nil, frozen)
	f := frozen[hourCutApp]
	if f == nil {
		t.Fatal("a failed PUT did not freeze")
	}
	// A valid chunk of someone else's line holds the key.
	other := colliderAt(t, f.key, applog.Record{TS: turn.Add(-time.Minute), Box: "box9", Seq: 77, Msg: "Z", Level: applog.LevelError})
	if _, err := dir.Put(ctx, f.key, other, ""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		pending[hourCutApp] = append(pending[hourCutApp], hourCutRec(turn.Add(time.Duration(i+1)*time.Minute), uint64(i+2), fmt.Sprint("next hour ", i)))
		logshipFlush(ctx, dir, pending, nil, frozen)
	}
	if len(pending) != 0 || len(frozen) != 0 {
		t.Fatalf("stalled: pending %v, frozen %v", pending, frozen)
	}
	linesOnce(t, dir, "A", "Z", "next hour 0", "next hour 1", "next hour 2")
}

// TestLogshipThawAfterPruneCountsOnce (round 1, Astra P1-2): a chunk lands
// unacknowledged, the hourly prune walks and counts it, and the thaw then
// finds it already there. Adding its size again would put an app under its
// cap over it and delete its oldest hour; the thaw forgets the ledger
// instead, and the hour survives.
func TestLogshipThawAfterPruneCountsOnce(t *testing.T) {
	f := newPruneFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 14, 12, 30, 0, 0, time.UTC)
	rec := applog.Record{TS: now, Box: "box1", Seq: 99, Msg: "hello"}
	_, bodies, err := applog.EncodeChunks([]applog.Record{rec})
	if err != nil {
		t.Fatal(err)
	}
	oldest := f.put("box1", now.Add(-2*time.Hour), 450)
	l := newPruneLedger(applog.FamilyLogs, "box1", logRetention{maxAge: 30 * 24 * time.Hour, maxBytes: int64(450 + len(bodies[0]))})
	l.prune(ctx, f.s, f.k, now) // walk: the old hour, under the cap
	frozen := logshipFrozen{}
	pending := map[applog.AppKey][]applog.Record{f.k: {rec}}
	logshipFlush(ctx, commitThenFailStore{f.s}, pending, l, frozen) // lands, unacknowledged
	l.prune(ctx, f.s, f.k, now)                                     // walks again and counts it: exactly the cap
	logshipFlush(ctx, f.s, pending, l, frozen)                      // finds it already there
	l.prune(ctx, f.s, f.k, now.Add(time.Minute))
	if !f.exists(oldest) || len(pending) != 0 {
		t.Fatalf("an app at its cap lost its oldest hour (exists %v), pending %v", f.exists(oldest), pending)
	}
}

// writeChunkAt puts a valid chunk of recs at key, as another box of the
// account could, at least as long as the size the key names (an honest
// shipper's object at a key is exactly that size).
func writeChunkAt(t *testing.T, s release.Store, key string, recs ...applog.Record) {
	t.Helper()
	body := colliderAt(t, key, recs...)
	if _, err := s.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
}

// rekeyedKey is the key of re-keyed attempt n of recs.
func rekeyedKey(t *testing.T, recs []applog.Record, n int) string {
	t.Helper()
	body, err := encodeRekeyed(recs, n)
	if err != nil {
		t.Fatal(err)
	}
	return mustKey(t)(applog.ChunkKey(hourCutApp.Acct, hourCutApp.App, recs[0].Box, applog.HourOf(recs[0].TS), recs[0].Seq, len(body)))
}

// lineCounts is how many times each message reads across the app's chunks.
func lineCounts(t *testing.T, s release.Store) map[string]int {
	t.Helper()
	seen := map[string]int{}
	for _, recs := range hourCutChunks(t, s) {
		for _, r := range recs {
			seen[r.Msg]++
		}
	}
	return seen
}

// TestLogshipSuccessiveCollisionsWalkDistinctKeys (#1830 H1): the plain key
// and the first seven re-keyed keys are all taken. Each attempt has a key
// no earlier one used, the record ships on the eighth, and the next hour
// ships behind it: nothing stalls.
func TestLogshipSuccessiveCollisionsWalkDistinctKeys(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	a := hourCutRec(turn.Add(-time.Minute), 1, "A")
	frozen := logshipFrozen{}
	pending := map[applog.AppKey][]applog.Record{hourCutApp: {a}}
	logshipFlush(ctx, failingStore{}, pending, nil, frozen)
	keys := map[string]bool{frozen[hourCutApp].key: true}
	writeChunkAt(t, dir, frozen[hourCutApp].key, applog.Record{TS: a.TS, Box: "box9", Seq: 70, Msg: "Z0", Level: applog.LevelError})
	for n := 1; n <= 7; n++ {
		k := rekeyedKey(t, []applog.Record{a}, n)
		if keys[k] {
			t.Fatalf("attempt %d reuses key %s", n, k)
		}
		keys[k] = true
		writeChunkAt(t, dir, k, applog.Record{TS: a.TS, Box: "box9", Seq: uint64(70 + n), Msg: fmt.Sprint("Z", n), Level: applog.LevelError})
	}
	for i := 0; i < 3 && len(pending) > 0; i++ {
		pending[hourCutApp] = append(pending[hourCutApp], hourCutRec(turn.Add(time.Duration(i+1)*time.Minute), uint64(i+2), fmt.Sprint("next hour ", i)))
		logshipFlush(ctx, dir, pending, nil, frozen)
	}
	if len(pending) != 0 || len(frozen) != 0 {
		t.Fatalf("stalled: pending %v, frozen %v", pending, frozen)
	}
	seen := lineCounts(t, dir)
	if seen["A"] != 1 || seen["next hour 0"] != 1 {
		t.Fatalf("lines %v", seen)
	}
	if _, _, err := dir.Get(ctx, rekeyedKey(t, []applog.Record{a}, 8)); err != nil {
		t.Fatalf("A not at attempt 8's key: %v", err)
	}
}

// TestLogshipCollisionWithOurSeqKeepsOurLine (#1830 H1): another box puts a
// chunk at our key holding a record with our box and seq but another
// message. Our line is re-shipped, so it reads; nothing is taken as
// delivered on the strength of a box and seq.
func TestLogshipCollisionWithOurSeqKeepsOurLine(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	a := hourCutRec(turn.Add(5*time.Minute), 1, "A")
	frozen := logshipFrozen{}
	pending := map[applog.AppKey][]applog.Record{hourCutApp: {a}}
	logshipFlush(ctx, failingStore{}, pending, nil, frozen)
	changed := a
	changed.Msg = "A changed"
	writeChunkAt(t, dir, frozen[hourCutApp].key, changed)
	logshipFlush(ctx, dir, pending, nil, frozen)
	if len(pending) != 0 || len(frozen) != 0 {
		t.Fatalf("still held: %v %v", pending, frozen)
	}
	if seen := lineCounts(t, dir); seen["A"] != 1 || seen["A changed"] != 1 {
		t.Fatalf("lines %v", seen)
	}
}

// TestLogshipTwoCollisionsLoseNothing (#1830 H1): the frozen chunk [A, B]
// meets, at its key, another box's chunk that holds A, and at its first
// re-keyed key unrelated content. Every frozen record is re-shipped, so
// nothing is lost; A reads twice, which only another box writing into this
// box's folder can cause (delivery on a confirmed collision is at least
// once).
func TestLogshipTwoCollisionsLoseNothing(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	at := turn.Add(5 * time.Minute)
	recs := []applog.Record{hourCutRec(at, 1, "A"), hourCutRec(at.Add(time.Second), 2, "B")}
	frozen := logshipFrozen{}
	pending := map[applog.AppKey][]applog.Record{hourCutApp: append([]applog.Record(nil), recs...)}
	logshipFlush(ctx, failingStore{}, pending, nil, frozen)
	writeChunkAt(t, dir, frozen[hourCutApp].key, recs[0])
	writeChunkAt(t, dir, rekeyedKey(t, recs, 1), applog.Record{TS: at, Box: "box9", Seq: 70, Msg: "U", Level: applog.LevelError})
	logshipFlush(ctx, dir, pending, nil, frozen)
	if len(pending) != 0 || len(frozen) != 0 {
		t.Fatalf("still held: %v %v", pending, frozen)
	}
	if seen := lineCounts(t, dir); seen["A"] != 2 || seen["B"] != 1 || seen["U"] != 1 {
		t.Fatalf("lines %v", seen)
	}
	if _, _, err := dir.Get(ctx, rekeyedKey(t, recs, 2)); err != nil {
		t.Fatalf("[A, B] not at attempt 2's key: %v", err)
	}
}

// TestLogshipReadBackIsBoundedByTheBody (#1830 H1): an object at our key
// larger than our body is other content, read no further than one byte past
// the body's size.
func TestLogshipReadBackIsBoundedByTheBody(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	body := []byte("our chunk")
	if _, err := dir.Put(ctx, "k", append(append([]byte(nil), body...), make([]byte, 1<<20)...), ""); err != nil {
		t.Fatal(err)
	}
	r := &readBackCounter{}
	out, err := shipChunk(ctx, &openCounting{DirStore: dir, r: r}, "logship", "k", body)
	if out != shipCollided || err == nil || r.n > len(body)+1 {
		t.Fatalf("outcome %v, err %v, read %d bytes", out, err, r.n)
	}
	if _, err := dir.Put(ctx, "same", body, ""); err != nil {
		t.Fatal(err)
	}
	if out, err := shipChunk(ctx, dir, "logship", "same", body); out != shipFound || err != nil {
		t.Fatalf("identical object: %v %v", out, err)
	}
}

type readBackCounter struct{ n int }

// openCounting streams through Open and counts the bytes read.
type openCounting struct {
	*release.DirStore
	r *readBackCounter
}

func (o *openCounting) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	rc, etag, err := o.DirStore.Open(ctx, key)
	if err != nil {
		return nil, "", err
	}
	return struct {
		io.Reader
		io.Closer
	}{readerFunc(func(p []byte) (int, error) { n, err := rc.Read(p); o.r.n += n; return n, err }), rc}, etag, nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// TestRekeyedBodiesGrowWithEachAttempt: re-keyed forms read as the same
// chunk and are strictly larger with each attempt, so each has its own key.
func TestRekeyedBodiesGrowWithEachAttempt(t *testing.T) {
	recs := []applog.Record{hourCutRec(turn, 1, "A"), hourCutRec(turn.Add(time.Second), 2, "B")}
	plain, _ := applog.EncodeChunk(recs)
	last := len(plain)
	for n := 1; n <= 20; n++ {
		body, err := encodeRekeyed(recs, n)
		if err != nil {
			t.Fatal(err)
		}
		got, err := applog.DecodeChunk(body)
		if err != nil || len(got) != 2 || got[1].Msg != "B" {
			t.Fatalf("attempt %d decodes to %v, %v", n, got, err)
		}
		if len(body) <= last {
			t.Fatalf("attempt %d is %d bytes, not more than %d", n, len(body), last)
		}
		last = len(body)
	}
}

// A read-back whose stream breaks partway is inconclusive, never a
// collision: the chunk landed, and re-keying would ship a second copy
// (Astra, census re-checks after H1). Both reads break at the same byte.
func TestLogshipShortReadBackIsInconclusive(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	body := []byte("our chunk, landed whole")
	if _, err := dir.Put(ctx, "k", body, ""); err != nil {
		t.Fatal(err)
	}
	out, err := shipChunk(ctx, &shortOpen{DirStore: dir, cuts: []int{len(body) / 2}}, "logship", "k", body)
	if out != shipUnknown || !errors.Is(err, errReadBackShort) {
		t.Fatalf("a broken read-back gave %v, %v; want unknown", out, err)
	}
}

// shortOpen ends each stream after the next of cuts bytes, as a broken
// body does.
type shortOpen struct {
	*release.DirStore
	cuts []int
}

func (o *shortOpen) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	rc, etag, err := o.DirStore.Open(ctx, key)
	if err != nil {
		return nil, "", err
	}
	cut := o.cuts[0]
	if len(o.cuts) > 1 {
		o.cuts = o.cuts[1:]
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(rc, int64(cut)), rc}, etag, nil
}

// The last re-key attempt still makes a chunk readers open, and the
// shipper never goes past it (gzip's header comment must end inside 512
// bytes).
func TestLogshipLastRekeyAttemptIsReadable(t *testing.T) {
	recs := []applog.Record{{TS: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC), Box: "b", Seq: 1, Msg: "m"}}
	body, err := encodeRekeyed(recs, logshipMaxRekeyAttempt)
	if err != nil {
		t.Fatal(err)
	}
	got, err := applog.DecodeChunk(body)
	if err != nil || len(got) != 1 || got[0].Msg != "m" {
		t.Fatalf("attempt %d does not decode: %v %v", logshipMaxRekeyAttempt, got, err)
	}
	if over, _ := encodeRekeyed(recs, 512); over != nil {
		if _, err := applog.DecodeChunk(over); err == nil {
			t.Fatal("expected attempt 512 to be unreadable; the cap's reason is gone, revisit it")
		}
	}
}

// colliderAt is a valid chunk of recs padded (through the gzip header
// comment) to at least the size key names: what another shipper's chunk
// at this key looks like.
func colliderAt(t *testing.T, key string, recs ...applog.Record) []byte {
	t.Helper()
	size, ok := applog.ChunkKeySize(key)
	if !ok {
		t.Fatalf("key %q names no size", key)
	}
	body, err := applog.EncodeChunk(recs)
	if err != nil {
		t.Fatal(err)
	}
	if pad := int(size) - len(body); pad > 0 {
		if body, err = encodeRekeyed(recs, max(pad-1, 1)); err != nil {
			t.Fatal(err)
		}
	}
	return body
}

// otherOfKeySize is non-chunk content exactly the size key names.
func otherOfKeySize(t *testing.T, key string) []byte {
	t.Helper()
	size, ok := applog.ChunkKeySize(key)
	if !ok {
		t.Fatalf("key %q names no size", key)
	}
	return []byte(strings.Repeat("x", int(size)))
}
