package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The lazy migration (lifetimes_migrate.go), driven through the real server,
// store and provision.WriteRecord of a claims-off console with lifetimes on,
// over a bucket that can fail, pause or record any call.

// ---- fixtures -------------------------------------------------------------

type migRow struct {
	OpID, App, Expect, Marked, State string
}

func migRows(t *testing.T, st *Store, host string) []migRow {
	t.Helper()
	rows, err := st.db.Query(`SELECT op_id, app, expect_etag, marked_etag, state FROM record_migrations WHERE host = ? ORDER BY rowid`, host)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []migRow
	for rows.Next() {
		var m migRow
		if err := rows.Scan(&m.OpID, &m.App, &m.Expect, &m.Marked, &m.State); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// oneMig is the host's only migration row, required in state.
func oneMig(t *testing.T, st *Store, host, state string) migRow {
	t.Helper()
	rows := migRows(t, st, host)
	if len(rows) != 1 || rows[0].State != state {
		t.Fatalf("migrations of %s = %+v, want one %s", host, rows, state)
	}
	return rows[0]
}

type migResult struct {
	rec   *provision.Record
	raw   []byte
	etag  string
	state string
	err   error
}

// migrateUnder runs migrateHostLifetimeLocked under both locks, as its
// callers do, with ctx a unit admitted on.
func migrateUnder(ctx context.Context, srv *Server, host, expect string) migResult {
	var r migResult
	_ = srv.withAppHost("bab", ltApp, host, func() error {
		r.rec, r.raw, r.etag, r.state, r.err = srv.migrateHostLifetimeLocked(ctx, testSigninHold(srv), "bab", ltApp, host, expect)
		return nil
	})
	return r
}

func migrateOn(t *testing.T, srv *Server, host, expect string) migResult {
	t.Helper()
	return migrateUnder(onCtx(t, srv), srv, host, expect)
}

// migrateAsync starts migrateUnder in a goroutine.
func migrateAsync(t *testing.T, srv *Server, host, expect string) <-chan migResult {
	t.Helper()
	ctx := onCtx(t, srv)
	out := make(chan migResult, 1)
	go func() { out <- migrateUnder(ctx, srv, host, expect) }()
	return out
}

func waitMig(t *testing.T, ch <-chan migResult) migResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the migration")
		return migResult{}
	}
}

// lateMarker issues op's step (1) marker PUT against etag, exactly as the
// migration writes it, held by gate before it reaches the bucket: the write
// a console that crashed mid-migration left outstanding.
func lateMarker(t *testing.T, l ltOn, gate *pauseGate, op string, raw []byte, etag string) <-chan error {
	t.Helper()
	marked, err := provision.MarkMigrating(raw, op)
	if err != nil {
		t.Fatal(err)
	}
	out := make(chan error, 1)
	go func() {
		ctx := provision.WithMigration(provision.WithRecordSequence(context.Background()), op)
		_, _, err := provision.WriteRecord(ctx, l.bucket, recKey(ltApp, ltOne), raw, marked, etag)
		out <- err
	}()
	waitForSignal(t, gate.entered, "the outstanding marker write")
	return out
}

// beginMig persists a pending migration as BeginMigration does at the start
// of the protocol: the state a crash right after it leaves.
func beginMig(t *testing.T, l ltOn, op, expect string) {
	t.Helper()
	if err := l.fx.st.BeginMigration(Migration{OpID: op, Account: "bab", App: ltApp, Host: ltOne, ExpectETag: expect, State: lifetimePending}); err != nil {
		t.Fatal(err)
	}
}

const migOp = "0123456789abcdef0123456789abcdef"

// requireMigrated: the record of shop at host at incarnation 1 with no marker
// and a record_seq, under the live slot {1, this key, "migration " + op}
// bound to a marked ETag, and the judge vouching for it.
func requireMigrated(t *testing.T, st release.Store, host, op string) provision.Record {
	t.Helper()
	raw, etag := rawOf(t, st, ltApp, host)
	if raw == nil {
		t.Fatalf("no record of %s", host)
	}
	rec := decodeRec(t, raw)
	if rec.Incarnation != 1 || rec.IncarnationMigrating != "" || rec.RecordSeq == 0 || rec.Retired {
		t.Fatalf("record = %s, want incarnation 1, no marker, a record_seq", raw)
	}
	slot, _ := slotOf(t, st, host)
	want := provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: "bab", App: ltApp, Intent: "migration " + op}
	if slot == nil || slot.RecordETag == "" {
		t.Fatalf("slot = %+v, want %+v bound to the marked record", slot, want)
	}
	got := *slot
	got.RecordETag = ""
	if got != want {
		t.Fatalf("slot = %+v, want %+v", *slot, want)
	}
	obs := provision.NewLifetimeJudge().Observe(context.Background(), st, "bab", ltApp, host)
	if obs.Verdict != provision.LifetimeValid || obs.ETag != etag {
		t.Fatalf("the judge says %v at %q, want valid at %q", obs.Verdict, obs.ETag, etag)
	}
	return rec
}

// recordPuts is how many PUTs reached key since the log began.
func recordPuts(l ltOn, key string) int {
	n := 0
	for _, op := range l.bucket.opsOf(key) {
		if op == "put" {
			n++
		}
	}
	return n
}

