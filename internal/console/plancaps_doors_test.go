package console

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/provision"
)

// atRunningCap turns plans on and leaves the fixture's ops account with
// exactly capN running things against a cap of capN (capN >= the free
// plan's 3).
func atRunningCap(t *testing.T, fx *consoleFixture, capN int) *Account {
	t.Helper()
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("ops account: %v", err)
	}
	for i := 0; ; i++ {
		n, err := fx.srv.runningThings(context.Background(), acct)
		if err != nil {
			t.Fatal(err)
		}
		if n > capN {
			capN = n
		}
		if n == capN {
			break
		}
		capsApp(t, fx, acct, fmt.Sprintf("filler%02d", i))
	}
	if _, err := fx.st.SetAccountPlan(acct.ID, "free", nil, PlanSourceSponsored, &plans.Limits{RunningThings: capN}, "test", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	return acct
}

func raiseRunningCap(t *testing.T, fx *consoleFixture, acct *Account, by int) {
	t.Helper()
	n, err := fx.srv.runningThings(context.Background(), acct)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.SetAccountPlan(acct.ID, "free", nil, PlanSourceSponsored, &plans.Limits{RunningThings: n + by}, "test", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
}

func TestCreateAppRefusedAtTheRunningThingsCap(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := atRunningCap(t, fx, 3)
	token := cliToken(t, fx, "paul@keymail.dev", "code-cap-create")
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", map[string]string{"name": "onemore"}, token)
	if status != http.StatusConflict || out["code"] != "cap" || out["error"] == nil {
		t.Fatalf("CLI create at the cap = %d %v, want 409 cap", status, out)
	}
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-cap-create-web")
	if st, _, _ := postForm(t, c, fx.u("/apps/new"), url.Values{"csrf": {csrf}, "name": {"webmore"}}); st != http.StatusSeeOther {
		t.Fatalf("browser create at the cap = %d, want the flash redirect", st)
	}
	for _, app := range []string{"onemore", "webmore"} {
		if has, _ := fx.st.HasAppIn(acct.ID, app); has {
			t.Fatalf("%s was created past the cap", app)
		}
	}
}

func TestCreateAppBelowTheCapStillWorks(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := atRunningCap(t, fx, 3)
	raiseRunningCap(t, fx, acct, 1)
	token := cliToken(t, fx, "paul@keymail.dev", "code-cap-below")
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", map[string]string{"name": "fits"}, token); status != http.StatusOK {
		t.Fatalf("create below the cap = %d %v", status, out)
	}
}

func TestTemporaryAppCountsTowardRunningThings(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.TemporaryApps = true
	atRunningCap(t, fx, 3)
	token := cliToken(t, fx, "paul@keymail.dev", "code-cap-temp")
	status, out := createTemporary(t, fx, token, "tmp-capcheck", 3600)
	if status != http.StatusConflict || out["code"] != "cap" {
		t.Fatalf("temporary create at the running cap = %d %v, want 409 cap", status, out)
	}
}

func TestRestoreRefusedAtTheRunningThingsCap(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-cap-restore")
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/delete", map[string]string{}, token); status != http.StatusOK {
		t.Fatalf("delete kass = %d %v", status, out)
	}
	atRunningCap(t, fx, 3)
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/restore", map[string]string{}, token)
	if status != http.StatusConflict || out["code"] != "cap" {
		t.Fatalf("CLI restore at the cap = %d %v, want 409 cap", status, out)
	}
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-cap-restore-web")
	if st, _, _ := postForm(t, c, fx.u("/trash/restore"), url.Values{"csrf": {csrf}, "app": {"kass"}}); st != http.StatusSeeOther {
		t.Fatalf("browser restore at the cap = %d, want the flash redirect", st)
	}
	if markerOf(t, fx, "kass") == nil {
		t.Fatal("a refused restore removed the trash marker")
	}
}

