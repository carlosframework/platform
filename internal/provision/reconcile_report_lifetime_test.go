package provision

import (
	"encoding/json"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The completeness report under a lifetime judge, over a record view
// snapshot (self-serve moves plan 1 with the edge asset cache's report).

// judgedPass runs one reported, judged pass over st.
func (x reportScene) judgedPass(t *testing.T, st release.Store) ReconcileReport {
	t.Helper()
	rep := ReconcileReport{}
	cfg := x.cfg
	cfg.Judge = NewLifetimeJudge()
	cfg.Report = &rep
	if err := Reconcile(ctx, st, x.reg, cfg); err != nil {
		t.Fatal(err)
	}
	return rep
}

// migrateRecord gives host's record incarnation 1 beside a live slot, as
// the console's migration does, written past any change index.
func (x reportScene) migrateRecord(t *testing.T, app, host string) {
	t.Helper()
	raw, _, err := x.s.Get(ctx, x.key(app, host))
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	body["incarnation"] = 1
	migrated, _ := json.Marshal(body)
	putReplace(t, x.s, x.key(app, host), migrated)
	judgePut(t, x.s, HostIncarnationKey(host), HostIncarnation{Account: x.sqid, App: app, Incarnation: 1, State: SlotLive})
}

// A record deleted, snapshotted absent, then recreated in the bucket with a
// new asset generation: the row is kept by the fresh own-key observation but
// not converged from the record, so shop is not complete, however healthy
// its sibling.
func TestJudgedReportOmitsTheAppOfARowKeptForARecreatedRecord(t *testing.T) {
	x := newReportScene(t, false)
	const host = "a.shop.example.com"
	if err := DeleteRecord(ctx, x.s, x.sqid, "shop", host); err != nil {
		t.Fatal(err)
	}
	sn := completeSnapshot(t, NewRecordView(x.s, release.NewChangeWatch(x.s)))
	again := reportRecord(x.sqid, "shop", "a")
	again.AssetGen = "fedcba9876543210"
	if err := CreateRecord(ctx, x.s, again); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		rep := x.judgedPass(t, sn.Store(x.s))
		mustGet(t, x.reg, host) // kept: the bucket holds a valid record
		if rep.Complete[x.shop()] {
			t.Fatalf("pass %d: shop is complete with a kept row its record did not converge: %v", i, rep.Complete)
		}
		if !rep.Complete[x.notes()] {
			t.Fatalf("pass %d: notes is not complete: %v", i, rep.Complete)
		}
	}
}

// A leftover record beside a retired slot is stale in the snapshot and in
// the bucket: a confirmed retirement. Its row goes, and the sibling's app is
// complete on this pass and on every later one.
func TestJudgedReportCountsAConfirmedStaleLeftoverAsApplied(t *testing.T) {
	x := newReportScene(t, false)
	const host = "a.shop.example.com"
	judgePut(t, x.s, HostIncarnationKey(host), HostIncarnation{Account: x.sqid, App: "shop", Incarnation: 1, State: SlotRetired})
	v := NewRecordView(x.s, release.NewChangeWatch(x.s))
	for i := 0; i < 2; i++ {
		if err := v.Rebuild(ctx); err != nil {
			t.Fatal(err)
		}
		rep := x.judgedPass(t, v.Snapshot().Store(x.s))
		if rt, _ := x.reg.Get(host); rt != nil {
			t.Fatalf("pass %d: the stale record's row was kept: %+v", i, rt)
		}
		if !rep.Complete[x.shop()] || !rep.Complete[x.notes()] {
			t.Fatalf("pass %d: Complete = %v, want shop and notes", i, rep.Complete)
		}
	}
}

// A body the snapshot holds stale because the bucket migrated it after the
// snapshot was taken is a record this pass did not apply: shop is not
// complete, and the row stays.
func TestJudgedReportOmitsTheAppOfASnapshotStaleMigratedRecord(t *testing.T) {
	x := newReportScene(t, false)
	const host = "a.shop.example.com"
	judgePut(t, x.s, HostIncarnationKey(host), HostIncarnation{Account: x.sqid, App: "shop", Incarnation: 1, State: SlotRetired})
	sn := completeSnapshot(t, NewRecordView(x.s, release.NewChangeWatch(x.s)))
	x.migrateRecord(t, "shop", host)
	rep := x.judgedPass(t, sn.Store(x.s))
	mustGet(t, x.reg, host)
	if rep.Complete[x.shop()] {
		t.Fatalf("shop is complete with its migrated record unapplied: %v", rep.Complete)
	}
	if !rep.Complete[x.notes()] {
		t.Fatalf("notes is not complete: %v", rep.Complete)
	}
}

// recordGets counts the store's Gets of key since the last reset.
func (x reportScene) recordGets(key string) int {
	n := 0
	for _, c := range x.s.got() {
		if c == "Get "+key {
			n++
		}
	}
	return n
}

