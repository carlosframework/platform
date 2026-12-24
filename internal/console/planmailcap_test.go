package console

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/release"
)

// capFixture is planMailFixture with both apps on the cap `carlos email
// enable` used to write whatever the plan: 50 a day.
func capFixture(t *testing.T) (*consoleFixture, *Account) {
	t.Helper()
	fx := planMailFixture(t)
	for _, app := range []string{"blog", "shop"} {
		if _, err := mail.ApplyGrant(context.Background(), fx.rel, release.OpsAccount, app, []string{"x.com"}, 50, "tier:free", "tier", planMailNow); err != nil {
			t.Fatal(err)
		}
	}
	acct, err := fx.st.AccountBySqid(release.OpsAccount)
	if err != nil || acct == nil {
		t.Fatalf("account: %v", err)
	}
	return fx, acct
}

func setPlan(t *testing.T, fx *consoleFixture, acct *Account, plan string, packs map[string]int, now time.Time) {
	t.Helper()
	if err := fx.srv.applyAccountPlan(context.Background(), acct, plan, packs, PlanSourceOperator, nil, "test", "ops@example.test", now); err != nil {
		t.Fatal(err)
	}
}

func grantOf(t *testing.T, fx *consoleFixture, app, id string) *mail.GrantBlock {
	t.Helper()
	sn, _, err := mail.GetSender(context.Background(), fx.rel, release.OpsAccount, app, id)
	if err != nil || sn == nil || sn.Grant == nil {
		t.Fatalf("sender %s/%s: %+v, %v", app, id, sn, err)
	}
	return sn.Grant
}

