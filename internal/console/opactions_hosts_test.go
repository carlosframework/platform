package console

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// opHeldFixture is lapseFixture's account (shop and blog) on an apps domain,
// with a worker and a catch-all custom domain on shop.
func opHeldFixture(t *testing.T) (*consoleFixture, *Account) {
	t.Helper()
	fx, acct, _ := lapseFixture(t)
	fx.srv.cfg.AppsDomain = "apps.example.test"
	lapseSidecarRec(t, fx, acct, "shop", "jobs", at(-90))
	lapseClaim(t, fx, acct, "shop", "www.shop.example", true, at(-90))
	lapseClaim(t, fx, acct, "blog", "blog.example", false, at(-90))
	return fx, acct
}

func holdAccount(t *testing.T, fx *consoleFixture, acct *Account) int64 {
	t.Helper()
	return openAct(t, fx.st, OperatorAction{Kind: actionAccount, AccountID: acct.ID, Account: acct.Sqid, Reason: "r", By: modOwner}, planNow)
}

func holdApp(t *testing.T, fx *consoleFixture, acct *Account, app string) int64 {
	t.Helper()
	return openAct(t, fx.st, OperatorAction{Kind: actionApp, AccountID: acct.ID, Account: acct.Sqid, App: app, Reason: "r", By: modOwner}, planNow)
}

func converge(t *testing.T, fx *consoleFixture, acct *Account) {
	t.Helper()
	if err := fx.srv.convergeActions(context.Background(), acct, planNow); err != nil {
		t.Fatal(err)
	}
}

