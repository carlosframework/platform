package console

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
	"github.com/carlosframework/platform/internal/telemetry"
)

// platformDoorPatterns is every platform door Tasks 8, 9 and 10 register.
var platformDoorPatterns = []string{
	"GET /api/cli/platform/{account}/customers",
	"GET /api/cli/platform/{account}/customers/{customer}",
	"PATCH /api/cli/platform/{account}/customers/{customer}",
	"POST /api/cli/platform/{account}/customers",
	"POST /api/cli/platform/{account}/customers/{customer}/credentials",
}

func platformCustomersURL(base, sqid string) string {
	return base + "/api/cli/platform/" + sqid + "/customers"
}

// grantPlatformAccount makes the account a platform account for up to max
// customers on plans, the first of them the default, and returns the grant.
func grantPlatformAccount(t *testing.T, fx *consoleFixture, sqid string, max int, plans ...string) *PlatformGrant {
	t.Helper()
	acct, err := fx.st.AccountBySqid(sqid)
	if err != nil || acct == nil {
		t.Fatalf("account %s: %+v %v", sqid, acct, err)
	}
	g := PlatformGrant{AccountID: acct.ID, MaxCustomers: max, Plans: plans, Reason: "r", GrantedBy: "ops@keymail.dev"}
	if len(plans) > 0 {
		g.DefaultPlan = plans[0]
	}
	ctx := context.Background()
	if err := fx.st.PutPlatformGrant(ctx, g, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := fx.st.PlatformGrant(ctx, acct.ID)
	if err != nil || got == nil {
		t.Fatalf("grant %+v %v", got, err)
	}
	return got
}

// platformToken mints the platform account's platform credential, as one of
// its current owners: a platform credential is held to its minter's
// current role at the platform doors (review round 3), so a fixture minter
// that is no member would leave it refused. An account with no owner falls
// back to serviceToken's passing owner.
func platformToken(t *testing.T, fx *consoleFixture, platformID int64, name string) string {
	t.Helper()
	var owner string
	err := fx.st.db.QueryRow(`SELECT address FROM memberships WHERE account_id = ? AND role = ? ORDER BY address LIMIT 1`,
		platformID, RoleOwner).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return serviceToken(t, fx.st, platformID, name, "", svcrole.Platform)
	}
	if err != nil {
		t.Fatal(err)
	}
	raw, err := fx.st.NewServicePrincipal(platformID, name, "", svcrole.Platform, owner, time.Now())
	if err != nil {
		t.Fatalf("NewServicePrincipal(%q): %v", name, err)
	}
	return raw
}

// callJSON is one request with no *testing.T, so goroutines can make it.
func callJSON(method, u, bearer string, body any) (int, map[string]any, string, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, "", err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		return 0, nil, "", err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, nil, "", err
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out) // a stdlib 404 is not JSON
	return res.StatusCode, out, string(raw), nil
}

func createCustomer(t *testing.T, base, sqid, bearer string, body map[string]any) (int, map[string]any, string) {
	t.Helper()
	status, out, raw, err := callJSON(http.MethodPost, platformCustomersURL(base, sqid), bearer, body)
	if err != nil {
		t.Fatal(err)
	}
	return status, out, raw
}

func getPlatform(t *testing.T, u, bearer string) (int, map[string]any, string) {
	t.Helper()
	status, out, raw, err := callJSON(http.MethodGet, u, bearer, nil)
	if err != nil {
		t.Fatal(err)
	}
	return status, out, raw
}

// customerIn is the reply's customer object.
func customerIn(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	c, ok := out["customer"].(map[string]any)
	if !ok {
		t.Fatalf("reply %v has no customer", out)
	}
	return c
}

func customersIn(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	list, ok := out["customers"].([]any)
	if !ok {
		t.Fatalf("reply %v has no customers list", out)
	}
	var cs []map[string]any
	for _, c := range list {
		cs = append(cs, c.(map[string]any))
	}
	return cs
}

// platformManifests is every account manifest in the bucket that names
// platformSqid as its platform, tombstones included.
func platformManifests(t *testing.T, rel release.Store, platformSqid string) []domains.AccountManifest {
	t.Helper()
	ctx := context.Background()
	keys, err := rel.List(ctx, "accounts/")
	if err != nil {
		t.Fatal(err)
	}
	var out []domains.AccountManifest
	for _, key := range keys {
		if _, ok := domains.AccountManifestSqid(key); !ok {
			continue
		}
		body, _, err := rel.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		var m domains.AccountManifest
		if err := json.Unmarshal(body, &m); err != nil {
			continue
		}
		if m.Platform == platformSqid {
			out = append(out, m)
		}
	}
	return out
}

// failStep is a platformMintStep that fails step, every time or (once) the
// first time only.
func failStep(step string, once bool) func(string) error {
	var fired atomic.Bool
	return func(s string) error {
		if s != step {
			return nil
		}
		if once && !fired.CompareAndSwap(false, true) {
			return nil
		}
		return fmt.Errorf("injected %s failure", step)
	}
}

// restartConsole stands in for a console restart: the first server stops
// answering and a new one starts over the same console.db and bucket, so
// startup runs MaterializeAccounts (Task 5).
func restartConsole(t *testing.T, fx *consoleFixture) (*Server, string) {
	t.Helper()
	fx.ts.Close()
	srv, err := NewServer(fx.srv.cfg, fx.st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.replicaKicks.Wait)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return srv, ts.URL
}

func TestPlatformDoorsTakeOnlyThePlatformRole(t *testing.T) {
	fx := newConsoleFixture(t)
	var doors []string
	for pattern, set := range fx.srv.cliRoles {
		path := pattern
		if _, p, ok := strings.Cut(pattern, " "); ok {
			path = p
		}
		if !strings.HasPrefix(path, "/api/cli/platform/") {
			if set.Permits(svcrole.Platform) {
				t.Errorf("%s permits the platform role; only the platform doors may", pattern)
			}
			continue
		}
		doors = append(doors, pattern)
		for _, r := range svcrole.All() {
			if set.Permits(r) != (r == svcrole.Platform) {
				t.Errorf("%s: Permits(%q) = %v, want exactly the platform role", pattern, r, set.Permits(r))
			}
		}
	}
	slices.Sort(doors)
	if !slices.Equal(doors, platformDoorPatterns) {
		t.Fatalf("platform doors %v, want %v", doors, platformDoorPatterns)
	}

	// A platform credential's mint names exactly those doors.
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	owner := cliToken(t, fx, "owner"+acct.Sqid+"@example.com", "code-platform-doors")
	status, out := postJSON(t, servicesURL(fx, acct.Sqid), map[string]any{"name": "cms", "role": "platform"}, owner)
	if status != http.StatusCreated {
		t.Fatalf("mint = %d %v", status, out)
	}
	if got := fmt.Sprint(out["doors"]); got != fmt.Sprint(platformDoorPatterns) {
		t.Fatalf("mint doors %s, want %v", got, platformDoorPatterns)
	}
}

func TestAdminCredentialIsRefusedAtPlatformDoors(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	admin := serviceToken(t, fx.st, acct.ID, "adm", "", svcrole.Admin)
	base := platformCustomersURL(fx.ts.URL, acct.Sqid)
	for _, c := range []struct {
		method, u string
		body      any
	}{
		{http.MethodGet, base, nil},
		{http.MethodGet, base + "/bcd", nil},
		{http.MethodPost, base, map[string]any{"name": "shop"}},
	} {
		status, out, raw, err := callJSON(c.method, c.u, admin, c.body)
		if err != nil {
			t.Fatal(err)
		}
		msg, _ := out["error"].(string)
		if status != http.StatusForbidden || !strings.Contains(msg, `holds role "admin"`) {
			t.Errorf("admin %s %s = %d %s, want the role gate's 403", c.method, c.u, status, raw)
		}
	}
	if m := platformManifests(t, fx.rel, acct.Sqid); len(m) != 0 {
		t.Fatalf("refused admin wrote manifests %+v", m)
	}
}

func TestPlatformDoorRefusesANonPlatformAndARevokedGrant(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	owner := cliToken(t, fx, "owner"+acct.Sqid+"@example.com", "code-platform-gate")
	list := platformCustomersURL(fx.ts.URL, acct.Sqid)

	status, out, _ := getPlatform(t, list, owner)
	wantPlatformError(t, "list with no grant", status, out, http.StatusForbidden, "door.not_platform")
	status, out, _ = createCustomer(t, fx.ts.URL, acct.Sqid, owner, map[string]any{"name": "shop"})
	wantPlatformError(t, "create with no grant", status, out, http.StatusForbidden, "door.not_platform")

	grantPlatformAccount(t, fx, acct.Sqid, 5)
	tok := platformToken(t, fx, acct.ID, "cms")
	for _, bearer := range []string{owner, tok} {
		if status, out, _ := getPlatform(t, list, bearer); status != http.StatusOK {
			t.Fatalf("list under the grant = %d %v", status, out)
		}
	}
	if _, err := fx.st.RevokePlatformGrant(context.Background(), acct.ID, "ops@keymail.dev", "r", time.Now()); err != nil {
		t.Fatal(err)
	}
	status, out, _ = getPlatform(t, list, owner)
	wantPlatformError(t, "owner's list after the revoke", status, out, http.StatusForbidden, "door.revoked")
	status, out, _ = createCustomer(t, fx.ts.URL, acct.Sqid, owner, map[string]any{"name": "shop"})
	wantPlatformError(t, "owner's create after the revoke", status, out, http.StatusForbidden, "door.revoked")
	// The platform credential's generation ended: resolution refuses it.
	if status, _, _ := getPlatform(t, list, tok); status != http.StatusUnauthorized {
		t.Fatalf("platform credential after the revoke = %d, want 401", status)
	}
	if m := platformManifests(t, fx.rel, acct.Sqid); len(m) != 0 {
		t.Fatalf("refused creates wrote manifests %+v", m)
	}
}

