package console

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/svcrole"
)

func TestParseModeratorPolicy(t *testing.T) {
	p, err := ParseModeratorPolicy(`{"daily_limit": 3, "protected": ["AbC1", " Pat@Example.com "]}`)
	if err != nil || p == nil || p.DailyLimit != 3 || !p.protects("abc1") || !p.protects("pat@example.com") || p.protects("example.com") {
		t.Errorf("policy = %+v, %v", p, err)
	}
	if p, err := ParseModeratorPolicy("  "); p != nil || err != nil {
		t.Errorf("unset = %+v, %v, want nil, nil", p, err)
	}
	for _, raw := range []string{`{`, `{"daily_limit": -1}`, `{"daily_limit": 1, "protectd": []}`, `{"daily_limit": 1, "protected": [""]}`, `{"daily_limit":1} x`} {
		p, err := ParseModeratorPolicy(raw)
		if p != nil || err == nil {
			t.Errorf("%s = %+v, %v, want an error", raw, p, err)
		}
	}
	if _, err := ParseModeratorPolicy(`{"daily_limit": "zz-private"}`); err == nil || strings.Contains(err.Error(), "zz-private") {
		t.Errorf("error = %v, want one that does not repeat the setting", err)
	}
}

// TestAdmitOperatorAction: ops owners and their moderators act; a fleet operator
// is told why not; anyone else gets the bare 404.
func TestAdmitOperatorAction(t *testing.T) {
	fx, op := opFixture(t)
	mod := moderatorToken(t, fx.st)
	if _, err := fx.st.db.Exec(`DELETE FROM memberships WHERE account_id = ? AND address = 'paul@keymail.dev'`, OpsAccountID); err != nil {
		t.Fatal(err)
	}
	owner := cliToken(t, fx, modOwner, "code-op-owner")
	stranger := cliToken(t, fx, "bill@keymail.dev", "code-op-stranger")
	admin := serviceToken(t, fx.st, OpsAccountID, "root", "", svcrole.Admin)
	act := func(tok string) (int, string) {
		t.Helper()
		p, ok := fx.st.CLIPrincipal(tok, time.Now())
		if !ok {
			t.Fatal("token does not resolve")
		}
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/cli/operator/x", nil)
		if _, ok := fx.srv.admitOperatorAction(w, r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, p))); ok {
			return http.StatusOK, ""
		}
		return w.Code, w.Body.String()
	}
	for who, tok := range map[string]string{"an ops owner": owner, "a moderator": mod} {
		if code, _ := act(tok); code != http.StatusOK {
			t.Errorf("%s = %d, want admitted", who, code)
		}
	}
	if code, body := act(op); code != http.StatusForbidden || !strings.Contains(body, `"error"`) {
		t.Errorf("a fleet operator = %d %s, want 403 with an error", code, body)
	}
	for who, tok := range map[string]string{"a stranger": stranger, "an admin credential": admin} {
		if code, body := act(tok); code != http.StatusNotFound || strings.Contains(body, "error\"") {
			t.Errorf("%s = %d %s, want the bare 404", who, code, body)
		}
	}
	if _, err := fx.st.db.Exec(`UPDATE memberships SET role = 'member' WHERE account_id = ? AND address = ?`, OpsAccountID, modOwner); err != nil {
		t.Fatal(err)
	}
	if code, _ := act(mod); code != http.StatusNotFound {
		t.Errorf("a moderator whose minter stepped down = %d, want 404", code)
	}
}

