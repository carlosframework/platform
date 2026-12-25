package console

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/release"
)

// deniedStoreFixture: plans on, titogo's own store granted on a fake
// provisioner.
func deniedStoreFixture(t *testing.T, code string) (*consoleFixture, *objstore.MemProvisioner, *Account) {
	t.Helper()
	fx, fake, token, _ := storeArmed(t, code)
	grantStore(t, fx, token)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx) // the fixture account is ops
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	return fx, fake, acct
}

func storageRow(acct *Account, used, limit int64, firstOver time.Time) capState {
	st := evaluateCap(nil, capStorage, used, limit, firstOver)
	st.AccountID = acct.ID
	return st
}

func titogoStore(t *testing.T, fx *consoleFixture) *objstore.Record {
	t.Helper()
	rec, _, err := objstore.Get(context.Background(), fx.rel, release.OpsAccount, "titogo")
	if err != nil || rec == nil {
		t.Fatalf("titogo store: %+v, %v", rec, err)
	}
	return rec
}

func hasWriteDeny(t *testing.T, policy string) bool {
	t.Helper()
	var doc struct {
		Statement []struct {
			Effect    string
			Action    []string
			Condition map[string]any
		}
	}
	if err := json.Unmarshal([]byte(policy), &doc); err != nil {
		t.Fatalf("policy: %v\n%s", err, policy)
	}
	for _, st := range doc.Statement {
		if st.Effect == "Deny" && len(st.Action) == 1 && st.Action[0] == "s3:PutObject" && st.Condition == nil {
			return true
		}
	}
	return false
}

func TestStorageDenyDue(t *testing.T) {
	acct := &Account{ID: 1}
	st := storageRow(acct, 150, 100, planNow)
	if storageDenyDue(st, planNow.Add(time.Hour)) {
		t.Error("due in grace")
	}
	st.NoticeAt = planNow
	if !storageDenyDue(st, planNow.Add(7*24*time.Hour)) {
		t.Error("not due with grace over and notice 7 days old")
	}
	ceiling := storageRow(acct, 200, 100, planNow)
	if !storageDenyDue(ceiling, planNow.Add(time.Minute)) {
		t.Error("not due at twice the cap")
	}
}

func TestStorageDenySetAfterGrace(t *testing.T) {
	fx, fake, acct := deniedStoreFixture(t, "code-plan-store-deny")
	st := storageRow(acct, 2_000_000_000, 1_500_000_000, planNow.Add(-10*24*time.Hour))
	st.NoticeAt = planNow.Add(-9 * 24 * time.Hour)
	if err := fx.srv.convergeStorageDeny(context.Background(), acct, st, true, planNow); err != nil {
		t.Fatal(err)
	}
	rec := titogoStore(t, fx)
	if rec.WritesDenied == nil {
		t.Fatal("record not marked")
	}
	if !hasWriteDeny(t, fake.PolicyFor(rec.Provisioned.IAMUser)) {
		t.Fatalf("policy has no write deny:\n%s", fake.PolicyFor(rec.Provisioned.IAMUser))
	}
	events, _ := fx.st.Events(acct.ID, "titogo", 10)
	found := false
	for _, e := range events {
		found = found || e.Action == "store.writes_denied"
	}
	if !found {
		t.Errorf("no store.writes_denied audit: %+v", events)
	}
}

