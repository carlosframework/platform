package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/svcrole"
)

func servicesURL(fx *consoleFixture, sqid string) string {
	return fx.ts.URL + "/api/cli/services/" + sqid
}

// grantPlatformGen makes the account a platform account and answers its
// generation.
func grantPlatformGen(t *testing.T, st *Store, accountID int64) int64 {
	t.Helper()
	ctx := context.Background()
	if err := st.PutPlatformGrant(ctx, PlatformGrant{AccountID: accountID, MaxCustomers: 5, Reason: "r",
		GrantedBy: "ops@keymail.dev"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	g, err := st.PlatformGrant(ctx, accountID)
	if err != nil || g == nil {
		t.Fatalf("grant %+v %v", g, err)
	}
	return g.Generation
}

// regrantPlatform revokes the account's grant and grants it again, so its
// credentials are swept and the grant is active under the next generation.
func regrantPlatform(t *testing.T, st *Store, accountID int64) int64 {
	t.Helper()
	if _, err := st.RevokePlatformGrant(context.Background(), accountID, "ops@keymail.dev", "r", time.Now()); err != nil {
		t.Fatal(err)
	}
	return grantPlatformGen(t, st, accountID)
}

// platformRoleToken mints a platform credential where one can exist: on
// a granted account of its own (never the ops account), bound to no app.
// The role matrices use it to walk the platform role through their doors.
func platformRoleToken(t *testing.T, st *Store, name string) string {
	t.Helper()
	id := testAccountID()
	if err := st.CreateAccount(id, domains.Sqid(id), "platform", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	grantPlatformGen(t, st, id)
	raw, err := st.NewServicePrincipal(id, name, "", svcrole.Platform, "owner@example.com", time.Now())
	if err != nil {
		t.Fatalf("platform credential %q: %v", name, err)
	}
	return raw
}

// probeStatus is the status a bearer gets at the services list door, which
// is closed to every service credential: a credential that resolves gets
// the closed door's 403, one that does not gets the unknown token's 401.
func probeStatus(t *testing.T, fx *consoleFixture, sqid, bearer string) int {
	t.Helper()
	status, _, _ := rawReq(t, http.MethodGet, servicesURL(fx, sqid), bearer, "")
	return status
}

// wantPlatformPrincipal fails unless raw resolves to acct's platform
// credential under generation gen.
func wantPlatformPrincipal(t *testing.T, st *Store, raw string, acct *Account, gen int64) Principal {
	t.Helper()
	p, ok := st.CLIPrincipal(raw, time.Now())
	if !ok || p.Kind != PrincipalService || p.Role != svcrole.Platform || p.App != "" || p.AccountID != acct.ID ||
		p.PlatformAccountID != acct.ID || p.Platform != acct.Sqid || p.PlatformGeneration != gen {
		t.Fatalf("CLIPrincipal = %+v %v, want the platform credential of %s at generation %d", p, ok, acct.Sqid, gen)
	}
	return p
}

// insertTokenRow writes a cli_tokens row as raw SQL, so a test can hold a
// row no mint door would write.
func insertTokenRow(t *testing.T, st *Store, raw, kind string, accountID int64, app, role string, expires, platformAccountID, platformGeneration int64) {
	t.Helper()
	now := time.Now().Unix()
	if _, err := st.db.ExecContext(context.Background(), `INSERT INTO cli_tokens
(token_hash, address, label, remote_addr, created_at, rotated_at, expires_at, kind, account_id, app, role, name, rungs,
credential_id, commands, scope, platform_account_id, platform_generation)
VALUES (?, 'paul@keymail.dev', '', '', ?, ?, ?, ?, ?, ?, ?, ?, '', ?, '', '', ?, ?)`,
		hashToken(raw), now, now, expires, kind, accountID, app, role, "row-"+raw, "cred-"+raw,
		platformAccountID, platformGeneration); err != nil {
		t.Fatal(err)
	}
}

func TestServicesDoorMintsAPlatformCredentialOnlyOnAGrantedAccount(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	owner := cliToken(t, fx, "owner"+acct.Sqid+"@example.com", "code-platform-cred-owner")
	mint := map[string]any{"name": "cms", "role": "platform"}

	status, out := postJSON(t, servicesURL(fx, acct.Sqid), mint, owner)
	wantPlatformError(t, "mint with no grant", status, out, http.StatusConflict, "svc.not_platform")
	gen := grantPlatformGen(t, fx.st, acct.ID)
	if _, err := fx.st.RevokePlatformGrant(context.Background(), acct.ID, "ops@keymail.dev", "r", time.Now()); err != nil {
		t.Fatal(err)
	}
	status, out = postJSON(t, servicesURL(fx, acct.Sqid), mint, owner)
	wantPlatformError(t, "mint under a revoked grant", status, out, http.StatusConflict, "svc.not_platform")
	if rows, err := fx.st.ServicePrincipals(acct.ID); err != nil || len(rows) != 0 {
		t.Fatalf("refused mints left %+v %v", rows, err)
	}

	// The re-grant runs under the next generation, and the mint takes it.
	if regen := grantPlatformGen(t, fx.st, acct.ID); regen != gen+1 {
		t.Fatalf("re-grant generation %d, want %d", regen, gen+1)
	}
	status, out = postJSON(t, servicesURL(fx, acct.Sqid), mint, owner)
	if status != http.StatusCreated || out["role"] != "platform" || out["app"] != "" || out["token"] == "" {
		t.Fatalf("mint on a granted account = %d %v, want 201 role platform, no app", status, out)
	}
	raw, _ := out["token"].(string)
	wantPlatformPrincipal(t, fx.st, raw, acct, gen+1)
	// The credential reaches the platform doors and nothing else.
	if got := fmt.Sprint(out["doors"]); got != fmt.Sprint(platformDoorPatterns) {
		t.Fatalf("mint doors %s, want exactly the platform doors %v", got, platformDoorPatterns)
	}
	var platformAccountID, platformGeneration int64
	if err := fx.st.db.QueryRowContext(context.Background(), `SELECT platform_account_id, platform_generation
 FROM cli_tokens WHERE token_hash = ?`, hashToken(raw)).Scan(&platformAccountID, &platformGeneration); err != nil {
		t.Fatal(err)
	}
	if platformAccountID != acct.ID || platformGeneration != gen+1 {
		t.Fatalf("row platform_account_id %d, platform_generation %d, want %d, %d", platformAccountID, platformGeneration, acct.ID, gen+1)
	}
}

func TestPlatformCredentialTakesNoApp(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	owner := "owner" + acct.Sqid + "@example.com"
	token := cliToken(t, fx, owner, "code-platform-cred-app")
	grantPlatformGen(t, fx.st, acct.ID)
	if _, err := fx.st.CreateAppIn(acct.ID, "site", owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	status, out := postJSON(t, servicesURL(fx, acct.Sqid), map[string]any{"name": "cms", "role": "platform", "app": "site"}, token)
	wantPlatformError(t, "mint bound to an app", status, out, http.StatusBadRequest, "svc.platform_app")
	// The store holds the rule, so the browser form cannot mint one either.
	if _, err := fx.st.NewServicePrincipal(acct.ID, "cms", "site", svcrole.Platform, owner, time.Now()); !errors.Is(err, ErrAppScopedPlatform) {
		t.Fatalf("store mint bound to an app = %v, want ErrAppScopedPlatform", err)
	}
	if rows, err := fx.st.ServicePrincipals(acct.ID); err != nil || len(rows) != 0 {
		t.Fatalf("refused mints left %+v %v", rows, err)
	}
}

func TestPlatformRoleRowWithAnAppDoesNotResolve(t *testing.T) {
	s := openTestStore(t)
	acct := mustAccount(t, s, "bcd")
	gen := grantPlatformGen(t, s, acct.ID)
	// The same row without the app resolves, so the app alone refuses it.
	insertTokenRow(t, s, "platform-whole", cliKindService, acct.ID, "", string(svcrole.Platform), 0, acct.ID, gen)
	if p, ok := s.CLIPrincipal("platform-whole", time.Now()); !ok || p.PlatformGeneration != gen {
		t.Fatalf("app-less platform row = %+v %v, want it to resolve", p, ok)
	}
	insertTokenRow(t, s, "platform-app", cliKindService, acct.ID, "x", string(svcrole.Platform), 0, acct.ID, gen)
	if p, ok := s.CLIPrincipal("platform-app", time.Now()); ok {
		t.Fatalf("platform row bound to app x resolved to %+v", p)
	}
}

func TestRowWithAPlatformAccountIDOnlyResolvesAsPlatformKind(t *testing.T) {
	s := openTestStore(t)
	acct := mustAccount(t, s, "bcd")
	later := time.Now().Add(time.Hour).Unix()
	for _, row := range []struct {
		kind, role string
		expires    int64
	}{
		{cliKindService, string(svcrole.Publish), 0},
		{cliKindApp, "", 0},
		{cliKindUser, "", later},
	} {
		plain := "plain-" + row.kind + row.role
		insertTokenRow(t, s, plain, row.kind, acct.ID, "", row.role, row.expires, 0, 0)
		if _, ok := s.CLIPrincipal(plain, time.Now()); !ok {
			t.Fatalf("kind %q role %q with no platform columns does not resolve", row.kind, row.role)
		}
		for _, cols := range [][2]int64{{5, 0}, {0, 1}, {5, 1}} {
			raw := plain + "-" + string(rune('a'+cols[0])) + string(rune('a'+cols[1]))
			insertTokenRow(t, s, raw, row.kind, acct.ID, "", row.role, row.expires, cols[0], cols[1])
			if p, ok := s.CLIPrincipal(raw, time.Now()); ok {
				t.Errorf("kind %q role %q with platform_account_id %d, platform_generation %d resolved to %+v",
					row.kind, row.role, cols[0], cols[1], p)
			}
		}
	}
}

func TestPlatformCredentialFromAnEndedGenerationIsRefused(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	owner := "owner" + acct.Sqid + "@example.com"
	gen := grantPlatformGen(t, fx.st, acct.ID)
	old, err := fx.st.NewServicePrincipal(acct.ID, "cms", "", svcrole.Platform, owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	p := wantPlatformPrincipal(t, fx.st, old, acct, gen)
	if status := probeStatus(t, fx, acct.Sqid, old); status != http.StatusForbidden {
		t.Fatalf("live platform credential = %d, want the closed door's 403", status)
	}

	if regen := regrantPlatform(t, fx.st, acct.ID); regen != gen+1 {
		t.Fatalf("re-grant generation %d, want %d", regen, gen+1)
	}
	if status := probeStatus(t, fx, acct.Sqid, old); status != http.StatusUnauthorized {
		t.Fatalf("generation %d credential after the re-grant = %d, want 401", gen, status)
	}
	// The revoke swept the row. Un-revoke it, so only the generation check
	// can refuse it (pre-flight C4).
	if _, err := fx.st.db.ExecContext(context.Background(), `UPDATE cli_tokens SET revoked_at = 0 WHERE credential_id = ?`,
		p.CredentialID); err != nil {
		t.Fatal(err)
	}
	if status := probeStatus(t, fx, acct.Sqid, old); status != http.StatusUnauthorized {
		t.Fatalf("un-revoked generation %d credential = %d, want 401", gen, status)
	}
	if q, ok := fx.st.CLIPrincipal(old, time.Now()); ok {
		t.Fatalf("un-revoked generation %d credential resolved to %+v", gen, q)
	}

	fresh, err := fx.st.NewServicePrincipal(acct.ID, "cms-2", "", svcrole.Platform, owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	wantPlatformPrincipal(t, fx.st, fresh, acct, gen+1)
	if status := probeStatus(t, fx, acct.Sqid, fresh); status != http.StatusForbidden {
		t.Fatalf("fresh platform credential = %d, want the closed door's 403", status)
	}
}

func TestRevokedPlatformCredentialIsGoneFromManagement(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	owner := cliToken(t, fx, "owner"+acct.Sqid+"@example.com", "code-platform-cred-manage")
	gen := grantPlatformGen(t, fx.st, acct.ID)
	mint := map[string]any{"name": "cms", "role": "platform"}
	status, out := postJSON(t, servicesURL(fx, acct.Sqid), mint, owner)
	if status != http.StatusCreated {
		t.Fatalf("mint = %d %v", status, out)
	}
	old, _ := out["token"].(string)
	regrantPlatform(t, fx.st, acct.ID)

	status, out = getJSON(t, servicesURL(fx, acct.Sqid), owner)
	if status != http.StatusOK {
		t.Fatalf("list = %d %v", status, out)
	}
	if services, _ := out["services"].([]any); len(services) != 0 {
		t.Fatalf("list after the revoke = %v, want no cms", services)
	}

	var before int
	if err := fx.st.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM cli_tokens WHERE account_id = ?`,
		acct.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	// ErrNoServicePrincipal: the stdlib 404, which carries no token.
	if status, body := postRaw(t, servicesURL(fx, acct.Sqid)+"/cms/rotate", map[string]any{}, owner); status != http.StatusNotFound ||
		body != "404 page not found\n" {
		t.Fatalf("rotate after the revoke = %d %q, want the stdlib 404", status, body)
	}
	var after int
	if err := fx.st.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM cli_tokens WHERE account_id = ?
 AND revoked_at = 0`, acct.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != 0 {
		t.Fatalf("rotate after the revoke left %d live rows (of %d), want none", after, before)
	}

	status, out = postJSON(t, servicesURL(fx, acct.Sqid), mint, owner)
	if status != http.StatusCreated {
		t.Fatalf("mint again = %d %v, want 201", status, out)
	}
	fresh, _ := out["token"].(string)
	wantPlatformPrincipal(t, fx.st, fresh, acct, gen+1)
	customers := platformCustomersURL(fx.ts.URL, acct.Sqid)
	if status, out := getJSON(t, customers, fresh); status != http.StatusOK {
		t.Fatalf("new token at the customer list = %d %v, want 200", status, out)
	}
	if status, _ := getJSON(t, customers, old); status != http.StatusUnauthorized {
		t.Fatalf("old token at the customer list = %d, want 401", status)
	}
}

// TestPlatformCredentialShapeAdmitsOnlyPublishAndDeploy: the platform door
// mints Publish or Deploy and nothing else, whatever the catalogue grows
// to (AGENTS.md, "A credential never mints a credential"). Every role is
// tried in every shape the two admitted roles take.
func TestPlatformCredentialShapeAdmitsOnlyPublishAndDeploy(t *testing.T) {
	for _, r := range svcrole.All() {
		for _, shape := range []struct {
			app   string
			rungs []string
		}{{"", nil}, {"site", []string{"edge"}}, {"site", nil}, {"", []string{"edge"}}} {
			_, _, err := platformCredentialShape(r, shape.app, shape.rungs, 0)
			admitted := (r == svcrole.Publish && shape.app == "" && shape.rungs == nil) ||
				(r == svcrole.Deploy && shape.app != "" && shape.rungs != nil)
			if (err == nil) != admitted {
				t.Errorf("platformCredentialShape(%q, %q, %v) = %v, want admitted=%v", r, shape.app, shape.rungs, err, admitted)
			}
		}
	}
}

func TestBrowserMintFormDoesNotOfferPlatform(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformGen(t, fx.st, acct.ID)
	p := &page{}
	fx.srv.servicePane(p, acct)
	if len(p.ServiceRoles) == 0 {
		t.Fatal("the form offers no roles")
	}
	if slices.Contains(p.ServiceRoles, string(svcrole.Platform)) {
		t.Fatalf("the form offers %v, want no %q", p.ServiceRoles, svcrole.Platform)
	}
}

// ---- per-customer credentials (Task 10) -----------------------------------

func credentialsURL(base, platform, customer string) string {
	return platformCustomerURL(base, platform, customer) + "/credentials"
}

func mintCustomerCredential(t *testing.T, base, platform, customer, bearer string, body any) (int, map[string]any, string) {
	t.Helper()
	status, out, raw, err := callJSON(http.MethodPost, credentialsURL(base, platform, customer), bearer, body)
	if err != nil {
		t.Fatal(err)
	}
	return status, out, raw
}

// customerCredential mints one through the door, which must answer 201, and
// returns the reply.
func customerCredential(t *testing.T, fx *consoleFixture, platform, customer, bearer string, body any) map[string]any {
	t.Helper()
	status, out, raw := mintCustomerCredential(t, fx.ts.URL, platform, customer, bearer, body)
	if status != http.StatusCreated {
		t.Fatalf("mint for %s = %d %s, want 201", customer, status, raw)
	}
	return out
}

func tokenIn(t *testing.T, out map[string]any) string {
	t.Helper()
	tok, _ := out["token"].(string)
	if tok == "" {
		t.Fatalf("reply %v has no token", out)
	}
	return tok
}

// customerCredentialRows counts the kind platform rows on the account.
func customerCredentialRows(t *testing.T, st *Store, accountID int64) int {
	t.Helper()
	var n int
	if err := st.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM cli_tokens WHERE kind = ? AND account_id = ?`,
		cliKindPlatform, accountID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// appsStatus is the status a bearer gets at GET /api/cli/apps, which every
// publish credential reaches: 200 while it resolves, 401 once it does not.
func appsStatus(t *testing.T, fx *consoleFixture, bearer string) int {
	t.Helper()
	status, _, _ := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps", bearer, "")
	return status
}

// secondCustomer creates cafe (ref 4813) on the platform and returns it.
func secondCustomer(t *testing.T, fx *consoleFixture, p *Account, tok string) *Account {
	t.Helper()
	status, out, raw := createCustomer(t, fx.ts.URL, p.Sqid, tok, map[string]any{"name": "cafe", "ref": "4813"})
	if status != http.StatusCreated {
		t.Fatalf("create cafe = %d %s", status, raw)
	}
	c, err := fx.st.AccountBySqid(customerIn(t, out)["account"].(string))
	if err != nil || c == nil {
		t.Fatalf("cafe row: %+v %v", c, err)
	}
	return c
}

func TestCustomerCredentialResolvesToTheCustomerOnly(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	before := time.Now()
	out := customerCredential(t, fx, p.Sqid, cust.Sqid, tok, map[string]any{"role": "publish"})
	if out["account"] != cust.Sqid || out["name"] != "shop" || out["role"] != "publish" || out["app"] != "" ||
		fmt.Sprint(out["rungs"]) != "[]" {
		t.Fatalf("mint reply %v, want shop's account and name, publish, no app, no rungs", out)
	}
	raw := tokenIn(t, out)
	expires, err := time.Parse(time.RFC3339, out["expires_at"].(string))
	if err != nil {
		t.Fatal(err)
	}

	pr, ok := fx.st.CLIPrincipal(raw, time.Now())
	if !ok || pr.Kind != PrincipalService || pr.AccountID != cust.ID || pr.Role != svcrole.Publish || pr.App != "" ||
		pr.Platform != p.Sqid || pr.PlatformAccountID != p.ID || pr.PlatformGeneration != 1 || pr.Name != "cms" ||
		pr.Rungs != nil || pr.CredentialID == "" {
		t.Fatalf("CLIPrincipal = %+v %v, want publish on %s from platform %s at generation 1", pr, ok, cust.Sqid, p.Sqid)
	}
	if key := principalKey(pr); key != fmt.Sprintf("service:%d/cms", cust.ID) {
		t.Fatalf("principalKey = %q, want the customer's own budget", key)
	}
	var kind, address string
	var exp, platformID, gen int64
	if err := fx.st.db.QueryRowContext(context.Background(), `SELECT kind, address, expires_at, platform_account_id,
 platform_generation FROM cli_tokens WHERE token_hash = ?`, hashToken(raw)).Scan(&kind, &address, &exp, &platformID, &gen); err != nil {
		t.Fatal(err)
	}
	actor := "service:" + p.Sqid + "/cms"
	if kind != cliKindPlatform || address != actor || exp != expires.Unix() || platformID != p.ID || gen != 1 {
		t.Fatalf("row kind %q address %q expires %d platform %d generation %d", kind, address, exp, platformID, gen)
	}
	if d := expires.Sub(before); d < PlatformCredentialDefaultTTL-time.Second || d > PlatformCredentialDefaultTTL+5*time.Second {
		t.Fatalf("expires_at %v is %v after the mint, want the default hour", expires, d)
	}

	// The customer's own account, and only its own.
	if status := appsStatus(t, fx, raw); status != http.StatusOK {
		t.Fatalf("GET /api/cli/apps = %d, want 200", status)
	}
	if status, _, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+p.Sqid+"/new", raw, `{"name":"site"}`); status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("app create on the platform account = %d %q, want the stdlib 404", status, body)
	}

	want := fmt.Sprintf(platformCopy["audit.credential_publish"], "shop", cust.Sqid, expires.UTC().Format("2 January 2006 15:04 UTC"))
	if rows := platformAudit(t, fx, cust.ID, auditPlatformCustomerCredential); len(rows) != 1 || rows[0].Detail != want || rows[0].Address != actor {
		t.Fatalf("customer audit %+v, want one %q by %s", rows, want, actor)
	}
}

// TestCustomerCredentialRefusedOnASecondCustomer (Astra r1-5): two customers
// each hold an app named site, and each credential reaches its own only.
func TestCustomerCredentialRefusedOnASecondCustomer(t *testing.T) {
	fx, p, tok, c1 := customerWorld(t, "free")
	c2 := secondCustomer(t, fx, p, tok)
	t1 := tokenIn(t, customerCredential(t, fx, p.Sqid, c1.Sqid, tok, map[string]any{"role": "publish"}))
	t2 := tokenIn(t, customerCredential(t, fx, p.Sqid, c2.Sqid, tok, map[string]any{"role": "publish"}))
	for _, c := range []struct {
		acct *Account
		tok  string
	}{{c1, t1}, {c2, t2}} {
		status, _, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+c.acct.Sqid+"/new", c.tok, `{"name":"site"}`)
		if status/100 != 2 {
			t.Fatalf("create site in %s = %d %s", c.acct.Sqid, status, body)
		}
		if status, _, body := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/"+c.acct.Sqid+"/site/channels", c.tok, ""); status != http.StatusOK {
			t.Fatalf("own channels in %s = %d %s, want 200", c.acct.Sqid, status, body)
		}
	}
	for _, c := range []struct {
		what, method, path, tok, body string
	}{
		{"T1 reads c2's channels", http.MethodGet, "/api/cli/apps/" + c2.Sqid + "/site/channels", t1, ""},
		{"T1 promotes in c2", http.MethodPost, "/api/cli/apps/" + c2.Sqid + "/site/promote", t1, `{"from":"edge","to":"beta"}`},
		{"T2 reads c1's channels", http.MethodGet, "/api/cli/apps/" + c1.Sqid + "/site/channels", t2, ""},
		{"T2 promotes in c1", http.MethodPost, "/api/cli/apps/" + c1.Sqid + "/site/promote", t2, `{"from":"edge","to":"beta"}`},
	} {
		if status, _, body := rawReq(t, c.method, fx.ts.URL+c.path, c.tok, c.body); status != http.StatusNotFound || body != "404 page not found\n" {
			t.Errorf("%s = %d %q, want the stdlib 404", c.what, status, body)
		}
	}
}

func TestCustomerCredentialExpiryBoundary(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	out := customerCredential(t, fx, p.Sqid, cust.Sqid, tok, map[string]any{"role": "publish"})
	raw := tokenIn(t, out)
	expires, err := time.Parse(time.RFC3339, out["expires_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fx.st.CLIPrincipal(raw, expires); !ok {
		t.Fatalf("credential at its expiry %v does not resolve", expires)
	}
	if pr, ok := fx.st.CLIPrincipal(raw, expires.Add(time.Second)); ok {
		t.Fatalf("credential a second past its expiry resolved to %+v", pr)
	}

	// The bounds, and a lifetime inside them.
	for _, c := range []struct {
		seconds int64
		status  int
	}{
		{int64((25 * time.Hour).Seconds()), http.StatusBadRequest},
		{30, http.StatusBadRequest},
		{-60, http.StatusBadRequest},
		{1 << 62, http.StatusBadRequest},
		{int64(PlatformCredentialMinTTL.Seconds()), http.StatusCreated},
		{int64(PlatformCredentialMaxTTL.Seconds()), http.StatusCreated},
	} {
		before := customerCredentialRows(t, fx.st, cust.ID)
		status, out, raw := mintCustomerCredential(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"role": "publish", "ttl_seconds": c.seconds})
		if status != c.status {
			t.Fatalf("ttl %ds = %d %s, want %d", c.seconds, status, raw, c.status)
		}
		after := customerCredentialRows(t, fx.st, cust.ID)
		if status == http.StatusBadRequest {
			wantPlatformError(t, fmt.Sprintf("ttl %ds", c.seconds), status, out, http.StatusBadRequest, "cred.ttl")
			if after != before {
				t.Fatalf("refused ttl %ds wrote a row", c.seconds)
			}
			continue
		}
		exp, err := time.Parse(time.RFC3339, out["expires_at"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Until(exp); d > time.Duration(c.seconds)*time.Second || d < time.Duration(c.seconds)*time.Second-time.Minute {
			t.Fatalf("ttl %ds expires in %v", c.seconds, d)
		}
	}

	// A row with no expiry is not one this console wrote: refused, never
	// read as "never".
	var credID string
	if err := fx.st.db.QueryRowContext(context.Background(), `SELECT credential_id FROM cli_tokens WHERE token_hash = ?`,
		hashToken(raw)).Scan(&credID); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.db.ExecContext(context.Background(), `UPDATE cli_tokens SET expires_at = 0 WHERE credential_id = ?`, credID); err != nil {
		t.Fatal(err)
	}
	if pr, ok := fx.st.CLIPrincipal(raw, time.Now()); ok {
		t.Fatalf("credential with expires_at 0 resolved to %+v", pr)
	}
}

func TestCustomerCredentialRefusedAfterRevokeAndLinkGone(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	raw := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, tok, map[string]any{"role": "publish"}))
	pr, ok := fx.st.CLIPrincipal(raw, time.Now())
	if !ok {
		t.Fatal("fresh credential does not resolve")
	}
	if status := appsStatus(t, fx, raw); status != http.StatusOK {
		t.Fatalf("live credential = %d, want 200", status)
	}

	ctx := context.Background()
	if _, err := fx.st.RevokePlatformGrant(ctx, p.ID, "ops@keymail.dev", "ended", time.Now()); err != nil {
		t.Fatal(err)
	}
	if status := appsStatus(t, fx, raw); status != http.StatusUnauthorized {
		t.Fatalf("after the revoke = %d, want 401", status)
	}
	grantPlatformAccount(t, fx, p.Sqid, 5, "free", "personal")
	if status := appsStatus(t, fx, raw); status != http.StatusUnauthorized {
		t.Fatalf("after the re-grant = %d, want 401", status)
	}
	// The revoke swept the row (Task 4). Un-revoke it, so only the
	// generation check can refuse it (pre-flight C4).
	if _, err := fx.st.db.ExecContext(ctx, `UPDATE cli_tokens SET revoked_at = 0 WHERE credential_id = ?`, pr.CredentialID); err != nil {
		t.Fatal(err)
	}
	if status := appsStatus(t, fx, raw); status != http.StatusUnauthorized {
		t.Fatalf("un-revoked credential of generation 1 = %d, want 401", status)
	}

	// A fresh credential under the new generation works, until the
	// customer is deleted: deletion does not revoke it, the link check
	// refuses it.
	tok2 := platformToken(t, fx, p.ID, "cms-2")
	fresh := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, tok2, map[string]any{"role": "publish"}))
	if q, ok := fx.st.CLIPrincipal(fresh, time.Now()); !ok || q.PlatformGeneration != 2 {
		t.Fatalf("fresh credential = %+v %v, want generation 2", q, ok)
	}
	if status := appsStatus(t, fx, fresh); status != http.StatusOK {
		t.Fatalf("fresh credential = %d, want 200", status)
	}
	if err := fx.st.DeleteAccount(cust.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if at := tokenRevokedAt(t, fx.st, hashToken(fresh)); at != 0 {
		t.Fatalf("deleting the customer revoked its credential (revoked_at %d); the link check is the witness", at)
	}
	if status := appsStatus(t, fx, fresh); status != http.StatusUnauthorized {
		t.Fatalf("after the customer's deletion = %d, want 401", status)
	}
}

// pausedMint runs a mint that blocks in platformCredentialBeforeInsert, runs
// during while it waits, releases it and answers its reply.
func pausedMint(t *testing.T, fx *consoleFixture, set func(*seamGate), platform, customer, bearer string, during func()) (int, map[string]any, string) {
	t.Helper()
	gate := newGate(t)
	set(gate)
	defer set(nil)
	type reply struct {
		status int
		out    map[string]any
		raw    string
		err    error
	}
	done := make(chan reply, 1)
	go func() {
		status, out, raw, err := callJSON(http.MethodPost, credentialsURL(fx.ts.URL, platform, customer), bearer, map[string]any{"role": "publish"})
		done <- reply{status, out, raw, err}
	}()
	guard := time.After(30 * time.Second)
	waitOrGuard(t, gate.entered, guard, "the mint never reached its insert")
	during()
	gate.open()
	r := waitOrGuard(t, done, guard, "the mint never answered")
	if r.err != nil {
		t.Fatal(r.err)
	}
	return r.status, r.out, r.raw
}

// TestCustomerCredentialMintPausedAcrossRevokeAndRegrant (Astra r1-2): the
// authority is re-checked inside the insert transaction, so a revoke and a
// re-grant while the mint waits, or the minter's own revoke, leaves no row.
func TestCustomerCredentialMintPausedAcrossRevokeAndRegrant(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	var mu sync.Mutex
	var cur *seamGate
	set := func(g *seamGate) { mu.Lock(); cur = g; mu.Unlock() }
	fx.srv.platformCredentialBeforeInsert = func() {
		mu.Lock()
		g := cur
		mu.Unlock()
		if g != nil {
			g.block()
		}
	}
	ctx := context.Background()
	revokeAndRegrant := func() {
		if _, err := fx.st.RevokePlatformGrant(ctx, p.ID, "ops@keymail.dev", "ended", time.Now()); err != nil {
			t.Error(err)
		}
		grantPlatformAccount(t, fx, p.Sqid, 5, "free", "personal")
	}
	wantNone := func(what string, status int, out map[string]any) {
		t.Helper()
		wantPlatformError(t, what, status, out, http.StatusForbidden, "door.revoked")
		if n := customerCredentialRows(t, fx.st, cust.ID); n != 0 {
			t.Fatalf("%s left %d kind platform rows, want none", what, n)
		}
		if rows := platformAudit(t, fx, cust.ID, auditPlatformCustomerCredential); len(rows) != 0 {
			t.Fatalf("%s audited %+v", what, rows)
		}
	}

	status, out, _ := pausedMint(t, fx, set, p.Sqid, cust.Sqid, tok, revokeAndRegrant)
	wantNone("platform credential across a revoke and re-grant", status, out)

	// A person owner, admitted under generation 2: the generation moves
	// under it.
	owner := cliToken(t, fx, "owner"+p.Sqid+"@example.com", "code-paused-mint-owner")
	status, out, _ = pausedMint(t, fx, set, p.Sqid, cust.Sqid, owner, revokeAndRegrant)
	wantNone("person owner across a revoke and re-grant", status, out)

	// A person owner who stops being an owner while the mint waits: the
	// grant and its generation are untouched, so the membership read in the
	// insert transaction is the check that refuses (Fable minor 4). A
	// second owner first, as the last owner cannot be demoted.
	second := "second" + p.Sqid + "@example.com"
	if err := fx.st.AddMember(p.ID, second, RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	g, err := fx.st.PlatformGrant(ctx, p.ID)
	if err != nil || g == nil {
		t.Fatalf("grant %+v %v", g, err)
	}
	status, out, _ = pausedMint(t, fx, set, p.Sqid, cust.Sqid, owner, func() {
		if err := fx.st.AddMember(p.ID, "owner"+p.Sqid+"@example.com", RoleMember, time.Now()); err != nil {
			t.Error(err)
		}
	})
	wantNone("person demoted to member during the mint", status, out)
	if after, err := fx.st.PlatformGrant(ctx, p.ID); err != nil || after.Generation != g.Generation || after.State != PlatformGrantActive {
		t.Fatalf("grant after the demotion %+v %v, want generation %d still active", after, err, g.Generation)
	}

	// Only the minter's own credential revoked: the grant is untouched.
	tok3 := platformToken(t, fx, p.ID, "cms-3")
	status, out, _ = pausedMint(t, fx, set, p.Sqid, cust.Sqid, tok3, func() {
		if err := fx.st.RevokeServicePrincipal(p.ID, "cms-3", time.Now()); err != nil {
			t.Error(err)
		}
	})
	wantNone("platform credential revoked during the mint", status, out)

	// Only the minter's own credential rotated (final re-review, Astra):
	// the credential id and the generation stay, but the secret the mint
	// authenticated with is gone, so the mint is refused and writes nothing.
	tok5 := platformToken(t, fx, p.ID, "cms-5")
	var fresh string
	status, out, _ = pausedMint(t, fx, set, p.Sqid, cust.Sqid, tok5, func() {
		var err error
		if fresh, _, err = fx.st.RotateServicePrincipal(p.ID, "cms-5", time.Now()); err != nil {
			t.Error(err)
		}
	})
	wantNone("platform credential rotated during the mint", status, out)
	if status, _, raw := pausedMint(t, fx, set, p.Sqid, cust.Sqid, fresh, func() {}); status != http.StatusCreated {
		t.Fatalf("mint with the rotated secret = %d %s, want 201", status, raw)
	}
	if n := customerCredentialRows(t, fx.st, cust.ID); n != 1 {
		t.Fatalf("kind platform rows = %d, want only the rotated secret's mint", n)
	}

	// With nothing in the way, the same mint goes through.
	tok4 := platformToken(t, fx, p.ID, "cms-4")
	if status, _, raw := pausedMint(t, fx, set, p.Sqid, cust.Sqid, tok4, func() {}); status != http.StatusCreated {
		t.Fatalf("undisturbed mint = %d %s, want 201", status, raw)
	}
}

func TestCustomerCredentialAuditNamesThePlatform(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	raw := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, tok, map[string]any{"role": "publish"}))
	if status, _, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+cust.Sqid+"/new", raw, `{"name":"site"}`); status/100 != 2 {
		t.Fatalf("create site = %d %s", status, body)
	}
	events, err := fx.st.Events(cust.ID, "site", 50)
	if err != nil {
		t.Fatal(err)
	}
	want := "platform:" + p.Sqid + "/cms"
	found := false
	for _, e := range events {
		if e.Action == "create" {
			found = true
			if e.Address != want {
				t.Fatalf("app create audited by %q, want %q", e.Address, want)
			}
		}
	}
	if !found {
		t.Fatalf("no create event in %+v", events)
	}
	// The platform credential itself keeps its service: actor (pre-flight C9).
	pr, ok := fx.st.CLIPrincipal(tok, time.Now())
	if !ok {
		t.Fatal("platform credential does not resolve")
	}
	if got := auditActor(pr, p); got != "service:"+p.Sqid+"/cms" {
		t.Fatalf("platform credential's actor %q, want service:%s/cms", got, p.Sqid)
	}
}

// TestCustomerCredentialNeverReachesPersonOrMintDoors pins the limits of
// the one exception to "a credential never mints a credential" (AGENTS.md):
// what the platform door mints reaches no mint door, this one included,
// and no person-only or operator door.
func TestCustomerCredentialNeverReachesPersonOrMintDoors(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	if _, err := fx.st.CreateAppIn(cust.ID, "site", "service:"+p.Sqid+"/cms", time.Now()); err != nil {
		t.Fatal(err)
	}
	publish := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, tok, map[string]any{"role": "publish"}))
	deploy := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, tok,
		map[string]any{"role": "deploy", "app": "site", "rungs": []string{"edge"}}))
	var before int
	count := func() int {
		t.Helper()
		var n int
		if err := fx.st.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM cli_tokens`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before = count()
	doors := []struct{ method, path, body string }{
		{http.MethodPost, "/api/cli/services/" + cust.Sqid, `{"name":"x","role":"publish"}`},
		{http.MethodGet, "/api/cli/services/" + cust.Sqid, ""},
		{http.MethodPost, "/api/cli/apps/" + cust.Sqid + "/site/instance-token", `{}`},
		{http.MethodPost, "/api/cli/apps/" + cust.Sqid + "/site/door-keys", `{}`},
		{http.MethodPost, "/api/cli/apps/" + cust.Sqid + "/site/email/credentials", `{"name":"x"}`},
		{http.MethodPost, "/api/cli/accounts/" + cust.Sqid + "/plan", `{"plan":"personal"}`},
		{http.MethodPost, "/api/cli/accounts/" + cust.Sqid + "/domains/purchases", `{}`},
		{http.MethodPost, "/api/cli/platform/" + cust.Sqid + "/customers", `{"name":"x"}`},
		{http.MethodPost, "/api/cli/platform/" + p.Sqid + "/customers/" + cust.Sqid + "/credentials", `{"role":"publish"}`},
		{http.MethodPost, "/api/cli/platform/" + cust.Sqid + "/customers/" + cust.Sqid + "/credentials", `{"role":"publish"}`},
	}
	for _, bearer := range []struct{ name, tok string }{{"publish", publish}, {"deploy", deploy}} {
		for _, d := range doors {
			if status, _, body := rawReq(t, d.method, fx.ts.URL+d.path, bearer.tok, d.body); status != http.StatusForbidden {
				t.Errorf("%s credential at %s %s = %d %s, want the role gate's 403", bearer.name, d.method, d.path, status, body)
			}
		}
	}
	if after := count(); after != before {
		t.Fatalf("cli_tokens rows %d, were %d: a refused mint wrote a credential", after, before)
	}
}

func TestCustomerCredentialDeployNarrowedToOneApp(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	for _, app := range []string{"site", "blog"} {
		if _, err := fx.st.CreateAppIn(cust.ID, app, "service:"+p.Sqid+"/cms", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	out := customerCredential(t, fx, p.Sqid, cust.Sqid, tok, map[string]any{"role": "deploy", "app": "site", "rungs": []string{"edge"}})
	if out["role"] != "deploy" || out["app"] != "site" || fmt.Sprint(out["rungs"]) != "[edge]" {
		t.Fatalf("deploy mint reply %v", out)
	}
	raw := tokenIn(t, out)
	pr, ok := fx.st.CLIPrincipal(raw, time.Now())
	if !ok || pr.Role != svcrole.Deploy || pr.App != "site" || !slices.Equal(pr.Rungs, []string{"edge"}) || pr.Platform != p.Sqid {
		t.Fatalf("CLIPrincipal = %+v %v, want deploy on site, rungs edge", pr, ok)
	}
	if status, _, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+cust.Sqid+"/blog/promote", raw, `{"from":"edge","to":"beta"}`); status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("promote blog = %d %q, want the stdlib 404", status, body)
	}
	if status, _, body := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/"+cust.Sqid+"/site/channels", raw, ""); status != http.StatusOK {
		t.Fatalf("site channels = %d %s, want 200", status, body)
	}
	want := fmt.Sprintf(platformCopy["audit.credential_deploy"], "site", "shop", cust.Sqid, "")
	if rows := platformAudit(t, fx, cust.ID, auditPlatformCustomerCredential); len(rows) != 1 || !strings.HasPrefix(rows[0].Detail, want) {
		t.Fatalf("customer audit %+v, want one starting %q", rows, want)
	}
}

// TestCustomerCredentialRefusalsWriteNothing (ruling B): every refusal comes
// before the platform's pending mints are finished, so a refused mint
// writes no row and finishes no promise. A valid mint finishes it on its
// way.
func TestCustomerCredentialRefusalsWriteNothing(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	if _, err := fx.st.CreateAppIn(cust.ID, "site", "service:"+p.Sqid+"/cms", time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := fx.st.ReservePlatformMint(ctx, PendingMint{MintID: strings.Repeat("ab", 16), Platform: p.Sqid, Ref: "4900",
		Name: "cafe", Plan: "free", PlanReason: "platform " + p.Sqid, By: "service:" + p.Sqid + "/cms",
		CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	stable := fmt.Sprintf("%q", "stable cannot be delegated: moving it needs a passkey in the console")
	for _, c := range []struct {
		what     string
		customer string
		body     map[string]any
		status   int
		error    string // "" for the stdlib 404
	}{
		{"an unknown field", cust.Sqid, map[string]any{"role": "publish", "tll": 60}, http.StatusBadRequest, "-"},
		{"no role", cust.Sqid, map[string]any{}, http.StatusBadRequest, platformCopy["cred.role"]},
		{"the platform role", cust.Sqid, map[string]any{"role": "platform"}, http.StatusBadRequest, platformCopy["cred.role"]},
		{"the admin role", cust.Sqid, map[string]any{"role": "admin"}, http.StatusBadRequest, platformCopy["cred.role"]},
		{"publish on an app", cust.Sqid, map[string]any{"role": "publish", "app": "site"}, http.StatusBadRequest, platformCopy["cred.role"]},
		{"publish with rungs", cust.Sqid, map[string]any{"role": "publish", "rungs": []string{"edge"}}, http.StatusBadRequest, platformCopy["cred.role"]},
		{"deploy with no app", cust.Sqid, map[string]any{"role": "deploy", "rungs": []string{"edge"}}, http.StatusBadRequest, platformCopy["cred.role"]},
		{"deploy with no rungs", cust.Sqid, map[string]any{"role": "deploy", "app": "site"}, http.StatusBadRequest, platformCopy["cred.role"]},
		{"deploy on stable", cust.Sqid, map[string]any{"role": "deploy", "app": "site", "rungs": []string{"stable"}}, http.StatusBadRequest, stable},
		{"a ttl too long", cust.Sqid, map[string]any{"role": "publish", "ttl_seconds": 90000}, http.StatusBadRequest, platformCopy["cred.ttl"]},
		{"deploy on an app the customer lacks", cust.Sqid, map[string]any{"role": "deploy", "app": "nope", "rungs": []string{"edge"}}, http.StatusNotFound, ""},
		{"an unknown customer", "zzzz", map[string]any{"role": "publish"}, http.StatusNotFound, ""},
		{"the platform itself", p.Sqid, map[string]any{"role": "publish"}, http.StatusNotFound, ""},
	} {
		status, out, raw := mintCustomerCredential(t, fx.ts.URL, p.Sqid, c.customer, tok, c.body)
		switch {
		case status != c.status:
			t.Errorf("%s = %d %s, want %d", c.what, status, raw, c.status)
		case c.error == "" && raw != "404 page not found\n":
			t.Errorf("%s = %q, want the stdlib 404", c.what, raw)
		case c.error == stable && fmt.Sprintf("%q", out["error"]) != stable:
			t.Errorf("%s = %s, want the services door's stable refusal", c.what, raw)
		case c.error != "" && c.error != "-" && c.error != stable && out["error"] != c.error:
			t.Errorf("%s = %s, want %q", c.what, raw, c.error)
		}
		if n := customerCredentialRows(t, fx.st, cust.ID); n != 0 {
			t.Fatalf("%s wrote %d kind platform rows", c.what, n)
		}
		if pm := pendingMints(t, fx.st, p.Sqid); len(pm) != 1 {
			t.Fatalf("%s: pending mints %+v, want the 4900 promise unfinished", c.what, pm)
		}
	}
	if rows := platformAudit(t, fx, cust.ID, auditPlatformCustomerCredential); len(rows) != 0 {
		t.Fatalf("refusals audited %+v", rows)
	}

	customerCredential(t, fx, p.Sqid, cust.Sqid, tok, map[string]any{"role": "publish"})
	if pm := pendingMints(t, fx.st, p.Sqid); len(pm) != 0 {
		t.Fatalf("pending mints %+v after a valid mint, want the promise finished", pm)
	}
}

// TestCustomerCredentialMintGoesOnPastAHeldPromise is Task 8's carry-forward
// (ruling C): a promise held because a live customer took its ref fails
// only a create for that ref. Minting a credential for another customer
// goes ahead, and the promise stays.
func TestCustomerCredentialMintGoesOnPastAHeldPromise(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	ctx := context.Background()
	if err := fx.st.ReservePlatformMint(ctx, PendingMint{MintID: strings.Repeat("ab", 16), Platform: p.Sqid,
		Ref: "4900", Name: "held", By: "service:" + p.Sqid + "/cms", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	holder := testAccountID()
	if _, err := fx.st.EnsureLinkedAccount(holder, domains.Sqid(holder), "holder", p.Sqid, "4900",
		strings.Repeat("cd", 16), time.Now()); err != nil {
		t.Fatal(err)
	}
	raw := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, tok, map[string]any{"role": "publish"}))
	if status := appsStatus(t, fx, raw); status != http.StatusOK {
		t.Fatalf("credential minted beside a held promise = %d, want 200", status)
	}
	if pm := pendingMints(t, fx.st, p.Sqid); len(pm) != 1 || pm[0].Ref != "4900" {
		t.Fatalf("pending mints %+v, want the held 4900 promise kept", pm)
	}
}

func TestUnknownTokenKindStillRefused(t *testing.T) {
	s := openTestStore(t)
	p := mustAccount(t, s, "bcd")
	gen := grantPlatformGen(t, s, p.ID)
	other := mustAccount(t, s, "bcf")
	grantPlatformGen(t, s, other.ID)
	reserveMint(t, s, "bcd", "aa11", "4812")
	c := customerOf("bcd", "bdf", "4812", "aa11")
	if err := s.CreateLinkedAccount(context.Background(), c, time.Now()); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour).Unix()
	// The well-formed row resolves, so each variant below is refused for
	// its one difference.
	insertTokenRow(t, s, "customer-ok", cliKindPlatform, c.ID, "", string(svcrole.Publish), later, p.ID, gen)
	if pr, ok := s.CLIPrincipal("customer-ok", time.Now()); !ok || pr.Platform != "bcd" || pr.AccountID != c.ID {
		t.Fatalf("well-formed customer row = %+v %v, want it to resolve", pr, ok)
	}
	for _, row := range []struct {
		what, kind, app, role string
		account, expires      int64
		platform, gen         int64
	}{
		{"an unknown kind", "platform2", "", string(svcrole.Publish), c.ID, later, p.ID, gen},
		{"no expiry", cliKindPlatform, "", string(svcrole.Publish), c.ID, 0, p.ID, gen},
		{"the platform role", cliKindPlatform, "", string(svcrole.Platform), c.ID, later, p.ID, gen},
		{"the admin role", cliKindPlatform, "", string(svcrole.Admin), c.ID, later, p.ID, gen},
		{"deploy with no rungs", cliKindPlatform, "x", string(svcrole.Deploy), c.ID, later, p.ID, gen},
		{"publish on an app", cliKindPlatform, "x", string(svcrole.Publish), c.ID, later, p.ID, gen},
		{"another platform", cliKindPlatform, "", string(svcrole.Publish), c.ID, later, other.ID, 1},
		{"bound to the platform itself", cliKindPlatform, "", string(svcrole.Publish), p.ID, later, p.ID, gen},
		{"no generation", cliKindPlatform, "", string(svcrole.Publish), c.ID, later, p.ID, 0},
		{"a later generation", cliKindPlatform, "", string(svcrole.Publish), c.ID, later, p.ID, gen + 1},
		{"no platform", cliKindPlatform, "", string(svcrole.Publish), c.ID, later, 0, 0},
	} {
		raw := "customer-" + strings.ReplaceAll(row.what, " ", "-")
		insertTokenRow(t, s, raw, row.kind, row.account, row.app, row.role, row.expires, row.platform, row.gen)
		if pr, ok := s.CLIPrincipal(raw, time.Now()); ok {
			t.Errorf("customer row with %s resolved to %+v", row.what, pr)
		}
	}
}

func TestPersonalTokenListOmitsCustomerCredentials(t *testing.T) {
	fx, p, cms, cust := customerWorld(t, "free")
	addr := "owner" + p.Sqid + "@example.com"
	owner := cliToken(t, fx, addr, "code-customer-cred-list")
	raw := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, owner, map[string]any{"role": "publish"}))
	var address, name string
	if err := fx.st.db.QueryRowContext(context.Background(), `SELECT address, name FROM cli_tokens WHERE token_hash = ?`,
		hashToken(raw)).Scan(&address, &name); err != nil {
		t.Fatal(err)
	}
	if address != addr || name != addr {
		t.Fatalf("person-minted row address %q name %q, want %q", address, name, addr)
	}
	if pr, ok := fx.st.CLIPrincipal(raw, time.Now()); !ok || auditActor(pr, cust) != "platform:"+p.Sqid+"/"+addr {
		t.Fatalf("person-minted credential = %+v %v", pr, ok)
	}
	tokens, err := fx.st.CLITokens(addr)
	if err != nil {
		t.Fatal(err)
	}
	// The person's terminal and the platform credential cms they minted
	// (platformToken mints as the platform's owner); never the customer
	// credential.
	ids := make([]string, 0, len(tokens))
	for _, tk := range tokens {
		ids = append(ids, tk.ID)
	}
	slices.Sort(ids)
	want := []string{hashToken(owner), hashToken(cms)}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("CLITokens(%s) = %+v, want the person's own terminal and cms alone", addr, tokens)
	}
}

// The Task 4 carry: under the armed claim gate, a Deploy per-customer
// credential minted through the store (an app-bound row, written under the
// app's permit) is swept by the grant's revoke, and the revoke succeeds.
func TestCustomerCredentialUnderTheGateIsSweptByARevoke(t *testing.T) {
	s, _, _ := sqlIngestFixture(t)
	ctx := context.Background()
	p := newPlatform(t, s, "bcd")
	grantPlatform(t, s, p)
	// Account 7 (bab, holding blog) becomes the platform's customer.
	if _, err := s.db.ExecContext(ctx, `UPDATE accounts SET platform = 'bcd', platform_ref = 'census' WHERE id = ?`, gateAcct); err != nil {
		t.Fatal(err)
	}
	platformTok, err := s.NewServicePrincipal(p, "cms", "", svcrole.Platform, "owner-bcd@example.com", platformNow)
	if err != nil {
		t.Fatal(err)
	}
	minter, ok := s.CLIPrincipal(platformTok, time.Now())
	if !ok {
		t.Fatal("platform credential does not resolve")
	}
	now := time.Now()
	raw, _, err := s.NewPlatformCustomerCredential(ctx, PlatformCredentialRequest{CustomerID: gateAcct, PlatformAccountID: p,
		Generation: minter.PlatformGeneration, Minter: minter, MinterTokenHash: hashToken(platformTok), Name: "cms", MintedBy: "service:bcd/cms", Role: svcrole.Deploy,
		App: "blog", Rungs: []string{"edge"}}, now)
	if err != nil {
		t.Fatalf("gated mint: %v", err)
	}
	if pr, ok := s.CLIPrincipal(raw, now); !ok || pr.App != "blog" || pr.Platform != "bcd" {
		t.Fatalf("gated customer credential = %+v %v", pr, ok)
	}
	revokeAt := now.Add(time.Minute)
	n, err := s.RevokePlatformGrant(ctx, p, "operator@example.com", "ended", revokeAt)
	if err != nil || n != 2 {
		t.Fatalf("RevokePlatformGrant under the gate = %d, %v; want 2 (cms and the customer credential), nil", n, err)
	}
	if at := tokenRevokedAt(t, s, hashToken(raw)); at != revokeAt.Unix() {
		t.Fatalf("customer credential revoked_at = %d, want %d", at, revokeAt.Unix())
	}
	if pr, ok := s.CLIPrincipal(raw, revokeAt); ok {
		t.Fatalf("swept customer credential resolved to %+v", pr)
	}
}

// TestExpiredTokenSweepUnderTheGateGoesOnPastACustomerCredential (final
// review, Fable I1): the expired-token sweep holds no permit. Under the
// armed claim gate an expired app-bound per-customer credential is left to
// app purge, and the sweep still purges an ordinary expired token instead
// of aborting on that row. Neither of the sweep's statements fails.
func TestExpiredTokenSweepUnderTheGateGoesOnPastACustomerCredential(t *testing.T) {
	s, _, _ := sqlIngestFixture(t)
	ctx := context.Background()
	p := newPlatform(t, s, "bcd")
	grantPlatform(t, s, p)
	if _, err := s.db.ExecContext(ctx, `UPDATE accounts SET platform = 'bcd', platform_ref = 'census' WHERE id = ?`, gateAcct); err != nil {
		t.Fatal(err)
	}
	platformTok, err := s.NewServicePrincipal(p, "cms", "", svcrole.Platform, "owner-bcd@example.com", platformNow)
	if err != nil {
		t.Fatal(err)
	}
	minter, ok := s.CLIPrincipal(platformTok, time.Now())
	if !ok {
		t.Fatal("platform credential does not resolve")
	}
	now := time.Now()
	deploy, _, err := s.NewPlatformCustomerCredential(ctx, PlatformCredentialRequest{CustomerID: gateAcct, PlatformAccountID: p,
		Generation: minter.PlatformGeneration, Minter: minter, MinterTokenHash: hashToken(platformTok), Name: "cms", MintedBy: "service:bcd/cms", Role: svcrole.Deploy,
		App: "blog", Rungs: []string{"edge"}, TTL: PlatformCredentialMinTTL}, now)
	if err != nil {
		t.Fatalf("gated mint: %v", err)
	}
	user := mintUserToken(t, s, "paul@keymail.dev", now)
	later := now.Add(CLITokenTTL + time.Hour)

	lastCLIPurge.Store(0)
	defer lastCLIPurge.Store(0)
	logs := captureLog(t)
	s.PurgeCLIAuth(later)
	if strings.Contains(logs.String(), "console: purge") {
		t.Fatalf("the sweep logged a failure under the gate:\n%s", logs)
	}

	rows := func(raw string) int {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cli_tokens WHERE token_hash = ?`, hashToken(raw)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := rows(user); n != 0 {
		t.Fatalf("expired ordinary token rows = %d after the sweep, want it purged", n)
	}
	if n := rows(deploy); n != 1 {
		t.Fatalf("expired app-bound customer credential rows = %d, want it left to app purge", n)
	}
	if pr, ok := s.CLIPrincipal(deploy, later); ok {
		t.Fatalf("expired customer credential resolved to %+v", pr)
	}
}

// TestExpiredTokenSweepTakesAppBoundCustomerCredentials: on a console
// without the claim gate the sweep deletes an expired app-bound
// per-customer credential with the rest, and keeps one still in date.
func TestExpiredTokenSweepTakesAppBoundCustomerCredentials(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	p := mustAccount(t, s, "bcd")
	gen := grantPlatformGen(t, s, p.ID)
	reserveMint(t, s, "bcd", "aa11", "4812")
	c := customerOf("bcd", "bdf", "4812", "aa11")
	if err := s.CreateLinkedAccount(ctx, c, time.Now()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	later := now.Add(CLITokenTTL + time.Hour)
	expired, live := now.Add(time.Hour).Unix(), later.Add(time.Hour).Unix()
	insertTokenRow(t, s, "deploy-expired", cliKindPlatform, c.ID, "blog", string(svcrole.Deploy), expired, p.ID, gen)
	insertTokenRow(t, s, "deploy-live", cliKindPlatform, c.ID, "blog", string(svcrole.Deploy), live, p.ID, gen)
	insertTokenRow(t, s, "publish-expired", cliKindPlatform, c.ID, "", string(svcrole.Publish), expired, p.ID, gen)
	user := mintUserToken(t, s, "paul@keymail.dev", now)

	lastCLIPurge.Store(0)
	defer lastCLIPurge.Store(0)
	logs := captureLog(t)
	s.PurgeCLIAuth(later)
	if strings.Contains(logs.String(), "console: purge") {
		t.Fatalf("the sweep logged a failure:\n%s", logs)
	}

	for raw, want := range map[string]int{"deploy-expired": 0, "deploy-live": 1, "publish-expired": 0, user: 0} {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cli_tokens WHERE token_hash = ?`, hashToken(raw)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("rows for %s after the sweep = %d, want %d", raw, n, want)
		}
	}
}

// TestRevokingAPlatformCredentialUnderTheGateEndsItsDeployMints: under the
// armed claim gate, the revoke of a platform credential ends the app-bound
// Deploy credential it minted with no permit (RevokeFree), and succeeds.
func TestRevokingAPlatformCredentialUnderTheGateEndsItsDeployMints(t *testing.T) {
	s, _, _ := sqlIngestFixture(t)
	ctx := context.Background()
	p := newPlatform(t, s, "bcd")
	grantPlatform(t, s, p)
	if _, err := s.db.ExecContext(ctx, `UPDATE accounts SET platform = 'bcd', platform_ref = 'census' WHERE id = ?`, gateAcct); err != nil {
		t.Fatal(err)
	}
	platformTok, err := s.NewServicePrincipal(p, "cms", "", svcrole.Platform, "owner-bcd@example.com", platformNow)
	if err != nil {
		t.Fatal(err)
	}
	minter, ok := s.CLIPrincipal(platformTok, time.Now())
	if !ok {
		t.Fatal("platform credential does not resolve")
	}
	now := time.Now()
	raw, _, err := s.NewPlatformCustomerCredential(ctx, PlatformCredentialRequest{CustomerID: gateAcct, PlatformAccountID: p,
		Generation: minter.PlatformGeneration, Minter: minter, MinterTokenHash: hashToken(platformTok), Name: "cms", MintedBy: "service:bcd/cms", Role: svcrole.Deploy,
		App: "blog", Rungs: []string{"edge"}}, now)
	if err != nil {
		t.Fatalf("gated mint: %v", err)
	}
	revokeAt := now.Add(time.Minute)
	if err := s.RevokeServicePrincipal(p, "cms", revokeAt); err != nil {
		t.Fatalf("RevokeServicePrincipal under the gate = %v", err)
	}
	if at := tokenRevokedAt(t, s, hashToken(raw)); at != revokeAt.Unix() {
		t.Fatalf("minted deploy credential revoked_at = %d, want %d", at, revokeAt.Unix())
	}
	if pr, ok := s.CLIPrincipal(raw, revokeAt); ok {
		t.Fatalf("minted deploy credential resolved to %+v", pr)
	}
}

// TestRevokingOrRotatingAPlatformCredentialEndsWhatItMinted (final review,
// Fable I2): an owner who revokes or rotates a leaked platform credential
// ends every per-customer credential it minted, from the next request.
// What the owner minted in person, and what another platform credential
// minted, go on working.
func TestRevokingOrRotatingAPlatformCredentialEndsWhatItMinted(t *testing.T) {
	for _, door := range []string{"revoke", "rotate", "revoke by id"} {
		t.Run(door, func(t *testing.T) {
			fx, p, tok, cust := customerWorld(t, "free")
			owner := cliToken(t, fx, "owner"+p.Sqid+"@example.com", "code-platform-minted-"+strings.ReplaceAll(door, " ", "-"))
			if _, err := fx.st.CreateAppIn(cust.ID, "site", "service:"+p.Sqid+"/cms", time.Now()); err != nil {
				t.Fatal(err)
			}
			publish := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, tok, map[string]any{"role": "publish"}))
			deploy := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, tok,
				map[string]any{"role": "deploy", "app": "site", "rungs": []string{"edge"}}))
			byPerson := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, owner, map[string]any{"role": "publish"}))
			other := platformToken(t, fx, p.ID, "cms-2")
			byOther := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, other, map[string]any{"role": "publish"}))
			for _, raw := range []string{publish, byPerson, byOther} {
				if status := appsStatus(t, fx, raw); status != http.StatusOK {
					t.Fatalf("live customer credential = %d, want 200", status)
				}
			}
			if status := channelsStatus(t, fx, cust.Sqid, "site", deploy); status != http.StatusOK {
				t.Fatalf("live deploy credential = %d, want 200", status)
			}

			if door == "revoke by id" {
				// The account pane's one Revoke button (RevokeAccountToken).
				if err := fx.st.RevokeAccountToken(p.ID, hashToken(tok), time.Now()); err != nil {
					t.Fatal(err)
				}
			} else if status, body := postRaw(t, servicesURL(fx, p.Sqid)+"/cms/"+door, map[string]any{}, owner); status != http.StatusOK {
				t.Fatalf("%s cms = %d %s, want 200", door, status, body)
			}
			if status := appsStatus(t, fx, publish); status != http.StatusUnauthorized {
				t.Fatalf("after the %s, cms's publish credential = %d, want 401", door, status)
			}
			if status := channelsStatus(t, fx, cust.Sqid, "site", deploy); status != http.StatusUnauthorized {
				t.Fatalf("after the %s, cms's deploy credential = %d, want 401", door, status)
			}
			for what, raw := range map[string]string{"the owner's": byPerson, "cms-2's": byOther} {
				if status := appsStatus(t, fx, raw); status != http.StatusOK {
					t.Fatalf("after the %s of cms, %s credential = %d, want 200", door, what, status)
				}
			}
			if status := appsStatus(t, fx, other); status != http.StatusForbidden && status != http.StatusOK {
				t.Fatalf("after the %s of cms, cms-2 itself = %d, want it still resolving", door, status)
			}
		})
	}
}