// TestModeratorMayAct has one row per thing that stops the agent.
func TestModeratorMayAct(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	exec := func(t *testing.T, fx *consoleFixture, q string, args ...any) {
		t.Helper()
		if _, err := fx.st.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	member := func(t *testing.T, fx *consoleFixture, acct *Account) string {
		t.Helper()
		return "owner" + acct.Sqid + "@example.com"
	}
	cases := []struct {
		name string
		prep func(t *testing.T, fx *consoleFixture, acct *Account, a *OperatorAction)
		ok   bool
	}{
		{name: "a free account", ok: true},
		{name: "no policy", prep: func(_ *testing.T, fx *consoleFixture, _ *Account, _ *OperatorAction) {
			fx.srv.cfg.ModeratorPolicy = nil
		}},
		{name: "limit 0", prep: func(_ *testing.T, fx *consoleFixture, _ *Account, _ *OperatorAction) {
			fx.srv.cfg.ModeratorPolicy = &ModeratorPolicy{}
		}},
		{name: "no evidence", prep: func(_ *testing.T, _ *consoleFixture, _ *Account, a *OperatorAction) { a.Evidence = " " }},
		{name: "the ops account", prep: func(_ *testing.T, _ *consoleFixture, _ *Account, a *OperatorAction) {
			a.AccountID = OpsAccountID
		}},
		{name: "an operator belongs to it", prep: func(t *testing.T, fx *consoleFixture, acct *Account, _ *OperatorAction) {
			if err := fx.st.SetOperator(member(t, fx, acct), true); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a system operator belongs to it", prep: func(t *testing.T, fx *consoleFixture, acct *Account, _ *OperatorAction) {
			fx.srv.cfg.SystemOperators = []string{member(t, fx, acct)}
		}},
		{name: "an ops member belongs to it", prep: func(t *testing.T, fx *consoleFixture, acct *Account, _ *OperatorAction) {
			mustMintingOwner(t, fx.st, OpsAccountID, member(t, fx, acct))
		}},
		{name: "a paid plan", prep: func(t *testing.T, fx *consoleFixture, acct *Account, _ *OperatorAction) {
			setPlan(t, fx, acct, "pro", nil, now)
		}},
		{name: "a live subscription", prep: func(t *testing.T, fx *consoleFixture, acct *Account, _ *OperatorAction) {
			if err := fx.st.SetBillingCustomer(acct.ID, "cus_1", now, "eur"); err != nil {
				t.Fatal(err)
			}
			exec(t, fx, `UPDATE billing_accounts SET subscription = 'sub_1', live = 1 WHERE account_id = ?`, acct.ID)
		}},
		{name: "sponsored", prep: func(t *testing.T, fx *consoleFixture, acct *Account, _ *OperatorAction) {
			if err := fx.srv.applyAccountPlan(ctx, acct, "free", nil, PlanSourceSponsored, &plans.Limits{RunningThings: 9}, "r", modOwner, now); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a platform account", prep: func(t *testing.T, fx *consoleFixture, acct *Account, _ *OperatorAction) {
			if err := fx.st.PutPlatformGrant(ctx, PlatformGrant{AccountID: acct.ID, MaxCustomers: 1, Reason: "r", GrantedBy: modOwner}, now); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a platform's customer", prep: func(t *testing.T, fx *consoleFixture, acct *Account, _ *OperatorAction) {
			exec(t, fx, `UPDATE accounts SET platform = 'zz' WHERE id = ?`, acct.ID)
		}},
		{name: "a protected account", prep: func(_ *testing.T, fx *consoleFixture, acct *Account, _ *OperatorAction) {
			fx.srv.cfg.ModeratorPolicy.Protected = []string{acct.Sqid}
		}},
		{name: "a protected member", prep: func(t *testing.T, fx *consoleFixture, acct *Account, _ *OperatorAction) {
			fx.srv.cfg.ModeratorPolicy.Protected = []string{strings.ToUpper(member(t, fx, acct))}
		}},
		{name: "plans unreadable", prep: func(t *testing.T, fx *consoleFixture, _ *Account, _ *OperatorAction) {
			exec(t, fx, `ALTER TABLE account_plans RENAME TO gone_plans`)
		}},
		{name: "billing unreadable", prep: func(t *testing.T, fx *consoleFixture, _ *Account, _ *OperatorAction) {
			exec(t, fx, `ALTER TABLE billing_accounts RENAME TO gone_billing`)
		}},
		{name: "grants unreadable", prep: func(t *testing.T, fx *consoleFixture, _ *Account, _ *OperatorAction) {
			exec(t, fx, `ALTER TABLE platform_grants RENAME TO gone_grants`)
		}},
		{name: "members unreadable", prep: func(t *testing.T, fx *consoleFixture, _ *Account, _ *OperatorAction) {
			exec(t, fx, `ALTER TABLE memberships RENAME TO gone_members`)
		}},
	}
	for _, kind := range []string{actionAccount, actionApp, actionPerson} {
		for _, c := range cases {
			t.Run(kind+"/"+c.name, func(t *testing.T) {
				fx := newConsoleFixture(t)
				fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
				acct := planAccount(t, fx, 501)
				fx.srv.cfg.ModeratorPolicy = &ModeratorPolicy{DailyLimit: 1}
				a := OperatorAction{Kind: kind, AccountID: acct.ID, Account: acct.Sqid, Reason: "r", Evidence: "https://example.com/login at 10:00", Credential: "cred"}
				switch kind {
				case actionApp:
					a.App = "shop"
				case actionPerson:
					a.AccountID, a.Account, a.Address = 0, "", member(t, fx, acct)
				}
				if c.prep != nil {
					c.prep(t, fx, acct, &a)
				}
				if kind == actionPerson && a.AccountID == OpsAccountID {
					mustMintingOwner(t, fx.st, OpsAccountID, a.Address)
				}
				err := fx.srv.moderatorMayAct(ctx, a)
				if c.ok != (err == nil) {
					t.Errorf("err = %v, want allowed %v", err, c.ok)
				}
			})
		}
	}
}

// TestPersonMayAct: a person is stopped only from locking out the people
// who run the platform.
func TestPersonMayAct(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	ctx := context.Background()
	acct := planAccount(t, fx, 501)
	setPlan(t, fx, acct, "pro", nil, time.Now())
	mustMintingOwner(t, fx.st, OpsAccountID, modOwner)
	mustMintingOwner(t, fx.st, OpsAccountID, "second@example.com")
	for _, c := range []struct {
		name string
		a    OperatorAction
		want error
	}{
		{"a paying account", OperatorAction{Kind: actionAccount, AccountID: acct.ID}, nil},
		{"a person", OperatorAction{Kind: actionPerson, Address: "x@example.com"}, nil},
		{"themself", OperatorAction{Kind: actionPerson, Address: modOwner}, errActProtected},
		{"another ops owner", OperatorAction{Kind: actionPerson, Address: "second@example.com"}, errActProtected},
		{"the ops account", OperatorAction{Kind: actionAccount, AccountID: OpsAccountID}, errActProtected},
		{"an ops app", OperatorAction{Kind: actionApp, AccountID: OpsAccountID, App: "kass"}, errActProtected},
	} {
		c.a.By = modOwner
		if err := fx.srv.personMayAct(ctx, c.a); !errors.Is(err, c.want) || (c.want == nil) != (err == nil) {
			t.Errorf("%s = %v, want %v", c.name, err, c.want)
		}
	}
}
