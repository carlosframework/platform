package console

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

// alertAppAccount is a store with one account (sqid "tst") holding apps.
func alertAppAccount(t *testing.T, apps ...string) (*Store, int64) {
	t.Helper()
	st := openTestStore(t)
	id := tempStoreAccount(t, st)
	for _, app := range apps {
		if _, err := st.CreateAppIn(id, app, "owner@example.com", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return st, id
}

func appThreshold(v float64) *float64 { return &v }

func mustSetAppRule(t *testing.T, st *Store, scope, sqid, app, rule string, set appRuleSetting) {
	t.Helper()
	if err := st.SetAppRuleForLiveApp(context.Background(), scope, sqid, app, rule, set); err != nil {
		t.Fatalf("SetAppRuleForLiveApp(%s, %s/%s, %s) = %v", scope, sqid, app, rule, err)
	}
}

// putAppRuleRow writes an alert_app_rules row directly, for an app the
// setter would refuse (a demo, or another app's row to keep).
func putAppRuleRow(t *testing.T, st *Store, scope, sqid, app, rule string) {
	t.Helper()
	if _, err := st.db.Exec(`INSERT INTO alert_app_rules (scope, account, app, rule, enabled, threshold) VALUES (?, ?, ?, ?, 1, 7)`,
		scope, sqid, app, rule); err != nil {
		t.Fatal(err)
	}
}

func appRuleRows(t *testing.T, st *Store, sqid, app string) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM alert_app_rules WHERE account = ? AND app = ?`, sqid, app).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mustUpsertListings(t *testing.T, st *Store, ls ...copyListing) {
	t.Helper()
	tx, err := st.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := upsertCopyListings(context.Background(), tx, ls); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func mustCopyListings(t *testing.T, st *Store) map[copyID]copyListing {
	t.Helper()
	got, err := st.CopyListings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func sameListings(t *testing.T, got map[copyID]copyListing, want ...copyListing) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("listings = %+v, want %+v", got, want)
	}
	for _, w := range want {
		g, ok := got[w.ID]
		if !ok || g.ID != w.ID || g.Incarnation != w.Incarnation || g.Hub != w.Hub || !g.SampledAt.Equal(w.SampledAt) || g.SampledAt.IsZero() != w.SampledAt.IsZero() {
			t.Fatalf("listing %+v = %+v (present %v), want %+v", w.ID, g, ok, w)
		}
	}
}

// Listings round-trip with their sample time to the nanosecond (the
// omission test compares hub sample times), an unknown time stays
// unknown, a write on the same key replaces the row, and a delete removes
// only the copies it names.
func TestCopyListingsRoundTrip(t *testing.T) {
	st := openTestStore(t)
	if got := mustCopyListings(t, st); len(got) != 0 {
		t.Fatalf("empty store lists %+v", got)
	}
	shop := copyID{Account: "tst", App: "shop", Host: "shop.example.com", Fleet: "", Box: "box-1"}
	// The same box name in another fleet is another copy.
	shopFleet := copyID{Account: "tst", App: "shop", Host: "shop.example.com", Fleet: "eu", Box: "box-1"}
	blog := copyID{Account: "tst", App: "blog", Host: "blog.example.com", Box: "box-2"}
	at := time.Date(2026, 12, 7, 10, 0, 0, 123456789, time.UTC)
	a := copyListing{ID: shop, Incarnation: "inc-1", Hub: "hub-a", SampledAt: at}
	b := copyListing{ID: shopFleet, Incarnation: "inc-1", Hub: "hub-b", SampledAt: at.Add(time.Second)}
	c := copyListing{ID: blog, Incarnation: "inc-9", Hub: "hub-a"} // undated legacy sighting
	mustUpsertListings(t, st, a, b, c)
	sameListings(t, mustCopyListings(t, st), a, b, c)

	// The same key again: hub, incarnation and time are replaced.
	a2 := copyListing{ID: shop, Incarnation: "inc-2", Hub: "hub-b", SampledAt: at.Add(time.Minute)}
	c2 := copyListing{ID: blog, Incarnation: "inc-9", Hub: "hub-a", SampledAt: at.Add(2 * time.Minute)}
	mustUpsertListings(t, st, a2, c2)
	sameListings(t, mustCopyListings(t, st), a2, b, c2)
	if n := alertCount(t, st, "alert_copy_listings"); n != 3 {
		t.Fatalf("%d listing rows after a replace, want 3", n)
	}

	// Nothing to write or drop is not an error.
	mustUpsertListings(t, st)
	tx, err := st.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := deleteCopyListings(context.Background(), tx, nil); err != nil {
		t.Fatal(err)
	}
	if err := deleteCopyListings(context.Background(), tx, []copyID{shop, {Account: "tst", App: "gone", Box: "box-9"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	sameListings(t, mustCopyListings(t, st), b, c2)

	// A delete rolled back with its transaction leaves the row.
	tx, err = st.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := deleteCopyListings(context.Background(), tx, []copyID{blog}); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	sameListings(t, mustCopyListings(t, st), b, c2)
}

// Per-app settings round-trip with and without a threshold, keyed by
// {account sqid, app}, one scope and rule at a time; a delete removes the
// one row.
func TestAppRuleSettingsRoundTrip(t *testing.T) {
	st, _ := alertAppAccount(t, "shop", "blog")
	ctx := context.Background()
	mustSetAppRule(t, st, "fleet", "tst", "shop", "copy_unhealthy", appRuleSetting{Enabled: true, Threshold: appThreshold(10)})
	mustSetAppRule(t, st, "fleet", "tst", "blog", "copy_unhealthy", appRuleSetting{Enabled: false})
	mustSetAppRule(t, st, "account:tst", "tst", "shop", "copy_unhealthy", appRuleSetting{Enabled: false, Threshold: appThreshold(30)})
	mustSetAppRule(t, st, "fleet", "tst", "shop", "app_errors", appRuleSetting{Enabled: true, Threshold: appThreshold(2.5)})

	got, err := st.AppRuleSettings(ctx, "fleet", "copy_unhealthy")
	if err != nil {
		t.Fatal(err)
	}
	want := map[[2]string]appRuleSetting{
		{"tst", "shop"}: {Enabled: true, Threshold: appThreshold(10)},
		{"tst", "blog"}: {Enabled: false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fleet copy_unhealthy = %s, want %s", fmtAppRules(got), fmtAppRules(want))
	}
	got, err = st.AppRuleSettings(ctx, "fleet", "app_errors")
	if err != nil || !reflect.DeepEqual(got, map[[2]string]appRuleSetting{{"tst", "shop"}: {Enabled: true, Threshold: appThreshold(2.5)}}) {
		t.Fatalf("fleet app_errors = %s, %v", fmtAppRules(got), err)
	}
	got, err = st.AppRuleSettings(ctx, "account:tst", "copy_unhealthy")
	if err != nil || !reflect.DeepEqual(got, map[[2]string]appRuleSetting{{"tst", "shop"}: {Enabled: false, Threshold: appThreshold(30)}}) {
		t.Fatalf("account copy_unhealthy = %s, %v", fmtAppRules(got), err)
	}

	// A second write replaces the row, and can clear the threshold.
	mustSetAppRule(t, st, "fleet", "tst", "shop", "copy_unhealthy", appRuleSetting{Enabled: false})
	got, err = st.AppRuleSettings(ctx, "fleet", "copy_unhealthy")
	if err != nil || !reflect.DeepEqual(got[[2]string{"tst", "shop"}], appRuleSetting{Enabled: false}) {
		t.Fatalf("after replace = %s, %v", fmtAppRules(got), err)
	}

	if err := st.DeleteAppRule(ctx, "fleet", "tst", "blog", "copy_unhealthy"); err != nil {
		t.Fatal(err)
	}
	// Deleting what is not there is not an error.
	if err := st.DeleteAppRule(ctx, "fleet", "tst", "blog", "copy_unhealthy"); err != nil {
		t.Fatal(err)
	}
	got, err = st.AppRuleSettings(ctx, "fleet", "copy_unhealthy")
	if _, ok := got[[2]string{"tst", "blog"}]; err != nil || len(got) != 1 || ok {
		t.Fatalf("after delete = %s, %v", fmtAppRules(got), err)
	}
	// The other scope's row for the same app is untouched.
	if n := appRuleRows(t, st, "tst", "shop"); n != 3 {
		t.Fatalf("shop has %d rows, want 3", n)
	}
}

func fmtAppRules(m map[[2]string]appRuleSetting) string {
	out := "{"
	for k, v := range m {
		th := "nil"
		if v.Threshold != nil {
			th = fmt.Sprint(*v.Threshold)
		}
		out += fmt.Sprintf("%s/%s:%v@%s ", k[0], k[1], v.Enabled, th)
	}
	return out + "}"
}

// The setter writes only for a live app of a live account: an unknown
// account, an unknown app, a trashed app and an app of another account are
// all errAlertAppUnknown, with no row.
func TestSetAppRuleRefusesNoLiveApp(t *testing.T) {
	st, id := alertAppAccount(t, "shop", "old")
	other := policyAccount(t, st)
	if _, err := st.CreateAppIn(other, "blog", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.TrashAppRow(id, "old", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ sqid, app string }{
		{"nope", "shop"}, {"tst", "nope"}, {"tst", "old"}, {"tst", "blog"},
	} {
		err := st.SetAppRuleForLiveApp(context.Background(), "fleet", c.sqid, c.app, "copy_unhealthy", appRuleSetting{Enabled: true})
		if !errors.Is(err, errAlertAppUnknown) {
			t.Errorf("set for %s/%s = %v, want errAlertAppUnknown", c.sqid, c.app, err)
		}
	}
	if n := alertCount(t, st, "alert_app_rules"); n != 0 {
		t.Fatalf("%d rows written for apps that are not live", n)
	}
}

// Every path that deletes an app row, and a rename, removes that app's
// per-app settings in its own transaction, in every scope, and no other
// app's; a re-made app of the same name starts with none, and the copy
// listings stay (copySignal removes those, spec §3.3 rule 3).
func TestForgetAppDeletesAlertAppRules(t *testing.T) {
	const linkID = "0123456789ab"
	listing := copyListing{ID: copyID{Account: "tst", App: "web", Host: "web.example.com", Box: "box-1"}, Incarnation: "i", Hub: "hub-a", SampledAt: alertT0}
	for _, c := range []struct {
		name   string
		create func(t *testing.T, st *Store, id int64, app string)
		remove func(t *testing.T, st *Store, id int64, app string)
	}{
		{name: "PurgeAppRow", remove: func(t *testing.T, st *Store, id int64, app string) {
			if err := st.TrashAppRow(id, app, time.Now()); err != nil {
				t.Fatal(err)
			}
			// Trashing alone keeps the settings: the app can be restored.
			if n := appRuleRows(t, st, "tst", app); n != 2 {
				t.Fatalf("trash removed settings: %d rows left, want 2", n)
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
		{name: "RenameAppIn", remove: func(t *testing.T, st *Store, id int64, app string) {
			// A stale row under the new name (left by a move, spec §4.4) is
			// not inherited by the renamed app either.
			putAppRuleRow(t, st, "fleet", "tst", "www", "copy_unhealthy")
			if err := st.RenameAppIn(id, app, "www"); err != nil {
				t.Fatal(err)
			}
			if n := appRuleRows(t, st, "tst", "www"); n != 0 {
				t.Fatalf("the renamed app inherited %d settings rows", n)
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
	} {
		t.Run(c.name, func(t *testing.T) {
			st, id := alertAppAccount(t, "api")
			if c.create != nil {
				c.create(t, st, id, "web")
			} else if _, err := st.CreateAppIn(id, "web", "owner@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			for _, app := range []string{"web", "api"} {
				mustSetAppRule(t, st, "fleet", "tst", app, "copy_unhealthy", appRuleSetting{Enabled: true, Threshold: appThreshold(10)})
				mustSetAppRule(t, st, "account:tst", "tst", app, "copy_unhealthy", appRuleSetting{Enabled: false})
			}
			// The same name in another account is another app.
			other := policyAccount(t, st)
			if _, err := st.CreateAppIn(other, "web", "owner@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			otherSqid := alertSqid(t, st, other)
			mustSetAppRule(t, st, "fleet", otherSqid, "web", "copy_unhealthy", appRuleSetting{Enabled: true})
			mustUpsertListings(t, st, listing)

			c.remove(t, st, id, "web")

			if n := appRuleRows(t, st, "tst", "web"); n != 0 {
				t.Fatalf("%s left %d settings rows of the removed app", c.name, n)
			}
			if n := appRuleRows(t, st, "tst", "api"); n != 2 {
				t.Fatalf("%s removed another app's settings: %d rows left, want 2", c.name, n)
			}
			if n := appRuleRows(t, st, otherSqid, "web"); n != 1 {
				t.Fatalf("%s removed another account's app's settings", c.name)
			}
			sameListings(t, mustCopyListings(t, st), listing)
			if _, err := st.CreateAppIn(id, "web", "owner@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			got, err := st.AppRuleSettings(context.Background(), "fleet", "copy_unhealthy")
			if err != nil {
				t.Fatal(err)
			}
			if s, ok := got[[2]string{"tst", "web"}]; ok {
				t.Fatalf("the re-made app inherited %+v", s)
			}
		})
	}
}

func alertSqid(t *testing.T, st *Store, id int64) string {
	t.Helper()
	a, err := st.AccountByID(id)
	if err != nil || a == nil {
		t.Fatalf("AccountByID(%d) = %v, %v", id, a, err)
	}
	return a.Sqid
}

// The demo expiry purge deletes the demo's app row; its per-app settings
// go in the same transaction, and another app's stay.
func TestForgetAppDeletesAlertAppRulesDemoPurge(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	putAppRuleRow(t, s.store, "fleet", d.AccountSqid, d.App, "copy_unhealthy")
	putAppRuleRow(t, s.store, "fleet", d.AccountSqid, "other-demo", "copy_unhealthy")
	now := time.Now()
	if err := s.store.TrashAppRow(d.AccountID, d.App, now); err != nil {
		t.Fatal(err)
	}
	if err := s.finishDemoPurge(t.Context(), d, now); err != nil {
		t.Fatal(err)
	}
	if l, err := s.store.AppLife(d.AccountID, d.App); err != nil || l != nil {
		t.Fatalf("demo purge left the app row: %+v, %v", l, err)
	}
	if n := appRuleRows(t, s.store, d.AccountSqid, d.App); n != 0 {
		t.Fatal("demo purge left the app's settings")
	}
	if n := appRuleRows(t, s.store, d.AccountSqid, "other-demo"); n != 1 {
		t.Fatal("demo purge removed another app's settings")
	}
	// A purge run that deletes no row (a re-run, after a new app took the
	// name) forgets nothing: the settings are the new app's.
	if _, err := s.store.CreateAppIn(d.AccountID, d.App, "owner@example.com", now); err != nil {
		t.Fatal(err)
	}
	putAppRuleRow(t, s.store, "fleet", d.AccountSqid, d.App, "copy_unhealthy")
	if err := s.finishDemoPurge(t.Context(), d, now); err != nil {
		t.Fatal(err)
	}
	if n := appRuleRows(t, s.store, d.AccountSqid, d.App); n != 1 {
		t.Fatalf("a purge that deleted no row removed the new app's settings: %d rows left, want 1", n)
	}
}

// An aborted demo claim deletes the target app row it reserved; that
// app's per-app settings go with it.
func TestForgetAppDeletesAlertAppRulesDemoClaimAbort(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	putAppRuleRow(t, s.store, "fleet", op.Target.Sqid, op.Target.App, "copy_unhealthy")
	putAppRuleRow(t, s.store, "fleet", op.Target.Sqid, "kept", "copy_unhealthy")
	if err := s.finishDemoClaimAbort(t.Context(), testSigninHold(s), op); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.store.AppLife(op.Target.AccountID, op.Target.App); l != nil {
		t.Fatal("abort left the target app row")
	}
	if n := appRuleRows(t, s.store, op.Target.Sqid, op.Target.App); n != 0 {
		t.Fatal("claim abort left the target app's settings")
	}
	if n := appRuleRows(t, s.store, op.Target.Sqid, "kept"); n != 1 {
		t.Fatal("claim abort removed another app's settings")
	}
}

// The setter's check and write are one transaction (ruling P2-B): a purge
// committed before it is refused with no row, a write committed first is
// deleted by the purge, and run against each other they never leave a row.
func TestSetAppRuleRacesPurge(t *testing.T) {
	ctx := context.Background()
	on := appRuleSetting{Enabled: true}

	// The purge first: the write is refused and writes nothing.
	st, id := alertAppAccount(t, "web")
	if err := st.TrashAppRow(id, "web", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.PurgeAppRow(id, "web"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAppRuleForLiveApp(ctx, "fleet", "tst", "web", "copy_unhealthy", on); !errors.Is(err, errAlertAppUnknown) {
		t.Fatalf("set after purge = %v, want errAlertAppUnknown", err)
	}
	if n := appRuleRows(t, st, "tst", "web"); n != 0 {
		t.Fatalf("set after purge wrote %d rows", n)
	}

	// The write first: the purge deletes it.
	st, id = alertAppAccount(t, "web")
	mustSetAppRule(t, st, "fleet", "tst", "web", "copy_unhealthy", on)
	if err := st.TrashAppRow(id, "web", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.PurgeAppRow(id, "web"); err != nil {
		t.Fatal(err)
	}
	if n := appRuleRows(t, st, "tst", "web"); n != 0 {
		t.Fatalf("purge after set left %d rows", n)
	}

	// Concurrently, against an unlink (which deletes a live row in one
	// step): whichever commits first, no row outlives the app.
	const linkID = "0123456789ab"
	for i := range 20 {
		st, id := alertAppAccount(t)
		if ok, err := insertAppRow(st.db, newAppRow{AccountID: id, App: "web", CreatedBy: "owner@example.com", CreatedAt: time.Now().Unix(), LinkID: linkID}); err != nil || !ok {
			t.Fatalf("linked app insert = %v, %v", ok, err)
		}
		var wg sync.WaitGroup
		var setErr, unlinkErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			setErr = st.SetAppRuleForLiveApp(ctx, "fleet", "tst", "web", "copy_unhealthy", on)
		}()
		go func() {
			defer wg.Done()
			_, unlinkErr = st.deleteLinkedAppRow(ctx, id, "web", linkID)
		}()
		wg.Wait()
		if unlinkErr != nil {
			t.Fatalf("run %d: unlink = %v", i, unlinkErr)
		}
		if setErr != nil && !errors.Is(setErr, errAlertAppUnknown) {
			t.Fatalf("run %d: set = %v, want nil or errAlertAppUnknown", i, setErr)
		}
		if n := appRuleRows(t, st, "tst", "web"); n != 0 {
			t.Fatalf("run %d: %d rows outlived the unlinked app (set err %v)", i, n, setErr)
		}
	}
}

// LiveApps is every (account sqid, app) that is not purged, unlinked or
// trashed, and not of a reaped account.
func TestLiveAppsExcludesTrashed(t *testing.T) {
	const linkID = "0123456789ab"
	st, id := alertAppAccount(t, "shop", "old", "gone", "cut")
	if ok, err := insertAppRow(st.db, newAppRow{AccountID: id, App: "linked", CreatedBy: "owner@example.com", CreatedAt: time.Now().Unix(), LinkID: linkID}); err != nil || !ok {
		t.Fatalf("linked app insert = %v, %v", ok, err)
	}
	if ok, err := insertAppRow(st.db, newAppRow{AccountID: id, App: "unlinked", CreatedBy: "owner@example.com", CreatedAt: time.Now().Unix(), LinkID: linkID}); err != nil || !ok {
		t.Fatalf("linked app insert = %v, %v", ok, err)
	}
	if err := st.TrashAppRow(id, "old", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.TrashAppRow(id, "gone", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.PurgeAppRow(id, "gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.deleteLinkedAppRow(context.Background(), id, "unlinked", linkID); err != nil {
		t.Fatal(err)
	}
	other := policyAccount(t, st)
	if _, err := st.CreateAppIn(other, "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	otherSqid := alertSqid(t, st, other)
	// A reaped account's straggler row is not a live app.
	dead := policyAccount(t, st)
	if _, err := st.CreateAppIn(dead, "blog", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE accounts SET deleted_at = 1 WHERE id = ?`, dead); err != nil {
		t.Fatal(err)
	}
	got, err := st.LiveApps(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[[2]string]bool{
		{"tst", "shop"}: true, {"tst", "cut"}: true, {"tst", "linked"}: true,
		{otherSqid, "shop"}: true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LiveApps = %v, want %v", got, want)
	}
}

// On a gated (host-claim) database every write of the two per-app alert
// tables is denied, even under an app permit: the alert engine is off on a
// host-claim console (claimWriterReasons).
func TestAlertAppTablesClaimSQLRefused(t *testing.T) {
	// One row each written before the gate, so the UPDATE and DELETE have a
	// row to be refused on.
	path := filepath.Join(t.TempDir(), "console.db")
	plain, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO alert_copy_listings (account, app, host, fleet, box, incarnation, hub, sampled_at) VALUES ('acct7', 'blog', 'h', '', 'b0', 'i', 'hub', 1)`,
		`INSERT INTO alert_app_rules (scope, account, app, rule, enabled) VALUES ('fleet', 'acct7', 'blog', 'copy_unhealthy', 1)`,
	} {
		if _, err := plain.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	plain.Close()
	s, err := OpenGated(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	seedGateApp(t, s)
	for _, table := range []string{"alert_copy_listings", "alert_app_rules"} {
		if claimSQLTables[table].Refuse == "" || claimWriterReasons["sql/"+table] == "" {
			t.Fatalf("%s is not a refused table with a written reason", table)
		}
	}
	err = s.withClaimSQL(gateCtx(t), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		for _, q := range []string{
			`INSERT INTO alert_copy_listings (account, app, host, fleet, box, incarnation, hub, sampled_at) VALUES ('acct7', 'blog', 'h', '', 'b1', 'i', 'hub', 1)`,
			`UPDATE alert_copy_listings SET hub = 'other'`,
			`DELETE FROM alert_copy_listings`,
			`INSERT INTO alert_app_rules (scope, account, app, rule, enabled) VALUES ('account:acct7', 'acct7', 'blog', 'copy_unhealthy', 1)`,
			`UPDATE alert_app_rules SET enabled = 0`,
			`DELETE FROM alert_app_rules`,
		} {
			_, err := v.db.Exec(q)
			requireDenied(t, q, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Astra branch R1 P2-3: MoveApp forgets the source's per-app settings in
// its transaction, so a new app made under the freed name inherits the
// fleet's rule, not its predecessor's "off".
func TestMoveAppForgetsSourceAlertAppRules(t *testing.T) {
	st, from := alertAppAccount(t, "shop")
	ctx := context.Background()
	if err := st.CreateAccount(42, "dest", "dest", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	mustSetAppRule(t, st, alertScopeFleet, "tst", "shop", copyUnhealthyKind, appRuleSetting{Enabled: false})
	if err := st.SetAlertRule(alertScopeFleet, copyUnhealthyKind, alertRuleSetting{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.MoveApp("shop", from, 42); err != nil {
		t.Fatal(err)
	}
	if n := appRuleRows(t, st, "tst", "shop"); n != 0 {
		t.Fatalf("%d settings rows left under the source's name after the move", n)
	}
	if _, err := st.CreateAppIn(from, "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	scope, err := st.AlertRuleSettings(alertScopeFleet)
	if err != nil {
		t.Fatal(err)
	}
	perApp, err := st.AppRuleSettings(ctx, alertScopeFleet, copyUnhealthyKind)
	if err != nil {
		t.Fatal(err)
	}
	live, err := st.LiveApps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if on, _ := copyAdmitted(copyUnhealthyKind, "tst", "shop", scope, perApp, live); !on {
		t.Fatal("the new shop does not inherit the fleet's rule, which is on")
	}
}