// deployOnSite is customerWorld with an app site in shop and a Deploy
// per-customer credential on it, which reads site's channels.
func deployOnSite(t *testing.T) (*consoleFixture, *Account, string, *Account, string) {
	t.Helper()
	fx, p, tok, cust := customerWorld(t, "free")
	if _, err := fx.st.CreateAppIn(cust.ID, "site", "service:"+p.Sqid+"/cms", time.Now()); err != nil {
		t.Fatal(err)
	}
	raw := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, tok,
		map[string]any{"role": "deploy", "app": "site", "rungs": []string{"edge"}}))
	if status := channelsStatus(t, fx, cust.Sqid, "site", raw); status != http.StatusOK {
		t.Fatalf("deploy credential at site's channels = %d, want 200", status)
	}
	return fx, p, tok, cust, raw
}

func channelsStatus(t *testing.T, fx *consoleFixture, account, app, bearer string) int {
	t.Helper()
	status, _, _ := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/"+account+"/"+app+"/channels", bearer, "")
	return status
}

// wantEnded fails unless the old Deploy credential is refused at app's
// channels in account: the unknown token's 401, or the family's 404.
func wantEnded(t *testing.T, fx *consoleFixture, what, account, app, raw string) {
	t.Helper()
	if status := channelsStatus(t, fx, account, app, raw); status != http.StatusUnauthorized && status != http.StatusNotFound {
		t.Fatalf("%s: old deploy credential at %s/%s = %d, want 401 or 404", what, account, app, status)
	}
	if pr, ok := fx.st.CLIPrincipal(raw, time.Now()); ok {
		t.Fatalf("%s: old deploy credential still resolves to %+v", what, pr)
	}
}

