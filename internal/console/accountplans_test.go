package console

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/plans"
)

func planStore(t *testing.T, accounts ...string) (*Store, map[string]int64) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ids := map[string]int64{}
	for i, sqid := range accounts {
		id := int64(100 + i)
		if err := st.CreateAccount(id, sqid, sqid, sqid+"@example.com", time.Unix(1_700_000_000, 0)); err != nil {
			t.Fatal(err)
		}
		ids[sqid] = id
	}
	return st, ids
}

var planNow = time.Unix(1_800_000_000, 0)

func TestAccountPlanAbsentIsNil(t *testing.T) {
	st, ids := planStore(t, "aaa")
	row, err := st.AccountPlan(ids["aaa"])
	if err != nil || row != nil {
		t.Fatalf("got %+v, %v; want nil, nil", row, err)
	}
}

func TestSetAccountPlanBumpsRevision(t *testing.T) {
	st, ids := planStore(t, "aaa")
	id := ids["aaa"]
	sp := &plans.Limits{RunningThings: 12}
	rev, err := st.SetAccountPlan(id, "personal", map[string]int{"apps": 2}, 0, "sponsored", sp, "existing user", "ops@example.com", planNow)
	if err != nil || rev != 1 {
		t.Fatalf("first set: rev %d, %v", rev, err)
	}
	rev, err = st.SetAccountPlan(id, "personal", map[string]int{"apps": 3}, 0, "sponsored", sp, "more apps", "ops@example.com", planNow)
	if err != nil || rev != 2 {
		t.Fatalf("second set: rev %d, %v", rev, err)
	}
	row, err := st.AccountPlan(id)
	if err != nil || row == nil {
		t.Fatalf("read back: %+v, %v", row, err)
	}
	if row.Sqid != "aaa" || row.Plan != "personal" || row.Source != "sponsored" || row.Reason != "more apps" ||
		row.UpdatedBy != "ops@example.com" || row.Revision != 2 || !row.UpdatedAt.Equal(planNow) {
		t.Fatalf("row %+v", row)
	}
	if !reflect.DeepEqual(row.Packs, map[string]int{"apps": 3}) {
		t.Fatalf("packs %v", row.Packs)
	}
	if row.Sponsored == nil || *row.Sponsored != *sp {
		t.Fatalf("sponsored %+v", row.Sponsored)
	}
	if _, err := st.SetAccountPlan(id, "free", nil, 0, "operator", nil, "back to free", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	row, _ = st.AccountPlan(id)
	if row.Sponsored != nil || len(row.Packs) != 0 {
		t.Fatalf("cleared row kept sponsored %+v / packs %v", row.Sponsored, row.Packs)
	}
}

func TestEnsureDefaultPlansInsertsOnlyMissing(t *testing.T) {
	st, ids := planStore(t, "aaa", "bbb", "ccc")
	if _, err := st.SetAccountPlan(ids["bbb"], "personal", nil, 0, "operator", nil, "paid", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	n, err := st.EnsureDefaultPlans("free", planNow)
	if err != nil || n != 2 {
		t.Fatalf("inserted %d, %v; want 2", n, err)
	}
	b, _ := st.AccountPlan(ids["bbb"])
	if b.Plan != "personal" || b.Revision != 1 {
		t.Fatalf("existing row changed: %+v", b)
	}
	a, _ := st.AccountPlan(ids["aaa"])
	if a == nil || a.Plan != "free" || a.Source != "default" || a.Revision != 1 || a.UpdatedBy != "plans" {
		t.Fatalf("default row %+v", a)
	}
	if n, err := st.EnsureDefaultPlans("free", planNow); err != nil || n != 0 {
		t.Fatalf("second ensure inserted %d, %v", n, err)
	}
}

func TestEnsureDefaultPlansSkipsDeletedAccounts(t *testing.T) {
	st, ids := planStore(t, "aaa", "gone")
	if _, err := st.db.Exec(`UPDATE accounts SET deleted_at = ? WHERE id = ?`, planNow.Unix(), ids["gone"]); err != nil {
		t.Fatal(err)
	}
	if n, err := st.EnsureDefaultPlans("free", planNow); err != nil || n != 1 {
		t.Fatalf("inserted %d, %v; want 1", n, err)
	}
	if row, _ := st.AccountPlan(ids["gone"]); row != nil {
		t.Fatalf("deleted account got a row: %+v", row)
	}
}

func TestPlansToPublish(t *testing.T) {
	st, ids := planStore(t, "aaa", "bbb", "ccc")
	if _, err := st.EnsureDefaultPlans("free", planNow); err != nil {
		t.Fatal(err)
	}
	rows, err := st.PlansToPublish("v1@abc", 0, 10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("got %d rows, %v; want 3", len(rows), err)
	}
	if rows, _ := st.PlansToPublish("v1@abc", 0, 2); len(rows) != 2 {
		t.Fatalf("limit ignored: %d rows", len(rows))
	}
	if err := st.MarkPlanPublished(ids["aaa"], 1, "v1@abc"); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.PlansToPublish("v1@abc", 0, 10)
	for _, r := range rows {
		if r.Sqid == "aaa" {
			t.Fatal("published row still due for the same catalog")
		}
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}
	rows, _ = st.PlansToPublish("v2@def", 0, 10)
	if len(rows) != 3 {
		t.Fatalf("catalog change: got %d rows, want 3", len(rows))
	}
	if _, err := st.db.Exec(`UPDATE accounts SET deleted_at = ? WHERE id = ?`, planNow.Unix(), ids["bbb"]); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.PlansToPublish("v2@def", 0, 10)
	if len(rows) != 2 {
		t.Fatalf("deleted account still due: got %d rows, want 2", len(rows))
	}
}

func TestMarkPlanPublishedIgnoresAStaleRevision(t *testing.T) {
	st, ids := planStore(t, "aaa")
	id := ids["aaa"]
	for range 2 {
		if _, err := st.SetAccountPlan(id, "free", nil, 0, "operator", nil, "r", "ops@example.com", planNow); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.MarkPlanPublished(id, 1, "c"); err != nil {
		t.Fatal(err)
	}
	if row, _ := st.AccountPlan(id); row.PublishedRevision != 0 {
		t.Fatalf("stale publish marked: %d", row.PublishedRevision)
	}
	if err := st.MarkPlanPublished(id, 2, "c"); err != nil {
		t.Fatal(err)
	}
	if row, _ := st.AccountPlan(id); row.PublishedRevision != 2 || row.PublishedCatalog != "c" {
		t.Fatalf("published %d / %q", row.PublishedRevision, row.PublishedCatalog)
	}
}

// Astra plans-1 finding 3: a plan write must not land on a deleted account.
func TestSetAccountPlanRefusesADeletedAccount(t *testing.T) {
	st, ids := planStore(t, "gone")
	if _, err := st.db.Exec(`UPDATE accounts SET deleted_at = ? WHERE id = ?`, planNow.Unix(), ids["gone"]); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAccountPlan(ids["gone"], "free", nil, 0, PlanSourceOperator, nil, "r", "ops@example.com", planNow); !errors.Is(err, ErrAccountGone) {
		t.Fatalf("err %v, want ErrAccountGone", err)
	}
	if row, _ := st.AccountPlan(ids["gone"]); row != nil {
		t.Fatalf("wrote %+v", row)
	}
	if _, err := st.SetAccountPlan(999999, "free", nil, 0, PlanSourceOperator, nil, "r", "ops@example.com", planNow); !errors.Is(err, ErrAccountGone) {
		t.Fatalf("unknown account: err %v, want ErrAccountGone", err)
	}
}

func TestSetBillingPlanWritesOnlyChanges(t *testing.T) {
	st, ids := planStore(t, "bab")
	id := ids["bab"]
	written, owned, err := st.SaveBillingSync(nil, id, &planChange{Plan: "personal", Packs: nil, Reason: "subscription sub_1 active"}, false, nil, planNow)
	if err != nil || !written || !owned {
		t.Fatalf("no row: written %v owned %v err %v", written, owned, err)
	}
	row, _ := st.AccountPlan(id)
	if row.Revision != 1 || row.Source != PlanSourceBilling || row.Plan != "personal" || row.UpdatedBy != "billing" || len(row.Packs) != 0 {
		t.Fatalf("row = %+v", row)
	}
	written, owned, err = st.SaveBillingSync(nil, id, &planChange{Plan: "personal", Packs: map[string]int{}, Reason: "subscription sub_1 active"}, false, nil, planNow.Add(time.Hour))
	if err != nil || written || !owned {
		t.Fatalf("same again: written %v owned %v err %v", written, owned, err)
	}
	if row, _ := st.AccountPlan(id); row.Revision != 1 {
		t.Fatalf("unchanged write bumped the revision: %+v", row)
	}
	written, _, err = st.SaveBillingSync(nil, id, &planChange{Plan: "personal", Packs: map[string]int{"apps": 1}, Reason: "subscription sub_1 active"}, false, nil, planNow)
	if err != nil || !written {
		t.Fatalf("packs changed: written %v err %v", written, err)
	}
	if row, _ := st.AccountPlan(id); row.Revision != 2 || row.Packs["apps"] != 1 {
		t.Fatalf("row = %+v", row)
	}
}

func TestSetBillingPlanTakesDefaultRows(t *testing.T) {
	st, ids := planStore(t, "bab")
	if _, err := st.EnsureDefaultPlans("free", planNow); err != nil {
		t.Fatal(err)
	}
	written, owned, err := st.SaveBillingSync(nil, ids["bab"], &planChange{Plan: "personal", Packs: nil, Reason: "subscription sub_1 active"}, false, nil, planNow)
	if err != nil || !written || !owned {
		t.Fatalf("written %v owned %v err %v", written, owned, err)
	}
	if row, _ := st.AccountPlan(ids["bab"]); row.Source != PlanSourceBilling || row.Plan != "personal" || row.Revision != 2 {
		t.Fatalf("row = %+v", row)
	}
	// A default row that already says the default plan, written by
	// billing as the default plan: the source still becomes billing.
	st2, ids2 := planStore(t, "bdk")
	if _, err := st2.EnsureDefaultPlans("free", planNow); err != nil {
		t.Fatal(err)
	}
	if written, _, err := st2.SaveBillingSync(nil, ids2["bdk"], &planChange{Plan: "free", Packs: nil, Reason: "subscription sub_1 ended"}, false, nil, planNow); err != nil || !written {
		t.Fatalf("default to billing-owned free: written %v err %v", written, err)
	}
}

func TestSetBillingPlanLeavesSponsoredAndOperatorRows(t *testing.T) {
	for _, source := range []string{PlanSourceSponsored, PlanSourceOperator} {
		st, ids := planStore(t, "bab")
		var sponsored *plans.Limits
		if source == PlanSourceSponsored {
			sponsored = &plans.Limits{RunningThings: 50}
		}
		if _, err := st.SetAccountPlan(ids["bab"], "free", nil, 0, source, sponsored, "by hand", "op@example.com", planNow); err != nil {
			t.Fatal(err)
		}
		before, _ := st.AccountPlan(ids["bab"])
		written, owned, err := st.SaveBillingSync(nil, ids["bab"], &planChange{Plan: "personal", Packs: map[string]int{"apps": 2}, Reason: "subscription sub_1 active"}, false, nil, planNow.Add(time.Hour))
		if err != nil || written || owned {
			t.Fatalf("%s: written %v owned %v err %v", source, written, owned, err)
		}
		after, _ := st.AccountPlan(ids["bab"])
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("%s row changed:\n%+v\n%+v", source, before, after)
		}
	}
}

func TestSetBillingPlanKeepsThrottleWhenUnchanged(t *testing.T) {
	st, ids := planStore(t, "bab")
	if _, _, err := st.SaveBillingSync(nil, ids["bab"], &planChange{Plan: "personal", Packs: nil, Reason: "subscription sub_1 active"}, false, nil, planNow); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAccountThrottle(ids["bab"], &plans.Throttle{Bandwidth: true, Until: planNow.Add(24 * time.Hour)}, planNow); err != nil {
		t.Fatal(err)
	}
	if written, _, err := st.SaveBillingSync(nil, ids["bab"], &planChange{Plan: "personal", Packs: nil, Reason: "subscription sub_1 active"}, false, nil, planNow.Add(time.Hour)); err != nil || written {
		t.Fatalf("written %v err %v", written, err)
	}
	if row, _ := st.AccountPlan(ids["bab"]); row.Throttle == nil || !row.Throttle.Bandwidth {
		t.Fatalf("throttle lost: %+v", row)
	}
}

func TestSetBillingPlanRefusesADeletedAccount(t *testing.T) {
	st, ids := planStore(t, "bab")
	if _, err := st.db.Exec(`UPDATE accounts SET deleted_at = 1 WHERE id = ?`, ids["bab"]); err != nil {
		t.Fatal(err)
	}
	// A deleted or missing account writes nothing, and the sync treats it
	// as done rather than retrying for ever.
	for _, id := range []int64{ids["bab"], 99999} {
		written, owned, err := st.SaveBillingSync(nil, id, &planChange{Plan: "personal", Reason: "x"}, true, lapseCaps, planNow)
		if err != nil || written || owned {
			t.Fatalf("account %d: written %v owned %v err %v", id, written, owned, err)
		}
		if row, _ := st.AccountPlan(id); row != nil {
			t.Fatalf("account %d: plan row written: %+v", id, row)
		}
	}
}