// sqlFailMigration refuses every update of record_migrations that sets col
// (marked_etag, or state to committed) until the returned func drops it.
func sqlFailMigration(t *testing.T, st *Store, when string) func() {
	t.Helper()
	if _, err := st.db.Exec(`CREATE TRIGGER lt_fail_migration BEFORE UPDATE ON record_migrations WHEN ` + when + `
BEGIN SELECT RAISE(ABORT, 'test: the migration update is refused'); END`); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	drop := func() {
		once.Do(func() {
			if _, err := st.db.Exec(`DROP TRIGGER lt_fail_migration`); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Cleanup(drop)
	return drop
}

func channelBeta(raw []byte) []byte {
	return bytes.Replace(raw, []byte(`"channel":"stable"`), []byte(`"channel":"beta"`), 1)
}

// updateFirst is a hook that lands an ordinary update of the record straight
// in the bucket the first time a PUT of key is about to run: an update that
// won between the migration's classification and its marker CAS.
func updateFirst(t *testing.T, l ltOn, key string) func(string, string) error {
	var once sync.Once
	return func(op, k string) error {
		if op == "put" && k == key {
			once.Do(func() {
				raw, e, err := l.fx.rel.Get(context.Background(), key)
				if err == nil {
					_, err = l.fx.rel.Put(context.Background(), key, channelBeta(raw), e)
				}
				if err != nil {
					t.Errorf("the winning update: %v", err)
				}
			})
		}
		return nil
	}
}

// ---- the protocol -------------------------------------------------------------

func TestMigrationMarksThenSlotsThenSets(t *testing.T) {
	l := newLtOn(t)
	e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	key, slotKey := recKey(ltApp, ltOne), provision.HostIncarnationKey(ltOne)
	r := migrateOn(t, l.fx.srv, ltOne, "")
	if r.err != nil || r.state != lifetimeCommitted {
		t.Fatalf("migrate = %q %v, want committed", r.state, r.err)
	}
	row := oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
	rec := requireMigrated(t, l.fx.rel, ltOne, row.OpID)
	if rec.RecordSeq != 2 || rec.Channel != "stable" {
		t.Fatalf("record = %+v, want record_seq 2 (marker, final) and the rest kept", rec)
	}
	slot, _ := slotOf(t, l.fx.rel, ltOne)
	if row.Expect != "" || row.Marked == "" || row.Marked == e || slot.RecordETag != row.Marked {
		t.Fatalf("row = %+v, slot bound to %q: want unbound, the marked ETag persisted and the slot bound to it", row, slot.RecordETag)
	}
	raw, etag := rawOf(t, l.fx.rel, ltApp, ltOne)
	if !bytes.Equal(r.raw, raw) || r.etag != etag || r.rec == nil || r.rec.Incarnation != 1 || r.rec.RecordSeq != 2 {
		t.Fatalf("migrate returned %s at %q, want the record as written", r.raw, r.etag)
	}
	// The order: the marker, then the slot, then the final record.
	var puts []string
	l.bucket.mu.Lock()
	for _, op := range l.bucket.ops {
		switch op {
		case "put " + key:
			puts = append(puts, "record")
		case "put " + slotKey:
			puts = append(puts, "slot")
		}
	}
	l.bucket.mu.Unlock()
	if strings.Join(puts, ",") != "record,slot,record" {
		t.Fatalf("puts = %v, want the marker, the slot, the final record", puts)
	}
}

func TestMigrationRestartsFromAnUpdateThatWon(t *testing.T) {
	l := newLtOn(t)
	legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	key := recKey(ltApp, ltOne)
	l.bucket.setHook(updateFirst(t, l, key))
	r := migrateOn(t, l.fx.srv, ltOne, "")
	if r.err != nil || r.state != lifetimeCommitted {
		t.Fatalf("migrate = %q %v, want committed from the updated record", r.state, r.err)
	}
	row := oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
	if rec := requireMigrated(t, l.fx.rel, ltOne, row.OpID); rec.Channel != "beta" {
		t.Fatalf("record = %+v, want the update that won kept", rec)
	}
	if n := recordPuts(l, key); n != 3 {
		t.Fatalf("record puts = %d, want the lost marker, the marker, the final record", n)
	}
}

func TestBoundMigrationReturnsConflictToItsCaller(t *testing.T) {
	l := newLtOn(t)
	e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	l.bucket.setHook(updateFirst(t, l, recKey(ltApp, ltOne)))
	r := migrateOn(t, l.fx.srv, ltOne, e)
	if !errors.Is(r.err, release.ErrCASConflict) || r.state != lifetimeSuperseded {
		t.Fatalf("migrate = %q %v, want superseded and the caller's CAS conflict", r.state, r.err)
	}
	oneMig(t, l.fx.st, ltOne, lifetimeSuperseded)
	raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
	if rec := decodeRec(t, raw); rec.Channel != "beta" || rec.IncarnationMigrating != "" || rec.Incarnation != 0 || rec.RecordSeq != 1 {
		t.Fatalf("record = %s, want the update intact, unmarked, fenced (record_seq 1)", raw)
	}
	if slot, _ := slotOf(t, l.fx.rel, ltOne); slot != nil {
		t.Fatalf("slot = %+v, want none", slot)
	}
}

// ---- the writers --------------------------------------------------------------

func TestAnIssuedWriteLosesToTheMarkerAndRetries(t *testing.T) {
	t.Cleanup(provision.SetRecordMigrationWaitForTest(10*time.Second, 10*time.Millisecond))
	l := newLtOn(t)
	legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	key := recKey(ltApp, ltOne)
	// The writer read the unmarked record and issued its PUT (record put 1);
	// the migration's final write (record put 3) is held so the marker
	// (record put 2) stands while the writer retries.
	wgate, whook := pauseNth(t, "put", key, 1)
	fgate, fhook := pauseNth(t, "put", key, 3)
	l.bucket.setHook(chain(fhook, whook)) // fhook first: it counts the writer's PUT while whook holds it
	wctx := onCtx(t, l.fx.srv)
	werr := make(chan error, 1)
	go func() { werr <- provision.SetRecordRegion(wctx, l.bucket, "bab", ltApp, ltOne, "uk") }()
	waitForSignal(t, wgate.entered, "the writer's PUT")
	mig := migrateAsync(t, l.fx.srv, ltOne, "")
	waitForSignal(t, fgate.entered, "the migration's final write")
	gets := func() int {
		n := 0
		for _, op := range l.bucket.opsOf(key) {
			if op == "get" {
				n++
			}
		}
		return n
	}
	before := gets()
	wgate.open()
	deadline := time.Now().Add(10 * time.Second)
	for gets() < before+3 {
		if time.Now().After(deadline) {
			t.Fatal("the writer never re-read the marked record")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case err := <-werr:
		t.Fatalf("the writer returned %v while the marker stood; want it waiting", err)
	default:
	}
	if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); decodeRec(t, raw).IncarnationMigrating == "" {
		t.Fatalf("record = %s, want the marker standing", raw)
	}
	fgate.open()
	if r := waitMig(t, mig); r.err != nil || r.state != lifetimeCommitted {
		t.Fatalf("migrate = %q %v, want committed", r.state, r.err)
	}
	if err := <-werr; err != nil {
		t.Fatalf("the writer = %v, want it to land on the migrated record", err)
	}
	row := oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
	if rec := requireMigrated(t, l.fx.rel, ltOne, row.OpID); rec.Region != "uk" || rec.RecordSeq != 3 {
		t.Fatalf("record = %+v, want the writer's region on the migrated record, record_seq 3", rec)
	}
}

func TestWriterGivesUpAfterTheBound(t *testing.T) {
	const wait = 200 * time.Millisecond
	t.Cleanup(provision.SetRecordMigrationWaitForTest(wait, 20*time.Millisecond))
	l := newLtOn(t)
	legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	key := recKey(ltApp, ltOne)
	fgate, fhook := pauseNth(t, "put", key, 2)
	l.bucket.setHook(fhook)
	mig := migrateAsync(t, l.fx.srv, ltOne, "")
	waitForSignal(t, fgate.entered, "the migration's final write")
	marked, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
	start := time.Now()
	err := provision.SetRecordRegion(onCtx(t, l.fx.srv), l.bucket, "bab", ltApp, ltOne, "uk")
	if !errors.Is(err, provision.ErrRecordMigrating) || !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("the writer = %v, want ErrRecordMigrating, a CAS conflict", err)
	}
	if waited := time.Since(start); waited < wait {
		t.Fatalf("the writer gave up after %v, before the bound %v", waited, wait)
	}
	if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); !bytes.Equal(raw, marked) {
		t.Fatalf("record = %s, want the marked record untouched", raw)
	}
	fgate.open()
	if r := waitMig(t, mig); r.err != nil || r.state != lifetimeCommitted {
		t.Fatalf("migrate = %q %v, want committed", r.state, r.err)
	}
	row := oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
	if rec := requireMigrated(t, l.fx.rel, ltOne, row.OpID); rec.Region != "" {
		t.Fatalf("record = %+v, want the writer's change absent", rec)
	}
}

// ---- the late marker -----------------------------------------------------------

func TestLateMarkerWriteIsCompletedNotStranded(t *testing.T) {
	points := []string{"before the classification", "between the classification and the dispatch", "between the dispatch and the CAS", "after the CAS"}
	for _, bound := range []bool{false, true} {
		for _, point := range points {
			name := "unbound, " + point
			if bound {
				name = "bound, " + point
			}
			t.Run(name, func(t *testing.T) {
				l := newLtOn(t)
				e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
				raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
				key, slotKey := recKey(ltApp, ltOne), provision.HostIncarnationKey(ltOne)
				expect := ""
				if bound {
					expect = e
				}
				beginMig(t, l, migOp, expect)
				gate, hook := pauseNth(t, "put", key, 1)
				l.bucket.setHook(hook)
				late := lateMarker(t, l, gate, migOp, raw, e)
				// The console that issued it is gone; a second one recovers.
				srv := l.restart(t)
				var lateErr error
				released := false
				releaseLate := func() {
					gate.open()
					lateErr, released = <-late, true
				}
				var fired atomic.Bool
				switch point {
				case "before the classification":
					releaseLate()
				case "between the classification and the dispatch":
					l.bucket.setAfter(func(op, k string, _ error) {
						if op == "get" && k == slotKey && fired.CompareAndSwap(false, true) {
							releaseLate()
						}
					})
				case "between the dispatch and the CAS":
					l.bucket.setHook(chain(hook, func(op, k string) error {
						if op == "put" && k == key && fired.CompareAndSwap(false, true) {
							releaseLate()
						}
						return nil
					}))
				case "after the CAS":
					l.bucket.setAfter(func(op, k string, err error) {
						if op == "put" && k == key && err == nil && fired.CompareAndSwap(false, true) {
							releaseLate()
						}
					})
				}
				recoverOn(t, srv)
				if !released {
					t.Fatal("the late marker was never released")
				}
				if point == "after the CAS" {
					if !errors.Is(lateErr, release.ErrCASConflict) {
						t.Fatalf("the late marker = %v, want it to lose to recovery's", lateErr)
					}
				} else if lateErr != nil {
					t.Fatalf("the late marker = %v, want it landed", lateErr)
				}
				oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
				requireMigrated(t, l.fx.rel, ltOne, migOp)
			})
		}
	}
}

func TestBoundMigrationFencesBeforeSuperseding(t *testing.T) {
	ctx := context.Background()
	// setup: a pending migration bound to A at E with its marker PUT against
	// E outstanding; the record is B; recovery's classification sees B, and
	// A (with E) comes back before recovery acts on it.
	setup := func(t *testing.T) (ltOn, *Server, string, <-chan error, *pauseGate) {
		l := newLtOn(t)
		e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		a, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		key := recKey(ltApp, ltOne)
		beginMig(t, l, migOp, e)
		gate, hook := pauseNth(t, "put", key, 1)
		l.bucket.setHook(hook)
		late := lateMarker(t, l, gate, migOp, a, e)
		eb, err := l.fx.rel.Put(ctx, key, channelBeta(a), e)
		if err != nil {
			t.Fatal(err)
		}
		srv := l.restart(t)
		var fired atomic.Bool
		l.bucket.setAfter(func(op, k string, _ error) {
			if op == "get" && k == provision.HostIncarnationKey(ltOne) && fired.CompareAndSwap(false, true) {
				if again, err := l.fx.rel.Put(ctx, key, a, eb); err != nil || again != e {
					t.Errorf("restoring A = %q %v, want the ETag %q again", again, err, e)
				}
			}
		})
		return l, srv, e, late, gate
	}
	t.Run("the fence closes it", func(t *testing.T) {
		l, srv, e, late, gate := setup(t)
		recoverOn(t, srv)
		oneMig(t, l.fx.st, ltOne, lifetimeSuperseded)
		_, etag := rawOf(t, l.fx.rel, ltApp, ltOne)
		if etag == e {
			t.Fatal("superseded without a fence: the record still has the ETag the marker PUT names")
		}
		gate.open()
		if err := <-late; !errors.Is(err, release.ErrCASConflict) {
			t.Fatalf("the late marker = %v, want a CAS conflict", err)
		}
		raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		if rec := decodeRec(t, raw); rec.IncarnationMigrating != "" || rec.RecordSeq != 1 || rec.Channel != "stable" {
			t.Fatalf("record = %s, want A fenced (record_seq 1) and no marker", raw)
		}
	})
	t.Run("without the fence the marker is stranded", func(t *testing.T) {
		l, srv, _, late, gate := setup(t)
		lifetimesFenceDisabled = true
		t.Cleanup(func() { lifetimesFenceDisabled = false })
		recoverOn(t, srv)
		oneMig(t, l.fx.st, ltOne, lifetimeSuperseded)
		gate.open()
		if err := <-late; err != nil {
			t.Fatalf("the late marker = %v; with the fence off it lands (the defect)", err)
		}
		raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		if rec := decodeRec(t, raw); rec.IncarnationMigrating != migOp {
			t.Fatalf("record = %s, want the stranded marker (the defect the fence closes)", raw)
		}
	})
}

// ---- recovery --------------------------------------------------------------

func TestMigrationRecoveryBranches(t *testing.T) {
	ctx := context.Background()
	key, slotKey := recKey(ltApp, ltOne), provision.HostIncarnationKey(ltOne)
	// pendingAt runs a real migration that stops pending at a failure.
	pendingAt := func(t *testing.T, l ltOn, fail func()) migRow {
		t.Helper()
		fail()
		r := migrateOn(t, l.fx.srv, ltOne, "")
		if !errors.Is(r.err, errLifetimePending) || r.state != lifetimePending {
			t.Fatalf("migrate = %q %v, want pending", r.state, r.err)
		}
		l.bucket.setHook(nil)
		return oneMig(t, l.fx.st, ltOne, lifetimePending)
	}
	recoverAgain := func(t *testing.T, l ltOn) {
		t.Helper()
		recoverOn(t, l.restart(t))
	}
	t.Run("own marker, its ETag never persisted", func(t *testing.T) {
		l := newLtOn(t)
		legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		var drop func()
		row := pendingAt(t, l, func() { drop = sqlFailMigration(t, l.fx.st, `NEW.marked_etag <> OLD.marked_etag`) })
		drop()
		raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		if row.Marked != "" || decodeRec(t, raw).IncarnationMigrating != row.OpID {
			t.Fatalf("row %+v, record %s: want the marker landed and its ETag not persisted", row, raw)
		}
		recoverAgain(t, l)
		oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
		requireMigrated(t, l.fx.rel, ltOne, row.OpID)
	})
	t.Run("own marker, no slot", func(t *testing.T) {
		l := newLtOn(t)
		legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		row := pendingAt(t, l, func() { l.bucket.setHook(failNth("put", slotKey, 1, false)) })
		if slot, _ := slotOf(t, l.fx.rel, ltOne); slot != nil || row.Marked == "" {
			t.Fatalf("slot %+v, row %+v: want no slot and the marked ETag persisted", slot, row)
		}
		recoverAgain(t, l)
		oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
		requireMigrated(t, l.fx.rel, ltOne, row.OpID)
	})
	t.Run("own marker under its slot", func(t *testing.T) {
		l := newLtOn(t)
		legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		row := pendingAt(t, l, func() { l.bucket.setHook(failNth("put", key, 2, false)) })
		if slot, _ := slotOf(t, l.fx.rel, ltOne); slot == nil || slot.RecordETag != row.Marked {
			t.Fatalf("slot = %+v, want it bound to the marked record", slot)
		}
		recoverAgain(t, l)
		oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
		requireMigrated(t, l.fx.rel, ltOne, row.OpID)
	})
	t.Run("own slot and done", func(t *testing.T) {
		l := newLtOn(t)
		legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		var drop func()
		row := pendingAt(t, l, func() { drop = sqlFailMigration(t, l.fx.st, `NEW.state = 'committed'`) })
		drop()
		requireMigrated(t, l.fx.rel, ltOne, row.OpID)
		puts, slotPuts := recordPuts(l, key), recordPuts(l, slotKey)
		recoverAgain(t, l)
		oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
		if recordPuts(l, key) != puts || recordPuts(l, slotKey) != slotPuts {
			t.Fatal("recovery of a finished migration wrote again")
		}
	})
	for _, bound := range []bool{false, true} {
		name := "eligible, unbound"
		if bound {
			name = "eligible, bound"
		}
		t.Run(name, func(t *testing.T) {
			l := newLtOn(t)
			e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
			expect := ""
			if bound {
				expect = e
			}
			beginMig(t, l, migOp, expect)
			recoverAgain(t, l)
			oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
			requireMigrated(t, l.fx.rel, ltOne, migOp)
		})
	}
	t.Run("bound and moved", func(t *testing.T) {
		l := newLtOn(t)
		e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		beginMig(t, l, migOp, e)
		a, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		if _, err := l.fx.rel.Put(ctx, key, channelBeta(a), e); err != nil {
			t.Fatal(err)
		}
		recoverAgain(t, l)
		oneMig(t, l.fx.st, ltOne, lifetimeSuperseded)
		raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		if rec := decodeRec(t, raw); rec.Channel != "beta" || rec.RecordSeq != 1 || rec.IncarnationMigrating != "" {
			t.Fatalf("record = %s, want the moved record fenced and unmarked", raw)
		}
		if slot, _ := slotOf(t, l.fx.rel, ltOne); slot != nil {
			t.Fatalf("slot = %+v, want none", slot)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		l := newLtOn(t)
		legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		beginMig(t, l, migOp, "")
		srv := l.restart(t)
		l.bucket.setHook(failNth("get", slotKey, 1, true))
		before := recordPuts(l, key)
		recoverOn(t, srv)
		oneMig(t, l.fx.st, ltOne, lifetimePending)
		if recordPuts(l, key) != before {
			t.Fatal("an unreadable observation wrote the record")
		}
		l.bucket.setHook(nil)
		recoverOn(t, srv)
		oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
		requireMigrated(t, l.fx.rel, ltOne, migOp)
	})
	t.Run("a corrupt body", func(t *testing.T) {
		l := newLtOn(t)
		e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		beginMig(t, l, migOp, "")
		if _, err := l.fx.rel.Put(ctx, key, []byte("broken"), e); err != nil {
			t.Fatal(err)
		}
		recoverAgain(t, l)
		oneMig(t, l.fx.st, ltOne, lifetimeSuperseded)
		if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); raw != nil {
			t.Fatalf("record = %s, want the corrupt body removed", raw)
		}
		keys, err := l.fx.rel.List(ctx, "control/quarantine/bab/shop/")
		if err != nil || len(keys) != 1 || !strings.HasPrefix(keys[0], "control/quarantine/bab/shop/"+ltOne+".") || !strings.HasSuffix(keys[0], ".json") {
			t.Fatalf("quarantine = %v %v, want one copy", keys, err)
		}
		if copied, _, _ := l.fx.rel.Get(ctx, keys[0]); string(copied) != "broken" {
			t.Fatalf("quarantined bytes = %q, want the corrupt body", copied)
		}
		if slot, _ := slotOf(t, l.fx.rel, ltOne); slot != nil {
			t.Fatalf("slot = %+v, want none", slot)
		}
	})
	t.Run("gone", func(t *testing.T) {
		l := newLtOn(t)
		legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		beginMig(t, l, migOp, "")
		if err := l.fx.rel.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
		recoverAgain(t, l)
		oneMig(t, l.fx.st, ltOne, lifetimeSuperseded)
		if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); raw != nil {
			t.Fatalf("record = %s, want none", raw)
		}
		if slot, _ := slotOf(t, l.fx.rel, ltOne); slot != nil {
			t.Fatalf("slot = %+v, want none", slot)
		}
	})
	t.Run("another lifetime", func(t *testing.T) {
		l := newLtOn(t)
		e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		beginMig(t, l, migOp, "")
		a, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		rec := decodeRec(t, a)
		rec.Incarnation = 2
		body, _ := json.Marshal(rec)
		if _, err := l.fx.rel.Put(ctx, key, body, e); err != nil {
			t.Fatal(err)
		}
		want := provision.HostIncarnation{Incarnation: 2, State: provision.SlotLive, Account: "bab", App: ltApp, Intent: "create other"}
		writeSlot(t, l.fx.rel, ltOne, want)
		recoverAgain(t, l)
		oneMig(t, l.fx.st, ltOne, lifetimeSuperseded)
		raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		if got := decodeRec(t, raw); got.Incarnation != 2 || got.RecordSeq != 1 {
			t.Fatalf("record = %s, want the other lifetime's record fenced", raw)
		}
		if slot, _ := slotOf(t, l.fx.rel, ltOne); slot == nil || *slot != want {
			t.Fatalf("slot = %+v, want %+v untouched", slot, want)
		}
	})
	t.Run("another operation's marker, no slot: adopted", func(t *testing.T) {
		l := newLtOn(t)
		e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		beginMig(t, l, migOp, "")
		a, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		other, _ := provision.MarkMigrating(a, "other")
		if _, err := l.fx.rel.Put(ctx, key, other, e); err != nil {
			t.Fatal(err)
		}
		// The first recovery adopts the marker, then stops at the slot.
		srv := l.restart(t)
		l.bucket.setHook(failNth("put", slotKey, 1, false))
		recoverOn(t, srv)
		l.bucket.setHook(nil)
		row := oneMig(t, l.fx.st, ltOne, lifetimePending)
		raw, etag := rawOf(t, l.fx.rel, ltApp, ltOne)
		if got := decodeRec(t, raw); got.IncarnationMigrating != migOp || got.RecordSeq != 1 || row.Marked != etag {
			t.Fatalf("record = %s, row %+v: want this migration's marker over the other, record_seq 1, the marked ETag persisted", raw, row)
		}
		recoverAgain(t, l)
		oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
		requireMigrated(t, l.fx.rel, ltOne, migOp)
	})
	t.Run("another operation's marker under a foreign slot", func(t *testing.T) {
		l := newLtOn(t)
		e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		beginMig(t, l, migOp, "")
		a, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		other, _ := provision.MarkMigrating(a, "other")
		if _, err := l.fx.rel.Put(ctx, key, other, e); err != nil {
			t.Fatal(err)
		}
		want := provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: "bab", App: "blog", Intent: "create other"}
		writeSlot(t, l.fx.rel, ltOne, want)
		recoverAgain(t, l)
		oneMig(t, l.fx.st, ltOne, lifetimeSuperseded)
		raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		if got := decodeRec(t, raw); got.IncarnationMigrating != "other" || got.RecordSeq != 1 {
			t.Fatalf("record = %s, want the other marker left and the record fenced", raw)
		}
		if slot, _ := slotOf(t, l.fx.rel, ltOne); slot == nil || *slot != want {
			t.Fatalf("slot = %+v, want %+v untouched", slot, want)
		}
	})
	t.Run("own marker under its slot bound to another body", func(t *testing.T) {
		l := newLtOn(t)
		e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		beginMig(t, l, migOp, "")
		a, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		marked, _ := provision.MarkMigrating(a, migOp)
		me, err := l.fx.rel.Put(ctx, key, marked, e)
		if err != nil {
			t.Fatal(err)
		}
		writeSlot(t, l.fx.rel, ltOne, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: "bab", App: ltApp,
			Intent: "migration " + migOp, RecordETag: "another-body"})
		recoverAgain(t, l)
		row := oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
		requireMigrated(t, l.fx.rel, ltOne, migOp)
		if slot, _ := slotOf(t, l.fx.rel, ltOne); slot.RecordETag != me || row.Marked != me {
			t.Fatalf("slot bound to %q, row %+v: want the slot rebound to the marked record %q", slot.RecordETag, row, me)
		}
	})
	t.Run("a slot not of this migration", func(t *testing.T) {
		l := newLtOn(t)
		legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		beginMig(t, l, migOp, "")
		want := provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: "bab", App: "blog", Intent: "create other"}
		writeSlot(t, l.fx.rel, ltOne, want)
		recoverAgain(t, l)
		oneMig(t, l.fx.st, ltOne, lifetimeSuperseded)
		raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		if got := decodeRec(t, raw); got.IncarnationMigrating != "" || got.Incarnation != 0 || got.RecordSeq != 1 {
			t.Fatalf("record = %s, want the stale record fenced and unmarked", raw)
		}
		if slot, _ := slotOf(t, l.fx.rel, ltOne); slot == nil || *slot != want {
			t.Fatalf("slot = %+v, want %+v untouched", slot, want)
		}
	})
	t.Run("a second crash during recovery", func(t *testing.T) {
		l := newLtOn(t)
		legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		beginMig(t, l, migOp, "")
		srv := l.restart(t)
		l.bucket.setHook(failNth("put", slotKey, 1, false))
		recoverOn(t, srv)
		oneMig(t, l.fx.st, ltOne, lifetimePending)
		raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		if decodeRec(t, raw).IncarnationMigrating != migOp {
			t.Fatalf("record = %s, want marked by the first recovery", raw)
		}
		l.bucket.setHook(nil)
		recoverAgain(t, l)
		oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
		requireMigrated(t, l.fx.rel, ltOne, migOp)
	})
}