func TestPlatformDoorAdmitsAnOwnerNotAMember(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	if err := fx.st.AddMember(acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	owner := cliToken(t, fx, "owner"+acct.Sqid+"@example.com", "code-platform-owner")
	member := cliToken(t, fx, "member@example.com", "code-platform-member")
	stranger := cliToken(t, fx, "stranger@example.com", "code-platform-stranger")
	list := platformCustomersURL(fx.ts.URL, acct.Sqid)

	if status, out, _ := getPlatform(t, list, owner); status != http.StatusOK || out["platform"] != acct.Sqid {
		t.Fatalf("owner's list = %d %v", status, out)
	}
	status, out, _ := getPlatform(t, list, member)
	wantPlatformError(t, "member's list", status, out, http.StatusForbidden, "door.not_owner")
	status, out, _ = createCustomer(t, fx.ts.URL, acct.Sqid, member, map[string]any{"name": "shop"})
	wantPlatformError(t, "member's create", status, out, http.StatusForbidden, "door.not_owner")
	if status, _, raw := getPlatform(t, list, stranger); status != http.StatusNotFound || raw != "404 page not found\n" {
		t.Fatalf("stranger's list = %d %q, want the stdlib 404", status, raw)
	}
}

func TestCustomerCreateMintsALinkedOwnerlessAccount(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5, "free", "personal")
	tok := platformToken(t, fx, acct.ID, "cms")

	status, out, raw := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	if status != http.StatusCreated || out["created"] != true {
		t.Fatalf("create = %d %s", status, raw)
	}
	c := customerIn(t, out)
	sqid, _ := c["account"].(string)
	if c["name"] != "shop" || c["ref"] != "4812" || c["plan"] != "free" || c["plan_source"] != PlanSourcePlatform ||
		c["claimed"] != false || fmt.Sprint(c["usage"]) != "[]" {
		t.Fatalf("customer %v", c)
	}

	ms := platformManifests(t, fx.rel, acct.Sqid)
	if len(ms) != 1 || ms[0].Sqid != sqid || ms[0].Owner != "" || ms[0].PlatformRef != "4812" || len(ms[0].PlatformMint) != 32 {
		t.Fatalf("manifests %+v, want one ownerless manifest for %s linked with ref 4812", ms, sqid)
	}
	cust, err := fx.st.AccountBySqid(sqid)
	if err != nil || cust == nil {
		t.Fatalf("customer row %s: %+v %v", sqid, cust, err)
	}
	if members, err := fx.st.Members(cust.ID); err != nil || len(members) != 0 {
		t.Fatalf("customer members %+v %v, want none", members, err)
	}
	row, err := fx.st.AccountPlan(cust.ID)
	if err != nil || row == nil || row.Plan != "free" || row.Source != PlanSourcePlatform || row.Reason != "platform "+acct.Sqid {
		t.Fatalf("plan row %+v %v, want free from platform %s", row, err, acct.Sqid)
	}
	if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 0 {
		t.Fatalf("pending mints after a create %+v", p)
	}
	actor := "service:" + acct.Sqid + "/cms"
	rows := platformAudit(t, fx, acct.ID, auditPlatformCustomerCreate)
	if want := fmt.Sprintf(platformCopy["audit.customer_create"], "shop", sqid); len(rows) != 1 || rows[0].Detail != want || rows[0].Address != actor {
		t.Fatalf("platform audit %+v, want %q by %s", rows, want, actor)
	}
	rows = platformAudit(t, fx, cust.ID, auditPlatformCustomerCreated)
	if want := fmt.Sprintf(platformCopy["audit.customer_created_by"], acct.Sqid); len(rows) != 1 || rows[0].Detail != want || rows[0].Address != actor {
		t.Fatalf("customer audit %+v, want %q by %s", rows, want, actor)
	}
}

func TestCustomerCreateIsIdempotentOnRef(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	tok := platformToken(t, fx, acct.ID, "cms")
	status, out, raw := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	if status != http.StatusCreated {
		t.Fatalf("first create = %d %s", status, raw)
	}
	first := customerIn(t, out)["account"]
	status, out, raw = createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "other", "ref": "4812"})
	if status != http.StatusOK || out["created"] != false {
		t.Fatalf("second create = %d %s, want 200 created false", status, raw)
	}
	if c := customerIn(t, out); c["account"] != first || c["name"] != "shop" {
		t.Fatalf("second create answered %v, want %v named shop", c, first)
	}
	if ms := platformManifests(t, fx.rel, acct.Sqid); len(ms) != 1 {
		t.Fatalf("manifests %+v, want one", ms)
	}
}

func TestCustomerCreateConcurrentSameRefMakesOneAccount(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 50)
	tok := platformToken(t, fx, acct.ID, "cms")
	const n = 8
	statuses := make([]int, n)
	sqids := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, out, _, err := callJSON(http.MethodPost, platformCustomersURL(fx.ts.URL, acct.Sqid), tok,
				map[string]any{"name": fmt.Sprintf("shop-%d", i), "ref": "4812"})
			statuses[i], errs[i] = status, err
			if c, ok := out["customer"].(map[string]any); ok {
				sqids[i], _ = c["account"].(string)
			}
		}()
	}
	wg.Wait()
	created := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		switch statuses[i] {
		case http.StatusCreated:
			created++
		case http.StatusOK:
		default:
			t.Fatalf("create %d = %d", i, statuses[i])
		}
		if sqids[i] == "" || sqids[i] != sqids[0] {
			t.Fatalf("creates answered %v, want one sqid", sqids)
		}
	}
	if created != 1 {
		t.Fatalf("%d creates answered 201, want 1 (%v)", created, statuses)
	}
	if n := linkedCount(t, fx.st, acct.Sqid); n != 1 {
		t.Fatalf("LinkedCustomerCount = %d, want 1", n)
	}
	if ms := platformManifests(t, fx.rel, acct.Sqid); len(ms) != 1 {
		t.Fatalf("manifests %+v, want one", ms)
	}
}

func TestCustomerCreateSurvivesAFailedFinish(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 1)
	tok := platformToken(t, fx, acct.ID, "cms")
	fx.srv.platformMintStep = failStep("finish", true)

	status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	wantPlatformError(t, "create with a failed finish", status, out, http.StatusBadGateway, "create.failed")
	ms := platformManifests(t, fx.rel, acct.Sqid)
	if len(ms) != 1 {
		t.Fatalf("manifests after the failed finish %+v, want one", ms)
	}
	stranded := ms[0].Sqid
	if row, err := fx.st.AccountBySqid(stranded); err != nil || row != nil {
		t.Fatalf("account row %s = %+v %v, want none", stranded, row, err)
	}
	if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 1 || p[0].Ref != "4812" || p[0].MintID != ms[0].PlatformMint {
		t.Fatalf("pending mints %+v, want the one the manifest carries", p)
	}
	if n := linkedCount(t, fx.st, acct.Sqid); n != 1 {
		t.Fatalf("LinkedCustomerCount = %d, want 1", n)
	}

	// The second create finishes the promise first (its step 3; the seam
	// fails only once), so the slot is held by the account the promise
	// became, and no new manifest is written. That the unfinished promise
	// counts is the LinkedCustomerCount check above.
	status, out, _ = createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "cafe", "ref": "4813"})
	if status != http.StatusConflict || out["error"] != fmt.Sprintf(platformCopy["create.cap"], 1) {
		t.Fatalf("second create = %d %v, want 409 create.cap", status, out)
	}
	if ms := platformManifests(t, fx.rel, acct.Sqid); len(ms) != 1 {
		t.Fatalf("manifests after the capped create %+v, want still one", ms)
	}

	// The retry lands on the account the first attempt minted.
	status, out, raw := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	if status != http.StatusOK || out["created"] != false || customerIn(t, out)["account"] != stranded {
		t.Fatalf("retry = %d %s, want 200 created false for %s", status, raw, stranded)
	}
	if ms := platformManifests(t, fx.rel, acct.Sqid); len(ms) != 1 {
		t.Fatalf("manifests after the retry %+v, want one", ms)
	}
	if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 0 {
		t.Fatalf("pending mints after the retry %+v", p)
	}
}

// landThenFailStore lands the first accounts/ Put it is armed for and then
// reports it failed: an ambiguous write.
type landThenFailStore struct {
	release.Store
	armed atomic.Bool
}

func (s *landThenFailStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if strings.HasPrefix(key, "accounts/") && s.armed.CompareAndSwap(true, false) {
		if _, err := s.Store.Put(ctx, key, body, ifMatch); err != nil {
			return "", err
		}
		return "", errors.New("injected: the write landed and its answer was lost")
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

func TestCustomerCreateSurvivesAFailedMintPut(t *testing.T) {
	wrap := &landThenFailStore{}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, WrapReleases: func(r release.Store) release.Store {
		wrap.Store = r
		return wrap
	}})
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	tok := platformToken(t, fx, acct.ID, "cms")
	wrap.armed.Store(true)

	status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	wantPlatformError(t, "create with a lost Put answer", status, out, http.StatusBadGateway, "create.failed")
	ms := platformManifests(t, fx.rel, acct.Sqid)
	if len(ms) != 1 {
		t.Fatalf("manifests after the lost answer %+v, want the one that landed", ms)
	}
	landed := ms[0].Sqid

	status, out, raw := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	if (status != http.StatusOK && status != http.StatusCreated) || customerIn(t, out)["account"] != landed {
		t.Fatalf("retry = %d %s, want the account that landed, %s", status, raw, landed)
	}
	if ms := platformManifests(t, fx.rel, acct.Sqid); len(ms) != 1 {
		t.Fatalf("manifests after the retry %+v, want one", ms)
	}
	if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 0 {
		t.Fatalf("pending mints after the retry %+v", p)
	}
}

