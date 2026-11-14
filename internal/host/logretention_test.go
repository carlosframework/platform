package host

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/release"
)

func TestLogRetentionFromEnv(t *testing.T) {
	t.Parallel()
	day := 24 * time.Hour
	for _, tc := range []struct {
		days, mb string
		want     logRetention
	}{
		{"", "", defaultLogRetention},
		{"90", "", logRetention{maxAge: 90 * day, maxBytes: 50 << 20}},
		{" 30 ", "2048", logRetention{maxAge: 30 * day, maxBytes: 2048 << 20}},
		{"", "off", logRetention{maxAge: 7 * day, maxBytes: 0}},
		{"365", "OFF", logRetention{maxAge: 365 * day, maxBytes: 0}},
		{"3660", "1048576", logRetention{maxAge: 3660 * day, maxBytes: 1 << 40}},
		// Refusals keep that setting's default and leave the other alone.
		{"0", "100", logRetention{maxAge: 7 * day, maxBytes: 100 << 20}},
		{"-1", "", defaultLogRetention},
		{"7d", "", defaultLogRetention},
		{"1.5", "", defaultLogRetention},
		{"3661", "", defaultLogRetention},
		{"14", "0", logRetention{maxAge: 14 * day, maxBytes: 50 << 20}},
		{"", "50MB", defaultLogRetention},
		{"", "1048577", defaultLogRetention},
	} {
		env := map[string]string{logRetentionDaysEnv: tc.days, logRetentionMBEnv: tc.mb}
		if got := logRetentionFromEnv(func(k string) string { return env[k] }); got != tc.want {
			t.Errorf("days=%q mb=%q: got %+v, want %+v", tc.days, tc.mb, got, tc.want)
		}
	}
}

// pruneCountStore counts the requests the prune pays for.
type pruneCountStore struct {
	release.Store
	lists, listDirs, deletes int
	failDelete               bool
}

func (c *pruneCountStore) List(ctx context.Context, prefix string) ([]string, error) {
	c.lists++
	return c.Store.List(ctx, prefix)
}

// ListDirs answers as S3 does: a prefix with no keys left under it is not
// a directory. DirStore keeps the emptied directory; its LISTs are local
// reads, so the cost this file tests is S3's.
func (c *pruneCountStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	c.listDirs++
	dirs, err := c.Store.ListDirs(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range dirs {
		if keys, err := c.Store.List(ctx, d); err != nil || len(keys) > 0 {
			out = append(out, d)
		}
	}
	return out, nil
}

func (c *pruneCountStore) Delete(ctx context.Context, key string) error {
	c.deletes++
	if c.failDelete {
		return errors.New("delete refused")
	}
	return c.Store.Delete(ctx, key)
}

func (c *pruneCountStore) reset() { c.lists, c.listDirs, c.deletes = 0, 0, 0 }

type pruneFixture struct {
	t   *testing.T
	s   *pruneCountStore
	k   applog.AppKey
	seq uint64
}

func newPruneFixture(t *testing.T) *pruneFixture {
	return &pruneFixture{t: t, s: &pruneCountStore{Store: release.NewDirStore(t.TempDir())}, k: applog.AppKey{Acct: "bde", App: "shop"}}
}

// put writes a chunk straight into the store, behind the ledger's back.
func (f *pruneFixture) put(box string, at time.Time, size int) string {
	f.t.Helper()
	f.seq++
	key := mustKey(f.t)(applog.ChunkKey(f.k.Acct, f.k.App, box, applog.HourOf(at), f.seq, size))
	if _, err := f.s.Store.Put(context.Background(), key, make([]byte, size), ""); err != nil {
		f.t.Fatal(err)
	}
	return key
}

func (f *pruneFixture) exists(key string) bool {
	_, _, err := f.s.Store.Get(context.Background(), key)
	return err == nil
}

// TestPruneCostFlatInRetention: the first pass walks every hour once; after
// that a pass LISTs only the hour it deletes, where the old prune LISTed
// every hour it kept, every hour (2,160 at 90 days). 14 days keeps the
// fixture quick; the counts do not depend on the length.
func TestPruneCostFlatInRetention(t *testing.T) {
	t.Parallel()
	f := newPruneFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 14, 12, 30, 0, 0, time.UTC)
	const hours = 14 * 24
	keys := make([]string, hours)
	for i := range hours { // i = 0 is the oldest, 14 days back
		keys[i] = f.put("box1", now.Add(-time.Duration(hours-1-i)*time.Hour), 100)
	}
	l := newPruneLedger(applog.FamilyLogs, "box1", logRetention{maxAge: 14 * 24 * time.Hour, maxBytes: 1 << 30})

	l.prune(ctx, f.s, f.k, now)
	if f.s.listDirs != 1 || f.s.lists != hours || f.s.deletes != 0 {
		t.Fatalf("first pass: listDirs=%d lists=%d deletes=%d, want 1, %d, 0", f.s.listDirs, f.s.lists, f.s.deletes, hours)
	}

	f.s.reset()
	// Two hours on, the oldest hour has ended before the cutoff; the next
	// has not.
	l.prune(ctx, f.s, f.k, now.Add(2*time.Hour))
	if f.s.listDirs != 1 || f.s.lists != 1 || f.s.deletes != 1 {
		t.Fatalf("steady pass: listDirs=%d lists=%d deletes=%d, want 1, 1, 1", f.s.listDirs, f.s.lists, f.s.deletes)
	}
	if f.exists(keys[0]) || !f.exists(keys[1]) {
		t.Fatalf("age floor: oldest survived=%v, next survived=%v; want false, true", f.exists(keys[0]), f.exists(keys[1]))
	}

	f.s.reset()
	l.prune(ctx, f.s, f.k, now.Add(2*time.Hour)) // nothing more due
	if f.s.listDirs != 1 || f.s.lists != 0 || f.s.deletes != 0 {
		t.Fatalf("idle pass: listDirs=%d lists=%d deletes=%d, want 1, 0, 0", f.s.listDirs, f.s.lists, f.s.deletes)
	}
}