// ---- the pass -------------------------------------------------------------------

func TestMigrationPassIsOffWithoutTheFlag(t *testing.T) {
	l := newLtOn(t)
	legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	legacyBody(t, l.fx.rel, ltApp, ltOld, "stable")
	one, oneTag := rawOf(t, l.fx.rel, ltApp, ltOne)
	done := make(chan struct{})
	go func() {
		l.fx.srv.StartIncarnationMigrationPass(context.Background())
		close(done)
	}()
	waitForSignal(t, done, "the pass to return with CARLOS_LIFETIMES_MIGRATE unset")
	if raw, tag := rawOf(t, l.fx.rel, ltApp, ltOne); !bytes.Equal(raw, one) || tag != oneTag {
		t.Fatalf("record = %s, want it untouched with the pass off", raw)
	}
	if rows := append(migRows(t, l.fx.st, ltOne), migRows(t, l.fx.st, ltOld)...); len(rows) != 0 {
		t.Fatalf("migrations = %+v, want none with the pass off", rows)
	}
	// With the flag the pass runs its iterations (one here: the context is
	// already done when the first ends).
	l.fx.srv.cfg.LifetimesMigrate = true
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l.fx.srv.StartIncarnationMigrationPass(ctx)
	for _, host := range []string{ltOne, ltOld} {
		row := oneMig(t, l.fx.st, host, lifetimeCommitted)
		requireMigrated(t, l.fx.rel, host, row.OpID)
	}
}