func TestCustomerCreateConvergesAcrossARestart(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5, "free")
	tok := platformToken(t, fx, acct.ID, "cms")
	fx.srv.platformMintStep = failStep("finish", false)
	status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	wantPlatformError(t, "create with a failed finish", status, out, http.StatusBadGateway, "create.failed")

	_, base := restartConsole(t, fx)
	status, out, raw := getPlatform(t, platformCustomersURL(base, acct.Sqid), tok)
	if status != http.StatusOK {
		t.Fatalf("list after the restart = %d %s", status, raw)
	}
	cs := customersIn(t, out)
	if len(cs) != 1 || cs[0]["ref"] != "4812" || cs[0]["plan"] != "free" || cs[0]["plan_source"] != PlanSourcePlatform ||
		out["count"] != float64(1) {
		t.Fatalf("list after the restart %s, want one customer 4812 on the platform's plan", raw)
	}
	if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 0 {
		t.Fatalf("pending mints after the restart %+v", p)
	}
	if ms := platformManifests(t, fx.rel, acct.Sqid); len(ms) != 1 || ms[0].Sqid != cs[0]["account"] {
		t.Fatalf("manifests %+v, want the one listed", ms)
	}
}

func TestCustomerListCountsAMaterializedMintOnceAfterARestart(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 2)
	tok := platformToken(t, fx, acct.ID, "cms")
	fx.srv.platformMintStep = failStep("finish", false)
	status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	wantPlatformError(t, "create with a failed finish", status, out, http.StatusBadGateway, "create.failed")

	srv, base := restartConsole(t, fx)
	srv.platformMintStep = failStep("finish", false)
	status, out, raw := getPlatform(t, platformCustomersURL(base, acct.Sqid), tok)
	if status != http.StatusOK {
		t.Fatalf("list with the finish failing = %d %s, want the read door to go on", status, raw)
	}
	if cs := customersIn(t, out); len(cs) != 1 || cs[0]["ref"] != "4812" || out["count"] != float64(1) {
		t.Fatalf("list %s, want one customer 4812 counted once", raw)
	}
	if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 1 {
		t.Fatalf("pending mints %+v, want the unfinished one", p)
	}

	srv.platformMintStep = nil
	status, _, raw = createCustomer(t, base, acct.Sqid, tok, map[string]any{"name": "cafe", "ref": "4813"})
	if status != http.StatusCreated {
		t.Fatalf("create 4813 under max 2 = %d %s, want 201", status, raw)
	}
	if n := linkedCount(t, fx.st, acct.Sqid); n != 2 {
		t.Fatalf("LinkedCustomerCount = %d, want 2", n)
	}
}

// lockedReply is a create's answer, from a goroutine.
type lockedReply struct {
	status int
	out    map[string]any
	raw    string
	err    error
}

// createAcrossALockedChange holds the platform's lifecycle lock, starts a
// create, waits until the create is about to take the lock, runs change,
// and releases: the create runs its step 2 after change.
func createAcrossALockedChange(t *testing.T, fx *consoleFixture, platform, tok string, body map[string]any, change func()) lockedReply {
	t.Helper()
	reached := make(chan struct{})
	var once sync.Once
	fx.srv.platformMintStep = func(step string) error {
		if step == "lock" {
			once.Do(func() { close(reached) })
		}
		return nil
	}
	defer func() { fx.srv.platformMintStep = nil }()
	unlock := fx.srv.lockPlatformLifecycle(platform)
	done := make(chan lockedReply, 1)
	go func() {
		status, out, raw, err := callJSON(http.MethodPost, platformCustomersURL(fx.ts.URL, platform), tok, body)
		done <- lockedReply{status, out, raw, err}
	}()
	guard := time.NewTimer(10 * time.Second)
	defer guard.Stop()
	select {
	case <-reached:
	case <-guard.C:
		unlock()
		t.Fatal("the create never reached the platform lock")
	}
	change()
	unlock()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatal(got.err)
		}
		return got
	case <-guard.C:
		t.Fatal("the create never answered")
	}
	return lockedReply{}
}

func TestCustomerCreateRechecksThePlatformUnderTheLock(t *testing.T) {
	fx := newConsoleFixture(t)
	for _, c := range []struct {
		name   string
		id     int64
		change func(*testing.T, *Account)
		status int
		row    string
	}{
		{"deleted", 501, func(t *testing.T, a *Account) {
			if err := fx.st.DeleteAccount(a.ID, time.Now()); err != nil {
				t.Fatal(err)
			}
		}, http.StatusNotFound, ""},
		{"revoked", 502, func(t *testing.T, a *Account) {
			if _, err := fx.st.RevokePlatformGrant(context.Background(), a.ID, "ops@keymail.dev", "r", time.Now()); err != nil {
				t.Fatal(err)
			}
		}, http.StatusForbidden, "door.revoked"},
	} {
		t.Run(c.name, func(t *testing.T) {
			acct := planAccount(t, fx, c.id)
			grantPlatformAccount(t, fx, acct.Sqid, 5)
			tok := platformToken(t, fx, acct.ID, "cms")
			got := createAcrossALockedChange(t, fx, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"},
				func() { c.change(t, acct) })
			if c.row == "" {
				if got.status != http.StatusNotFound || got.raw != "404 page not found\n" {
					t.Fatalf("create on a platform deleted under it = %d %q, want the stdlib 404", got.status, got.raw)
				}
			} else {
				wantPlatformError(t, "create on a platform revoked under it", got.status, got.out, c.status, c.row)
			}
			if ms := platformManifests(t, fx.rel, acct.Sqid); len(ms) != 0 {
				t.Fatalf("manifests %+v, want none", ms)
			}
			if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 0 {
				t.Fatalf("pending mints %+v, want none", p)
			}
		})
	}
}

// TestCustomerCreateReadsTheGrantUnderTheLock: a grant an operator changed
// while the create waited for the lock is the one the create obeys, for its
// plans and for its cap.
func TestCustomerCreateReadsTheGrantUnderTheLock(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5, "free", "personal")
	tok := platformToken(t, fx, acct.ID, "cms")

	got := createAcrossALockedChange(t, fx, acct.Sqid, tok, map[string]any{"name": "shop", "plan": "personal"},
		func() { grantPlatformAccount(t, fx, acct.Sqid, 5, "free") })
	if got.status != http.StatusBadRequest || got.out["error"] != fmt.Sprintf(platformCopy["create.plan"], "free") {
		t.Fatalf("create on a plan dropped under it = %d %s, want 400 create.plan", got.status, got.raw)
	}

	if status, _, raw := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop"}); status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, raw)
	}
	got = createAcrossALockedChange(t, fx, acct.Sqid, tok, map[string]any{"name": "cafe"},
		func() { grantPlatformAccount(t, fx, acct.Sqid, 1, "free") })
	if got.status != http.StatusConflict || got.out["error"] != fmt.Sprintf(platformCopy["create.cap"], 1) {
		t.Fatalf("create past a max lowered under it = %d %s, want 409 create.cap", got.status, got.raw)
	}
	if ms := platformManifests(t, fx.rel, acct.Sqid); len(ms) != 1 {
		t.Fatalf("manifests %+v, want the one good create's", ms)
	}
}

func TestCustomerCreateRefusesAPlanOutsideTheGrant(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5, "free")
	tok := platformToken(t, fx, acct.ID, "cms")
	for _, plan := range []string{"personal", "gold"} {
		status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "plan": plan})
		if status != http.StatusBadRequest || out["error"] != fmt.Sprintf(platformCopy["create.plan"], "free") {
			t.Errorf("create on plan %s = %d %v, want 400 create.plan", plan, status, out)
		}
	}
	if ms := platformManifests(t, fx.rel, acct.Sqid); len(ms) != 0 {
		t.Fatalf("refused creates wrote %+v", ms)
	}

	// With no catalog a grant has no plans, a named plan is refused, and a
	// customer gets no plan row (decision D8).
	bare := newConsoleFixture(t)
	other := planAccount(t, bare, 502)
	grantPlatformAccount(t, bare, other.Sqid, 5)
	otherTok := platformToken(t, bare, other.ID, "cms")
	status, out, _ := createCustomer(t, bare.ts.URL, other.Sqid, otherTok, map[string]any{"name": "shop", "plan": "free"})
	wantPlatformError(t, "a named plan with no catalog", status, out, http.StatusBadRequest, "create.no_catalog_plan")
	status, out, raw := createCustomer(t, bare.ts.URL, other.Sqid, otherTok, map[string]any{"name": "shop"})
	if status != http.StatusCreated {
		t.Fatalf("create with no catalog = %d %s", status, raw)
	}
	if c := customerIn(t, out); c["plan"] != nil || c["plan_source"] != nil {
		t.Fatalf("customer with no catalog %v, want no plan", c)
	}
}

func TestCustomerCreateStopsAtMaxCustomers(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 2)
	tok := platformToken(t, fx, acct.ID, "cms")
	for _, name := range []string{"shop", "cafe"} {
		if status, _, raw := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": name}); status != http.StatusCreated {
			t.Fatalf("create %s = %d %s", name, status, raw)
		}
	}
	status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "bakery"})
	if status != http.StatusConflict || out["error"] != fmt.Sprintf(platformCopy["create.cap"], 2) {
		t.Fatalf("third create = %d %v, want 409 create.cap", status, out)
	}
	if ms := platformManifests(t, fx.rel, acct.Sqid); len(ms) != 2 {
		t.Fatalf("manifests %+v, want two", ms)
	}

	grantPlatformAccount(t, fx, acct.Sqid, 1)
	status, out, raw := getPlatform(t, platformCustomersURL(fx.ts.URL, acct.Sqid), tok)
	if status != http.StatusOK || len(customersIn(t, out)) != 2 || out["count"] != float64(2) || out["max_customers"] != float64(1) {
		t.Fatalf("list after lowering the grant = %d %s, want both customers still listed", status, raw)
	}
}