func TestRunningThingsCapIsExactUnderConcurrentCreates(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := atRunningCap(t, fx, 3)
	raiseRunningCap(t, fx, acct, 1)
	token := cliToken(t, fx, "paul@keymail.dev", "code-cap-race")
	var mu sync.Mutex
	created := 0
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, _ := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", map[string]string{"name": fmt.Sprintf("race%d", i)}, token)
			if status == http.StatusOK {
				mu.Lock()
				created++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if created != 1 {
		t.Fatalf("%d creates succeeded for one free slot, want exactly 1", created)
	}
}

func TestCreateAppWithoutACatalogUnchanged(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	for i := range 5 {
		capsApp(t, fx, acct, fmt.Sprintf("many%d", i))
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-cap-nocat")
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", map[string]string{"name": "stillfine"}, token); status != http.StatusOK {
		t.Fatalf("create with no catalog = %d %v", status, out)
	}
}

// sponsorCustomDomains keeps the cap as atRunningCap left it and adds custom
// domains, so a first-route attach meets the running-things cap rather than
// the custom-domain gate.
func sponsorCustomDomains(t *testing.T, fx *consoleFixture, acct *Account) {
	t.Helper()
	row, err := fx.st.AccountPlan(acct.ID)
	if err != nil || row == nil || row.Sponsored == nil {
		t.Fatalf("plan row: %+v, %v", row, err)
	}
	sp := *row.Sponsored
	sp.CustomDomains = true
	if _, err := fx.st.SetAccountPlan(acct.ID, "free", nil, PlanSourceSponsored, &sp, "test", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
}

func TestInstanceCreateRefusedAtTheRunningThingsCap(t *testing.T) {
	fx, token := instanceFixture(t, "code-cap-instance")
	enableInstances(t, fx, "titogo", titoManifest())
	atRunningCap(t, fx, 3)
	status, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "titogo"), token, `{"host":"acme.go.tito.io","region":"ie"}`)
	if status != http.StatusConflict || !strings.Contains(out, `"code":"cap"`) {
		t.Fatalf("instance create at the cap = %d %s, want 409 cap", status, out)
	}
	if _, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io"); err == nil {
		t.Fatal("an instance record was written past the cap")
	}
}

func TestFirstRouteAttachRefusedAtTheRunningThingsCap(t *testing.T) {
	fx, token := instanceFixture(t, "code-cap-firstroute")
	shipVersion(t, fx, "titogo", "v1")
	seedChannel(t, fx, "titogo", "canary/live", "v1")
	acct := atRunningCap(t, fx, 3)
	sponsorCustomDomains(t, fx, acct)
	status, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), token, `{"host":"shop.example.com","kind":"static"}`)
	if status != http.StatusConflict {
		t.Fatalf("first-route attach at the cap = %d %s, want 409", status, out)
	}
	if _, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", "shop.example.com"); err == nil {
		t.Fatal("a first-route record was written past the cap")
	}
}

func TestSidecarCreateRefusedAtTheSidecarCap(t *testing.T) {
	fx, token := instanceFixture(t, "code-cap-sidecar")
	enableSidecars(t, fx, "titogo", titoSidecarManifest())
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct, _ := fx.st.AccountBySqid("bab")
	capsSidecar(t, fx, acct, "titogo", "first")
	status, _, out := rawReq(t, http.MethodPost, sidecarsURL(fx, "bab", "titogo"), token, `{"name":"bot","region":"ie"}`)
	if status != http.StatusConflict || !strings.Contains(out, `"code":"cap"`) {
		t.Fatalf("second sidecar on free = %d %s, want 409 cap", status, out)
	}
	if _, _, err := fx.rel.Get(context.Background(), provision.SidecarRecordKey("bab", "titogo", "bot")); err == nil {
		t.Fatal("a sidecar record was written past the cap")
	}
}

func TestInstanceAndSidecarCreateWithoutACatalogUnchanged(t *testing.T) {
	fx, token := instanceFixture(t, "code-cap-inst-nocat")
	enableInstances(t, fx, "titogo", titoManifest())
	if status, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "titogo"), token, `{"host":"acme.go.tito.io","region":"ie"}`); status != http.StatusCreated {
		t.Fatalf("instance create with no catalog = %d %s", status, out)
	}
	enableSidecars(t, fx, "titogo", titoSidecarManifest())
	acct, _ := fx.st.AccountBySqid("bab")
	capsSidecar(t, fx, acct, "titogo", "first")
	if status, _, out := rawReq(t, http.MethodPost, sidecarsURL(fx, "bab", "titogo"), token, `{"name":"bot","region":"ie"}`); status != http.StatusCreated {
		t.Fatalf("sidecar create with no catalog = %d %s", status, out)
	}
}

func accountCount(t *testing.T, fx *consoleFixture) int {
	t.Helper()
	all, err := fx.st.Accounts()
	if err != nil {
		t.Fatal(err)
	}
	return len(all)
}

func TestNewAccountRefusedForASecondFreeAccount(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	before := accountCount(t, fx)
	token := cliToken(t, fx, "paul@keymail.dev", "code-cap-acct")
	status, out := postJSON(t, fx.ts.URL+"/auth/cli/accounts", map[string]string{"name": "second"}, token)
	if status != http.StatusConflict || out["code"] != "cap" {
		t.Fatalf("CLI second free account = %d %v, want 409 cap", status, out)
	}
	c := signInPaul(t, fx)
	st, loc, _ := postForm(t, c, fx.ts.URL+"/accounts/new", url.Values{"csrf": {sessionToken(t, fx, c)}, "name": {"thirdtry"}})
	if st != http.StatusSeeOther || loc != "/accounts/new" {
		t.Fatalf("browser second free account = %d -> %q, want the flash redirect back to /accounts/new", st, loc)
	}
	if after := accountCount(t, fx); after != before {
		t.Fatalf("accounts %d -> %d: one was minted past the cap", before, after)
	}
}

