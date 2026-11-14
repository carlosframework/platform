package provision

import (
	"testing"
)

// BoxServesRecord is the mailer's "on this box" (platform mail submission
// design, decision 4). It must agree, record for record, with what a real
// reconcile pass on that box mints: one store of records across regions,
// pools, fleet labels and serving classes, one pass per box scope, and the
// minted set compared with BoxServesRecord's answer for every record.
func TestBoxServesRecordMatchesReconciler(t *testing.T) {
	s, sqid := shopSetup(t)
	recs := []Record{
		fleetRecord(sqid, "fa.shop.example.com", ""),
		fleetRecord(sqid, "fb.shop.example.com", "pi-1"),
		fleetRecord(sqid, "fc.shop.example.com", "pi-2"),
	}
	ie := shopRecord(sqid)
	ie.Host, ie.Slug = "ie.shop.example.com", "ie"
	us := shopRecord(sqid)
	us.Host, us.Slug, us.Region = "us.shop.example.com", "us", "us"
	pooled := shopRecord(sqid)
	pooled.Host, pooled.Slug, pooled.Pool = "pool.shop.example.com", "pool", "tito"
	static := shopRecord(sqid)
	static.Host, static.Slug, static.Kind = "static.shop.example.com", "static", "static"
	labelled := shopRecord(sqid)
	labelled.Host, labelled.Slug, labelled.FleetBox = "stale.shop.example.com", "stale", "pi-2"
	recs = append(recs, ie, us, pooled, static, labelled)
	for _, rec := range recs {
		if err := CreateRecord(ctx, s, rec); err != nil {
			t.Fatalf("%s: %v", rec.Host, err)
		}
	}
	scopes := []BoxScope{
		{Region: "ie"},
		{Region: "us"},
		{Region: "ie", Pools: []string{"tito"}},
		{Region: "ie", Pools: []string{"", "tito"}},
		{Region: "eu"},
		{Region: "fleet/pi", FleetBox: "pi-1"},
		{Region: "fleet/pi", FleetBox: "pi-2"},
		{Region: "fleet/pi"},
		{Region: "ie", FleetBox: "pi-1"},
	}
	sawTrue, sawFalse := false, false
	for _, scope := range scopes {
		reg := regWith(t)
		if err := Reconcile(ctx, s, reg, ReconcileConfig{Region: scope.Region, Pools: scope.Pools, FleetBox: scope.FleetBox, DataDir: "/data"}); err != nil {
			t.Fatal(err)
		}
		for _, rec := range recs {
			got, err := GetRecord(ctx, s, rec.Account, rec.App, rec.Host)
			if err != nil {
				t.Fatal(err)
			}
			rt, err := reg.Get(rec.Host)
			if err != nil {
				t.Fatal(err)
			}
			minted := rt != nil
			if serves := BoxServesRecord(scope, *got); serves != minted {
				t.Errorf("scope %+v, record %s (region %q pool %q label %q kind %q): BoxServesRecord %v, the reconciler minted %v",
					scope, rec.Host, got.Region, got.Pool, got.FleetBox, got.Kind, serves, minted)
			}
			sawTrue = sawTrue || minted
			sawFalse = sawFalse || !minted
		}
	}
	if !sawTrue || !sawFalse {
		t.Fatalf("the table never exercised both answers (minted %v, refused %v)", sawTrue, sawFalse)
	}
	// A retired record is no box's, even one whose scope matches.
	gone := ie
	gone.Retired = true
	if BoxServesRecord(BoxScope{Region: "ie"}, gone) {
		t.Fatal("a retired record is served")
	}
}