func TestCustomerCreateRefusesBadNamesAndRefs(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	tok := platformToken(t, fx, acct.ID, "cms")
	for _, c := range []struct {
		body map[string]any
		id   string
	}{
		{map[string]any{"name": "Shop!"}, "create.name"},
		{map[string]any{"name": ""}, "create.name"},
		{map[string]any{"name": "shop", "ref": "a b"}, "create.ref"},
		{map[string]any{"name": "shop", "ref": strings.Repeat("a", 65)}, "create.ref"},
		{map[string]any{"name": "shop", "ref": "é"}, "create.ref"},
	} {
		status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, c.body)
		wantPlatformError(t, fmt.Sprintf("create %v", c.body), status, out, http.StatusBadRequest, c.id)
	}
	// The longest ref and every character the grammar allows are taken.
	ok := strings.Repeat("a", 64-len("AZaz09._:-")) + "AZaz09._:-"
	if status, _, raw := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": ok}); status != http.StatusCreated {
		t.Fatalf("create with ref %q = %d %s", ok, status, raw)
	}
	if ms := platformManifests(t, fx.rel, acct.Sqid); len(ms) != 1 {
		t.Fatalf("manifests %+v, want only the good create's", ms)
	}
}

func TestCustomerListAndShowCarryUsage(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	tok := platformToken(t, fx, acct.ID, "cms")
	status, out, raw := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	if status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, raw)
	}
	sqid, _ := customerIn(t, out)["account"].(string)
	cust, err := fx.st.AccountBySqid(sqid)
	if err != nil || cust == nil {
		t.Fatal(err)
	}
	now := time.Now()
	grace := now.Add(time.Hour).Truncate(time.Second)
	for _, st := range []capState{
		{AccountID: cust.ID, Cap: capStorage, Period: capPeriod(capStorage, now), Level: levelWarn, Used: 90, Limit: 100, UpdatedAt: now},
		{AccountID: cust.ID, Cap: capEmail, Period: capPeriod(capEmail, now), Level: levelOver, Used: 120, Limit: 100,
			FirstOver: now, GraceEnds: grace, UpdatedAt: now},
		{AccountID: cust.ID, Cap: capBandwidth, Period: "2001-01", Level: levelOver, Used: 9, Limit: 1, UpdatedAt: now},
	} {
		if err := fx.st.PutCapState(st); err != nil {
			t.Fatal(err)
		}
	}
	want := fmt.Sprintf("[map[cap:storage level:warn limit:100 used:90] map[cap:email grace_ends:%s level:over limit:100 used:120]]",
		grace.UTC().Format(time.RFC3339))

	status, show, raw := getPlatform(t, platformCustomersURL(fx.ts.URL, acct.Sqid)+"/"+sqid, tok)
	if status != http.StatusOK || show["account"] != sqid || fmt.Sprint(show["usage"]) != want {
		t.Fatalf("show = %d %s, want usage %s", status, raw, want)
	}
	status, list, raw := getPlatform(t, platformCustomersURL(fx.ts.URL, acct.Sqid), tok)
	if status != http.StatusOK || list["platform"] != acct.Sqid || list["max_customers"] != float64(5) || list["count"] != float64(1) {
		t.Fatalf("list = %d %s", status, raw)
	}
	if cs := customersIn(t, list); len(cs) != 1 || fmt.Sprint(cs[0]["usage"]) != want {
		t.Fatalf("list %s, want usage %s", raw, want)
	}
	status, byRef, raw := getPlatform(t, platformCustomersURL(fx.ts.URL, acct.Sqid)+"?ref=4812", tok)
	if cs := customersIn(t, byRef); status != http.StatusOK || len(cs) != 1 || cs[0]["account"] != sqid || fmt.Sprint(cs[0]["usage"]) != want {
		t.Fatalf("list ?ref=4812 = %d %s", status, raw)
	}
	status, byRef, raw = getPlatform(t, platformCustomersURL(fx.ts.URL, acct.Sqid)+"?ref=4813", tok)
	if cs := customersIn(t, byRef); status != http.StatusOK || len(cs) != 0 || byRef["count"] != float64(1) {
		t.Fatalf("list ?ref=4813 = %d %s, want no customers", status, raw)
	}
}

// TestCustomerReadDoorsAnswerTheirOwnFailureRows: a store error on list or
// show is 500 with the door's own row, not the status text.
func TestCustomerReadDoorsAnswerTheirOwnFailureRows(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	// Both doors read the customers' cap rows after the gate.
	if _, err := fx.st.db.ExecContext(context.Background(), `DROP TABLE plan_cap_state`); err != nil {
		t.Fatal(err)
	}
	status, out, _ := getPlatform(t, platformCustomersURL(fx.ts.URL, p.Sqid), tok)
	wantPlatformError(t, "list with a failing store", status, out, http.StatusInternalServerError, "list.failed")
	status, out, _ = getPlatform(t, platformCustomersURL(fx.ts.URL, p.Sqid)+"?ref=4812", tok)
	wantPlatformError(t, "list ?ref= with a failing store", status, out, http.StatusInternalServerError, "list.failed")
	status, out, _ = getPlatform(t, platformCustomersURL(fx.ts.URL, p.Sqid)+"/"+cust.Sqid, tok)
	wantPlatformError(t, "show with a failing store", status, out, http.StatusInternalServerError, "show.failed")
}

func TestCustomerDoorsHideOtherPlatformsCustomers(t *testing.T) {
	fx := newConsoleFixture(t)
	a := planAccount(t, fx, 501)
	b := planAccount(t, fx, 502)
	grantPlatformAccount(t, fx, a.Sqid, 5)
	grantPlatformAccount(t, fx, b.Sqid, 5)
	tokA := platformToken(t, fx, a.ID, "cms")
	tokB := platformToken(t, fx, b.ID, "cms")
	status, out, raw := createCustomer(t, fx.ts.URL, b.Sqid, tokB, map[string]any{"name": "shop"})
	if status != http.StatusCreated {
		t.Fatalf("B's create = %d %s", status, raw)
	}
	theirs, _ := customerIn(t, out)["account"].(string)
	if status, _, _ := getPlatform(t, platformCustomersURL(fx.ts.URL, b.Sqid)+"/"+theirs, tokB); status != http.StatusOK {
		t.Fatalf("B's own show = %d", status)
	}

	statusTheirs, _, rawTheirs := getPlatform(t, platformCustomersURL(fx.ts.URL, a.Sqid)+"/"+theirs, tokA)
	statusUnknown, _, rawUnknown := getPlatform(t, platformCustomersURL(fx.ts.URL, a.Sqid)+"/zzzz", tokA)
	if statusTheirs != http.StatusNotFound || statusUnknown != http.StatusNotFound || rawTheirs != rawUnknown ||
		rawTheirs != "404 page not found\n" {
		t.Fatalf("A on B's customer = %d %q, on an unknown sqid = %d %q, want the identical stdlib 404",
			statusTheirs, rawTheirs, statusUnknown, rawUnknown)
	}
	// A's credential speaks for A only.
	if status, _, raw := getPlatform(t, platformCustomersURL(fx.ts.URL, b.Sqid), tokA); status != http.StatusNotFound || raw != "404 page not found\n" {
		t.Fatalf("A's credential on B's list = %d %q, want the stdlib 404", status, raw)
	}
}

func TestPlatformCredentialRefusedAtOrdinaryDoors(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	tok := platformToken(t, fx, acct.ID, "cms")
	for _, c := range []struct {
		method, u string
		body      any
	}{
		// The account's app list (GET /api/cli/apps/<p> alone is no route).
		{http.MethodGet, fx.ts.URL + "/api/cli/apps/" + acct.Sqid + "/list", nil},
		{http.MethodGet, fx.ts.URL + "/api/cli/apps", nil},
		{http.MethodPost, servicesURL(fx, acct.Sqid), map[string]any{"name": "other", "role": "publish"}},
	} {
		status, out, raw, err := callJSON(c.method, c.u, tok, c.body)
		if err != nil {
			t.Fatal(err)
		}
		msg, _ := out["error"].(string)
		roleRefusal := strings.Contains(msg, `holds role "platform"`) ||
			strings.Contains(msg, "this door is closed to service credentials")
		if status != http.StatusForbidden || !roleRefusal {
			t.Errorf("platform credential at %s %s = %d %s, want the role gate's refusal", c.method, c.u, status, raw)
		}
	}
	if rows, err := fx.st.ServicePrincipals(acct.ID); err != nil || len(rows) != 1 {
		t.Fatalf("service principals %+v %v, want only cms", rows, err)
	}
}

// wantHeldPromise fails unless a refused finish left one pending mint for
// ref, counted, and count-1 manifests naming the platform.
func wantHeldPromise(t *testing.T, fx *consoleFixture, platform, ref string, count int) {
	t.Helper()
	if p := pendingMints(t, fx.st, platform); len(p) != 1 || p[0].Ref != ref {
		t.Fatalf("pending mints %+v, want the promise for %s kept", p, ref)
	}
	if n := linkedCount(t, fx.st, platform); n != count {
		t.Fatalf("LinkedCustomerCount = %d, want %d: the held promise keeps its slot", n, count)
	}
	if ms := platformManifests(t, fx.rel, platform); len(ms) != count-1 {
		t.Fatalf("manifests naming the platform %+v, want %d: a held promise writes none", ms, count-1)
	}
}

// heldIDFixture is a platform, its credential, and the id the bucket will
// give the next mint, with no manifest written for it.
func heldIDFixture(t *testing.T) (*consoleFixture, *Account, string, int64) {
	t.Helper()
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	tok := platformToken(t, fx, acct.ID, "cms")
	next, err := domains.NextAccountID(context.Background(), fx.rel)
	if err != nil {
		t.Fatal(err)
	}
	return fx, acct, tok, next
}

// wantNoManifest fails if the bucket has a manifest at id.
func wantNoManifest(t *testing.T, fx *consoleFixture, id int64) {
	t.Helper()
	if _, _, err := fx.rel.Get(context.Background(), domains.AccountManifestKey(domains.Sqid(id))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest at the held id %d: %v, want none written", id, err)
	}
}