func TestMigrationPassRunsOnlyWithLifetimesOn(t *testing.T) {
	l := newLifetimesFx(t)
	legacyRecord(t, l.fx.rel, ltOne, "stable")
	l.fx.srv.cfg.LifetimesMigrate = true
	if l.fx.srv.incarnationMigrationIteration(context.Background()) {
		t.Fatal("the migration pass ran before the cutover")
	}
	if rows := migRows(t, l.fx.st, ltOne); len(rows) != 0 {
		t.Fatalf("migrations = %+v, want none before the cutover", rows)
	}
}

func TestMigrationSkipsAFieldlessRecordBesideAnUnrelatedSlot(t *testing.T) {
	l := newLtOn(t)
	l.fx.srv.cfg.LifetimesMigrate = true
	// one: a fieldless record beside another app's live slot.
	legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	other := provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: "bab", App: "blog", Intent: "create other"}
	writeSlot(t, l.fx.rel, ltOne, other)
	// fresh: a fieldless record beside a retired slot of its own key.
	legacyBody(t, l.fx.rel, ltApp, ltFresh, "stable")
	retired := provision.HostIncarnation{Incarnation: 3, State: provision.SlotRetired, Account: "bab", App: ltApp, Intent: "retire earlier"}
	writeSlot(t, l.fx.rel, ltFresh, retired)
	// old: a legacy record with no slot, which the pass migrates.
	legacyBody(t, l.fx.rel, ltApp, ltOld, "stable")
	one, oneTag := rawOf(t, l.fx.rel, ltApp, ltOne)
	fresh, freshTag := rawOf(t, l.fx.rel, ltApp, ltFresh)
	if !l.fx.srv.incarnationMigrationIteration(context.Background()) {
		t.Fatal("the migration pass did not run with lifetimes on")
	}
	for host, want := range map[string]struct {
		raw  []byte
		tag  string
		slot provision.HostIncarnation
	}{ltOne: {one, oneTag, other}, ltFresh: {fresh, freshTag, retired}} {
		if rows := migRows(t, l.fx.st, host); len(rows) != 0 {
			t.Fatalf("%s: migrations = %+v, want none", host, rows)
		}
		if raw, tag := rawOf(t, l.fx.rel, ltApp, host); !bytes.Equal(raw, want.raw) || tag != want.tag {
			t.Fatalf("%s: record = %s, want it untouched (not even fenced)", host, raw)
		}
		if slot, _ := slotOf(t, l.fx.rel, host); slot == nil || *slot != want.slot {
			t.Fatalf("%s: slot = %+v, want %+v untouched", host, slot, want.slot)
		}
	}
	row := oneMig(t, l.fx.st, ltOld, lifetimeCommitted)
	requireMigrated(t, l.fx.rel, ltOld, row.OpID)
}