// The report's retirement confirmation is cached per snapshot (merge review
// 4): a persistent leftover beside a retired slot costs its bucket re-judge
// on the first pass of a snapshot generation and no record GET after; a slot
// change, a write by this box and a rebuild each start it again.
func TestJudgedReportCachesARetirementConfirmationPerSnapshot(t *testing.T) {
	x := newReportScene(t, false)
	const host = "a.shop.example.com"
	key := x.key("shop", host)
	slotKey := HostIncarnationKey(host)
	judgePut(t, x.s, slotKey, HostIncarnation{Account: x.sqid, App: "shop", Incarnation: 1, State: SlotRetired})
	v := NewRecordView(x.s, release.NewChangeWatch(x.s))
	if err := v.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	sn := v.Snapshot()
	pass := func(i int, wantGets bool) {
		t.Helper()
		x.s.reset()
		rep := x.judgedPass(t, sn.Store(x.s))
		if !rep.Complete[x.shop()] {
			t.Fatalf("pass %d: shop is not complete beside a confirmed leftover: %v", i, rep.Complete)
		}
		if got := x.recordGets(key); (got > 0) != wantGets {
			t.Fatalf("pass %d: %d record GET(s) of the leftover, want any: %v", i, got, wantGets)
		}
	}
	pass(1, true) // the re-judge (and the bucket rescan that removes the row)
	if n := sn.retired.len(); n != 1 {
		t.Fatalf("cached confirmations = %d, want 1", n)
	}
	pass(2, false)
	pass(3, false)

	// A slot change (still retired, a new version) invalidates the entry.
	judgePut(t, x.s, slotKey, HostIncarnation{Account: x.sqid, App: "shop", Incarnation: 2, State: SlotRetired})
	pass(4, true)
	pass(5, false)

	// A write by this box through the snapshot's store drops it.
	st := sn.Store(x.s)
	raw, etag, err := x.s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(ctx, key, raw, etag); err != nil {
		t.Fatal(err)
	}
	if n := sn.retired.len(); n != 0 {
		t.Fatalf("cached confirmations after a write = %d, want 0", n)
	}
	pass(6, true)

	// A rebuild replaces the snapshot, and the new one starts empty.
	if err := v.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	if v.Snapshot() == sn {
		t.Fatal("fixture: the rebuild kept the snapshot")
	}
	sn = v.Snapshot()
	if n := sn.retired.len(); n != 0 {
		t.Fatalf("a rebuilt snapshot holds %d confirmation(s), want 0", n)
	}
	pass(7, true)
	pass(8, false)
}

// Under a live slot no confirmation is cached, whatever the bucket answers:
// the one fresh judgment per snapshot generation is the pass's answer, and
// later passes of the same snapshot report the app incomplete without a
// record GET. A slot change judges again (merge review 5).
func TestJudgedReportJudgesALiveSlotAnswerOncePerSnapshot(t *testing.T) {
	t.Run("confirmed stale beside a live slot", func(t *testing.T) {
		x := newReportScene(t, false)
		const host = "a.shop.example.com"
		key := x.key("shop", host)
		slotKey := HostIncarnationKey(host)
		judgePut(t, x.s, slotKey, HostIncarnation{Account: x.sqid, App: "shop", Incarnation: 1, State: SlotLive})
		sn := completeSnapshot(t, NewRecordView(x.s, release.NewChangeWatch(x.s)))
		pass := func(i int, wantGets, wantComplete bool) {
			t.Helper()
			x.s.reset()
			rep := x.judgedPass(t, sn.Store(x.s))
			if rep.Complete[x.shop()] != wantComplete {
				t.Fatalf("pass %d: shop complete %v, want %v: %v", i, rep.Complete[x.shop()], wantComplete, rep.Complete)
			}
			if got := x.recordGets(key); (got > 0) != wantGets {
				t.Fatalf("pass %d: %d record GET(s) of the leftover, want any: %v", i, got, wantGets)
			}
			if n := sn.retired.confirmedLen(); n != 0 {
				t.Fatalf("pass %d: %d confirmation(s) cached under a live slot", i, n)
			}
		}
		pass(1, true, true) // the one fresh judgment: confirmed stale
		pass(2, false, false)
		pass(3, false, false)
		judgePut(t, x.s, slotKey, HostIncarnation{Account: x.sqid, App: "shop", Incarnation: 2, State: SlotLive})
		pass(4, true, true)
		pass(5, false, false)
	})
	t.Run("valid on the bucket", func(t *testing.T) {
		x := newReportScene(t, false)
		const host = "a.shop.example.com"
		judgePut(t, x.s, HostIncarnationKey(host), HostIncarnation{Account: x.sqid, App: "shop", Incarnation: 1, State: SlotRetired})
		sn := completeSnapshot(t, NewRecordView(x.s, release.NewChangeWatch(x.s)))
		x.migrateRecord(t, "shop", host)
		for i := 0; i < 3; i++ {
			x.s.reset()
			rep := x.judgedPass(t, sn.Store(x.s))
			if rep.Complete[x.shop()] {
				t.Fatalf("pass %d: shop is complete with its migrated record unapplied: %v", i, rep.Complete)
			}
			// The report's re-judge runs once; the removal phase's own
			// fresh observation of the row's key still reads it each pass.
			if n := sn.retired.confirmedLen(); n != 0 {
				t.Fatalf("pass %d: %d confirmation(s) cached for a valid record", i, n)
			}
			if n := sn.retired.incompleteLen(); n != 1 {
				t.Fatalf("pass %d: %d incomplete answer(s) cached, want 1", i, n)
			}
		}
	})
}