// wantNothingFor fails if a refused create left a promise, a manifest at
// the held id, or anything naming the platform in the bucket.
func wantNothingFor(t *testing.T, fx *consoleFixture, platform string, id int64, pending int) {
	t.Helper()
	if p := pendingMints(t, fx.st, platform); len(p) != pending {
		t.Fatalf("pending mints %+v, want %d", p, pending)
	}
	wantNoManifest(t, fx, id)
	if ms := platformManifests(t, fx.rel, platform); len(ms) != 0 {
		t.Fatalf("manifests naming the platform %+v, want none", ms)
	}
}

// TestCustomerFinishRefusesAnIDHeldByAnotherAccount: the bucket would give
// the create an id this console holds for an unlinked account whose
// manifest the bucket lacks. Nothing is written (ruling A): no manifest, no
// row, and the create's own fresh promise is withdrawn, so a refused create
// leaves nothing behind (fix round 2). Every retry answers create.failed
// until an operator repairs it.
func TestCustomerFinishRefusesAnIDHeldByAnotherAccount(t *testing.T) {
	fx, acct, tok, next := heldIDFixture(t)
	if err := fx.st.CreateAccount(next, domains.Sqid(next), "other", "other@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"4812", "4812", "4813", ""} {
		status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": ref})
		wantPlatformError(t, "create over a held id", status, out, http.StatusBadGateway, "create.failed")
		wantNothingFor(t, fx, acct.Sqid, next, 0)
	}
	other, err := fx.st.AccountBySqid(domains.Sqid(next))
	if err != nil || other == nil || other.Name != "other" {
		t.Fatalf("the other account %+v %v, want it untouched", other, err)
	}
	if linked, _, err := fx.st.AccountPlatform(context.Background(), next); err != nil || linked != "" {
		t.Fatalf("the other account's link %q %v, want none", linked, err)
	}
	if status, out, raw := getPlatform(t, platformCustomersURL(fx.ts.URL, acct.Sqid), tok); status != http.StatusOK ||
		len(customersIn(t, out)) != 0 || out["count"] != float64(0) {
		t.Fatalf("list = %d %s, want no customers and nothing counted", status, raw)
	}
}

// TestCustomerFinishRefusesAnIDHeldBySamePlatformCustomer is Astra's P1-1:
// an existing customer of the same platform whose manifest is missing, so
// the next mint is given its id. The create must not answer 201 with the
// old customer, nor write a manifest at its id.
func TestCustomerFinishRefusesAnIDHeldBySamePlatformCustomer(t *testing.T) {
	fx, acct, tok, next := heldIDFixture(t)
	ctx := context.Background()
	if err := fx.st.CreateLinkedAccount(ctx, NewLinkedAccount{ID: next, Sqid: domains.Sqid(next), Name: "old",
		Platform: acct.Sqid, Ref: "4700", MintID: strings.Repeat("ab", 16), By: "service:" + acct.Sqid + "/cms"},
		time.Now()); err != nil {
		t.Fatal(err)
	}
	status, out, raw := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	if status == http.StatusCreated || status == http.StatusOK {
		t.Fatalf("create over a same-platform customer's id = %d %s, want no customer answered", status, raw)
	}
	wantPlatformError(t, "create over a same-platform customer's id", status, out, http.StatusBadGateway, "create.failed")
	if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 0 {
		t.Fatalf("pending mints %+v, want the refused create's withdrawn", p)
	}
	wantNoManifest(t, fx, next)
	if old, err := fx.st.LinkedCustomer(ctx, acct.Sqid, domains.Sqid(next)); err != nil || old == nil || old.Ref != "4700" || old.Name != "old" {
		t.Fatalf("the old customer %+v %v, want it untouched", old, err)
	}
	if rows := platformAudit(t, fx, acct.ID, auditPlatformCustomerCreate); len(rows) != 0 {
		t.Fatalf("audit %+v, want no create recorded", rows)
	}

	// The store holds the same rule: a row at the id finishes the mint only
	// when it carries the mint's own id.
	err := fx.st.CreateLinkedAccount(ctx, NewLinkedAccount{ID: next, Sqid: domains.Sqid(next), Name: "shop",
		Platform: acct.Sqid, Ref: "4812", MintID: strings.Repeat("cd", 16)}, time.Now())
	if !errors.Is(err, errLinkedIDTaken) {
		t.Fatalf("CreateLinkedAccount over a same-platform customer with another mint id = %v, want errLinkedIDTaken", err)
	}
}

// TestCustomerHeldIDKeepsAnAcceptedPromise: a promise accepted earlier
// (its first finish failed before writing) that then meets a held id stays
// pending, keeping its slot and ref. It fails only a create for its own ref;
// the platform's reads go on, and a create for another ref is refused only
// because it meets the same held id, and leaves nothing behind.
func TestCustomerHeldIDKeepsAnAcceptedPromise(t *testing.T) {
	fx, acct, tok, next := heldIDFixture(t)
	fx.srv.platformMintStep = failStep("mint", true)
	status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	wantPlatformError(t, "create with a failed mint", status, out, http.StatusBadGateway, "create.failed")
	if err := fx.st.CreateAccount(next, domains.Sqid(next), "other", "other@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.finishPendingMints(context.Background(), acct); err != nil {
		t.Fatalf("finishing with a held promise = %v, want nil: the gate goes on", err)
	}
	if status, out, raw := getPlatform(t, platformCustomersURL(fx.ts.URL, acct.Sqid), tok); status != http.StatusOK || out["count"] != float64(1) {
		t.Fatalf("list = %d %s, want the held promise counted", status, raw)
	}
	for _, ref := range []string{"4812", "4813"} {
		status, out, _ = createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": ref})
		wantPlatformError(t, "create "+ref+" behind a held id", status, out, http.StatusBadGateway, "create.failed")
		if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 1 || p[0].Ref != "4812" {
			t.Fatalf("pending mints %+v, want only the accepted 4812 promise", p)
		}
		wantNoManifest(t, fx, next)
	}
}

// TestCustomerRecoveryRefusesAnotherIdentityBeforeAnalytics (final review,
// Astra I1): a pending mint finds its own manifest in the bucket, but this
// console holds that id for another account. The recovery is refused before
// any effect: the other account's telemetry.json is byte for byte what it
// was, no row is written or linked, nothing is audited, and the promise is
// kept, holding its slot and ref.
func TestCustomerRecoveryRefusesAnotherIdentityBeforeAnalytics(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	tok := platformToken(t, fx, acct.ID, "cms")
	ctx := context.Background()
	mintID := strings.Repeat("ab", 16)
	if err := fx.st.ReservePlatformMint(ctx, PendingMint{MintID: mintID, Platform: acct.Sqid, Ref: "4812", Name: "shop",
		By: "service:" + acct.Sqid + "/cms", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// A first attempt wrote the manifest; the console then lost the row,
	// and another account took the id.
	id, sqid, _, err := domains.MintLinkedAccount(ctx, fx.rel, "shop", acct.Sqid, "4812", mintID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.st.CreateAccount(id, sqid, "other", "other@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := telemetry.Update(ctx, fx.rel, telemetry.AccountKey(sqid), func(st *telemetry.Settings) {
		st.Analytics = &telemetry.Analytics{Count: telemetry.CountOff}
	}); err != nil {
		t.Fatal(err)
	}
	before, _, err := fx.rel.Get(ctx, telemetry.AccountKey(sqid))
	if err != nil {
		t.Fatal(err)
	}

	if status, _, raw := getPlatform(t, platformCustomersURL(fx.ts.URL, acct.Sqid), tok); status != http.StatusOK {
		t.Fatalf("list = %d %s, want the read door to go on past the held promise", status, raw)
	}
	_, err = fx.srv.finishPlatformMint(ctx, acct, pendingMints(t, fx.st, acct.Sqid)[0])
	if !errors.Is(err, errPlatformMintHeld) || errors.Is(err, errMintNotWritten) {
		t.Fatalf("finish = %v, want held, with its manifest written", err)
	}

	after, _, err := fx.rel.Get(ctx, telemetry.AccountKey(sqid))
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("the other account's telemetry.json = %s %v, was %s: want it unchanged", after, err, before)
	}
	if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 1 || p[0].MintID != mintID || p[0].Ref != "4812" {
		t.Fatalf("pending mints %+v, want the promise kept", p)
	}
	if n := linkedCount(t, fx.st, acct.Sqid); n != 1 {
		t.Fatalf("LinkedCustomerCount = %d, want 1: the held promise keeps its slot", n)
	}
	other, err := fx.st.AccountBySqid(sqid)
	if err != nil || other == nil || other.Name != "other" {
		t.Fatalf("the other account %+v %v, want it untouched", other, err)
	}
	if linked, _, err := fx.st.AccountPlatform(ctx, id); err != nil || linked != "" {
		t.Fatalf("the other account's link %q %v, want none", linked, err)
	}
	if rows := platformAudit(t, fx, acct.ID, auditPlatformCustomerCreate); len(rows) != 0 {
		t.Fatalf("audit %+v, want no create recorded", rows)
	}
}

// TestCustomerHeldPromiseFailsOnlyItsOwnRef is fix round 2 (ruling C): a
// promise held because a live customer took its ref fails only a create for
// that ref. The gate goes on, a create for another ref succeeds, and the
// held promise keeps counting against capacity.
func TestCustomerHeldPromiseFailsOnlyItsOwnRef(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 3)
	tok := platformToken(t, fx, acct.ID, "cms")
	ctx := context.Background()
	if err := fx.st.ReservePlatformMint(ctx, PendingMint{MintID: strings.Repeat("ab", 16), Platform: acct.Sqid,
		Ref: "4812", Name: "shop", By: "service:" + acct.Sqid + "/cms", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	holder := testAccountID()
	if _, err := fx.st.EnsureLinkedAccount(holder, domains.Sqid(holder), "held", acct.Sqid, "4812",
		strings.Repeat("cd", 16), time.Now()); err != nil {
		t.Fatal(err)
	}
	// The gate on every door goes on past it, and finishing it writes
	// nothing: no manifest carries its mint id (the ref is refused before
	// the mint, Astra A3).
	bucketBefore, err := fx.rel.List(ctx, "accounts/")
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.finishPendingMints(ctx, acct); err != nil {
		t.Fatalf("finishing with a held promise = %v, want nil", err)
	}
	if after, err := fx.rel.List(ctx, "accounts/"); err != nil || !slices.Equal(after, bucketBefore) {
		t.Fatalf("bucket accounts/ after the held finish %v %v, was %v: want nothing written", after, err, bucketBefore)
	}
	for _, m := range platformManifests(t, fx.rel, acct.Sqid) {
		if m.PlatformMint == strings.Repeat("ab", 16) {
			t.Fatalf("manifest %+v carries the held promise's mint id", m)
		}
	}

	// A create for another ref succeeds.
	status, out, raw := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "cafe", "ref": "4813"})
	if status != http.StatusCreated || customerIn(t, out)["ref"] != "4813" {
		t.Fatalf("create 4813 beside a held promise = %d %s, want 201", status, raw)
	}

	// A create for the held ref is refused, writing nothing.
	keys := func() []string {
		t.Helper()
		k, err := fx.rel.List(ctx, "accounts/")
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	before := keys()
	customersBefore, err := fx.st.LinkedCustomers(ctx, acct.Sqid)
	if err != nil {
		t.Fatal(err)
	}
	status, out, _ = createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	wantPlatformError(t, "create for the held ref", status, out, http.StatusBadGateway, "create.failed")
	if after := keys(); !slices.Equal(after, before) {
		t.Fatalf("bucket accounts/ %v, was %v: want nothing written", after, before)
	}
	if after, err := fx.st.LinkedCustomers(ctx, acct.Sqid); err != nil || len(after) != len(customersBefore) {
		t.Fatalf("customers %+v %v, was %+v", after, err, customersBefore)
	}
	if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 1 || p[0].Ref != "4812" {
		t.Fatalf("pending mints %+v, want the held 4812 promise alone", p)
	}

	// The held promise counts: held + its promise + 4813 fill max 3.
	status, out, raw = getPlatform(t, platformCustomersURL(fx.ts.URL, acct.Sqid), tok)
	if status != http.StatusOK || len(customersIn(t, out)) != 2 || out["count"] != float64(3) {
		t.Fatalf("list = %d %s, want two customers and a count of 3", status, raw)
	}
	status, out, _ = createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "bakery", "ref": "4814"})
	if status != http.StatusConflict || out["error"] != fmt.Sprintf(platformCopy["create.cap"], 3) {
		t.Fatalf("create past the cap = %d %v, want 409 create.cap counting the held promise", status, out)
	}
}

