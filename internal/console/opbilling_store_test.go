package console

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestBillingFunnel(t *testing.T) {
	st, ids := planStore(t, "faa", "fab", "fac", "fad", "fae", "faf", "fag")
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	old := now.Add(-40 * 24 * time.Hour)
	recent := now.Add(-2 * 24 * time.Hour)
	// faa: an app, its owner seen recently.
	if _, err := st.CreateAppIn(ids["faa"], "shop", "faa@example.com", old); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureUser("faa@example.com", old); err != nil {
		t.Fatal(err)
	}
	if err := st.TouchLastSeen(context.Background(), "faa@example.com", recent); err != nil {
		t.Fatal(err)
	}
	// fab: an app, its owner seen long ago, but signed in recently.
	if _, err := st.CreateAppIn(ids["fab"], "blog", "fab@example.com", old); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureUser("fab@example.com", old); err != nil {
		t.Fatal(err)
	}
	if err := st.TouchLastSeen(context.Background(), "fab@example.com", old); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSession("fab@example.com", "", recent); err != nil {
		t.Fatal(err)
	}
	// fac: an app and a recent deploy, nobody seen.
	if _, err := st.CreateAppIn(ids["fac"], "docs", "fac@example.com", old); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordEvent(ids["fac"], "docs", "fac@example.com", "promote", "", recent); err != nil {
		t.Fatal(err)
	}
	// fad: a deleted app only, an old deploy and a recent non-deploy event.
	if _, err := st.CreateAppIn(ids["fad"], "gone", "fad@example.com", old); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE apps SET deleted_at = ? WHERE app = 'gone'`, old.Unix()); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordEvent(ids["fad"], "gone", "fad@example.com", "rollback", "", old); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordEvent(ids["fad"], "gone", "fad@example.com", "env.set", "", recent); err != nil {
		t.Fatal(err)
	}
	// fae: a member (not the owner) seen recently.
	if _, err := st.db.Exec(`INSERT INTO memberships (account_id, address, role, added_at) VALUES (?, 'm@example.com', 'member', ?)`,
		ids["fae"], old.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureUser("m@example.com", old); err != nil {
		t.Fatal(err)
	}
	if err := st.TouchLastSeen(context.Background(), "m@example.com", recent); err != nil {
		t.Fatal(err)
	}
	// faf: deleted, with an app and a recent visit; counts nowhere.
	if _, err := st.CreateAppIn(ids["faf"], "dead", "faf@example.com", old); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureUser("faf@example.com", old); err != nil {
		t.Fatal(err)
	}
	if err := st.TouchLastSeen(context.Background(), "faf@example.com", recent); err != nil {
		t.Fatal(err)
	}
	if err := st.ReapAccount(ids["faf"], now); err != nil {
		t.Fatal(err)
	}
	// fag: nothing at all.

	signed, apps, active, err := st.BillingFunnel(now)
	if err != nil {
		t.Fatal(err)
	}
	if signed != 6 || apps != 3 || active != 4 {
		t.Errorf("funnel = %d, %d, %d; want 6 live, 3 with a live app, 4 active (faa, fab, fac, fae)", signed, apps, active)
	}

	empty, _ := planStore(t)
	if s, a, n, err := empty.BillingFunnel(now); err != nil || s != 0 || a != 0 || n != 0 {
		t.Errorf("empty store: %d, %d, %d, %v", s, a, n, err)
	}
}

func TestNearestCaps(t *testing.T) {
	st, ids := planStore(t, "naa", "nab", "nac")
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	put := func(account int64, c capID, used, limit int64) {
		t.Helper()
		if err := st.PutCapState(capState{AccountID: account, Cap: c, Period: capPeriod(c, now), Level: levelOK,
			Used: used, Limit: limit, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	// naa: bandwidth at 8 of 10 GB (0.8) is nearer than running at 2 of 3.
	put(ids["naa"], capRunningThings, 2, 3)
	put(ids["naa"], capBandwidth, 8_000_000_000, 10_000_000_000)
	// nab: a lapse-only cap and a cap with no limit are not candidates.
	put(ids["nab"], capSidecars, 9, 1)
	put(ids["nab"], capEmail, 99, 0)
	put(ids["nab"], capStorage, 1, 4)
	// nac: a tie goes to the cap first in usageCaps.
	put(ids["nac"], capEmail, 5, 10)
	put(ids["nac"], capRunningThings, 1, 2)

	// naa: last month's bandwidth row, over its limit, is a stale period
	// and does not count; nor does yesterday's email row.
	if err := st.PutCapState(capState{AccountID: ids["naa"], Cap: capEmail, Period: "2026-11-08", Level: levelOver,
		Used: 50, Limit: 10, UpdatedAt: now.Add(-24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	got, err := st.NearestCaps(now)
	if err != nil {
		t.Fatal(err)
	}
	pick := map[int64]capID{}
	for id, s := range got {
		pick[id] = s.Cap
		if s.AccountID != id {
			t.Errorf("row for %d carries account %d", id, s.AccountID)
		}
	}
	want := map[int64]capID{ids["naa"]: capBandwidth, ids["nab"]: capStorage, ids["nac"]: capRunningThings}
	if !reflect.DeepEqual(pick, want) {
		t.Errorf("nearest = %v, want %v", pick, want)
	}
	if s := got[ids["naa"]]; s.Used != 8_000_000_000 || s.Limit != 10_000_000_000 {
		t.Errorf("naa = %+v", s)
	}
	// A month later every row above is a past period but running things
	// and storage, which have none.
	later, err := st.NearestCaps(now.AddDate(0, 1, 0))
	if err != nil {
		t.Fatal(err)
	}
	pick = map[int64]capID{}
	for id, s := range later {
		pick[id] = s.Cap
	}
	if want := map[int64]capID{ids["naa"]: capRunningThings, ids["nab"]: capStorage, ids["nac"]: capRunningThings}; !reflect.DeepEqual(pick, want) {
		t.Errorf("a month later: nearest = %v, want %v", pick, want)
	}
}
