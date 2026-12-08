package console

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
)

// Reviews C and D, round 2, as Paul ruled them on 2026-12-08 (#1743): one
// group of tests per ruling, over the worlds of apiprocesssize_test.go,
// processsize_resign_test.go and processsize_fixr1_test.go.

// ---- F1: the policy GET only detects ---------------------------------------

// pzrParkedObserve starts a real policy GET of shop that parks after its
// bucket read, before it compares what it saw (getObserve). It returns once
// the GET is parked; release lets it finish and returns its reply.
func pzrParkedObserve(t *testing.T, fx *consoleFixture, token string) (release func() policyReply) {
	t.Helper()
	parked, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fx.srv.processSizeHooks.getObserve = func(string, string) {
		once.Do(func() {
			close(parked)
			<-resume
		})
	}
	type result struct {
		code int
		out  string
	}
	done := make(chan result, 1)
	go func() {
		code, _, out := policyReq(t, fx, http.MethodGet, "shop", token, "", nil)
		done <- result{code, out}
	}()
	select {
	case <-parked:
	case r := <-done:
		t.Fatalf("the GET finished without observing: %d %s", r.code, r.out)
	}
	return func() policyReply {
		t.Helper()
		close(resume)
		r := <-done
		fx.srv.processSizeHooks.getObserve = nil
		if r.code != http.StatusOK {
			t.Fatalf("the parked GET = %d %s", r.code, r.out)
		}
		var reply policyReply
		if err := json.Unmarshal([]byte(r.out), &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
}

// pzrPutLandedMarkFailed is przWorld with sidekiq=12g set through the door
// whose put landed and whose synced mark failed: owed at revision 1, the
// row pending, the bucket carrying the row's payload.
func pzrPutLandedMarkFailed(t *testing.T, code string) (*consoleFixture, string, *pzStore) {
	t.Helper()
	fx, token, bucket := przWorld(t, code)
	drop := func() {}
	bucket.afterPolicyPut = func() {
		drop = przTrigger(t, fx, "pzr_no_sync", "BEFORE UPDATE OF synced_etag ON app_policy_revisions")
	}
	pzDoorOK(t, fx, token, "sidekiq", "12g")
	bucket.afterPolicyPut = nil
	drop()
	przWant(t, "after the failed mark", pzRead(t, fx), psStateOwed, 1, time.Time{}, false)
	if row := pzrRow(t, fx); !row.Pending || row.Revision != 1 {
		t.Fatalf("after the failed mark: row %+v; want revision 1 pending", row)
	}
	return fx, token, bucket
}

// pzrRow is shop's recorded policy row.
func pzrRow(t *testing.T, fx *consoleFixture) AppPolicyRow {
	t.Helper()
	row, err := fx.st.AppPolicyRecordContext(context.Background(), OpsAccountID, "shop")
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// TestStaleGetMarksNothingSynced (Review C R2, ruling F1): a GET parks
// where it used to mark the row synced, holding a pending row and a bucket
// that carries its payload. A re-sign of the same revision then settles
// the state itself, records fresh signed bytes and fails its put. The
// released GET marks nothing: the newer bytes stay pending, so the pass
// keeps the app a candidate and never reports a renewal the bucket lacks.
func TestStaleGetMarksNothingSynced(t *testing.T) {
	fx, token, bucket := pzrPutLandedMarkFailed(t, "code-pzr-stale-get")
	_, landed, _ := przBucket(t, fx)

	release := pzrParkedObserve(t, fx, token)
	bucket.set(true, false)
	przPass(fx)
	bucket.set(false, false)
	resigned := pzrRow(t, fx)
	if !resigned.Pending || bytes.Equal(resigned.Wire, landed) {
		t.Fatalf("after the re-sign whose put failed: row pending %v, new bytes %v; want the newer bytes pending",
			resigned.Pending, !bytes.Equal(resigned.Wire, landed))
	}
	przWant(t, "the pass settled the landed put", pzRead(t, fx), psStatePublished, 1, time.Time{}, true)

	release()
	row := pzrRow(t, fx)
	if !row.Pending || !bytes.Equal(row.Wire, resigned.Wire) || row.SyncedETag != resigned.SyncedETag {
		t.Fatalf("after the stale GET: row pending %v, etag %q; want the re-sign's bytes still pending at etag %q",
			row.Pending, row.SyncedETag, resigned.SyncedETag)
	}
	if _, now, _ := przBucket(t, fx); !bytes.Equal(now, landed) {
		t.Fatal("the bucket changed; the put was to fail")
	}
	przWant(t, "after the stale GET", pzRead(t, fx), psStatePublished, 1, time.Time{}, true)
}

// TestGetLeavesALandedPutToThePass (ruling F1, replacing round 1's
// TestGetSettlesALandedPutAndMarksItSynced): the door's put landed and its
// synced mark failed. A GET finds the bucket carrying the recorded
// revision's payload and settles nothing: the state stays owed and the row
// pending. The next pass settles it, under the policy lock: the row marked
// synced, then the state.
func TestGetLeavesALandedPutToThePass(t *testing.T) {
	fx, token, _ := pzrPutLandedMarkFailed(t, "code-pzr-landed")
	if v := pzGet(t, fx, token).ProcessSizePublication; v == nil || v.State != string(psStateOwed) || v.Revision != 1 {
		t.Fatalf("GET publication = %+v; want owed at 1", v)
	}
	przWant(t, "after the GET", pzRead(t, fx), psStateOwed, 1, time.Time{}, false)
	if row := pzrRow(t, fx); !row.Pending {
		t.Fatalf("the GET marked the row synced: %+v", row)
	}
	przPass(fx)
	przWant(t, "the pass", pzRead(t, fx), psStatePublished, 1, time.Time{}, true)
	if row := pzrRow(t, fx); row.Pending || row.Revision != 1 {
		t.Fatalf("the row after the pass = %+v; want revision 1 synced", row)
	}
}

// ---- F2: one durable "process sizes tracked" marker -----------------------

// pzrTablesAway makes every read of each table fail until the returned
// function puts them back: a console database that cannot answer them.
func pzrTablesAway(t *testing.T, fx *consoleFixture, tables ...string) func() {
	t.Helper()
	for _, table := range tables {
		if _, err := fx.st.db.Exec(`ALTER TABLE ` + table + ` RENAME TO pzr_away_` + table); err != nil {
			t.Fatal(err)
		}
	}
	var once sync.Once
	back := func() {
		once.Do(func() {
			for _, table := range tables {
				if _, err := fx.st.db.Exec(`ALTER TABLE pzr_away_` + table + ` RENAME TO ` + table); err != nil {
					t.Error(err)
				}
			}
		})
	}
	t.Cleanup(back)
	return back
}

// pzrPolicyAudits is how many policy audit rows shop has, of any kind.
func pzrPolicyAudits(t *testing.T, fx *consoleFixture) int {
	t.Helper()
	var n int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM audit WHERE account_id = ? AND app = 'shop' AND action = ?`,
		OpsAccountID, policyAuditAction).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// pzrPass runs one re-sign pass and fails if it reports a failed job.
func pzrPass(t *testing.T, fx *consoleFixture, what string) {
	t.Helper()
	ctx, run := jobCtx()
	fx.srv.resignAppPolicies(ctx)
	if run.err != nil {
		t.Fatalf("%s: the pass failed: %v", what, run.err)
	}
}

// TestNeverSizedAppRenewsWithTheSizeTablesUnreadable (Review D R2 #1,
// ruling F2): an app that has never had a process size is untracked, so
// its policy PUT and its re-sign read neither the wanted table nor the
// publication state. With both unreadable it is written and renewed as
// before #1743.
func TestNeverSizedAppRenewsWithTheSizeTablesUnreadable(t *testing.T) {
	fx, token, _ := przWorld(t, "code-pzr-never")
	code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"default_size":"standard"}`, policyCreate)
	if code != http.StatusOK {
		t.Fatalf("the first PUT = %d %s", code, out)
	}
	pzrPass(t, fx, "the start pass")
	back := pzrTablesAway(t, fx, "app_process_size_publication", "app_process_sizes")
	_, _, etag := przBucket(t, fx)
	code, _, out = policyReq(t, fx, http.MethodPut, "shop", token, `{"egress_allow":["10.0.5.20"]}`, policyIfMatch(etag))
	if code != http.StatusOK {
		t.Fatalf("the PUT with the size tables unreadable = %d %s; want 200", code, out)
	}
	written, _, _ := przBucket(t, fx)
	pzrPass(t, fx, "the pass with the size tables unreadable")
	renewed, _, _ := przBucket(t, fx)
	if written.Revision != 2 || renewed.Revision != 2 || !renewed.SignedAt.After(written.SignedAt) {
		t.Fatalf("the PUT wrote revision %d signed %s; the pass left revision %d signed %s; want 2 renewed",
			written.Revision, written.SignedAt, renewed.Revision, renewed.SignedAt)
	}
	if v := pzGet(t, fx, token); v.ProcessSizePublication != nil || len(v.WantedProcessSizes) != 0 {
		t.Fatalf("the GET with the size tables unreadable: %+v", v)
	}
	back()
	if row := pzrRow(t, fx); row.Pending || row.ProcessSizesTracked {
		t.Fatalf("the row = %+v; want synced and untracked", row)
	}
}

// TestPutAfterAnUnpublishedClearFailsClosed (Review D R2 #1, ruling F2):
// a clear is recorded and its publication fails, so the wanted table and
// the recorded policy are both empty while the bucket still carries the
// size. The app stays tracked, so a policy PUT with the publication state
// unreadable is refused and records nothing.
func TestPutAfterAnUnpublishedClearFailsClosed(t *testing.T) {
	fx, token, bucket := przPublished(t, "code-pzr-clear")
	bucket.set(true, false)
	code, out := pzDoor(t, fx, token, "sidekiq", "")
	fsWant(t, "a clear whose publish fails", code, out, http.StatusBadGateway, policyUnpublishedMsg)
	bucket.set(false, false)
	before, audits := pzRead(t, fx), pzrPolicyAudits(t, fx)
	if before.revision != 2 || len(before.table) != 0 || !maps.Equal(before.published, przSidekiq) {
		t.Fatalf("the world: %+v", before)
	}
	_, _, etag := przBucket(t, fx)
	back := pzrTablesAway(t, fx, "app_process_size_publication")
	code, _, out2 := policyReq(t, fx, http.MethodPut, "shop", token, `{"egress_allow":["10.0.5.20"]}`, policyIfMatch(etag))
	back()
	fsWant(t, "a PUT after an unpublished clear, the state unreadable", code, out2, http.StatusServiceUnavailable, policyRecordFailedMsg)
	after := pzRead(t, fx)
	if after.revision != 2 || !maps.Equal(after.published, przSidekiq) || !psSame(after.pub, before.pub) || pzrPolicyAudits(t, fx) != audits {
		t.Fatalf("the refused PUT recorded something: %+v (audits %d -> %d); was %+v", after, audits, pzrPolicyAudits(t, fx), before)
	}
}

// TestAdoptingASizedPolicySetsTheMarker (ruling F2): the console's
// database is from before the set, and the bucket holds a policy with
// sidekiq=12g. The pass adopts it; the adoption marks the app tracked in
// its own write, so the marker stands even when the repair after it
// fails. Adopting a policy with no process size marks nothing.
func TestAdoptingASizedPolicySetsTheMarker(t *testing.T) {
	t.Run("with process sizes", func(t *testing.T) {
		fx, _, _ := przWorld(t, "code-pzr-adopt")
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard", ProcessSizes: maps.Clone(przSidekiq)})
		// The repair's revision is an update; the adoption is an insert.
		drop := przTrigger(t, fx, "pzr_no_repair", "BEFORE UPDATE OF revision ON app_policy_revisions")
		przPass(fx)
		drop()
		if row := pzrRow(t, fx); row.Revision != 1 || !row.ProcessSizesTracked {
			t.Fatalf("after the adoption: row revision %d, tracked %v; want 1, tracked", row.Revision, row.ProcessSizesTracked)
		}
		przPass(fx)
		st := pzRead(t, fx)
		if row := pzrRow(t, fx); st.revision != 2 || st.pub.State != psStateRemoved || len(st.published) != 0 || !row.ProcessSizesTracked {
			t.Fatalf("after the repair: %+v, tracked %v", st, row.ProcessSizesTracked)
		}
	})
	t.Run("without", func(t *testing.T) {
		fx, _, _ := przWorld(t, "code-pzr-adopt-plain")
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard"})
		pzrPass(t, fx, "the adoption")
		if row := pzrRow(t, fx); row.Revision != 1 || row.ProcessSizesTracked {
			t.Fatalf("after the adoption: row revision %d, tracked %v; want 1, untracked", row.Revision, row.ProcessSizesTracked)
		}
	})
}

// TestAClearKeepsTheMarker (ruling F2): the first set marks the app
// tracked in its transaction; clearing its only size, and the passes
// after, leave it tracked.
func TestAClearKeepsTheMarker(t *testing.T) {
	fx, token, _ := przWorld(t, "code-pzr-keep")
	if row := pzrRow(t, fx); row.ProcessSizesTracked {
		t.Fatal("a never-sized app is tracked")
	}
	pzDoorOK(t, fx, token, "sidekiq", "12g")
	if row := pzrRow(t, fx); !row.ProcessSizesTracked {
		t.Fatal("the first set did not mark the app tracked")
	}
	pzDoorOK(t, fx, token, "sidekiq", "")
	przPass(fx)
	przPass(fx)
	if row := pzrRow(t, fx); !row.ProcessSizesTracked {
		t.Fatal("the clear or the passes after it unmarked the app")
	}
}

// TestRecreatedAppStartsUntracked (ruling F2): the marker belongs to the
// app's lifetime. Purged and created again, shop is untracked, and its
// PUT and re-sign read neither size table.
func TestRecreatedAppStartsUntracked(t *testing.T) {
	fx, token, _ := przPublished(t, "code-pzr-recreated")
	if err := fx.rel.Delete(context.Background(), apppolicy.Key(fx.sqid, "shop")); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.TrashAppRow(OpsAccountID, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(OpsAccountID, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if row := pzrRow(t, fx); row.ProcessSizesTracked {
		t.Fatal("the recreated app is tracked")
	}
	back := pzrTablesAway(t, fx, "app_process_size_publication", "app_process_sizes")
	defer back()
	code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"default_size":"standard"}`, policyCreate)
	if code != http.StatusOK {
		t.Fatalf("the recreated app's PUT with the size tables unreadable = %d %s", code, out)
	}
	pzrPass(t, fx, "the recreated app's pass")
	if p, _, _ := przBucket(t, fx); p.Revision != 2 || len(p.ProcessSizes) != 0 {
		t.Fatalf("the recreated app's policy = %+v; want revision 2 with no process size", p)
	}
}

// ---- F3: the door refuses while the bucket is ahead -------------------------

// pzrBucketAheadAt7 is przPublished moved on to the Review D R2 world:
// sidekiq=12g recorded and published at revision 7 (six writes by an older
// console on the same database that kept the size), then the bucket alone
// at a verified revision 8 with the same content.
func pzrBucketAheadAt7(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx, token, _ := przPublished(t, code)
	for range 6 {
		przOlderWrite(t, fx, func(p *apppolicy.Policy) { p.ProcessSizes = maps.Clone(przSidekiq) })
	}
	if ahead := pzfBucketAhead(t, fx); ahead != 8 {
		t.Fatalf("the bucket is at %d; want 8", ahead)
	}
	if row := pzrRow(t, fx); row.Revision != 7 {
		t.Fatalf("the database is at %d; want 7", row.Revision)
	}
	return fx, token
}

// pzrUnchanged fails unless shop's recorded row, table, publication state
// and audit rows are what before and audits were.
func pzrUnchanged(t *testing.T, fx *consoleFixture, what string, row AppPolicyRow, before pzState, audits int) {
	t.Helper()
	now := pzrRow(t, fx)
	if now.Revision != row.Revision || !bytes.Equal(now.Wire, row.Wire) || now.SyncedETag != row.SyncedETag || now.Pending != row.Pending {
		t.Fatalf("%s changed the recorded policy: revision %d etag %q pending %v; was revision %d etag %q pending %v",
			what, now.Revision, now.SyncedETag, now.Pending, row.Revision, row.SyncedETag, row.Pending)
	}
	after := pzRead(t, fx)
	if !maps.Equal(after.table, before.table) || !psSame(after.pub, before.pub) || pzrPolicyAudits(t, fx) != audits ||
		!maps.Equal(after.published, before.published) {
		t.Fatalf("%s wrote something: %+v; was %+v", what, after, before)
	}
}

// TestDoorRefusesWhileTheBucketIsAhead (Review D R2 P1-2, ruling F3): with
// the database at revision 7 and a verified bucket at 8, the door adopts
// nothing on any branch. It answers PZ-59, run the same command again,
// and writes no row. The next re-sign adopts 8, and the same command then
// succeeds.
func TestDoorRefusesWhileTheBucketIsAhead(t *testing.T) {
	for _, c := range []struct {
		name, code, worker, size string
		revision                 uint64
		table                    map[string]string
	}{
		// The size is in the table already: the idempotent retry, which
		// used to adopt 8 before a read that could still refuse.
		{"the idempotent retry", "code-pzr-ahead-retry", "sidekiq", "12g", 8, przSidekiq},
		// A change: the revision after the adopted one.
		{"a change", "code-pzr-ahead-change", "mail-jobs", "8g", 9, map[string]string{"sidekiq": "12g", "mail-jobs": "8g"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, token := pzrBucketAheadAt7(t, c.code)
			row, before, audits := pzrRow(t, fx), pzRead(t, fx), pzrPolicyAudits(t, fx)
			code, out := pzDoor(t, fx, token, c.worker, c.size)
			fsWant(t, "the door with the bucket ahead", code, out, http.StatusConflict, pzFill(processSizeMovedMsg, "{app}", "shop"))
			pzrUnchanged(t, fx, "the refusal", row, before, audits)

			pzrPass(t, fx, "the pass that adopts")
			if row := pzrRow(t, fx); row.Revision != 8 {
				t.Fatalf("after the pass: the database is at %d; want 8", row.Revision)
			}
			pzDoorOK(t, fx, token, c.worker, c.size)
			st := pzRead(t, fx)
			if st.revision != c.revision || !maps.Equal(st.table, c.table) || !maps.Equal(st.published, c.table) || st.pub.State != psStatePublished {
				t.Fatalf("the same command again: %+v; want revision %d publishing %v", st, c.revision, c.table)
			}
		})
	}
}

// ---- F2, the create path ----------------------------------------------------

// pzrCreated creates shop-c on a one-box fleet with shop unsized, and
// returns its stored record as JSON with its creation time and asset
// generation zeroed. away
// names the size tables made unreadable for the create.
func pzrCreated(t *testing.T, code string, away ...string) []byte {
	t.Helper()
	fx, token, _ := pzCreateWorld(t, code, false, "pi-1")
	back := pzrTablesAway(t, fx, away...)
	code2, out := createShop(t, fx, token, `{"host":"shop-c.example.com"}`)
	back()
	if code2 != http.StatusCreated {
		t.Fatalf("the unsized create with %v unreadable = %d %s", away, code2, out)
	}
	rec, _ := storedShop(t, fx, "shop-c.example.com")
	// The creation time and the asset generation differ on every create.
	rec.CreatedAt, rec.AssetGen = time.Time{}, ""
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestUntrackedCreateReadsNoSizeTable (ruling F2): an app that has never
// had a process size is untracked, so its create reads neither size table.
// With both unreadable it persists the same record as with both readable.
func TestUntrackedCreateReadsNoSizeTable(t *testing.T) {
	want := pzrCreated(t, "code-pzr-create-plain")
	got := pzrCreated(t, "code-pzr-create-away", "app_process_sizes", "app_process_size_publication")
	if !bytes.Equal(got, want) {
		t.Fatalf("the create with the size tables unreadable stored\n%s\nwant\n%s", got, want)
	}
}

// TestTrackedCreateFailsClosed (ruling F2): a tracked app's create keeps
// its checks. With the wanted table unreadable, a sized private create is
// refused before anything is provisioned: no record, no bucket, no store.
func TestTrackedCreateFailsClosed(t *testing.T) {
	fx, token, reg := pzCreateWorld(t, "code-pzr-create-tracked", true, "pi-1")
	fake := pzfPrivateShop(t, fx, reg)
	back := pzrTablesAway(t, fx, "app_process_sizes")
	code, out := createShop(t, fx, token, `{"host":"shop-c.example.com"}`)
	back()
	fsWant(t, "a tracked create with the wanted table unreadable", code, out, http.StatusServiceUnavailable, policyReadFailedMsg)
	noShopRecord(t, fx, "shop-c.example.com")
	pzfNoStore(t, fx, fake, "shop-c")
}
