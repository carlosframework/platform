package console

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// psStoreNow is a whole second, which is what the store keeps.
var psStoreNow = time.Unix(1_800_000_000, 0)

// psInTx runs fn in a transaction of its own and commits when it succeeds.
func psInTx(t *testing.T, st *Store, fn func(tx *sql.Tx) error) error {
	t.Helper()
	tx, err := st.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func mustSetProcessSize(t *testing.T, st *Store, lifetime, process, size string) {
	t.Helper()
	if err := psInTx(t, st, func(tx *sql.Tx) error {
		if err := setAppProcessSizeTx(context.Background(), tx, lifetime, process, size, "owner@example.com", psStoreNow); err != nil || size == "" {
			return err
		}
		// The door's transaction marks the lifetime tracked with its first
		// set (ruling F2).
		return trackProcessSizesTx(context.Background(), tx, lifetime, psStoreNow)
	}); err != nil {
		t.Fatalf("set %s=%q: %v", process, size, err)
	}
}

// mustPublication stores p as the publication state of a lifetime that has
// none yet.
func mustPublication(t *testing.T, st *Store, lifetime string, p psPublication) {
	t.Helper()
	swapped, err := st.CompareAndSetProcessSizePublication(context.Background(), lifetime, psPublication{}, p)
	if err != nil || !swapped {
		t.Fatalf("store %+v = %v, %v", p, swapped, err)
	}
}

func publicationOf(t *testing.T, st *Store, lifetime string) psPublication {
	t.Helper()
	p, err := st.ProcessSizePublication(context.Background(), lifetime)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func processSizesOf(t *testing.T, st *Store, accountID int64, app string) (string, map[string]string) {
	t.Helper()
	lifetime, sizes, err := st.AppProcessSizes(context.Background(), accountID, app)
	if err != nil {
		t.Fatal(err)
	}
	return lifetime, sizes
}

// processSizeRows counts the rows of both lifetime tables for lifetime.
func processSizeRows(t *testing.T, st *Store, lifetime string) (sizes, publications int) {
	t.Helper()
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM app_process_sizes WHERE lifetime = ?`, lifetime).Scan(&sizes); err != nil {
		t.Fatal(err)
	}
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM app_process_size_publication WHERE lifetime = ?`, lifetime).Scan(&publications); err != nil {
		t.Fatal(err)
	}
	return sizes, publications
}

func TestProcessSizesRoundTrip(t *testing.T) {
	st, id, life := policyApp(t, "shop")
	if got, sizes := processSizesOf(t, st, id, "shop"); got != life || sizes != nil {
		t.Fatalf("a new app = %q, %v, want its lifetime and no sizes", got, sizes)
	}
	mustSetProcessSize(t, st, life, "sidekiq", "12g")
	mustSetProcessSize(t, st, life, "mail-jobs", "4g")
	mustSetProcessSize(t, st, life, "sidekiq", "8g") // a change replaces
	want := map[string]string{"sidekiq": "8g", "mail-jobs": "4g"}
	if got, sizes := processSizesOf(t, st, id, "shop"); got != life || !maps.Equal(sizes, want) {
		t.Fatalf("sizes = %q, %v, want %q, %v", got, sizes, life, want)
	}
	if err := psInTx(t, st, func(tx *sql.Tx) error {
		sizes, err := appProcessSizesTx(context.Background(), tx, life)
		if err == nil && !maps.Equal(sizes, want) {
			t.Errorf("inside a transaction: %v, want %v", sizes, want)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var by string
	var at int64
	if err := st.db.QueryRow(`SELECT set_by, set_at FROM app_process_sizes WHERE lifetime = ? AND process = 'sidekiq'`, life).Scan(&by, &at); err != nil {
		t.Fatal(err)
	}
	if by != "owner@example.com" || at != psStoreNow.Unix() {
		t.Fatalf("set by %q at %d", by, at)
	}

	// "" clears one process, and clearing one that has no size is fine.
	mustSetProcessSize(t, st, life, "sidekiq", "")
	mustSetProcessSize(t, st, life, "sidekiq", "")
	if _, sizes := processSizesOf(t, st, id, "shop"); !maps.Equal(sizes, map[string]string{"mail-jobs": "4g"}) {
		t.Fatalf("after a clear: %v", sizes)
	}

	// No app, and a trashed app, have no sizes to publish.
	if got, sizes := processSizesOf(t, st, id, "no-such-app"); got != "" || sizes != nil {
		t.Fatalf("an absent app = %q, %v", got, sizes)
	}
	if err := st.TrashAppRow(id, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, sizes := processSizesOf(t, st, id, "shop"); got != "" || sizes != nil {
		t.Fatalf("a trashed app = %q, %v", got, sizes)
	}
	// The rows wait for the restore.
	if err := st.RestoreAppRow(id, "shop"); err != nil {
		t.Fatal(err)
	}
	if got, sizes := processSizesOf(t, st, id, "shop"); got != life || !maps.Equal(sizes, map[string]string{"mail-jobs": "4g"}) {
		t.Fatalf("a restored app = %q, %v", got, sizes)
	}

	// A lifetime no app row names takes no size.
	for _, dead := range []string{"", "dead-lifetime"} {
		err := psInTx(t, st, func(tx *sql.Tx) error {
			return setAppProcessSizeTx(context.Background(), tx, dead, "sidekiq", "12g", "owner@example.com", psStoreNow)
		})
		if !errors.Is(err, errAppLifetimeNone) {
			t.Fatalf("a size for lifetime %q: %v, want errAppLifetimeNone", dead, err)
		}
	}
	if n, _ := processSizeRows(t, st, "dead-lifetime"); n != 0 {
		t.Fatal("a dead lifetime took a size")
	}
}

func TestProcessSizeApps(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	a, b := policyAccount(t, st), policyAccount(t, st)
	for _, c := range []struct {
		account int64
		app     string
	}{{a, "shop"}, {a, "plain"}, {b, "shop"}, {b, "trashed"}} {
		if _, err := st.CreateAppIn(c.account, c.app, "owner@example.com", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if refs, err := st.ProcessSizeApps(ctx); err != nil || len(refs) != 0 {
		t.Fatalf("with no process size: %v, %v", refs, err)
	}
	for _, c := range []struct {
		account int64
		app     string
	}{{a, "shop"}, {b, "shop"}, {b, "trashed"}} {
		life := mustLife(t, st, c.account, c.app).Lifetime
		mustSetProcessSize(t, st, life, "sidekiq", "12g")
		mustSetProcessSize(t, st, life, "mail-jobs", "4g")
	}
	// A trashed app still counts: a restore brings its sizes back.
	if err := st.TrashAppRow(b, "trashed", time.Now()); err != nil {
		t.Fatal(err)
	}
	sqid := func(id int64) string {
		acct, err := st.AccountByID(id)
		if err != nil || acct == nil {
			t.Fatalf("account %d: %v, %v", id, acct, err)
		}
		return acct.Sqid
	}
	want := []AppRef{{sqid(a), "shop"}, {sqid(b), "shop"}, {sqid(b), "trashed"}}
	slices.SortFunc(want, func(x, y AppRef) int {
		if x.Sqid != y.Sqid {
			if x.Sqid < y.Sqid {
				return -1
			}
			return 1
		}
		if x.App < y.App {
			return -1
		}
		return 1
	})
	refs, err := st.ProcessSizeApps(ctx)
	if err != nil || !slices.Equal(refs, want) {
		t.Fatalf("ProcessSizeApps = %v, %v, want %v", refs, err, want)
	}
	// Clearing every size of an app takes it off the list.
	life := mustLife(t, st, a, "shop").Lifetime
	mustSetProcessSize(t, st, life, "sidekiq", "")
	mustSetProcessSize(t, st, life, "mail-jobs", "")
	refs, err = st.ProcessSizeApps(ctx)
	if err != nil || slices.Contains(refs, AppRef{sqid(a), "shop"}) || len(refs) != 2 {
		t.Fatalf("after clearing: %v, %v", refs, err)
	}
}

func TestProcessSizePublicationRoundTrip(t *testing.T) {
	st, _, life := policyApp(t, "shop")
	if p := publicationOf(t, st, life); !psEqual(p, psPublication{}) {
		t.Fatalf("no row = %+v, want none", p)
	}
	full := psPublication{State: psStateRemoved, Revision: 9, DetectedAt: psStoreNow, ConfirmedAt: psStoreNow.Add(time.Minute),
		Missing: []string{"mail-jobs"}, Removed: []string{"sidekiq=12g", "worker=4g"}}
	mustPublication(t, st, life, full)
	if p := publicationOf(t, st, life); !psEqual(p, full) {
		t.Fatalf("read back %+v, want %+v", p, full)
	}
	absent := psPublication{State: psStateOwed, Absent: true}
	if swapped, err := st.CompareAndSetProcessSizePublication(context.Background(), life, full, absent); err != nil || !swapped {
		t.Fatalf("swap = %v, %v", swapped, err)
	}
	if p := publicationOf(t, st, life); !psEqual(p, absent) || p.Missing != nil || p.Removed != nil {
		t.Fatalf("read back %+v, want %+v", p, absent)
	}
	// Inside a transaction too.
	if err := psInTx(t, st, func(tx *sql.Tx) error {
		p, err := processSizePublicationTx(context.Background(), tx, life)
		if err == nil && !psEqual(p, absent) {
			t.Errorf("inside a transaction: %+v", p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A state this build does not know is refused when read and when
	// written, never guessed at.
	if _, err := st.CompareAndSetProcessSizePublication(context.Background(), life, absent, psPublication{State: "half-published"}); err == nil {
		t.Fatal("an unknown state was written")
	}
	if _, err := st.db.Exec(`UPDATE app_process_size_publication SET state = 'half-published' WHERE lifetime = ?`, life); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ProcessSizePublication(context.Background(), life); err == nil {
		t.Fatal("an unknown stored state was read as a state")
	}
}

// Every write of the state is a compare-and-set on the stored state and
// revision: one whose `was` no longer matches answers false and changes
// nothing (spec §6.2, ruling 7).
func TestCompareAndSetProcessSizePublication(t *testing.T) {
	st, _, life := policyApp(t, "shop")
	ctx := context.Background()
	cas := func(was, next psPublication) bool {
		t.Helper()
		swapped, err := st.CompareAndSetProcessSizePublication(ctx, life, was, next)
		if err != nil {
			t.Fatalf("cas %+v -> %+v: %v", was, next, err)
		}
		return swapped
	}
	none := psPublication{}
	owed1 := psPublication{State: psStateOwed, Revision: 1}
	owed2 := psPublication{State: psStateOwed, Revision: 2}
	published1 := psPublication{State: psStatePublished, Revision: 1, ConfirmedAt: psStoreNow}

	// none -> none holds while there is no row.
	if !cas(none, none) {
		t.Fatal("none -> none with no row was refused")
	}
	if !cas(none, owed1) {
		t.Fatal("the first write was refused")
	}
	stays := func(want psPublication, why string) {
		t.Helper()
		if p := publicationOf(t, st, life); !psEqual(p, want) {
			t.Fatalf("%s: the state is %+v, want %+v", why, p, want)
		}
	}
	// A reader that saw no row was overtaken by the first write.
	if cas(none, owed2) || cas(none, none) {
		t.Fatal("a write from none swapped over a stored row")
	}
	stays(owed1, "a stale none")
	// The wrong revision, and the wrong state.
	if cas(owed2, published1) {
		t.Fatal("a write from the wrong revision swapped")
	}
	if cas(published1, owed2) {
		t.Fatal("a write from the wrong state swapped")
	}
	stays(owed1, "a stale state or revision")
	// The state that was read swaps, once.
	if !cas(owed1, published1) {
		t.Fatal("the matching write was refused")
	}
	if cas(owed1, owed2) {
		t.Fatal("the same write swapped twice")
	}
	stays(published1, "a repeated write")

	// A confirmed and an unconfirmed removal share a state and a revision,
	// and are still different states to compare.
	unconfirmed := psPublication{State: psStateRemoved, Revision: 7, DetectedAt: psStoreNow, Removed: []string{"sidekiq=12g"}}
	confirmed := unconfirmed
	confirmed.ConfirmedAt = psStoreNow.Add(time.Minute)
	if !cas(published1, unconfirmed) {
		t.Fatal("published -> removed? was refused")
	}
	if cas(confirmed, owed2) {
		t.Fatal("a write from the confirmed removal swapped over the unconfirmed one")
	}
	stays(unconfirmed, "a stale confirmation")
	if !cas(unconfirmed, confirmed) {
		t.Fatal("removed? -> removed was refused")
	}
	if cas(unconfirmed, owed2) {
		t.Fatal("a write from the unconfirmed removal swapped over the confirmed one")
	}
	stays(confirmed, "a stale removed?")
	// The comparison is on being confirmed, not on the instant: a caller
	// may hold the time it computed, which the store keeps to the second.
	held := confirmed
	held.ConfirmedAt = confirmed.ConfirmedAt.Add(300 * time.Millisecond)
	if !cas(held, owed2) {
		t.Fatal("a sub-second difference in the confirmation time lost the swap")
	}

	// To none deletes the row, on the same comparison.
	if cas(owed1, none) {
		t.Fatal("a stale delete swapped")
	}
	if !cas(owed2, none) {
		t.Fatal("the matching delete was refused")
	}
	if _, n := processSizeRows(t, st, life); n != 0 {
		t.Fatal("none left a row")
	}

	// A lifetime that names no app row takes no state.
	for _, dead := range []string{"", "dead-lifetime"} {
		if swapped, err := st.CompareAndSetProcessSizePublication(ctx, dead, none, owed1); swapped || !errors.Is(err, errAppLifetimeNone) {
			t.Fatalf("lifetime %q: %v, %v, want errAppLifetimeNone", dead, swapped, err)
		}
	}
	if _, n := processSizeRows(t, st, "dead-lifetime"); n != 0 {
		t.Fatal("a dead lifetime took a state")
	}
}

// Inside a record transaction the write is the same compare-and-set
// (pre-flight ruling C9): a state that moved since it was read fails the
// transaction, and the rollback takes the record's other rows with it.
func TestSetProcessSizePublicationTxIsConditional(t *testing.T) {
	st, id, life := policyApp(t, "shop")
	ctx := context.Background()
	none := psPublication{}
	owed1 := psPublication{State: psStateOwed, Revision: 1}
	owed2 := psPublication{State: psStateOwed, Revision: 2}

	record := func(was, next psPublication, size string) error {
		return psInTx(t, st, func(tx *sql.Tx) error {
			if err := setAppProcessSizeTx(ctx, tx, life, "sidekiq", size, "owner@example.com", psStoreNow); err != nil {
				return err
			}
			return setProcessSizePublicationTx(ctx, tx, life, was, next)
		})
	}
	if err := record(none, owed1, "12g"); err != nil {
		t.Fatal(err)
	}
	// The door read none; a GET stored owed(1) before its transaction.
	if err := record(none, owed2, "8g"); !errors.Is(err, errProcessSizePublicationMoved) {
		t.Fatalf("a stale write inside a transaction: %v, want errProcessSizePublicationMoved", err)
	}
	if p := publicationOf(t, st, life); !psEqual(p, owed1) {
		t.Fatalf("the state moved: %+v", p)
	}
	if _, sizes := processSizesOf(t, st, id, "shop"); !maps.Equal(sizes, map[string]string{"sidekiq": "12g"}) {
		t.Fatalf("the refused transaction left its size behind: %v", sizes)
	}
	// Read again, apply again: it goes through.
	if err := record(owed1, owed2, "8g"); err != nil {
		t.Fatal(err)
	}
	if _, sizes := processSizesOf(t, st, id, "shop"); !maps.Equal(sizes, map[string]string{"sidekiq": "8g"}) || !psEqual(publicationOf(t, st, life), owed2) {
		t.Fatalf("after the retry: %v, %+v", sizes, publicationOf(t, st, life))
	}
}

// The comparison covers the evidence too (review D, fix round 1): an
// observation of an open incident adds to the lists, and one of owed flips
// absent, with the state and the revision unchanged. A reader that was
// overtaken by such a write is refused, outside a transaction and inside
// one, where the whole transaction rolls back.
func TestCompareAndSetProcessSizePublicationComparesTheEvidence(t *testing.T) {
	st, id, life := policyApp(t, "shop")
	ctx := context.Background()
	cas := func(was, next psPublication) bool {
		t.Helper()
		swapped, err := st.CompareAndSetProcessSizePublication(ctx, life, was, next)
		if err != nil {
			t.Fatalf("cas %+v -> %+v: %v", was, next, err)
		}
		return swapped
	}
	stays := func(want psPublication, why string) {
		t.Helper()
		if p := publicationOf(t, st, life); !psEqual(p, want) {
			t.Fatalf("%s: the state is %+v, want %+v", why, p, want)
		}
	}

	// Readers A and B both read dropped(5, [sidekiq]).
	read := psPublication{State: psStateDropped, Revision: 5, DetectedAt: psStoreNow, Missing: []string{"sidekiq"}}
	mustPublication(t, st, life, read)
	// B saw one more missing entry and stores it.
	seenByB, _ := nextProcessSizePublication(read, psEvent{Kind: psSeenRecordedMissing, Missing: []string{"mail-jobs"}, Now: psStoreNow.Add(time.Minute)})
	if seenByB.State != read.State || seenByB.Revision != read.Revision {
		t.Fatalf("the observation moved the state: %+v", seenByB)
	}
	if !cas(read, seenByB) {
		t.Fatal("B's write was refused")
	}
	// A, overtaken, would write the shorter list back.
	seenByA, _ := nextProcessSizePublication(read, psEvent{Kind: psSeenRecordedMissing, Missing: []string{"sidekiq"}, Now: psStoreNow.Add(2 * time.Minute)})
	if cas(read, seenByA) {
		t.Fatal("a stale observer overwrote newer evidence at the same state and revision")
	}
	stays(seenByB, "a stale missing list")
	// The same inside a record transaction: it fails and takes the
	// transaction's size with it.
	err := psInTx(t, st, func(tx *sql.Tx) error {
		if err := setAppProcessSizeTx(ctx, tx, life, "sidekiq", "12g", "owner@example.com", psStoreNow); err != nil {
			return err
		}
		repair, _ := nextProcessSizePublication(read, psEvent{Kind: psRepairStarted, Revision: 6, Now: psStoreNow})
		return setProcessSizePublicationTx(ctx, tx, life, read, repair)
	})
	if !errors.Is(err, errProcessSizePublicationMoved) {
		t.Fatalf("a stale write inside a transaction: %v, want errProcessSizePublicationMoved", err)
	}
	stays(seenByB, "a stale transaction")
	if _, sizes := processSizesOf(t, st, id, "shop"); sizes != nil {
		t.Fatalf("the refused transaction left its size behind: %v", sizes)
	}
	// A reads again and applies its event to what it finds.
	if !cas(seenByB, seenByB) {
		t.Fatal("a write from the state just read was refused")
	}

	// Each evidence field alone: removed, the detection time, absent.
	removal := psPublication{State: psStateRemoved, Revision: 5, DetectedAt: psStoreNow, Removed: []string{"sidekiq=12g"}}
	more := removal
	more.Removed = []string{"mail-jobs=4g", "sidekiq=12g"}
	if !cas(seenByB, more) {
		t.Fatal("dropped -> removed? was refused")
	}
	if cas(removal, removal) {
		t.Fatal("a stale removed list swapped")
	}
	earlier := more
	earlier.DetectedAt = more.DetectedAt.Add(-time.Hour)
	if cas(earlier, removal) {
		t.Fatal("a different detection time swapped")
	}
	stays(more, "a stale removed list or detection time")

	owed, absent := psPublication{State: psStateOwed, Revision: 5}, psPublication{State: psStateOwed, Revision: 5, Absent: true}
	if !cas(more, owed) || !cas(owed, absent) {
		t.Fatal("removed? -> owed -> owed, absent was refused")
	}
	if cas(owed, psPublication{State: psStatePublished, Revision: 5, ConfirmedAt: psStoreNow}) {
		t.Fatal("a reader that saw an object swapped over the absent flag")
	}
	stays(absent, "a stale absent flag")
	// To none is the same comparison.
	if cas(owed, psPublication{}) {
		t.Fatal("a stale delete swapped")
	}
	if !cas(absent, psPublication{}) {
		t.Fatal("the matching delete was refused")
	}
}

// The first-use obligation is the deployment's: it is written once, and
// nothing an app does afterwards removes it (spec §6.8).
func TestFloorObligationIsDeploymentWide(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { st.Close() }()
	ctx := context.Background()
	obligation := func(wantExists, wantConfirmed bool, when string) {
		t.Helper()
		exists, confirmed, err := st.FloorObligation(ctx)
		if err != nil || exists != wantExists || confirmed != wantConfirmed {
			t.Fatalf("%s: obligation = %v, %v, %v, want %v, %v", when, exists, confirmed, err, wantExists, wantConfirmed)
		}
	}
	times := func() (created, confirmed int64) {
		t.Helper()
		var n int
		if err := st.db.QueryRow(`SELECT COUNT(*) FROM console_obligations`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("console_obligations has %d rows (%v), want 1", n, err)
		}
		if err := st.db.QueryRow(`SELECT created_at, confirmed_at FROM console_obligations WHERE name = 'process-sizes-floor'`).Scan(&created, &confirmed); err != nil {
			t.Fatal(err)
		}
		return created, confirmed
	}

	obligation(false, false, "a new deployment")
	if changed, err := st.ConfirmFloorObligation(ctx, psStoreNow); changed || !errors.Is(err, errFloorObligationNone) {
		t.Fatalf("confirming with no obligation: %v, %v, want false, errFloorObligationNone", changed, err)
	}
	obligation(false, false, "after a confirmation of nothing")

	// The setting's transaction: the size and the obligation together.
	id := tempStoreAccount(t, st)
	if _, err := st.CreateAppIn(id, "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	life := mustLife(t, st, id, "shop").Lifetime
	set := func(size string, at time.Time) {
		t.Helper()
		if err := psInTx(t, st, func(tx *sql.Tx) error {
			if err := setAppProcessSizeTx(ctx, tx, life, "sidekiq", size, "owner@example.com", at); err != nil {
				return err
			}
			return ensureFloorObligationTx(ctx, tx, at)
		}); err != nil {
			t.Fatal(err)
		}
	}
	set("12g", psStoreNow)
	obligation(true, false, "after the first set")
	// It inserts once: a later set leaves the first row as it is.
	set("8g", psStoreNow.Add(time.Hour))
	if created, confirmed := times(); created != psStoreNow.Unix() || confirmed != 0 {
		t.Fatalf("after a second set: created %d confirmed %d, want %d and 0", created, confirmed, psStoreNow.Unix())
	}

	// Clearing every size, the sweep, purging the app and reopening the
	// store all leave it, unconfirmed.
	set("", psStoreNow.Add(2*time.Hour))
	obligation(true, false, "after every size is cleared")
	if err := st.SweepInteractive(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	obligation(true, false, "after the sweep")
	if err := st.TrashAppRow(id, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.PurgeAppRow(id, "shop"); err != nil {
		t.Fatal(err)
	}
	obligation(true, false, "after the app is purged")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	obligation(true, false, "after the store is reopened")

	// Confirming is idempotent, and the first confirmation's time stays.
	confirmedAt := psStoreNow.Add(3 * time.Hour)
	for i, at := range []time.Time{confirmedAt, confirmedAt.Add(time.Hour), confirmedAt.Add(2 * time.Hour)} {
		// Only the first call changed the row.
		if changed, err := st.ConfirmFloorObligation(ctx, at); err != nil || changed != (i == 0) {
			t.Fatalf("confirmation %d: %v, %v, want %v, nil", i, changed, err, i == 0)
		}
		obligation(true, true, "after a confirmation")
		if created, confirmed := times(); created != psStoreNow.Unix() || confirmed != confirmedAt.Unix() {
			t.Fatalf("confirmation %d: created %d confirmed %d, want %d and %d", i, created, confirmed, psStoreNow.Unix(), confirmedAt.Unix())
		}
	}
	// A set after the confirmation does not reopen it.
	if err := psInTx(t, st, func(tx *sql.Tx) error { return ensureFloorObligationTx(ctx, tx, confirmedAt.Add(time.Hour)) }); err != nil {
		t.Fatal(err)
	}
	obligation(true, true, "after a later set")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	obligation(true, true, "confirmed, after the store is reopened")
}

// psSizedState is a publication state that no removal may leave behind.
var psSizedState = psPublication{State: psStateDropped, Revision: 4, DetectedAt: psStoreNow, Missing: []string{"sidekiq"}}

// psSize gives the lifetime a process size and psSizedState.
func psSize(t *testing.T, st *Store, lifetime string) {
	t.Helper()
	mustSetProcessSize(t, st, lifetime, "sidekiq", "12g")
	mustPublication(t, st, lifetime, psSizedState)
}

func psSizedAs(t *testing.T, st *Store, accountID int64, app, why string) {
	t.Helper()
	life, sizes := processSizesOf(t, st, accountID, app)
	if !maps.Equal(sizes, map[string]string{"sidekiq": "12g"}) {
		t.Fatalf("%s: sizes = %v", why, sizes)
	}
	if p := publicationOf(t, st, life); !psEqual(p, psSizedState) {
		t.Fatalf("%s: publication = %+v", why, p)
	}
}

func psUnsized(t *testing.T, st *Store, accountID int64, app, why string) {
	t.Helper()
	life, sizes := processSizesOf(t, st, accountID, app)
	if life == "" || sizes != nil {
		t.Fatalf("%s: %q has sizes %v", why, life, sizes)
	}
	if p := publicationOf(t, st, life); !psEqual(p, psPublication{}) {
		t.Fatalf("%s: publication = %+v", why, p)
	}
}

// The sizes and the publication state belong to the app's lifetime: a
// rename and a move keep them, and a new app under the old name starts
// with none.
func TestProcessSizesFollowTheLifetime(t *testing.T) {
	st, id, life := policyApp(t, "shop")
	psSize(t, st, life)

	if err := st.RenameAppIn(id, "shop", "store"); err != nil {
		t.Fatal(err)
	}
	psSizedAs(t, st, id, "store", "after a rename")
	if got, sizes := processSizesOf(t, st, id, "shop"); got != "" || sizes != nil {
		t.Fatalf("the old name still resolves: %q, %v", got, sizes)
	}
	if _, err := st.CreateAppIn(id, "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	psUnsized(t, st, id, "shop", "a new app under the old name")

	other := policyAccount(t, st)
	if err := st.MoveApp("store", id, other); err != nil {
		t.Fatal(err)
	}
	psSizedAs(t, st, other, "store", "after a move")
	if _, err := st.CreateAppIn(id, "store", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	psUnsized(t, st, id, "store", "a new app under the source's name")

	// Trash and restore keep the lifetime, and the rows with it.
	if err := st.TrashAppRow(other, "store", time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, m := processSizeRows(t, st, life); n != 1 || m != 1 {
		t.Fatalf("a trashed app's rows: %d sizes, %d states", n, m)
	}
	if err := st.RestoreAppRow(other, "store"); err != nil {
		t.Fatal(err)
	}
	psSizedAs(t, st, other, "store", "after a restore")
}

// Every path that deletes an app row ends its lifetime's process sizes and
// publication state, and the next app of that name starts with none.
func TestProcessSizesDoNotSurviveAPurge(t *testing.T) {
	const linkID = "0123456789ab"
	for _, c := range []struct {
		name   string
		create func(t *testing.T, st *Store, id int64, app string)
		remove func(t *testing.T, st *Store, id int64, app string)
	}{
		{name: "PurgeAppRow", remove: func(t *testing.T, st *Store, id int64, app string) {
			if err := st.TrashAppRow(id, app, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := st.PurgeAppRow(id, app); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "deleteLinkedAppRow",
			create: func(t *testing.T, st *Store, id int64, app string) {
				if ok, err := insertAppRow(st.db, newAppRow{AccountID: id, App: app, CreatedBy: "owner@example.com", CreatedAt: time.Now().Unix(), LinkID: linkID}); err != nil || !ok {
					t.Fatalf("linked app insert = %v, %v", ok, err)
				}
			},
			remove: func(t *testing.T, st *Store, id int64, app string) {
				if ok, err := st.deleteLinkedAppRow(context.Background(), id, app, linkID); err != nil || !ok {
					t.Fatalf("deleteLinkedAppRow = %v, %v", ok, err)
				}
			}},
		{name: "PurgeClaimAppRow", remove: func(t *testing.T, st *Store, id int64, app string) {
			claimAppID(t, st, id, app, "inc-1")
			if _, err := st.db.Exec(`UPDATE apps SET claim_op = 'op-1', deleted_at = 1 WHERE account_id = ? AND app = ?`, id, app); err != nil {
				t.Fatal(err)
			}
			if err := st.PurgeClaimAppRow(context.Background(), id, app, "inc-1", "op-1"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "ReapAccount", remove: func(t *testing.T, st *Store, id int64, app string) {
			if err := st.ReapAccount(id, time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := openTestStore(t)
			id := tempStoreAccount(t, st)
			if c.create != nil {
				c.create(t, st, id, "shop")
			} else if _, err := st.CreateAppIn(id, "shop", "owner@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			life := mustLife(t, st, id, "shop").Lifetime
			psSize(t, st, life)
			// Another account's app is not touched by the removal.
			other := policyAccount(t, st)
			if _, err := st.CreateAppIn(other, "shop", "owner@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			psSize(t, st, mustLife(t, st, other, "shop").Lifetime)

			c.remove(t, st, id, "shop")
			if n, m := processSizeRows(t, st, life); n != 0 || m != 0 {
				t.Fatalf("%s left the dead lifetime's rows: %d sizes, %d states", c.name, n, m)
			}
			psSizedAs(t, st, other, "shop", "another account's app after "+c.name)
			if _, err := st.CreateAppIn(id, "shop", "owner@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			if next := mustLife(t, st, id, "shop").Lifetime; next == life {
				t.Fatal("the recreated app kept the old lifetime")
			}
			psUnsized(t, st, id, "shop", "the next app of the name after "+c.name)
		})
	}
}

// An older console's purge deletes the app row and knows nothing of these
// tables. The rows it leaves belong to a lifetime no row names: the next
// app of the name does not inherit them, and the sweep removes them
// (pre-flight ruling C20 named this test).
func TestProcessSizesDoNotSurviveAnOlderWritersPurge(t *testing.T) {
	st, id, life := policyApp(t, "shop")
	psSize(t, st, life)
	keep := policyAccount(t, st)
	if _, err := st.CreateAppIn(keep, "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	psSize(t, st, mustLife(t, st, keep, "shop").Lifetime)
	if err := psInTx(t, st, func(tx *sql.Tx) error { return ensureFloorObligationTx(context.Background(), tx, psStoreNow) }); err != nil {
		t.Fatal(err)
	}

	// The older writer's purge: the row, and nothing else.
	if _, err := st.db.Exec(`DELETE FROM apps WHERE account_id = ? AND app = 'shop'`, id); err != nil {
		t.Fatal(err)
	}
	if n, m := processSizeRows(t, st, life); n != 1 || m != 1 {
		t.Fatalf("the plain delete took the rows itself: %d sizes, %d states", n, m)
	}
	if refs, err := st.ProcessSizeApps(context.Background()); err != nil || len(refs) != 1 {
		t.Fatalf("a dead lifetime's sizes count as an app in use: %v, %v", refs, err)
	}

	// Created again: empty, before any sweep.
	if _, err := st.CreateAppIn(id, "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if next := mustLife(t, st, id, "shop").Lifetime; next == life {
		t.Fatal("the recreated app kept the old lifetime")
	}
	psUnsized(t, st, id, "shop", "the recreated app")

	// The sweep removes the dead rows of both tables, and only those.
	if err := st.SweepInteractive(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, m := processSizeRows(t, st, life); n != 0 || m != 0 {
		t.Fatalf("the sweep kept the dead lifetime's rows: %d sizes, %d states", n, m)
	}
	psSizedAs(t, st, keep, "shop", "a live app after the sweep")
	psUnsized(t, st, id, "shop", "the recreated app after the sweep")
	if exists, _, err := st.FloorObligation(context.Background()); err != nil || !exists {
		t.Fatalf("the sweep took the deployment's obligation: %v, %v", exists, err)
	}
}

// The three tables are classified for the claim SQL gate, so a console
// with host claims on opens with them, and the deployment's obligation,
// which names no app, is written there with no app permit.
func TestProcessSizeTablesAreClassified(t *testing.T) {
	st := openGatedStore(t)
	present, err := claimSQLCensus(st.bootDB(), claimSQLTables)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app_process_sizes", "app_process_size_publication", "console_obligations"} {
		if spec, ok := present[name]; !ok || spec.NonApp == "" {
			t.Errorf("%s classified as %+v (present %v), want NonApp", name, spec, ok)
		}
	}
	ctx := context.Background()
	if err := psInTx(t, st, func(tx *sql.Tx) error { return ensureFloorObligationTx(ctx, tx, psStoreNow) }); err != nil {
		t.Fatalf("the obligation under the gate: %v", err)
	}
	if changed, err := st.ConfirmFloorObligation(ctx, psStoreNow); err != nil || !changed {
		t.Fatalf("the confirmation under the gate: %v, %v", changed, err)
	}
	if exists, confirmed, err := st.FloorObligation(ctx); err != nil || !exists || !confirmed {
		t.Fatalf("obligation under the gate = %v, %v, %v", exists, confirmed, err)
	}
	// A lifetime that names no app row takes no state there either.
	if swapped, err := st.CompareAndSetProcessSizePublication(ctx, "dead-lifetime", psPublication{}, psPublication{State: psStateOwed, Revision: 1}); swapped || !errors.Is(err, errAppLifetimeNone) {
		t.Fatalf("a dead lifetime under the gate: %v, %v", swapped, err)
	}
}
