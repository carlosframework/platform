package console

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestLapseItemRoundTrip(t *testing.T) {
	st, ids := planStore(t, "bab")
	id := ids["bab"]
	ctx := context.Background()
	created := planNow.Add(-48*time.Hour + 500*time.Millisecond)
	it := lapseItem{AccountID: id, App: "shop", Kind: "instance", Ref: "shop-1.example.com", ThingCreated: created, UpdatedAt: planNow}
	if err := st.PutLapseItem(ctx, it); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLapseItem(ctx, lapseItem{AccountID: id, App: "shop", Kind: "app", Ref: "shop", ThingCreated: created, Keep: true, UpdatedAt: planNow}); err != nil {
		t.Fatal(err)
	}
	got, err := st.LapseItems(id)
	if err != nil || len(got) != 2 {
		t.Fatalf("items = %+v, %v", got, err)
	}
	want := it
	want.ThingCreated = created.Truncate(time.Second).UTC()
	want.UpdatedAt = planNow.UTC()
	var inst lapseItem
	for _, g := range got {
		if g.Kind == "instance" {
			inst = g
		}
	}
	if !reflect.DeepEqual(inst, want) {
		t.Fatalf("instance item = %+v, want %+v", inst, want)
	}
	it.Keep, it.DisabledAt, it.UpdatedAt = true, planNow, planNow.Add(time.Hour)
	if err := st.PutLapseItem(ctx, it); err != nil {
		t.Fatal(err)
	}
	got, _ = st.LapseItems(id)
	for _, g := range got {
		if g.Kind == "instance" && (!g.Keep || !g.DisabledAt.Equal(planNow) || !g.UpdatedAt.Equal(planNow.Add(time.Hour))) {
			t.Fatalf("updated item = %+v", g)
		}
	}
	if err := st.DeleteLapseItem(ctx, id, "shop", "instance", "shop-1.example.com"); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.LapseItems(id); len(got) != 1 || got[0].Kind != "app" || !got[0].Keep {
		t.Fatalf("after delete = %+v", got)
	}
}

func TestLiveAppsCreated(t *testing.T) {
	st, ids := planStore(t, "bab")
	id := ids["bab"]
	for i, app := range []string{"live", "restoring", "trashed"} {
		if _, err := st.CreateAppIn(id, app, "o@example.com", planNow.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.Exec(`UPDATE apps SET deleted_at = ?, restoring = 1 WHERE app = 'restoring'`, planNow.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE apps SET deleted_at = ? WHERE app = 'trashed'`, planNow.Unix()); err != nil {
		t.Fatal(err)
	}
	got, err := st.LiveAppsCreated(id)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]time.Time{"live": planNow.UTC(), "restoring": planNow.Add(time.Hour).UTC()}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for app, at := range want {
		if !got[app].Equal(at) {
			t.Fatalf("%s created %v, want %v (all %v)", app, got[app], at, got)
		}
	}
}

func TestPutLapseItemGoesThroughTheAppGate(t *testing.T) {
	s, _, _ := sqlIngestFixture(t)
	_, err := s.db.Exec(`INSERT INTO plan_lapse_items (account_id, app, kind, ref, thing_created, updated_at)
 VALUES (7, 'blog', 'app', 'blog', 1, 1)`)
	requireDenied(t, "raw plan_lapse_items insert", err)
	it := lapseItem{AccountID: gateAcct, App: "blog", Kind: "app", Ref: "blog", ThingCreated: planNow, Keep: true, UpdatedAt: planNow}
	if err := s.PutLapseItem(t.Context(), it); err != nil {
		t.Fatalf("PutLapseItem under the gate: %v", err)
	}
	if err := s.DeleteLapseItem(t.Context(), gateAcct, "blog", "app", "blog"); err != nil {
		t.Fatalf("DeleteLapseItem under the gate: %v", err)
	}
}

func TestClaimSQLCensusAcceptsPlanLapseItems(t *testing.T) {
	s := openGatedStore(t)
	present, err := claimSQLCensus(s.bootDB(), claimSQLTables)
	if err != nil {
		t.Fatal(err)
	}
	if sp, ok := present["plan_lapse_items"]; !ok || sp.NonApp != "" || sp.App != "app" || sp.Account != "account_id" {
		t.Fatalf("plan_lapse_items classified as %+v (present %v)", sp, ok)
	}
}