func TestStorageDenyClearsWhenBackUnder(t *testing.T) {
	fx, fake, acct := deniedStoreFixture(t, "code-plan-store-clear")
	st := storageRow(acct, 3_000_000_000, 1_000_000_000, planNow)
	if err := fx.srv.convergeStorageDeny(context.Background(), acct, st, true, planNow); err != nil {
		t.Fatal(err)
	}
	under := storageRow(acct, 500_000_000, 1_000_000_000, planNow)
	if err := fx.srv.convergeStorageDeny(context.Background(), acct, under, true, planNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rec := titogoStore(t, fx)
	if rec.WritesDenied != nil || hasWriteDeny(t, fake.PolicyFor(rec.Provisioned.IAMUser)) {
		t.Fatal("deny not lifted when usage fell under the cap")
	}
	events, _ := fx.st.Events(acct.ID, "titogo", 10)
	found := false
	for _, e := range events {
		found = found || e.Action == "store.writes_allowed"
	}
	if !found {
		t.Errorf("no store.writes_allowed audit")
	}
}

func TestStorageDenyUnchangedWhenUnmeasured(t *testing.T) {
	fx, _, acct := deniedStoreFixture(t, "code-plan-store-unknown")
	if err := fx.srv.convergeStorageDeny(context.Background(), acct, storageRow(acct, 3_000_000_000, 1_000_000_000, planNow), true, planNow); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.convergeStorageDeny(context.Background(), acct, capState{}, false, planNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if titogoStore(t, fx).WritesDenied == nil {
		t.Fatal("an unmeasured pass cleared the deny")
	}
}

func TestStorageDenyWithoutACatalogUnchanged(t *testing.T) {
	fx, _, acct := deniedStoreFixture(t, "code-plan-store-off")
	fx.srv.cfg.PlanCatalog = nil
	if err := fx.srv.convergeStorageDeny(context.Background(), acct, storageRow(acct, 3_000_000_000, 1_000_000_000, planNow), true, planNow); err != nil {
		t.Fatal(err)
	}
	if titogoStore(t, fx).WritesDenied != nil {
		t.Fatal("denied with plans off")
	}
}

// failingStore fails EnsureUser while fail is set.
type failingStore struct {
	*objstore.MemProvisioner
	fail bool
}

func (f *failingStore) EnsureUser(ctx context.Context, name, path, bucketARN string, deny *objstore.DenyTag, mode objstore.DenyMode) (string, error) {
	if f.fail {
		return "", errors.New("iam down")
	}
	return f.MemProvisioner.EnsureUser(ctx, name, path, bucketARN, deny, mode)
}

// Finding 1: a regrant that failed is retried on the next pass.
func TestStorageDenyRetriesAFailedRegrant(t *testing.T) {
	fx, fake, acct := deniedStoreFixture(t, "code-plan-store-retry")
	flaky := &failingStore{MemProvisioner: fake, fail: true}
	fx.srv.cfg.StoreProvisioner = flaky
	st := storageRow(acct, 3_000_000_000, 1_000_000_000, planNow)
	if err := fx.srv.convergeStorageDeny(context.Background(), acct, st, true, planNow); err == nil {
		t.Fatal("a failed regrant reported success")
	}
	flaky.fail = false
	if err := fx.srv.convergeStorageDeny(context.Background(), acct, st, true, planNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rec := titogoStore(t, fx)
	if !hasWriteDeny(t, fake.PolicyFor(rec.Provisioned.IAMUser)) {
		t.Fatal("the deny never reached the policy after the regrant failed once")
	}
}

// Finding 5: a plan without a storage limit lifts an existing deny.
func TestStorageDenyClearedWhenLimitRemoved(t *testing.T) {
	fx, fake, acct := deniedStoreFixture(t, "code-plan-store-nolimit")
	if err := fx.srv.convergeStorageDeny(context.Background(), acct, storageRow(acct, 3_000_000_000, 1_000_000_000, planNow), true, planNow); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(exampleCatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	c, err := plans.ParseCatalog([]byte(strings.Replace(string(b), `"storage_bytes": 1073741824,`, `"storage_bytes": 0,`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.PlanCatalog = c
	fx.srv.planGracePass(context.Background(), planNow.Add(time.Hour))
	rec := titogoStore(t, fx)
	if rec.WritesDenied != nil || hasWriteDeny(t, fake.PolicyFor(rec.Provisioned.IAMUser)) {
		t.Fatal("removing the storage limit left the deny in place")
	}
}