// ---- the judge agrees -----------------------------------------------------------

func TestJudgeKeepsAMarkedRecordUnderItsMigrationSlot(t *testing.T) {
	for _, start := range []string{"a fieldless record", "a marker whose operation is gone"} {
		t.Run(start, func(t *testing.T) { testJudgeAlongTheMigration(t, start != "a fieldless record") })
	}
}

// testJudgeAlongTheMigration runs one migration with its slot write and its
// final write held and asks the judge at every step; adopt starts from a
// record marked by an operation that has no row.
func testJudgeAlongTheMigration(t *testing.T, adopt bool) {
	l := newLtOn(t)
	e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	key, slotKey := recKey(ltApp, ltOne), provision.HostIncarnationKey(ltOne)
	judge := provision.NewLifetimeJudge()
	observe := func(want provision.LifetimeVerdict, what string) provision.Observation {
		t.Helper()
		obs := judge.Observe(context.Background(), l.fx.rel, "bab", ltApp, ltOne)
		if obs.Verdict != want {
			t.Fatalf("%s: the judge says %v (%v), want %v", what, obs.Verdict, obs.Err, want)
		}
		return obs
	}
	if adopt {
		a, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
		lost, _ := provision.MarkMigrating(a, "lost")
		if _, err := l.fx.rel.Put(context.Background(), key, lost, e); err != nil {
			t.Fatal(err)
		}
		if obs := observe(provision.LifetimeValid, "marked by a lost operation, no slot"); obs.Rec.IncarnationMigrating != "lost" {
			t.Fatalf("observation = %+v, want the lost marker", obs)
		}
	}
	sgate, shook := pauseNth(t, "put", slotKey, 1)
	fgate, fhook := pauseNth(t, "put", key, 2)
	l.bucket.setHook(chain(shook, fhook))
	mig := migrateAsync(t, l.fx.srv, ltOne, "")

	waitForSignal(t, sgate.entered, "the slot write")
	obs := observe(provision.LifetimeValid, "marked, no slot")
	if obs.Rec.IncarnationMigrating == "" || obs.Rec.IncarnationMigrating == "lost" || obs.Slot != nil {
		t.Fatalf("observation = %+v, want this migration's marked record and no slot", obs)
	}
	op := obs.Rec.IncarnationMigrating

	sgate.open()
	waitForSignal(t, fgate.entered, "the final write")
	obs = observe(provision.LifetimeValid, "marked, under its own migration slot")
	if obs.Slot == nil || obs.Slot.Intent != "migration "+op || obs.Slot.RecordETag != obs.ETag {
		t.Fatalf("observation = %+v, want the migration's slot bound to the marked record", obs)
	}
	// The same marked record under a slot of another operation, or under
	// its own slot bound to another body, is stale.
	another := *obs.Slot
	another.Intent = "migration other"
	if v := provision.LifetimeOf(obs.Rec, obs.ETag, &another); v != provision.LifetimeStale {
		t.Fatalf("marked under another operation's slot: %v, want stale", v)
	}
	elsewhere := *obs.Slot
	elsewhere.RecordETag = "another-body"
	if v := provision.LifetimeOf(obs.Rec, obs.ETag, &elsewhere); v != provision.LifetimeStale {
		t.Fatalf("marked under its slot bound to another body: %v, want stale", v)
	}

	fgate.open()
	if r := waitMig(t, mig); r.err != nil || r.state != lifetimeCommitted {
		t.Fatalf("migrate = %q %v, want committed", r.state, r.err)
	}
	obs = observe(provision.LifetimeValid, "the final record under the slot")
	if obs.Rec.Incarnation != 1 || obs.Rec.IncarnationMigrating != "" {
		t.Fatalf("observation = %+v, want incarnation 1 and no marker", obs)
	}
}