func TestFirstAccountIsNeverRefused(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	signInAs(t, fx, "newcomer@keymail.dev", "code-cap-first")
	accts, err := fx.st.AccountsFor("newcomer@keymail.dev")
	if err != nil || len(accts) != 1 {
		t.Fatalf("first sign-in with plans on: %d accounts, %v; want the auto-minted one", len(accts), err)
	}
}

func TestNewAccountAllowedWhenTheOtherIsPaid(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	ops, _ := fx.st.AccountBySqid(fx.sqid)
	if _, err := fx.st.SetAccountPlan(ops.ID, "personal", nil, PlanSourceOperator, nil, "r", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-cap-acct-paid")
	if status, out := postJSON(t, fx.ts.URL+"/auth/cli/accounts", map[string]string{"name": "second"}, token); status != http.StatusOK {
		t.Fatalf("a first free account beside a paid one = %d %v", status, out)
	}
}

func TestNewAccountWithoutACatalogUnchanged(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-cap-acct-nocat")
	for _, name := range []string{"one", "two"} {
		if status, out := postJSON(t, fx.ts.URL+"/auth/cli/accounts", map[string]string{"name": name}, token); status != http.StatusOK {
			t.Fatalf("account %s with no catalog = %d %v", name, status, out)
		}
	}
}

func TestFleetCreateRefusedOnAPlanWithoutFleets(t *testing.T) {
	fx, token := fleetFixture(t, "code-cap-fleet")
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	status, out := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "acme", "bucket": "bkt-1"}, token)
	if status != http.StatusConflict || out["code"] != "cap" {
		t.Fatalf("fleet create on free = %d %v, want 409 cap", status, out)
	}
}

func TestCustomDomainRefusedOnAFreePlan(t *testing.T) {
	fx, member := instanceFixture(t, "code-cap-domain")
	shipVersion(t, fx, "titogo", "v1")
	seedChannel(t, fx, "titogo", "canary/live", "v1")
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	for name, body := range map[string]string{
		"alias":       `{"host":"tickets.example.com","route":"go.tito.io"}`,
		"first route": `{"host":"fresh.example.com","kind":"static"}`,
	} {
		code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), member, body)
		if code != http.StatusConflict {
			t.Errorf("%s on free = %d %s, want 409", name, code, out)
		}
	}
	claimAbsent(t, fx, "tickets.example.com")
	claimAbsent(t, fx, "fresh.example.com")
}

func TestFleetsAndDomainsWithoutACatalogUnchanged(t *testing.T) {
	fx, member := instanceFixture(t, "code-cap-domain-nocat")
	if code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), member, `{"host":"tickets.example.com","route":"go.tito.io"}`); code != http.StatusOK {
		t.Fatalf("alias attach with no catalog = %d %s", code, out)
	}
	fx2, token := fleetFixture(t, "code-cap-fleet-nocat")
	if status, out := postJSON(t, fleetsURL(fx2, fx2.sqid)+"/new", map[string]string{"name": "acme", "bucket": "bkt-1"}, token); status != http.StatusOK {
		t.Fatalf("fleet create with no catalog = %d %v", status, out)
	}
}

// Review Focus 5: an address under the deployment's apps domain is the
// account's own platform address, not a custom domain, so free plans keep it.
func TestPlatformHostnamesStayFreeOnFreePlans(t *testing.T) {
	fx, member := instanceFixture(t, "code-cap-platform")
	fx.srv.cfg.AppsDomain = "apps.example.com"
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct, _ := fx.st.AccountBySqid("bab")
	if fx.srv.customDomain("shop.bab.apps.example.com", acct.Sqid) {
		t.Fatal("an address under the apps domain was treated as a custom domain")
	}
	if !fx.srv.customDomain("shop.example.com", acct.Sqid) {
		t.Fatal("a customer domain was not treated as a custom domain")
	}
	if ref := fx.srv.customDomainRefusal(acct, "shop.bab.apps.example.com"); ref != nil {
		t.Fatalf("free plan refused its own platform address: %+v", ref)
	}
	_ = member
}

// Astra plans-3a finding 2: concurrent creates by one person who owns only
// paid accounts must not mint more free accounts than the allowance.
func TestFreeAccountCapIsExactUnderConcurrentCreates(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	ops, _ := fx.st.AccountBySqid(fx.sqid)
	if _, err := fx.st.SetAccountPlan(ops.ID, "personal", nil, PlanSourceOperator, nil, "r", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-cap-acct-race")
	var mu sync.Mutex
	created := 0
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, _ := postJSON(t, fx.ts.URL+"/auth/cli/accounts", map[string]string{"name": fmt.Sprintf("race%d", i)}, token)
			if status == http.StatusOK {
				mu.Lock()
				created++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if created != 1 {
		t.Fatalf("%d free accounts minted concurrently, want exactly 1", created)
	}
}