func TestPlanSenderCap(t *testing.T) {
	const most = 1<<61 - 1
	for _, c := range []struct {
		name           string
		limit, ceiling int
		want           int
	}{
		{"the free plan keeps the default", 50, 10000, 50},
		{"a paid plan gets the account's pause point", 1000, 10000, 2000},
		{"never above the ceiling", 8000, 10000, 10000},
		{"an unlimited sponsored account stops at the ceiling", most, 10000, 10000},
		{"a plan with no email limit keeps the default", 0, 10000, 50},
		{"the default is never above the ceiling", 25, 25, 25},
	} {
		if got := planSenderCap(&plans.Limits{EmailPerDay: c.limit}, plans.Limits{EmailPerDay: c.ceiling}); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

func TestPaidPlanRaisesEverySenderCap(t *testing.T) {
	fx, acct := capFixture(t)
	setPlan(t, fx, acct, "personal", nil, planMailNow)
	for _, app := range []string{"blog", "shop"} {
		g := grantOf(t, fx, app, mail.SenderAppID)
		if g.DailyCap != 2000 || g.Source != mail.GrantSourcePlan {
			t.Errorf("%s grant = %+v, want 2000 from the plan", app, g)
		}
		if len(g.Domains) != 1 || g.Domains[0] != "x.com" {
			t.Errorf("%s domains = %v, want them kept", app, g.Domains)
		}
	}
	setPlan(t, fx, acct, "personal", map[string]int{"email": 1}, planMailNow)
	if g := grantOf(t, fx, "blog", mail.SenderAppID); g.DailyCap != 4000 {
		t.Errorf("with an email pack = %d, want 4000", g.DailyCap)
	}
	setPlan(t, fx, acct, "free", nil, planMailNow)
	if g := grantOf(t, fx, "blog", mail.SenderAppID); g.DailyCap != 50 {
		t.Errorf("back on free = %d, want 50", g.DailyCap)
	}
}

// An account that was already paying when this shipped: no plan change ever
// comes, so the hourly pass has to do it.
func TestGracePassRaisesCapsOfAccountsAlreadyPaying(t *testing.T) {
	fx, acct := capFixture(t)
	if _, err := fx.st.SetAccountPlan(acct.ID, "personal", nil, PlanSourceBilling, nil, "", "billing", planMailNow); err != nil {
		t.Fatal(err)
	}
	fx.srv.planGracePass(context.Background(), planMailNow)
	if g := grantOf(t, fx, "blog", mail.SenderAppID); g.DailyCap != 2000 {
		t.Fatalf("cap = %d, want 2000", g.DailyCap)
	}
}

func TestPlanCapLeavesAnOperatorsCap(t *testing.T) {
	fx, acct := capFixture(t)
	if _, err := mail.ApplyGrant(context.Background(), fx.rel, release.OpsAccount, "blog", []string{"x.com"}, 5000, "operator", "ops@example.test", planMailNow); err != nil {
		t.Fatal(err)
	}
	setPlan(t, fx, acct, "personal", nil, planMailNow)
	if g := grantOf(t, fx, "blog", mail.SenderAppID); g.DailyCap != 5000 || g.Source != "operator" {
		t.Fatalf("grant = %+v, want the operator's 5000", g)
	}
	if g := grantOf(t, fx, "shop", mail.SenderAppID); g.DailyCap != 2000 {
		t.Fatalf("shop = %d, want 2000", g.DailyCap)
	}
}

func pauseAs(t *testing.T, fx *consoleFixture, app, kind string) {
	t.Helper()
	if _, err := mail.SetSenderPaused(context.Background(), fx.rel, fx.srv.cfg.MailProvisioner, release.OpsAccount, app, mail.SenderAppID, true, kind, planMailNow); err != nil {
		t.Fatal(err)
	}
}

func paused(t *testing.T, fx *consoleFixture, app string) bool {
	t.Helper()
	sn, _, err := mail.GetSender(context.Background(), fx.rel, release.OpsAccount, app, mail.SenderAppID)
	if err != nil || sn == nil {
		t.Fatalf("sender: %v", err)
	}
	return mail.EffectivePause(sn) != nil
}

// Paying raises the cap at once, but the pause the old cap caused today
// clears on the UTC day roll.
func TestPaidPlanLeavesTodaysCapPauseToTheDayRoll(t *testing.T) {
	fx, acct := capFixture(t)
	sends(t, fx, "blog", 50, planMailNow)
	pauseAs(t, fx, "blog", mail.PauseKindCap)
	fx.srv.at(planMailNow)
	setPlan(t, fx, acct, "personal", nil, planMailNow)
	if g := grantOf(t, fx, "blog", mail.SenderAppID); g.DailyCap != 2000 {
		t.Fatalf("cap = %d, want it raised while paused", g.DailyCap)
	}
	if !paused(t, fx, "blog") {
		t.Fatal("lifted the same day")
	}
	if err := fx.srv.at(planMailNow.Add(24*time.Hour)).resumePlanMail(context.Background(), acct); err != nil {
		t.Fatal(err)
	}
	if paused(t, fx, "blog") {
		t.Fatal("still paused the next day")
	}
}

func TestPaidPlanLeavesOtherPauses(t *testing.T) {
	fx, acct := capFixture(t)
	sends(t, fx, "blog", 60, planMailNow)
	pauseAs(t, fx, "blog", mail.PauseKindRate)
	pauseAs(t, fx, "shop", "")
	setPlan(t, fx, acct, "personal", nil, planMailNow)
	for app, kind := range map[string]string{"blog": mail.PauseKindRate, "shop": ""} {
		sn, _, err := mail.GetSender(context.Background(), fx.rel, release.OpsAccount, app, mail.SenderAppID)
		if err != nil {
			t.Fatal(err)
		}
		if pz := mail.EffectivePause(sn); pz == nil || pz.Kind != kind {
			t.Errorf("%s pause = %+v, want kind %q kept", app, pz, kind)
		}
		if sn.Grant.DailyCap != 2000 {
			t.Errorf("%s cap = %d, want it raised while paused", app, sn.Grant.DailyCap)
		}
	}
}

func TestPlanCapWithoutACatalogChangesNothing(t *testing.T) {
	fx, acct := capFixture(t)
	if _, err := fx.st.SetAccountPlan(acct.ID, "personal", nil, PlanSourceBilling, nil, "", "billing", planMailNow); err != nil {
		t.Fatal(err)
	}
	catalog := fx.srv.cfg.PlanCatalog
	converge := func() *mail.GrantBlock {
		t.Helper()
		if err := fx.srv.at(planMailNow).resumePlanMail(context.Background(), acct); err != nil {
			t.Fatal(err)
		}
		return grantOf(t, fx, "blog", mail.SenderAppID)
	}
	fx.srv.cfg.PlanCatalog = nil
	if g := converge(); g.DailyCap != 50 || g.Source != "tier:free" {
		t.Fatalf("grant = %+v, want it untouched", g)
	}
	fx.srv.cfg.PlanCatalog = catalog
	if g := converge(); g.DailyCap != 2000 {
		t.Fatalf("with the catalog back = %+v, want 2000", g)
	}
}

// An instance sender's grant names no cap, which reads as the default, so
// it follows the plan like the app sender does.
func TestPaidPlanRaisesInstanceSenders(t *testing.T) {
	fx, acct := capFixture(t)
	id, err := mail.InstanceSenderID("a.shop.example")
	if err != nil {
		t.Fatal(err)
	}
	sn := &mail.Sender{ID: id, Scope: mail.ScopeInstance, Host: "a.shop.example", Source: mail.SourceDomain,
		Grant: &mail.GrantBlock{Source: "instance", At: planMailNow, By: "owner@example.test", Addresses: []string{"a@x.com"}}}
	if _, err := mail.PutSender(context.Background(), fx.rel, release.OpsAccount, "shop", sn, ""); err != nil {
		t.Fatal(err)
	}
	setPlan(t, fx, acct, "personal", nil, planMailNow)
	g := grantOf(t, fx, "shop", id)
	if g.DailyCap != 2000 || len(g.Addresses) != 1 {
		t.Fatalf("grant = %+v, want 2000 and its address kept", g)
	}
}

// An operator who sets the very number the plan gives has still decided it.
func TestOperatorsInstanceCapEqualToThePlansSurvivesAPack(t *testing.T) {
	fx, acct := capFixture(t)
	ctx := context.Background()
	const host = "a.shop.example"
	id, err := mail.InstanceSenderID(host)
	if err != nil {
		t.Fatal(err)
	}
	sn := &mail.Sender{ID: id, Scope: mail.ScopeInstance, Host: host, Source: mail.SourceDomain,
		Grant: &mail.GrantBlock{Source: "instance", At: planMailNow}}
	if _, err := mail.PutSender(ctx, fx.rel, release.OpsAccount, "shop", sn, ""); err != nil {
		t.Fatal(err)
	}
	setPlan(t, fx, acct, "personal", nil, planMailNow)
	if _, _, err := mail.SetInstanceSenderCap(ctx, fx.rel, release.OpsAccount, "shop", host, 2000, "ops@example.test", planMailNow); err != nil {
		t.Fatal(err)
	}
	setPlan(t, fx, acct, "personal", map[string]int{"email": 1}, planMailNow)
	if g := grantOf(t, fx, "shop", id); g.DailyCap != 2000 || g.Source != "operator" {
		t.Fatalf("grant = %+v, want the operator's 2000", g)
	}
}

// capStore fails writes of failPut and reads of failGet, and runs afterPut
// once, after a write of putKey.
type capStore struct {
	release.Store
	failPut, failGet, putKey string
	afterPut                 func()
}

func (c *capStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if c.failGet != "" && key == c.failGet {
		return nil, "", errors.New("store is down")
	}
	return c.Store.Get(ctx, key)
}

func (c *capStore) Put(ctx context.Context, key string, b []byte, etag string) (string, error) {
	if c.failPut != "" && key == c.failPut {
		return "", errors.New("store is down")
	}
	e, err := c.Store.Put(ctx, key, b, etag)
	if err == nil && c.afterPut != nil && key == c.putKey {
		f := c.afterPut
		c.afterPut = nil
		f()
	}
	return e, err
}

// One app whose record cannot be written does not hold back the next.
func TestOneFailingSenderDoesNotHoldBackTheOthers(t *testing.T) {
	fx, acct := capFixture(t)
	if _, err := fx.st.SetAccountPlan(acct.ID, "personal", nil, PlanSourceBilling, nil, "", "billing", planMailNow); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.Releases = &capStore{Store: fx.rel, failPut: mail.SenderKey(release.OpsAccount, "blog", mail.SenderAppID)}
	if err := fx.srv.at(planMailNow).resumePlanMail(context.Background(), acct); err == nil || !strings.Contains(err.Error(), "blog") {
		t.Fatalf("err = %v, want blog's failure", err)
	}
	if g := grantOf(t, fx, "shop", mail.SenderAppID); g.DailyCap != 2000 {
		t.Fatalf("shop = %d, want 2000", g.DailyCap)
	}
}

// Nor does an app sender that cannot be read hold back its own app's
// instances: their caps rise, and their pauses are left for the next pass.
func TestAnUnreadableAppSenderDoesNotHoldBackItsInstances(t *testing.T) {
	fx, acct := capFixture(t)
	ctx := context.Background()
	id, err := mail.InstanceSenderID("a.shop.example")
	if err != nil {
		t.Fatal(err)
	}
	yesterday := planMailNow.Add(-24 * time.Hour)
	sn := &mail.Sender{ID: id, Scope: mail.ScopeInstance, Host: "a.shop.example", Source: mail.SourceDomain,
		Grant: &mail.GrantBlock{Source: "instance", At: planMailNow, Addresses: []string{"a@x.com"}},
		Pause: &mailwire.Pause{Kind: mail.PauseKindCap, At: yesterday}}
	if _, err := mail.PutSender(ctx, fx.rel, release.OpsAccount, "shop", sn, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.SetAccountPlan(acct.ID, "personal", nil, PlanSourceBilling, nil, "", "billing", planMailNow); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.Releases = &capStore{Store: fx.rel, failGet: mail.SenderKey(release.OpsAccount, "shop", mail.SenderAppID)}
	if err := fx.srv.at(planMailNow).resumePlanMail(ctx, acct); err == nil || !strings.Contains(err.Error(), "shop") {
		t.Fatalf("err = %v, want shop's failure", err)
	}
	got, _, err := mail.GetSender(ctx, fx.rel, release.OpsAccount, "shop", id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Grant.DailyCap != 2000 || mail.EffectivePause(got) == nil {
		t.Fatalf("instance = %+v, pause %+v; want 2000 and still paused", got.Grant, mail.EffectivePause(got))
	}
}

// A plan cap that cannot be settled never costs the create: with no time to
// spare, or with the app's mail lock held, the sender is answered as made.
func TestStartOnPlanCapLeavesTimeToAnswer(t *testing.T) {
	fx, acct := capFixture(t)
	if _, err := fx.st.SetAccountPlan(acct.ID, "personal", nil, PlanSourceBilling, nil, "", "billing", planMailNow); err != nil {
		t.Fatal(err)
	}
	sn, _, err := mail.GetSender(context.Background(), fx.rel, release.OpsAccount, "blog", mail.SenderAppID)
	if err != nil {
		t.Fatal(err)
	}
	start := func(left time.Duration) int {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), left)
		defer cancel()
		got := fx.srv.startOnPlanCap(ctx, acct, "blog", sn)
		if ctx.Err() != nil {
			t.Fatal("no time left to answer")
		}
		return got.Grant.DailyCap
	}
	if c := start(planCapReplyReserve - time.Second); c != 50 {
		t.Fatalf("cap = %d with no time to spare, want 50", c)
	}
	unlock := mail.LockApp(release.OpsAccount, "blog")
	c := start(planCapReplyReserve + 200*time.Millisecond)
	unlock()
	if c != 50 {
		t.Fatalf("cap = %d behind a held lock, want 50", c)
	}
	// The cap is written and the plan cannot be read again: the answer still
	// names the cap in force.
	store := &capStore{Store: fx.rel, putKey: mail.SenderKey(release.OpsAccount, "blog", mail.SenderAppID), afterPut: func() {
		if _, err := fx.st.db.Exec(`ALTER TABLE account_plans RENAME TO account_plans_away`); err != nil {
			t.Error(err)
		}
	}}
	fx.srv.cfg.Releases = store
	if c := start(planCapReplyReserve + 10*time.Second); c != 2000 {
		t.Fatalf("cap = %d after a failed check, want the 2000 in force", c)
	}
	if store.afterPut != nil {
		t.Fatal("the cap was never written")
	}
	if g := grantOf(t, fx, "blog", mail.SenderAppID); g.DailyCap != 2000 {
		t.Fatalf("stored cap = %d, want 2000", g.DailyCap)
	}
	// Nor does it name the old cap when the hourly pass set the new one first.
	if _, err := fx.st.db.Exec(`ALTER TABLE account_plans_away RENAME TO account_plans`); err != nil {
		t.Fatal(err)
	}
	if c := start(planCapReplyReserve + 10*time.Second); c != 2000 {
		t.Fatalf("cap = %d with nothing left to write, want 2000", c)
	}
	// The write went through and the sender cannot be read back.
	if _, err := mail.ApplyGrant(context.Background(), fx.rel, release.OpsAccount, "blog", []string{"x.com"}, 50, "tier:free", "tier", planMailNow); err != nil {
		t.Fatal(err)
	}
	store = &capStore{Store: fx.rel, putKey: mail.SenderKey(release.OpsAccount, "blog", mail.SenderAppID)}
	store.afterPut = func() { store.failGet = store.putKey }
	fx.srv.cfg.Releases = store
	if c := start(planCapReplyReserve + 10*time.Second); c != 2000 {
		t.Fatalf("cap = %d when the sender cannot be read back, want 2000", c)
	}
}

func TestEnableAndInstanceCreateStartOnThePlansCap(t *testing.T) {
	t.Run("enable", func(t *testing.T) {
		fx, fake, _, token := emailArmed(t, "code-email-plancap")
		fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
		governOps(fx)
		if _, err := fx.st.SetAccountPlan(OpsAccountID, "personal", nil, PlanSourceBilling, nil, "", "billing", time.Now()); err != nil {
			t.Fatal(err)
		}
		app, domain := "titogo", "titogo.bab.oncarlos.com"
		provisionEmail(t, fx, fake, token, app, domain, "hello@"+domain)
		if g := grantOf(t, fx, app, mail.SenderAppID); g.DailyCap != 2000 || g.Source != mail.GrantSourcePlan {
			t.Fatalf("grant = %+v, want the plan's 2000", g)
		}
	})
	t.Run("instance create", func(t *testing.T) {
		fx, tok, u := instanceSenderFixture(t)
		fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
		governOps(fx)
		if _, err := fx.st.SetAccountPlan(OpsAccountID, "personal", nil, PlanSourceBilling, nil, "", "billing", time.Now()); err != nil {
			t.Fatal(err)
		}
		status, _, out := rawReq(t, http.MethodPost, u+"/"+isHost+"/email", tok, `{"addresses":["paul@go.tito.io"]}`)
		if status != http.StatusOK || !strings.Contains(out, `"daily_cap":2000`) {
			t.Fatalf("create = %d %s, want a cap of 2000", status, out)
		}
	})
}