// TestPruneByteCapCountsOwnWrites: the ledger learns this box's own writes
// from the flush, so the byte cap holds without re-LISTing hours it already
// knows.
func TestPruneByteCapCountsOwnWrites(t *testing.T) {
	t.Parallel()
	f := newPruneFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 14, 12, 30, 0, 0, time.UTC)
	oldest := f.put("box1", now.Add(-3*time.Hour), 400)
	middle := f.put("box1", now.Add(-2*time.Hour), 400)
	other := f.put("box2", now.Add(-3*time.Hour), 400) // not ours
	l := newPruneLedger(applog.FamilyLogs, "box1", logRetention{maxAge: 30 * 24 * time.Hour, maxBytes: 801})
	l.prune(ctx, f.s, f.k, now) // walk: 800 of 801
	if !f.exists(oldest) || !f.exists(middle) {
		t.Fatal("under the cap, something went")
	}

	// The flush writes a chunk into the current hour, through the ledger.
	pending := map[applog.AppKey][]applog.Record{f.k: {{TS: now, Box: "box1", Seq: 99, Msg: "hello"}}}
	logshipFlush(ctx, f.s, pending, l)
	if len(pending) != 0 {
		t.Fatalf("flush held records: %v", pending)
	}

	f.s.reset()
	l.prune(ctx, f.s, f.k, now)
	if f.exists(oldest) || !f.exists(middle) || !f.exists(other) {
		t.Fatalf("over the cap: oldest=%v middle=%v other box=%v; want false, true, true", f.exists(oldest), f.exists(middle), f.exists(other))
	}
	// One hour dropped: one LIST for it, none to size anything.
	if f.s.lists != 1 {
		t.Fatalf("lists = %d, want 1 (the dropped hour only)", f.s.lists)
	}
}

// TestPruneRewalkCorrectsDrift: a chunk the ledger never heard of (a Put that
// landed after reporting failure) is invisible to the cap until the daily
// re-walk, and counted after it.
func TestPruneRewalkCorrectsDrift(t *testing.T) {
	t.Parallel()
	f := newPruneFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 14, 12, 30, 0, 0, time.UTC)
	old := f.put("box1", now.Add(-5*time.Hour), 400)
	l := newPruneLedger(applog.FamilyLogs, "box1", logRetention{maxAge: 30 * 24 * time.Hour, maxBytes: 1000})
	l.prune(ctx, f.s, f.k, now)

	f.put("box1", now.Add(-5*time.Hour), 800) // same, known hour; ledger unaware
	l.prune(ctx, f.s, f.k, now.Add(time.Hour))
	if !f.exists(old) {
		t.Fatal("dropped before the re-walk could have seen the drift")
	}
	l.prune(ctx, f.s, f.k, now.Add(pruneRewalk))
	if f.exists(old) {
		t.Fatal("the re-walk did not count the unrecorded chunk")
	}
}

// TestPruneNoByteCap: MB=off keeps everything inside the age floor however
// large, and never sizes an hour.
func TestPruneNoByteCap(t *testing.T) {
	t.Parallel()
	f := newPruneFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 14, 12, 30, 0, 0, time.UTC)
	aged := f.put("box1", now.Add(-8*24*time.Hour), 10)
	var big []string
	for i := 1; i <= 3; i++ {
		big = append(big, f.put("box1", now.Add(-time.Duration(i)*time.Hour), 60<<20))
	}
	l := newPruneLedger(applog.FamilyLogs, "box1", logRetention{maxAge: 7 * 24 * time.Hour})
	l.prune(ctx, f.s, f.k, now)
	if f.exists(aged) {
		t.Fatal("past the age floor, survived")
	}
	for _, k := range big {
		if !f.exists(k) {
			t.Fatalf("%s went with no byte cap", k)
		}
	}
	if f.s.lists != 1 {
		t.Fatalf("lists = %d, want 1 (the aged hour only)", f.s.lists)
	}
}