// unreadableKeyStore fails every Get of one key.
type unreadableKeyStore struct {
	release.Store
	key string
}

func (s *unreadableKeyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		return nil, "", errors.New("injected: unreadable")
	}
	return s.Store.Get(ctx, key)
}

// TestCustomerFinishWaitsOutAnUnreadableManifest: a manifest the mint's
// scan cannot read keeps the promise, writes nothing, and the create
// succeeds once it reads again.
func TestCustomerFinishWaitsOutAnUnreadableManifest(t *testing.T) {
	wrap := &unreadableKeyStore{}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, WrapReleases: func(r release.Store) release.Store {
		wrap.Store = r
		return wrap
	}})
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	tok := platformToken(t, fx, acct.ID, "cms")
	ctx := context.Background()
	if err := WriteAccountManifest(ctx, fx.rel, acct.ID, acct.Sqid, acct.Name, acct.CreatedAt); err != nil {
		t.Fatal(err)
	}
	wrap.key = domains.AccountManifestKey(acct.Sqid)

	status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	wantPlatformError(t, "create over an unreadable manifest", status, out, http.StatusBadGateway, "create.failed")
	wantHeldPromise(t, fx, acct.Sqid, "4812", 1)

	wrap.key = ""
	status, out, raw := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	if status != http.StatusOK || out["created"] != false {
		t.Fatalf("retry = %d %s, want the promise finished and the ref hit", status, raw)
	}
	if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 0 {
		t.Fatalf("pending mints %+v", p)
	}
}

// TestCustomerCreateRefusedWritesNothingWithAPendingMint is ruling B (Astra
// P2-4): a create refused for its body writes nothing, not even the finish
// of an earlier promise.
func TestCustomerCreateRefusedWritesNothingWithAPendingMint(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5, "free")
	tok := platformToken(t, fx, acct.ID, "cms")
	fx.srv.platformMintStep = failStep("finish", true)
	status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	wantPlatformError(t, "create with a failed finish", status, out, http.StatusBadGateway, "create.failed")
	ctx := context.Background()
	snapshot := func() string {
		t.Helper()
		keys, err := fx.rel.List(ctx, "accounts/")
		if err != nil {
			t.Fatal(err)
		}
		var accounts, plans, events int
		for q, n := range map[string]*int{
			`SELECT COUNT(*) FROM accounts`:      &accounts,
			`SELECT COUNT(*) FROM account_plans`: &plans,
			`SELECT COUNT(*) FROM audit`:         &events,
		} {
			if err := fx.st.db.QueryRowContext(ctx, q).Scan(n); err != nil {
				t.Fatal(err)
			}
		}
		return fmt.Sprintf("manifests %v, accounts %d, plans %d, audit rows %d, pending %d",
			keys, accounts, plans, events, len(pendingMints(t, fx.st, acct.Sqid)))
	}
	before := snapshot()
	for _, body := range []map[string]any{
		{"name": "Shop!"},
		{"name": "shop", "ref": "a b"},
		{"name": "shop", "plan": "gold"},
	} {
		status, _, raw := createCustomer(t, fx.ts.URL, acct.Sqid, tok, body)
		if status != http.StatusBadRequest {
			t.Fatalf("create %v = %d %s, want 400", body, status, raw)
		}
		if after := snapshot(); after != before {
			t.Fatalf("refused create %v wrote: %s, was %s", body, after, before)
		}
	}
	status, _, raw := rawReq(t, http.MethodPost, platformCustomersURL(fx.ts.URL, acct.Sqid), tok, `{"name":`)
	if status != http.StatusBadRequest {
		t.Fatalf("malformed create = %d %s", status, raw)
	}
	if after := snapshot(); after != before {
		t.Fatalf("malformed create wrote: %s, was %s", after, before)
	}
}

// TestCustomerCreateFinishesAPromiseMadeAfterItsGate is create's own
// finish (step 3): a promise another create left unfinished after this
// create passed the gate is finished under the lock, so this create lands
// on that account instead of refusing a ref a promise holds.
func TestCustomerCreateFinishesAPromiseMadeAfterItsGate(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	tok := platformToken(t, fx, acct.ID, "cms")
	reached, release := make(chan struct{}), make(chan struct{})
	var locks, finishes atomic.Int32
	fx.srv.platformMintStep = func(step string) error {
		switch {
		case step == "lock" && locks.Add(1) == 1:
			close(reached)
			<-release
		case step == "finish" && finishes.Add(1) == 1:
			return errors.New("injected finish failure")
		}
		return nil
	}
	type reply struct {
		status int
		out    map[string]any
		raw    string
		err    error
	}
	done := make(chan reply, 1)
	go func() {
		status, out, raw, err := callJSON(http.MethodPost, platformCustomersURL(fx.ts.URL, acct.Sqid), tok,
			map[string]any{"name": "shop", "ref": "4812"})
		done <- reply{status, out, raw, err}
	}()
	guard := time.NewTimer(10 * time.Second)
	defer guard.Stop()
	select {
	case <-reached:
	case <-guard.C:
		t.Fatal("the first create never reached the platform lock")
	}
	// The second create passes the first's gate and lock, and leaves its
	// promise unfinished.
	status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	close(release)
	wantPlatformError(t, "second create with a failed finish", status, out, http.StatusBadGateway, "create.failed")
	ms := platformManifests(t, fx.rel, acct.Sqid)
	if len(ms) != 1 {
		t.Fatalf("manifests %+v, want the second create's", ms)
	}
	var got reply
	select {
	case got = <-done:
	case <-guard.C:
		t.Fatal("the first create never answered")
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.status != http.StatusOK || got.out["created"] != false || customerIn(t, got.out)["account"] != ms[0].Sqid {
		t.Fatalf("first create = %d %s, want 200 created false for %s", got.status, got.raw, ms[0].Sqid)
	}
	if p := pendingMints(t, fx.st, acct.Sqid); len(p) != 0 {
		t.Fatalf("pending mints %+v, want none", p)
	}
}

// TestCustomerHeldRefRefusalFinishesNothingElse is fix round 3 (Astra): a
// create for a held promise's ref is refused before the platform's other
// promises are finished, so the refused request writes nothing.
func TestCustomerHeldRefRefusalFinishesNothingElse(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, acct.Sqid, 5)
	tok := platformToken(t, fx, acct.ID, "cms")
	ctx := context.Background()
	by := "service:" + acct.Sqid + "/cms"
	// A: held, because a live customer holds its ref. B: finishable.
	for _, m := range []PendingMint{
		{MintID: strings.Repeat("ab", 16), Platform: acct.Sqid, Ref: "4812", Name: "shop", By: by, CreatedAt: time.Now()},
		{MintID: strings.Repeat("ef", 16), Platform: acct.Sqid, Ref: "4900", Name: "cafe", By: by, CreatedAt: time.Now()},
	} {
		if err := fx.st.ReservePlatformMint(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	holder := testAccountID()
	if _, err := fx.st.EnsureLinkedAccount(holder, domains.Sqid(holder), "held", acct.Sqid, "4812",
		strings.Repeat("cd", 16), time.Now()); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		keys, err := fx.rel.List(ctx, "accounts/")
		if err != nil {
			t.Fatal(err)
		}
		var accounts, plans, audit int
		for q, n := range map[string]*int{
			`SELECT COUNT(*) FROM accounts`:      &accounts,
			`SELECT COUNT(*) FROM account_plans`: &plans,
			`SELECT COUNT(*) FROM audit`:         &audit,
		} {
			if err := fx.st.db.QueryRowContext(ctx, q).Scan(n); err != nil {
				t.Fatal(err)
			}
		}
		return fmt.Sprintf("manifests %v, accounts %d, plans %d, audit rows %d", keys, accounts, plans, audit)
	}
	before := snapshot()

	status, out, _ := createCustomer(t, fx.ts.URL, acct.Sqid, tok, map[string]any{"name": "shop", "ref": "4812"})
	wantPlatformError(t, "create for the held ref", status, out, http.StatusBadGateway, "create.failed")
	if after := snapshot(); after != before {
		t.Fatalf("the refused create wrote: %s, was %s", after, before)
	}
	p := pendingMints(t, fx.st, acct.Sqid)
	if len(p) != 2 {
		t.Fatalf("pending mints %+v, want A and B both still pending", p)
	}
}

// ---- customer update (Task 9) ------------------------------------------------

func platformCustomerURL(base, platform, customer string) string {
	return platformCustomersURL(base, platform) + "/" + customer
}

func updateCustomer(t *testing.T, base, platform, customer, bearer string, body any) (int, map[string]any, string) {
	t.Helper()
	status, out, raw, err := callJSON(http.MethodPatch, platformCustomerURL(base, platform, customer), bearer, body)
	if err != nil {
		t.Fatal(err)
	}
	return status, out, raw
}

// customerWorld is a console with the example catalog, platform account
// 501 granted up to 5 customers on free and personal, its platform
// credential, and one customer, shop with ref 4812, created through the
// door on plan.
func customerWorld(t *testing.T, plan string) (*consoleFixture, *Account, string, *Account) {
	t.Helper()
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	p := planAccount(t, fx, 501)
	grantPlatformAccount(t, fx, p.Sqid, 5, "free", "personal")
	tok := platformToken(t, fx, p.ID, "cms")
	status, out, raw := createCustomer(t, fx.ts.URL, p.Sqid, tok, map[string]any{"name": "shop", "ref": "4812", "plan": plan})
	if status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, raw)
	}
	cust, err := fx.st.AccountBySqid(customerIn(t, out)["account"].(string))
	if err != nil || cust == nil {
		t.Fatalf("customer row: %+v %v", cust, err)
	}
	return fx, p, tok, cust
}