func TestMigrationTakesTheAppLockThenTheHostname(t *testing.T) {
	l := newLtOn(t)
	l.fx.srv.cfg.LifetimesMigrate = true
	c := installLockChecker(t)
	legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	if !l.fx.srv.incarnationMigrationIteration(context.Background()) {
		t.Fatal("the migration pass did not run with lifetimes on")
	}
	if got := c.appAndHost(); len(got) < 2 || got[0] != "app bab/"+ltApp || got[1] != "host "+ltOne {
		t.Fatalf("the pass took %v, want the app lock then the hostname", got)
	}
	oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
	legacyBody(t, l.fx.rel, ltApp, ltOld, "stable")
	if err := l.fx.st.BeginMigration(Migration{OpID: migOp, Account: "bab", App: ltApp, Host: ltOld, State: lifetimePending}); err != nil {
		t.Fatal(err)
	}
	recoverOn(t, l.fx.srv)
	if got := c.taken("host " + ltOld); len(got) != 1 {
		t.Fatalf("recovery took the hostname %v, want once", got)
	}
	oneMig(t, l.fx.st, ltOld, lifetimeCommitted)
	c.check(t)
}

func TestMigrationWaitsForAnotherPendingOperation(t *testing.T) {
	l := newLtOn(t)
	l.fx.srv.cfg.LifetimesMigrate = true
	legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	one, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
	if err := l.fx.st.BeginRetirement(Retirement{OpID: "other", Kind: retireNormal, Account: "bab", App: ltApp, Host: ltOne, Incarnation: 1}); err != nil {
		t.Fatal(err)
	}
	// The caller's form answers settling and persists nothing.
	if r := migrateOn(t, l.fx.srv, ltOne, ""); !errors.Is(r.err, errLifetimeSettling) || r.state != "" {
		t.Fatalf("migrate = %q %v, want settling", r.state, r.err)
	}
	// The pass leaves the hostname alone; a pending migration waits.
	l.fx.srv.incarnationMigrationIteration(context.Background())
	if rows := migRows(t, l.fx.st, ltOne); len(rows) != 0 {
		t.Fatalf("migrations = %+v, want none while another operation is pending", rows)
	}
	beginMig(t, l, migOp, "")
	recoverOn(t, l.fx.srv)
	oneMig(t, l.fx.st, ltOne, lifetimePending)
	if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); !bytes.Equal(raw, one) {
		t.Fatalf("record = %s, want it untouched while another operation is pending", raw)
	}
	if err := l.fx.st.SetRetirementState("other", lifetimeVoid); err != nil {
		t.Fatal(err)
	}
	recoverOn(t, l.fx.srv)
	oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
	requireMigrated(t, l.fx.rel, ltOne, migOp)
}

