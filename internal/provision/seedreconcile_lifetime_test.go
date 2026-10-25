package provision

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// A journal row at swapped decides by its own record (seedreconcile.go). A
// record its slot no longer vouches for is gone to the journal's rules,
// which roll the import back; it never opens the gate or redoes the swap's
// record CAS. A record whose lifetime cannot be judged leaves the import
// alone, as an unreadable record does today.
func TestImportJournalIgnoresAStaleRecord(t *testing.T) {
	for _, state := range []string{seeds.StateCommitted, seeds.StateReady} {
		t.Run("stale "+state, func(t *testing.T) {
			x := journaledImport(t, state)
			x.cfg.Judge = NewLifetimeJudge()
			// The fieldless record beside a retired slot: an old console's
			// late write after the lifetime ended.
			judgePut(t, x.s, HostIncarnationKey(x.rec.Host), HostIncarnation{Account: x.rec.Account, App: x.rec.App, Incarnation: 1, State: SlotRetired})
			b := x.box(t)
			before, _ := GetRecord(ctx, x.s, x.rec.Account, x.rec.App, x.rec.Host)
			if err := Reconcile(ctx, x.s, x.reg, x.cfg); err != nil {
				t.Fatal(err)
			}
			// No swap replay and no commit: the record is exactly as it was
			// (a committed import would have had its gate cleared and the
			// journal dropped, a ready one its record CAS redone to swapped).
			after, _ := GetRecord(ctx, x.s, x.rec.Account, x.rec.App, x.rec.Host)
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("record changed: %+v -> %+v", before, after)
			}
			// The journal's rule for a record that is gone: the rollback.
			x.rolledBack(t, b, true)
		})
	}
	t.Run("without a judge the committed import commits as today", func(t *testing.T) {
		x := journaledImport(t, seeds.StateCommitted)
		judgePut(t, x.s, HostIncarnationKey(x.rec.Host), HostIncarnation{Account: x.rec.Account, App: x.rec.App, Incarnation: 1, State: SlotRetired})
		if err := Reconcile(ctx, x.s, x.reg, x.cfg); err != nil {
			t.Fatal(err)
		}
		if j, _ := x.reg.ImportJournal(x.rec.Host); j != nil {
			t.Fatalf("journal = %+v, want it dropped by the commit", j)
		}
		if got := mustGet(t, x.reg, x.rec.Host); got.ImportGate != "" {
			t.Fatalf("gate = %q, want it cleared", got.ImportGate)
		}
	})
	t.Run("an unreadable observation leaves the import alone", func(t *testing.T) {
		x := journaledImport(t, seeds.StateCommitted)
		x.cfg.Judge = NewLifetimeJudge()
		judgePut(t, x.s, HostIncarnationKey(x.rec.Host), map[string]any{"incarnation": 0})
		b := x.box(t)
		if err := Reconcile(ctx, x.s, x.reg, x.cfg); err != nil {
			t.Fatal(err)
		}
		x.untouched(t)
		if len(b.steps) != 0 {
			t.Fatalf("a rollback started: %q", b.steps)
		}
	})
	t.Run("the cleanup's re-read is judged", func(t *testing.T) {
		// A rollback already under way meets the stale record at its
		// cleanup step: the record is gone to it, so step 8 marks nothing.
		x := journaledImport(t, seeds.StateAborted)
		x.cfg.Judge = NewLifetimeJudge()
		judgePut(t, x.s, HostIncarnationKey(x.rec.Host), HostIncarnation{Account: x.rec.Account, App: x.rec.App, Incarnation: 1, State: SlotRetired})
		b := x.box(t)
		before, _ := GetRecord(ctx, x.s, x.rec.Account, x.rec.App, x.rec.Host)
		if err := Reconcile(ctx, x.s, x.reg, x.cfg); err != nil {
			t.Fatal(err)
		}
		x.rolledBack(t, b, true)
		after, _ := GetRecord(ctx, x.s, x.rec.Account, x.rec.App, x.rec.Host)
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("a stale record was marked rolled back: %+v -> %+v", before, after)
		}
	})
}

// A record migrated after the record view's snapshot was taken, by a write
// whose index bump never landed: the snapshot holds the fieldless body, the
// bucket the migrated one beside its live incarnation-1 slot. Over the
// snapshot the old body reads stale, so the pass's scan drops it, but the
// journal decides by the bucket: a committed import commits, a swapped one
// is left to the loop, and neither is rolled back.
func TestImportJournalJudgesTheBucketNotTheSnapshot(t *testing.T) {
	migrate := func(t *testing.T, x journaled) {
		t.Helper()
		key := RecordKey(x.rec.Account, x.rec.App, x.rec.Host)
		raw, etag, err := x.s.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		body["incarnation"] = 1
		migrated, _ := json.Marshal(body)
		if _, err := x.s.Put(ctx, key, migrated, etag); err != nil {
			t.Fatal(err)
		}
		judgePut(t, x.s, HostIncarnationKey(x.rec.Host), HostIncarnation{Account: x.rec.Account, App: x.rec.App, Incarnation: 1, State: SlotLive})
	}
	snapshot := func(t *testing.T, x journaled) release.Store {
		t.Helper()
		v := NewRecordView(x.s, release.NewChangeWatch(x.s))
		if err := v.Rebuild(ctx); err != nil {
			t.Fatal(err)
		}
		return v.Snapshot().Store(x.s)
	}
	t.Run("a committed import commits", func(t *testing.T) {
		x := journaledImport(t, seeds.StateCommitted)
		x.cfg.Judge = NewLifetimeJudge()
		b := x.box(t)
		snap := snapshot(t, x)
		migrate(t, x)
		if err := Reconcile(ctx, snap, x.reg, x.cfg); err != nil {
			t.Fatal(err)
		}
		if len(b.steps) != 0 || !b.local || !b.replica {
			t.Fatalf("a valid import was rolled back: steps %q local %v replica %v", b.steps, b.local, b.replica)
		}
		if j, _ := x.reg.ImportJournal(x.rec.Host); j != nil {
			t.Fatalf("journal = %+v, want it dropped by the commit", j)
		}
		if got := mustGet(t, x.reg, x.rec.Host); got.ImportGate != "" {
			t.Fatalf("gate = %q, want it cleared", got.ImportGate)
		}
	})
	t.Run("a swapped import is left to the loop", func(t *testing.T) {
		x := journaledImport(t, seeds.StateSwapped)
		x.cfg.Judge = NewLifetimeJudge()
		b := x.box(t)
		snap := snapshot(t, x)
		migrate(t, x)
		if err := Reconcile(ctx, snap, x.reg, x.cfg); err != nil {
			t.Fatal(err)
		}
		if len(b.steps) != 0 || !b.local || !b.replica {
			t.Fatalf("a valid import was rolled back: steps %q local %v replica %v", b.steps, b.local, b.replica)
		}
		if j, _ := x.reg.ImportJournal(x.rec.Host); j == nil {
			t.Fatal("the journal row is gone")
		}
	})
}