// customerPlanRow is the account's plan row, which must exist.
func customerPlanRow(t *testing.T, fx *consoleFixture, id int64) AccountPlanRow {
	t.Helper()
	row, err := fx.st.AccountPlan(id)
	if err != nil || row == nil {
		t.Fatalf("plan row of %d: %+v %v", id, row, err)
	}
	return *row
}

// wantCustomerNamed fails unless the customer's row and its manifest both
// carry name.
func wantCustomerNamed(t *testing.T, fx *consoleFixture, sqid, name string) {
	t.Helper()
	if a, err := fx.st.AccountBySqid(sqid); err != nil || a == nil || a.Name != name {
		t.Fatalf("customer row %+v %v, want name %q", a, err, name)
	}
	if m := readManifest(t, fx.rel, sqid); m.Name != name {
		t.Fatalf("customer manifest name %q, want %q", m.Name, name)
	}
}

func TestCustomerRenameRewritesTheManifest(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	before := readManifest(t, fx.rel, cust.Sqid)
	planBefore := customerPlanRow(t, fx, cust.ID)

	status, out, raw := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"name": "shop-2"})
	if status != http.StatusOK || out["account"] != cust.Sqid || out["name"] != "shop-2" || out["ref"] != "4812" ||
		out["plan"] != "free" {
		t.Fatalf("rename = %d %s, want the customer's view named shop-2", status, raw)
	}
	wantCustomerNamed(t, fx, cust.Sqid, "shop-2")
	m := readManifest(t, fx.rel, cust.Sqid)
	if m.ID != before.ID || m.Platform != p.Sqid || m.PlatformRef != "4812" || m.PlatformMint != before.PlatformMint ||
		m.Owner != "" || !m.CreatedAt.Equal(before.CreatedAt) || m.Deleted() {
		t.Fatalf("manifest after the rename %+v, was %+v: only the name may change", m, before)
	}
	if after := customerPlanRow(t, fx, cust.ID); after.Revision != planBefore.Revision {
		t.Fatalf("a rename wrote the plan row: revision %d, was %d", after.Revision, planBefore.Revision)
	}
	actor := "service:" + p.Sqid + "/cms"
	want := fmt.Sprintf(platformCopy["audit.customer_rename"], "shop", "shop-2")
	for _, id := range []int64{p.ID, cust.ID} {
		if rows := platformAudit(t, fx, id, auditPlatformCustomerRename); len(rows) != 1 || rows[0].Detail != want || rows[0].Address != actor {
			t.Fatalf("rename audit on %d %+v, want one %q by %s", id, rows, want, actor)
		}
	}

	// The same name again changes nothing and records nothing.
	if status, _, raw := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"name": "shop-2"}); status != http.StatusOK {
		t.Fatalf("rename to the same name = %d %s", status, raw)
	}
	if rows := platformAudit(t, fx, p.ID, auditPlatformCustomerRename); len(rows) != 1 {
		t.Fatalf("rename audit %+v, want the first rename only", rows)
	}
}

// TestCustomerUpdateRefusalsWriteNothing: an empty body, a bad name, a plan
// outside the grant and someone else's customer are all refused before
// anything is written.
func TestCustomerUpdateRefusalsWriteNothing(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	planBefore := customerPlanRow(t, fx, cust.ID)
	for _, c := range []struct {
		what   string
		body   map[string]any
		status int
		want   string
	}{
		{"an empty body", map[string]any{}, http.StatusBadRequest, platformCopy["update.empty"]},
		{"a reason alone", map[string]any{"reason": "because"}, http.StatusBadRequest, platformCopy["update.empty"]},
		{"a bad name", map[string]any{"name": "Shop Two"}, http.StatusBadRequest, platformCopy["create.name"]},
		{"a bad name with a good plan", map[string]any{"name": "-shop", "plan": "personal"}, http.StatusBadRequest, platformCopy["create.name"]},
		{"a plan outside the grant", map[string]any{"name": "shop-2", "plan": "team"}, http.StatusBadRequest,
			fmt.Sprintf(platformCopy["create.plan"], "free, personal")},
	} {
		status, out, raw := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, c.body)
		if status != c.status || out["error"] != c.want {
			t.Errorf("%s = %d %s, want %d %q", c.what, status, raw, c.status, c.want)
		}
	}

	// Another platform's customer, and an account that is no customer, are
	// the stdlib 404.
	other := planAccount(t, fx, 502)
	grantPlatformAccount(t, fx, other.Sqid, 5, "free")
	otherTok := platformToken(t, fx, other.ID, "cms")
	status, out, raw := createCustomer(t, fx.ts.URL, other.Sqid, otherTok, map[string]any{"name": "cafe"})
	if status != http.StatusCreated {
		t.Fatalf("other platform's create = %d %s", status, raw)
	}
	otherCust := customerIn(t, out)["account"].(string)
	for _, sqid := range []string{otherCust, other.Sqid, "zzzz"} {
		if status, _, raw := updateCustomer(t, fx.ts.URL, p.Sqid, sqid, tok, map[string]any{"name": "taken"}); status != http.StatusNotFound || raw != "404 page not found\n" {
			t.Errorf("update of %s through %s = %d %q, want the stdlib 404", sqid, p.Sqid, status, raw)
		}
	}

	wantCustomerNamed(t, fx, cust.Sqid, "shop")
	wantCustomerNamed(t, fx, otherCust, "cafe")
	if after := customerPlanRow(t, fx, cust.ID); after.Revision != planBefore.Revision || after.Plan != "free" {
		t.Fatalf("plan row %+v, was %+v: refusals write nothing", after, planBefore)
	}
	for _, action := range []string{auditPlatformCustomerRename, auditPlatformCustomerPlan} {
		if rows := platformAudit(t, fx, p.ID, action); len(rows) != 0 {
			t.Fatalf("%s audit %+v after refusals, want none", action, rows)
		}
	}
}

func TestCustomerPlanChangeGoesThroughTheTransition(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "personal")
	// More running things than free covers, so the lapse outlives the
	// transition's own re-converge (as TestApplyAccountPlanMarksALapse).
	now := time.Now()
	for i, app := range []string{"a", "b", "c", "d"} {
		lapseApp_(t, fx, cust, app, now.Add(time.Duration(i-10)*time.Hour))
	}
	status, out, raw := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"plan": "free", "reason": "downgrade 4812"})
	if status != http.StatusOK || out["plan"] != "free" || out["plan_source"] != PlanSourcePlatform || out["name"] != "shop" {
		t.Fatalf("plan change = %d %s", status, raw)
	}
	actor := "service:" + p.Sqid + "/cms"
	row := customerPlanRow(t, fx, cust.ID)
	if row.Plan != "free" || row.Source != PlanSourcePlatform || row.Reason != "downgrade 4812" || row.UpdatedBy != actor {
		t.Fatalf("plan row %+v, want free from the platform with its reason", row)
	}
	if row.LapseSince.IsZero() {
		t.Fatalf("personal -> free over the free caps left lapse_since unset: %+v", row)
	}
	want := fmt.Sprintf(platformCopy["audit.customer_plan"], "shop", "free")
	for _, id := range []int64{p.ID, cust.ID} {
		if rows := platformAudit(t, fx, id, auditPlatformCustomerPlan); len(rows) != 1 || rows[0].Detail != want || rows[0].Address != actor {
			t.Fatalf("plan audit on %d %+v, want one %q by %s", id, rows, want, actor)
		}
	}

	// The same plan again writes nothing: no revision bump (which would
	// drop a throttle the grace pass set) and no audit.
	if status, _, raw := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"plan": "free"}); status != http.StatusOK {
		t.Fatalf("same plan again = %d %s", status, raw)
	}
	if again := customerPlanRow(t, fx, cust.ID); again.Revision != row.Revision {
		t.Fatalf("the same plan again bumped the revision %d -> %d", row.Revision, again.Revision)
	}
	if rows := platformAudit(t, fx, p.ID, auditPlatformCustomerPlan); len(rows) != 1 {
		t.Fatalf("plan audit %+v, want the first change only", rows)
	}

	// With no reason the platform is named; paying again ends the lapse in
	// the same call.
	if status, _, raw := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"plan": "personal"}); status != http.StatusOK {
		t.Fatalf("back to personal = %d %s", status, raw)
	}
	if row := customerPlanRow(t, fx, cust.ID); row.Plan != "personal" || row.Reason != "platform "+p.Sqid || !row.LapseSince.IsZero() {
		t.Fatalf("plan row %+v, want personal for reason %q and the lapse ended", row, "platform "+p.Sqid)
	}
}