func TestMigrationPassAdoptsAMarkerWhoseOperationIsGone(t *testing.T) {
	l := newLtOn(t)
	l.fx.srv.cfg.LifetimesMigrate = true
	e := legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	a, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
	lost, _ := provision.MarkMigrating(a, "lost")
	if _, err := l.fx.rel.Put(context.Background(), recKey(ltApp, ltOne), lost, e); err != nil {
		t.Fatal(err)
	}
	// No row for "lost" and no slot: an ordinary writer can only stall on it.
	t.Cleanup(provision.SetRecordMigrationWaitForTest(30*time.Millisecond, 10*time.Millisecond))
	if err := provision.SetRecordRegion(onCtx(t, l.fx.srv), l.bucket, "bab", ltApp, ltOne, "uk"); !errors.Is(err, provision.ErrRecordMigrating) {
		t.Fatalf("a writer over the stranded marker = %v, want ErrRecordMigrating", err)
	}
	ran, candidates := l.fx.srv.incarnationMigrationPass(context.Background())
	if !ran || candidates != 1 {
		t.Fatalf("the pass ran %v with %d candidates, want it to select the marked record", ran, candidates)
	}
	row := oneMig(t, l.fx.st, ltOne, lifetimeCommitted)
	requireMigrated(t, l.fx.rel, ltOne, row.OpID)
	if err := provision.SetRecordRegion(onCtx(t, l.fx.srv), l.bucket, "bab", ltApp, ltOne, "uk"); err != nil {
		t.Fatalf("a writer after the adoption = %v", err)
	}
}