// TestCustomerDeployCredentialEndsWithItsApp (Task 10 fix round 1): a
// per-customer Deploy credential is bound to its app by name, and it never
// reaches a later app given that name, in that account or another.
func TestCustomerDeployCredentialEndsWithItsApp(t *testing.T) {
	t.Run("delete and recreate", func(t *testing.T) {
		fx, p, _, cust, raw := deployOnSite(t)
		if err := fx.st.TrashAppRow(cust.ID, "site", time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := fx.st.PurgeAppRow(cust.ID, "site"); err != nil {
			t.Fatal(err)
		}
		if n := customerCredentialRows(t, fx.st, cust.ID); n != 0 {
			t.Fatalf("purging site left %d kind platform rows", n)
		}
		if _, err := fx.st.CreateAppIn(cust.ID, "site", "service:"+p.Sqid+"/cms", time.Now()); err != nil {
			t.Fatal(err)
		}
		wantEnded(t, fx, "after delete and recreate", cust.Sqid, "site", raw)
	})
	t.Run("rename away and rename another in", func(t *testing.T) {
		fx, p, _, cust, raw := deployOnSite(t)
		// A live per-customer row left at the name another app is renamed
		// to (a predecessor's leftover) is revoked too, never inherited.
		insertTokenRow(t, fx.st, "leftover", cliKindPlatform, cust.ID, "next", string(svcrole.Deploy),
			time.Now().Add(time.Hour).Unix(), p.ID, 1)
		if _, err := fx.st.db.ExecContext(context.Background(), `UPDATE cli_tokens SET rungs = 'edge' WHERE token_hash = ?`,
			hashToken("leftover")); err != nil {
			t.Fatal(err)
		}
		for _, app := range []string{"other", "spare"} {
			if _, err := fx.st.CreateAppIn(cust.ID, app, "service:"+p.Sqid+"/cms", time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		if err := fx.st.RenameAppIn(cust.ID, "site", "old-site"); err != nil {
			t.Fatal(err)
		}
		wantEnded(t, fx, "after the rename away", cust.Sqid, "old-site", raw)
		if err := fx.st.RenameAppIn(cust.ID, "other", "site"); err != nil {
			t.Fatal(err)
		}
		wantEnded(t, fx, "after another app took the name", cust.Sqid, "site", raw)
		if err := fx.st.RenameAppIn(cust.ID, "spare", "next"); err != nil {
			t.Fatal(err)
		}
		if at := tokenRevokedAt(t, fx.st, hashToken("leftover")); at == 0 {
			t.Fatal("the leftover credential at the destination name is still live after the rename")
		}
	})
	t.Run("move", func(t *testing.T) {
		fx, p, tok, cust, raw := deployOnSite(t)
		c2 := secondCustomer(t, fx, p, tok)
		if err := fx.st.MoveApp("site", cust.ID, c2.ID); err != nil {
			t.Fatal(err)
		}
		wantEnded(t, fx, "after the move, at the destination", c2.Sqid, "site", raw)
		if _, err := fx.st.CreateAppIn(cust.ID, "site", "service:"+p.Sqid+"/cms", time.Now()); err != nil {
			t.Fatal(err)
		}
		wantEnded(t, fx, "after the move, at a new site in the source", cust.Sqid, "site", raw)
	})
	t.Run("trashed", func(t *testing.T) {
		// Defence in depth: a trashed app's credential does not resolve,
		// whatever its row says.
		fx, _, _, cust, raw := deployOnSite(t)
		if err := fx.st.TrashAppRow(cust.ID, "site", time.Now()); err != nil {
			t.Fatal(err)
		}
		if at := tokenRevokedAt(t, fx.st, hashToken(raw)); at != 0 {
			t.Fatalf("trash revoked the row (revoked_at %d); the resolver's app check is the witness", at)
		}
		wantEnded(t, fx, "while site is trashed", cust.Sqid, "site", raw)
	})
}

// TestDemotedOwnersPlatformCredentialMintsNothing (review round 3, Astra
// P2): a platform credential is held to its minter's current role, as a
// person is. Once its minter steps down to member it mints no per-customer
// credential, whether the demotion lands before the request or while the
// mint waits on its insert.
func TestDemotedOwnersPlatformCredentialMintsNothing(t *testing.T) {
	fx, p, _, cust := customerWorld(t, "free")
	const alice = "alice@example.com"
	if err := fx.st.AddMember(p.ID, alice, RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	person := cliToken(t, fx, alice, "code-demoted-platform-minter")
	status, out := postJSON(t, servicesURL(fx, p.Sqid), map[string]any{"name": "alice-cms", "role": "platform"}, person)
	if status != http.StatusCreated {
		t.Fatalf("alice's platform credential = %d %v, want 201", status, out)
	}
	aliceCMS, _ := out["token"].(string)
	customerCredential(t, fx, p.Sqid, cust.Sqid, aliceCMS, map[string]any{"role": "publish"})

	demote := func() {
		if err := fx.st.AddMember(p.ID, alice, RoleMember, time.Now()); err != nil {
			t.Error(err)
		}
	}
	demote()
	status, out, _ = mintCustomerCredential(t, fx.ts.URL, p.Sqid, cust.Sqid, aliceCMS, map[string]any{"role": "publish"})
	wantPlatformError(t, "a demoted owner's platform credential", status, out, http.StatusForbidden, "door.not_owner")
	if n := customerCredentialRows(t, fx.st, cust.ID); n != 1 {
		t.Fatalf("kind platform rows = %d, want only the mint made while alice was an owner", n)
	}

	// Demoted while the mint waits: the door admitted it, and the insert
	// transaction's re-check refuses it.
	if err := fx.st.AddMember(p.ID, alice, RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var cur *seamGate
	set := func(g *seamGate) { mu.Lock(); cur = g; mu.Unlock() }
	fx.srv.platformCredentialBeforeInsert = func() {
		mu.Lock()
		g := cur
		mu.Unlock()
		if g != nil {
			g.block()
		}
	}
	status, out, _ = pausedMint(t, fx, set, p.Sqid, cust.Sqid, aliceCMS, demote)
	wantPlatformError(t, "a platform credential whose minter is demoted during the mint", status, out, http.StatusForbidden, "door.revoked")
	if n := customerCredentialRows(t, fx.st, cust.ID); n != 1 {
		t.Fatalf("kind platform rows = %d after the paused mint, want 1", n)
	}
}

// TestCustomerPublishCredentialIsTheCustomersOwner (review round 3, Paul's
// ruling): a live per-customer Publish credential counts as an owner at the
// customer account's owner-only doors, so a platform keeps attaching and
// detaching domains for a customer nobody has claimed (platform accounts
// spec §6.2, §7). A door the browser also holds behind a step-up is not
// one of them (round 4): deleting an app (owner plus passkey), a temporary
// app's TTL (a delete by another door) and turning an instance's password
// off refuse it before anything changes.
func TestCustomerPublishCredentialIsTheCustomersOwner(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	raw := tokenIn(t, customerCredential(t, fx, p.Sqid, cust.Sqid, tok, map[string]any{"role": "publish"}))
	if status, _, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+cust.Sqid+"/new", raw, `{"name":"site"}`); status/100 != 2 {
		t.Fatalf("create site = %d %s", status, body)
	}
	detach := domainsURL(fx, cust.Sqid, "site") + "/nothing.example.com"
	if status, _, body := rawReq(t, http.MethodDelete, detach, raw, ""); status != http.StatusOK {
		t.Fatalf("detach with the customer's publish credential = %d %s, want 200", status, body)
	}
	if ok, err := fx.st.CreateTemporaryAppIn(cust.ID, "tmp-site", "service:"+p.Sqid+"/cms", time.Now(), time.Now().Add(time.Hour)); err != nil || !ok {
		t.Fatalf("CreateTemporaryAppIn = %v %v", ok, err)
	}
	life := func(app string) AppLife {
		t.Helper()
		l, err := fx.st.AppLife(cust.ID, app)
		if err != nil || l == nil {
			t.Fatalf("AppLife(%s) = %+v %v", app, l, err)
		}
		return *l
	}
	for _, step := range []struct{ what, app, tail, body string }{
		{"delete site", "site", "/delete", ""},
		{"set tmp-site's TTL", "tmp-site", "/ttl", `{"ttl_seconds":172800}`},
	} {
		before := life(step.app)
		status, _, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+cust.Sqid+"/"+step.app+step.tail, raw, step.body)
		if status != http.StatusForbidden {
			t.Errorf("%s with the customer's publish credential = %d %s, want 403 (a step-up door)", step.what, status, body)
		}
		if after := life(step.app); after != before {
			t.Errorf("%s refused, but %s changed: %+v, was %+v", step.what, step.app, after, before)
		}
	}
	if trashed, err := fx.st.HasTrashedAppIn(cust.ID, "site"); err != nil || trashed {
		t.Errorf("site in the Trash = %v %v after a refused delete", trashed, err)
	}

	pr, ok := fx.st.CLIPrincipal(raw, time.Now())
	if !ok {
		t.Fatal("the customer credential does not resolve")
	}
	if !fx.srv.ownerAuthority(pr, cust) {
		t.Error("ownerAuthority refuses the customer's publish credential")
	}
	if fx.srv.stepUpOwnerAuthority(pr, cust) {
		t.Error("the step-up owner rule admits the customer's publish credential")
	}
	// Not on any other account: the platform's own, or another customer.
	c2 := secondCustomer(t, fx, p, tok)
	for _, acct := range []*Account{p, c2} {
		if fx.srv.ownerAuthority(pr, acct) {
			t.Errorf("ownerAuthority admits the customer's credential on %s", acct.Sqid)
		}
	}
}
