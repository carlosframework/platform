package console

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
)

func approveAt(t *testing.T, fx *consoleFixture, sqid string, at time.Time) {
	t.Helper()
	if _, err := objstore.PutEntitlement(context.Background(), fx.rel, sqid, &objstore.Entitlement{
		Applied:  &objstore.Applied{By: "owner@example.com", At: at.Add(-time.Hour)},
		Decision: &objstore.Decision{Approved: true, By: "op@keymail.dev", At: at},
	}, ""); err != nil {
		t.Fatal(err)
	}
}

// Free accounts approved for object storage before the draft's cutoff keep
// 1 GB (#1076); later approvals, pending applications and other plans keep
// nothing, and the kept figure reaches the published record.
func TestKeptStorageGrandfathersApprovedFreeAccounts(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = draftFreeStorageCatalog(t)
	cutoff := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)

	early := planAccount(t, fx, 601)   // Free, approved before the cutoff: keeps 1 GB
	late := planAccount(t, fx, 602)    // Free, approved after it: 50 MB
	pending := planAccount(t, fx, 603) // Free, applied, undecided: 50 MB
	paid := planAccount(t, fx, 604)    // Personal, approved early: its own 25 GB
	approveAt(t, fx, early.Sqid, cutoff.Add(-48*time.Hour))
	approveAt(t, fx, late.Sqid, cutoff.Add(time.Hour))
	if _, err := objstore.PutEntitlement(context.Background(), fx.rel, pending.Sqid, &objstore.Entitlement{
		Applied: &objstore.Applied{By: "x@example.com", At: cutoff.Add(-72 * time.Hour)},
	}, ""); err != nil {
		t.Fatal(err)
	}
	approveAt(t, fx, paid.Sqid, cutoff.Add(-48*time.Hour))
	if _, err := fx.st.SetAccountPlan(paid.ID, "personal", nil, PlanSourceOperator, nil, "test", "op", time.Now()); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	fx.srv.planLimitsPass(context.Background(), now)
	fx.srv.planLimitsPass(context.Background(), now) // idempotent

	want := map[*Account]int64{early: 1 << 30, late: 50 << 20, pending: 50 << 20, paid: 25 << 30}
	for acct, bytes := range want {
		l, err := fx.srv.EffectiveLimits(acct)
		if err != nil || l == nil || l.StorageBytes != bytes {
			t.Errorf("%s: effective storage %v, %v; want %d", acct.Sqid, l, err, bytes)
		}
		rec, _ := readLimits(t, fx, acct.Sqid)
		if rec == nil || rec.Limits.StorageBytes != bytes {
			t.Errorf("%s: published record %+v, want storage %d", acct.Sqid, rec, bytes)
		}
	}
	row, err := fx.st.AccountPlan(early.ID)
	if err != nil || row.Kept == nil || row.Kept.StorageBytes != 1<<30 || planRowSponsored(row) {
		t.Fatalf("early row = %+v, %v; want 1 GB kept and not sponsored", row, err)
	}
	// Kept is the earlier offer, not a sponsorship: the scan requirement
	// and the hourly mail limit still hold.
	if l, _ := fx.srv.EffectiveLimits(early); !l.StorageScanRequired || l.EmailPerHour != 5 {
		t.Errorf("kept account lost the plan's other limits: %+v", l)
	}
	for _, acct := range []*Account{late, pending, paid} {
		if row, _ := fx.st.AccountPlan(acct.ID); row.Kept != nil {
			t.Errorf("%s kept %+v", acct.Sqid, row.Kept)
		}
	}
}

// A catalog without kept_storage settles nothing and reads no entitlement.
func TestKeptStorageNeedsTheCatalogField(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 611)
	approveAt(t, fx, acct.Sqid, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	fx.srv.planLimitsPass(context.Background(), time.Now())
	if row, _ := fx.st.AccountPlan(acct.ID); row == nil || row.Kept != nil {
		t.Fatalf("row = %+v, want a row with nothing kept", row)
	}
}

// Until kept storage is settled, nothing acts on the lowered figure (Astra
// #1076 R1 finding 3): the limits pass publishes nothing and the storage
// cap is unmeasured. Once the entitlements can be read, both go ahead with
// the kept figure.
func TestKeptStorageUnsettledHoldsBackTheNewFigure(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = draftFreeStorageCatalog(t)
	acct := planAccount(t, fx, 621)
	approveAt(t, fx, acct.Sqid, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	good := fx.srv.cfg.Releases
	fx.srv.cfg.Releases = entitlementListErrorStore{Store: good}
	now := time.Now()
	fx.srv.planLimitsPass(context.Background(), now)
	if rec, _ := readLimits(t, fx, acct.Sqid); rec != nil {
		t.Fatalf("published %+v before kept storage was settled", rec.Limits)
	}
	l, _ := fx.srv.EffectiveLimits(acct)
	if _, errs := fx.srv.measureCaps(context.Background(), acct, l, now); !errors.Is(errs[capStorage], errKeptUnsettled) {
		t.Fatalf("storage cap measured while unsettled: %v", errs[capStorage])
	}
	fx.srv.cfg.Releases = good
	fx.srv.planLimitsPass(context.Background(), now)
	if rec, _ := readLimits(t, fx, acct.Sqid); rec == nil || rec.Limits.StorageBytes != 1<<30 {
		t.Fatalf("after the retry: %+v, want 1 GB kept", rec)
	}
	if _, errs := fx.srv.measureCaps(context.Background(), acct, l, now); errors.Is(errs[capStorage], errKeptUnsettled) {
		t.Fatal("storage cap still unmeasured after settling")
	}
}