func undo(t *testing.T, fx *consoleFixture, id int64) {
	t.Helper()
	if err := fx.st.UndoAction(context.Background(), id, modOwner, "r", planNow); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorHosts(t *testing.T) {
	fx, acct := opHeldFixture(t)
	q := acct.Sqid
	shop := []string{"shop." + q + ".apps.example.test", "*.shop." + q + ".apps.example.test",
		"shop-0.example.com", "shop-1.example.com", "shop-2.example.com", provision.SidecarHost("jobs", "shop", q),
		"www.shop.example", "*.www.shop.example"}
	whole := append(slices.Clone(shop), q+".apps.example.test", "*."+q+".apps.example.test",
		"blog."+q+".apps.example.test", "*.blog."+q+".apps.example.test",
		"blog-0.example.com", "blog-1.example.com", "blog.example")
	slices.Sort(shop)
	slices.Sort(whole)

	appID := holdApp(t, fx, acct, "shop")
	converge(t, fx, acct)
	if got := publishedDisabled(t, fx, acct); !slices.Equal(got, shop) {
		t.Fatalf("shop taken down: published\n%v, want\n%v", got, shop)
	}
	acctID := holdAccount(t, fx, acct)
	converge(t, fx, acct)
	if got := publishedDisabled(t, fx, acct); !slices.Equal(got, whole) {
		t.Fatalf("account suspended: published\n%v, want\n%v", got, whole)
	}
	if got := disabledOf(t, fx, acct); got != nil {
		t.Errorf("the lapse list = %v, want untouched", got)
	}
	undo(t, fx, acctID)
	converge(t, fx, acct)
	if got := publishedDisabled(t, fx, acct); !slices.Equal(got, shop) {
		t.Fatalf("account restored, shop still down: published\n%v, want\n%v", got, shop)
	}
	undo(t, fx, appID)
	converge(t, fx, acct)
	if got := publishedDisabled(t, fx, acct); got != nil {
		t.Fatalf("all restored: published %v, want none", got)
	}
}

// TestOperatorHostsNewThings: the pass picks up what appeared after a
// suspension, and the account's own wildcard covers it before that.
func TestOperatorHostsNewThings(t *testing.T) {
	fx, acct := opHeldFixture(t)
	holdAccount(t, fx, acct)
	converge(t, fx, acct)
	if !slices.Contains(publishedDisabled(t, fx, acct), "*."+acct.Sqid+".apps.example.test") {
		t.Fatal("no wildcard for the account's own names")
	}
	lapseApp_(t, fx, acct, "late", at(0))
	lapseInstanceRec(t, fx, acct, "late", "late.example.com", at(0))
	fx.srv.planLimitsPass(context.Background(), planNow.Add(actionRecheck))
	if !slices.Contains(publishedDisabled(t, fx, acct), "late.example.com") {
		t.Error("the pass did not turn off a host created after the suspension")
	}
}

// opFailListStore fails listings under one prefix.
type opFailListStore struct {
	release.Store
	prefix string
}

func (f *opFailListStore) List(ctx context.Context, prefix string) ([]string, error) {
	if f.prefix != "" && strings.HasPrefix(prefix, f.prefix) {
		return nil, fmt.Errorf("listing failed")
	}
	return f.Store.List(ctx, prefix)
}

// TestOperatorHostsFailedRead: a listing that fails still turns off the
// computed names, says so, and never shortens a list in force.
func TestOperatorHostsFailedRead(t *testing.T) {
	ctx := context.Background()
	fx, acct := opHeldFixture(t)
	fail := &opFailListStore{Store: fx.srv.cfg.Releases, prefix: "apps/" + acct.Sqid + "/shop/"}
	fx.srv.cfg.Releases = fail
	holdAccount(t, fx, acct)
	if err := fx.srv.convergeActions(ctx, acct, planNow); err == nil {
		t.Error("a failed listing was not reported")
	}
	got := publishedDisabled(t, fx, acct)
	for _, h := range []string{"*." + acct.Sqid + ".apps.example.test", "blog-0.example.com"} {
		if !slices.Contains(got, h) {
			t.Errorf("published %v, want %s in it", got, h)
		}
	}
	fail.prefix = ""
	converge(t, fx, acct)
	before := publishedDisabled(t, fx, acct)
	fail.prefix = "apps/" + acct.Sqid + "/shop/"
	if err := fx.srv.convergeActions(ctx, acct, planNow); err == nil {
		t.Error("a failed listing was not reported")
	}
	if got := publishedDisabled(t, fx, acct); !slices.Equal(got, before) {
		t.Errorf("a failed listing changed the list to\n%v, want\n%v", got, before)
	}
}

// TestOperatorHostsOutlivePlanChanges: no plan change, sponsorship or lapse
// pass clears them, and a lapse's own list is merged in, not replaced.
func TestOperatorHostsOutlivePlanChanges(t *testing.T) {
	ctx := context.Background()
	fx, acct, _ := lapseFixture(t)
	lapseAndTurnOff(t, fx, acct)
	holdApp(t, fx, acct, "shop")
	converge(t, fx, acct)
	held := func(when string, lapsed bool) {
		t.Helper()
		got := publishedDisabled(t, fx, acct)
		if !slices.Contains(got, "shop-0.example.com") || slices.Contains(got, "blog-0.example.com") || slices.Contains(got, "blog-1.example.com") != lapsed || !slices.IsSorted(got) {
			t.Errorf("%s: published %v (blog-1 wanted: %v)", when, got, lapsed)
		}
	}
	held("both", true)
	later := planNow.Add(week + time.Hour)
	fx.srv.planGracePass(ctx, later)
	fx.srv.planLimitsPass(ctx, later)
	held("after a grace pass", true)
	applyPlan(t, fx, acct, "personal", nil, nil, later)
	held("after paying", false)
	applyPlan(t, fx, acct, "free", nil, &plans.Limits{RunningThings: 99}, later)
	held("after a sponsorship", false)
}

// TestConvergeActionsNeedsAPlan: with no catalogue, or a plan it can't
// price, the error says the hosts are not off.
func TestConvergeActionsNeedsAPlan(t *testing.T) {
	ctx := context.Background()
	fx, acct := opHeldFixture(t)
	holdAccount(t, fx, acct)
	if _, err := fx.st.db.Exec(`UPDATE account_plans SET plan = 'gone' WHERE account_id = ?`, acct.ID); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.convergeActions(ctx, acct, planNow); err == nil {
		t.Error("a plan the catalogue can't price reported success")
	}
	fx.srv.cfg.PlanCatalog = nil
	if err := fx.srv.convergeActions(ctx, acct, planNow); !errors.Is(err, errNoPlanCatalog) {
		t.Errorf("no catalogue = %v, want errNoPlanCatalog", err)
	}
}