func TestMigrationPassSlowsDownWhenIdle(t *testing.T) {
	for _, c := range []struct {
		ran        bool
		candidates int
		want       time.Duration
	}{
		{true, 0, 10 * time.Minute},
		{true, 1, time.Minute},
		{true, 120, time.Minute},
		{false, 0, time.Minute},
	} {
		if got := migrationPassInterval(c.ran, c.candidates); got != c.want {
			t.Fatalf("migrationPassInterval(%v, %d) = %v, want %v", c.ran, c.candidates, got, c.want)
		}
	}
	// The pass reports what it found: one candidate, then none.
	l := newLtOn(t)
	l.fx.srv.cfg.LifetimesMigrate = true
	legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
	if ran, n := l.fx.srv.incarnationMigrationPass(context.Background()); !ran || n != 1 {
		t.Fatalf("first pass = %v %d, want one candidate", ran, n)
	}
	if ran, n := l.fx.srv.incarnationMigrationPass(context.Background()); !ran || n != 0 || migrationPassInterval(ran, n) != lifetimesMigrateIdleInterval {
		t.Fatalf("second pass = %v %d, want none and the idle cadence", ran, n)
	}

	// A listed candidate that a durable pending operation blocks is not an
	// attempt: the pass is idle and slows down (final review F5).
	b := newLtOn(t)
	b.fx.srv.cfg.LifetimesMigrate = true
	etag := legacyBody(t, b.fx.rel, ltApp, ltOld, "stable")
	if err := b.fx.st.BeginAllocation(Allocation{OpID: "other", Account: "bab", App: ltApp, Host: ltOld, Incarnation: 1, Body: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		ran, n := b.fx.srv.incarnationMigrationPass(context.Background())
		if !ran || n != 0 || migrationPassInterval(ran, n) != lifetimesMigrateIdleInterval {
			t.Fatalf("pass %d over a blocked candidate = %v %d, want no attempt and the idle cadence", i+1, ran, n)
		}
	}
	if _, now := rawOf(t, b.fx.rel, ltApp, ltOld); now != etag {
		t.Fatal("the blocked candidate's record changed")
	}
}

func TestMigrationFenceReadsOneMarkerAcrossSpellings(t *testing.T) {
	l := newLtOn(t)
	ctx := context.Background()
	rec := provision.Record{Schema: 1, Host: ltOne, Slug: "one", App: ltApp, Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC()}
	body, _ := json.Marshal(rec)
	// Two spellings with different values; DecodeRecord reads the last.
	body = bytes.Replace(body, []byte(`{`), []byte(`{"Incarnation_Migrating":"first","incarnation_migrating":"second",`), 1)
	if _, err := l.fx.rel.Put(ctx, recKey(ltApp, ltOne), body, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := provision.RecordMarker(body); err != nil || got != "second" || decodeRec(t, body).IncarnationMigrating != "second" {
		t.Fatalf("RecordMarker = %q %v, want the marker DecodeRecord reads", got, err)
	}
	var res fenceResult
	_ = l.fx.srv.withHostname(ltOne, func() error {
		var err error
		res, _, err = l.fx.srv.fenceRecord(ctx, "bab", ltApp, ltOne, fenceOwner{Tombstone: true})
		if err != nil {
			t.Fatalf("the fence = %v, want it written", err)
		}
		return nil
	})
	if res != fenced {
		t.Fatalf("the fence = %v, want fenced", res)
	}
	raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
	if got := decodeRec(t, raw); got.RecordSeq != 1 || got.IncarnationMigrating != "second" {
		t.Fatalf("record = %s, want the same body fenced", raw)
	}
}