// TestPruneDeleteFailureForgetsSizes: a half-deleted hour makes the ledger
// walk again rather than trust sizes that no longer match.
func TestPruneDeleteFailureForgetsSizes(t *testing.T) {
	t.Parallel()
	f := newPruneFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 14, 12, 30, 0, 0, time.UTC)
	for i := range 3 {
		f.put("box1", now.Add(-time.Duration(i)*time.Hour), 600)
	}
	l := newPruneLedger(applog.FamilyLogs, "box1", logRetention{maxAge: 30 * 24 * time.Hour, maxBytes: 1000})
	f.s.failDelete = true
	l.prune(ctx, f.s, f.k, now)
	if _, ok := l.apps[f.k]; ok {
		t.Fatal("ledger kept its sizes after a failed delete")
	}
	f.s.failDelete = false
	f.s.reset()
	l.prune(ctx, f.s, f.k, now)
	if f.s.lists != 3+2 { // walk all three, then LIST the two it drops
		t.Fatalf("lists = %d, want 5 (re-walk plus two drops)", f.s.lists)
	}
	left, err := f.s.Store.List(ctx, mustKey(t)(applog.FamilyBoxPrefix(applog.FamilyLogs, f.k.Acct, f.k.App, "box1")))
	if err != nil || len(left) != 1 {
		t.Fatalf("chunks left = %v (%v), want 1", left, err)
	}
}

// TestPruneLedgersArePerFamily: the errors loop's ledger never sees the logs
// loop's writes, and each prunes only its own family.
func TestPruneLedgersArePerFamily(t *testing.T) {
	t.Parallel()
	f := newPruneFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 14, 12, 30, 0, 0, time.UTC)
	logKey := f.put("box1", now.Add(-8*24*time.Hour), 10)
	errKey := mustKey(t)(applog.FamilyChunkKey(applog.FamilyErrors, f.k.Acct, f.k.App, "box1", applog.HourOf(now.Add(-8*24*time.Hour)), 1, 10))
	if _, err := f.s.Store.Put(ctx, errKey, make([]byte, 10), ""); err != nil {
		t.Fatal(err)
	}
	newPruneLedger(applog.FamilyErrors, "box1", defaultLogRetention).prune(ctx, f.s, f.k, now)
	if f.exists(errKey) || !f.exists(logKey) {
		t.Fatalf("errors prune: errors chunk survived=%v, logs chunk survived=%v; want false, true", f.exists(errKey), f.exists(logKey))
	}
}

// TestPruneLedgerCountsEveryWriteOnce: after a walk, every chunk a flush
// writes adds its size exactly once, including repeated writes into one
// hour and late writes into an older hour (records held through a bucket
// outage). The ledger must then match a fresh walk byte for byte, for both
// shipping families.
func TestPruneLedgerCountsEveryWriteOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 11, 14, 12, 30, 0, 0, time.UTC)
	stamps := []time.Time{now, now.Add(time.Minute), now.Add(-3 * time.Hour), now.Add(-3*time.Hour + time.Minute), now}
	ret := logRetention{maxAge: 30 * 24 * time.Hour, maxBytes: 1 << 30}

	for _, fam := range []applog.Family{applog.FamilyLogs, applog.FamilyErrors} {
		f := newPruneFixture(t)
		l := newPruneLedger(fam, "box1", ret)
		if fam == applog.FamilyLogs {
			f.put("box1", now.Add(-3*time.Hour), 77) // an existing older hour
		} else {
			key := mustKey(t)(applog.FamilyChunkKey(fam, f.k.Acct, f.k.App, "box1", applog.HourOf(now.Add(-3*time.Hour)), 1, 77))
			if _, err := f.s.Store.Put(ctx, key, make([]byte, 77), ""); err != nil {
				t.Fatal(err)
			}
		}
		l.prune(ctx, f.s, f.k, now) // walk
		for i, ts := range stamps {
			seq := uint64(100 + i)
			if fam == applog.FamilyLogs {
				logshipFlush(ctx, f.s, map[applog.AppKey][]applog.Record{f.k: {{TS: ts, Box: "box1", Seq: seq, Msg: "line"}}}, l)
			} else {
				errshipFlush(ctx, f.s, map[applog.AppKey][]apperr.Record{f.k: {{TS: ts, Box: "box1", Seq: seq, Source: "log", Name: "boom", FP: "fp"}}}, l)
			}
		}
		got := maps.Clone(l.apps[f.k].bytes)

		fresh := newPruneLedger(fam, "box1", ret)
		fresh.prune(ctx, f.s, f.k, now)
		want := fresh.apps[f.k].bytes
		if len(want) != 2 || !maps.Equal(got, want) {
			t.Fatalf("%s: ledger %v, fresh walk %v (want two hours, equal)", fam, got, want)
		}
	}
}