func TestCustomerPlanChangeStaysInsideTheGrant(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	// The operator narrows the grant to free.
	if err := fx.st.PutPlatformGrant(context.Background(), PlatformGrant{AccountID: p.ID, MaxCustomers: 5,
		Plans: []string{"free"}, DefaultPlan: "free", Reason: "r", GrantedBy: "ops@keymail.dev"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	before := customerPlanRow(t, fx, cust.ID)
	status, out, raw := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"plan": "personal"})
	if want := fmt.Sprintf(platformCopy["create.plan"], "free"); status != http.StatusBadRequest || out["error"] != want {
		t.Fatalf("plan dropped from the grant = %d %s, want 400 %q", status, raw, want)
	}
	if after := customerPlanRow(t, fx, cust.ID); after.Plan != "free" || after.Revision != before.Revision {
		t.Fatalf("plan row %+v, was %+v", after, before)
	}
}

func TestCustomerPlanChangeRefusesOperatorRows(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	ctx := context.Background()
	if err := fx.srv.applyAccountPlan(ctx, cust, "personal", nil, PlanSourceOperator, nil, "comp", "ops@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	before := customerPlanRow(t, fx, cust.ID)
	status, out, _ := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"name": "shop-2", "plan": "free"})
	wantPlatformError(t, "plan change over an operator row", status, out, http.StatusConflict, "update.operator_plan")
	if after := customerPlanRow(t, fx, cust.ID); after.Plan != "personal" || after.Source != PlanSourceOperator || after.Revision != before.Revision {
		t.Fatalf("plan row %+v, was %+v: the operator's row is kept", after, before)
	}
	// The refusal wrote nothing: not even the rename that came with it.
	wantCustomerNamed(t, fx, cust.Sqid, "shop")
	for _, action := range []string{auditPlatformCustomerRename, auditPlatformCustomerPlan} {
		if rows := platformAudit(t, fx, p.ID, action); len(rows) != 0 {
			t.Fatalf("%s audit %+v after the refusal, want none", action, rows)
		}
	}

	// A sponsored row is the operator's too.
	if err := fx.srv.applyAccountPlan(ctx, cust, "free", nil, PlanSourceSponsored, &plans.Limits{RunningThings: 9},
		"launch", "ops@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	status, out, _ = updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"plan": "personal"})
	wantPlatformError(t, "plan change over a sponsored row", status, out, http.StatusConflict, "update.operator_plan")

	// The write itself refuses under the lapse lock, whatever the door
	// read before it.
	if err := fx.srv.applyPlatformPlan(ctx, cust, "personal", "r", "service:"+p.Sqid+"/cms", time.Now()); !errors.Is(err, errPlanSetByOperator) {
		t.Fatalf("applyPlatformPlan over a sponsored row = %v, want errPlanSetByOperator", err)
	}

	// The name is still the platform's to change.
	if status, _, raw := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"name": "shop-2"}); status != http.StatusOK {
		t.Fatalf("rename beside an operator's plan = %d %s", status, raw)
	}
	wantCustomerNamed(t, fx, cust.Sqid, "shop-2")
}

// TestCustomerUpdateGoesOnPastAHeldPromise is Task 8's carry-forward
// (ruling C): a promise held because a live customer took its ref fails
// only a create for that ref. The update door's gate passes over it, and
// the promise stays.
func TestCustomerUpdateGoesOnPastAHeldPromise(t *testing.T) {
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
	status, out, raw := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"name": "shop-2", "plan": "personal"})
	if status != http.StatusOK || out["name"] != "shop-2" || out["plan"] != "personal" {
		t.Fatalf("update beside a held promise = %d %s, want 200", status, raw)
	}
	if pm := pendingMints(t, fx.st, p.Sqid); len(pm) != 1 || pm[0].Ref != "4900" {
		t.Fatalf("pending mints %+v, want the held 4900 promise kept", pm)
	}
}

// TestCustomerUpdateRefusedWhenAnOperatorAssignsMidway is Task 9 fix round
// 1 (Astra): an operator assigns a plan after the door's pre-check and
// before its plan change. The transition's re-check under the lapse lock
// refuses it, and because the plan runs before the rename, the 409 leaves
// the name, the plan row and the audit untouched.
func TestCustomerUpdateRefusedWhenAnOperatorAssignsMidway(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	var operatorRow AccountPlanRow
	fired := false
	fx.srv.updateBeforePlan = func() {
		fired = true
		if err := fx.srv.applyAccountPlan(context.Background(), cust, "free", nil, PlanSourceOperator, nil, "comp",
			"ops@keymail.dev", time.Now()); err != nil {
			t.Errorf("operator assignment: %v", err)
			return
		}
		row, err := fx.st.AccountPlan(cust.ID)
		if err != nil || row == nil {
			t.Errorf("operator row: %+v %v", row, err)
			return
		}
		operatorRow = *row
	}
	status, out, _ := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"name": "shop-2", "plan": "personal"})
	if !fired {
		t.Fatal("the update never reached its plan change")
	}
	wantPlatformError(t, "update across an operator's assignment", status, out, http.StatusConflict, "update.operator_plan")
	if after := customerPlanRow(t, fx, cust.ID); after.Plan != "free" || after.Source != PlanSourceOperator ||
		after.Revision != operatorRow.Revision {
		t.Fatalf("plan row %+v, want the operator's row %+v untouched", after, operatorRow)
	}
	wantCustomerNamed(t, fx, cust.Sqid, "shop")
	for _, id := range []int64{p.ID, cust.ID} {
		for _, action := range []string{auditPlatformCustomerRename, auditPlatformCustomerPlan} {
			if rows := platformAudit(t, fx, id, action); len(rows) != 0 {
				t.Fatalf("%s audit on %d %+v after the refusal, want none", action, id, rows)
			}
		}
	}
}

// TestCustomerUpdateRefusedWritesNothingWithAPendingMint is ruling B for
// update (Task 9 fix round 1): a refused update does not finish the
// platform's pending mints. Once a valid update arrives, the gate finishes
// them as before.
func TestCustomerUpdateRefusedWritesNothingWithAPendingMint(t *testing.T) {
	fx, p, tok, cust := customerWorld(t, "free")
	ctx := context.Background()
	if err := fx.st.ReservePlatformMint(ctx, PendingMint{MintID: strings.Repeat("ab", 16), Platform: p.Sqid, Ref: "4900",
		Name: "cafe", Plan: "free", PlanReason: "platform " + p.Sqid, By: "service:" + p.Sqid + "/cms",
		CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	wantUnfinished := func(what string) {
		t.Helper()
		if pm := pendingMints(t, fx.st, p.Sqid); len(pm) != 1 || pm[0].Ref != "4900" {
			t.Fatalf("%s: pending mints %+v, want the 4900 promise unfinished", what, pm)
		}
		if ms := platformManifests(t, fx.rel, p.Sqid); len(ms) != 1 || ms[0].Sqid != cust.Sqid {
			t.Fatalf("%s: manifests naming the platform %+v, want shop's alone", what, ms)
		}
		if cs, err := fx.st.LinkedCustomers(ctx, p.Sqid); err != nil || len(cs) != 1 {
			t.Fatalf("%s: customers %+v %v, want shop alone", what, cs, err)
		}
		if rows := platformAudit(t, fx, p.ID, auditPlatformCustomerCreate); len(rows) != 1 {
			t.Fatalf("%s: create audit %+v, want shop's alone", what, rows)
		}
		wantCustomerNamed(t, fx, cust.Sqid, "shop")
	}
	for _, c := range []struct {
		what     string
		customer string
		body     map[string]any
		status   int
	}{
		{"an empty body", cust.Sqid, map[string]any{}, http.StatusBadRequest},
		{"an unknown field", cust.Sqid, map[string]any{"nmae": "shop-2"}, http.StatusBadRequest},
		{"a bad name", cust.Sqid, map[string]any{"name": "Shop Two"}, http.StatusBadRequest},
		{"a plan outside the grant", cust.Sqid, map[string]any{"plan": "team"}, http.StatusBadRequest},
		{"an unknown customer", "zzzz", map[string]any{"name": "shop-2"}, http.StatusNotFound},
	} {
		status, _, raw := updateCustomer(t, fx.ts.URL, p.Sqid, c.customer, tok, c.body)
		if status != c.status {
			t.Fatalf("%s = %d %s, want %d", c.what, status, raw, c.status)
		}
		wantUnfinished(c.what)
	}

	// A valid update finishes the promise on its way.
	if status, _, raw := updateCustomer(t, fx.ts.URL, p.Sqid, cust.Sqid, tok, map[string]any{"name": "shop-2"}); status != http.StatusOK {
		t.Fatalf("valid update = %d %s", status, raw)
	}
	if pm := pendingMints(t, fx.st, p.Sqid); len(pm) != 0 {
		t.Fatalf("pending mints %+v after a valid update, want the promise finished", pm)
	}
	if cs, err := fx.st.LinkedCustomers(ctx, p.Sqid); err != nil || len(cs) != 2 {
		t.Fatalf("customers %+v %v, want shop-2 and cafe", cs, err)
	}
}
