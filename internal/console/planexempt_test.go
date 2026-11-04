package console

import (
	"context"
	"database/sql"
	"errors"
	"go/ast"
	"go/token"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/release"
)

// The ops account is exempt from plans (Paul, 2026-10-28): no limits
// record, no caps, no grace, lapse or throttle, no billing, and owning it
// is not owning a free account. planExempt is the one predicate.

// governOps puts the fixture's own account, which is ops, under plans, for
// the tests that exercise plans through the fixture's account and doors.
func governOps(fx *consoleFixture) { fx.st.planExemptID = 0 }

// opsPlanAccount is the built-in ops account, created when the fixture's
// store does not have it yet, owned by owner.
func opsPlanAccount(t *testing.T, fx *consoleFixture, owner string) *Account {
	t.Helper()
	acct, err := fx.st.AccountByID(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if acct == nil {
		if err := fx.st.CreateAccount(OpsAccountID, opsSqid, "ops", owner, planNow); err != nil {
			t.Fatal(err)
		}
	} else if err := fx.st.AddMember(OpsAccountID, owner, RoleOwner, planNow); err != nil {
		t.Fatal(err)
	}
	if acct, err = fx.st.AccountByID(OpsAccountID); err != nil || acct == nil {
		t.Fatalf("ops account: %v", err)
	}
	return acct
}

// opsSponsoredRow gives ops the kind of row dev holds today: a sponsored
// free assignment, published, with a throttle and a lapse mark.
func opsSponsoredRow(t *testing.T, fx *consoleFixture, ops *Account) *AccountPlanRow {
	t.Helper()
	if _, err := fx.st.SetAccountPlan(ops.ID, "free", nil, 0, PlanSourceSponsored, &plans.Limits{RunningThings: 1}, "rehearsal", "paul@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.db.Exec(`UPDATE account_plans SET lapse_since = ?, throttle = '{"bandwidth":true,"until":"2099-01-01T00:00:00Z"}' WHERE account_id = ?`, planNow.Unix(), ops.ID); err != nil {
		t.Fatal(err)
	}
	row, err := fx.st.AccountPlan(ops.ID)
	if err != nil || row == nil {
		t.Fatalf("ops row: %v", err)
	}
	return row
}

func TestPlanExemptIsTheOpsAccountAlone(t *testing.T) {
	fx := newConsoleFixture(t)
	if !fx.st.planExempt(OpsAccountID) {
		t.Fatal("ops is not exempt")
	}
	for _, id := range []int64{0, 2, 501} {
		if fx.st.planExempt(id) {
			t.Fatalf("account %d is exempt", id)
		}
	}
}

func TestPlanExemptLimitsPassWritesNoRecordAndRemovesAnOldOne(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	ops := opsPlanAccount(t, fx, "paul@example.com")
	other := planAccount(t, fx, 501)

	// A fresh deployment: no row for ops, no record.
	fx.srv.planLimitsPass(context.Background(), planNow)
	if row, _ := fx.st.AccountPlan(ops.ID); row != nil {
		t.Fatalf("the default pass gave ops a row: %+v", row)
	}
	if r, _ := readLimits(t, fx, ops.Sqid); r != nil {
		t.Fatalf("ops has a limits record: %+v", r)
	}
	if r, _ := readLimits(t, fx, other.Sqid); r == nil {
		t.Fatal("another account's record was not published")
	}

	// Dev today: a row and a record written before the exemption. The
	// record goes once per console start; the row is left as it is.
	row := opsSponsoredRow(t, fx, ops)
	old := &plans.Record{Account: ops.Sqid, CatalogID: fx.srv.cfg.PlanCatalog.ID(), Plan: "free", Source: PlanSourceSponsored,
		Revision: row.Revision, Limits: plans.Limits{RunningThings: 1, IdleSeconds: 60}, IssuedAt: planNow,
		Throttle: &plans.Throttle{Awake: true}, Disabled: []string{"shop.example.com"}}
	if _, err := plans.PutLimits(context.Background(), fx.rel, old, ""); err != nil {
		t.Fatal(err)
	}
	fx.srv.planExemptSettled.Store(false) // a console start
	fx.srv.planLimitsPass(context.Background(), planNow)
	if r, _ := readLimits(t, fx, ops.Sqid); r != nil {
		t.Fatalf("the old ops record is still there: %+v", r)
	}
	after, _ := fx.st.AccountPlan(ops.ID)
	if after == nil || after.Revision != row.Revision || after.Source != row.Source || after.Plan != row.Plan ||
		after.PublishedRevision != row.PublishedRevision || after.Throttle == nil || after.LapseSince.IsZero() {
		t.Fatalf("the ops row changed: %+v, was %+v", after, row)
	}

	// A later pass, or a publish asked for directly, writes nothing back.
	fx.srv.planLimitsPass(context.Background(), planNow)
	if err := fx.srv.publishAccountLimits(context.Background(), *after, planNow); err != nil {
		t.Fatal(err)
	}
	if r, _ := readLimits(t, fx, ops.Sqid); r != nil {
		t.Fatalf("ops record written back: %+v", r)
	}
}

func TestPlanExemptHasNoLimitsOrCaps(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	ops := opsPlanAccount(t, fx, "paul@example.com")
	opsSponsoredRow(t, fx, ops)
	for i := range 5 {
		capsApp(t, fx, ops, "app"+string(rune('a'+i)))
	}
	capsSidecar(t, fx, ops, "appa", "w1")
	capsSidecar(t, fx, ops, "appa", "w2")
	if l, err := fx.srv.EffectiveLimits(ops); err != nil || l != nil {
		t.Fatalf("ops limits = %+v, %v; want none", l, err)
	}
	for i := range 6 {
		if err := fx.st.AddMember(ops.ID, "crew"+string(rune('a'+i))+"@example.com", RoleMember, planNow); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	for name, err := range map[string]error{
		"running things": fx.srv.checkRunningThings(ctx, ops, 1),
		"restore":        fx.srv.checkRestore(ctx, ops, "appa"),
		"sidecars":       fx.srv.checkSidecars(ctx, ops, "appa"),
		"fleets":         fx.srv.checkFleets(ops),
		"custom domains": fx.srv.checkCustomDomains(ops),
		"daemon":         fx.srv.checkDaemon(ops, "appa"),
		"always on":      fx.srv.checkAlwaysOnCreate(ops, "appa"),
		"members":        fx.srv.checkMemberCap(ops, 10),
	} {
		if err != nil {
			t.Errorf("%s for ops: %v", name, err)
		}
	}
}

// TestPlanExemptOwnershipIsNotAFreeAccount is the planExempt skip in
// checkNewFreeAccount. An ops owner never reaches it (opsOwner passes them
// first), so the exempt account here is one kim owns without owning ops.
func TestPlanExemptOwnershipIsNotAFreeAccount(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	owner := "kim@example.com"
	const exemptID = 503
	if err := fx.st.CreateAccount(exemptID, "cdef", "exempt", owner, planNow); err != nil {
		t.Fatal(err)
	}
	fx.st.planExemptID = exemptID
	if err := fx.srv.checkNewFreeAccount(owner); err != nil {
		t.Fatalf("owning the exempt account alone counted as a free account: %v", err)
	}
	exempt, err := fx.st.AccountByID(exemptID)
	if err != nil || exempt == nil {
		t.Fatalf("exempt account: %v", err)
	}
	opsSponsoredRow(t, fx, exempt)
	if err := fx.srv.checkNewFreeAccount(owner); err != nil {
		t.Fatalf("owning the exempt account with a free row counted as a free account: %v", err)
	}
	// The cap itself still holds for the person's real accounts.
	if err := fx.st.CreateAccount(502, "bac", "mine", owner, planNow); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.checkNewFreeAccount(owner); !isCap(err) {
		t.Fatalf("owner of the exempt account and one free account: %v, want the cap", err)
	}
}

func TestPlanExemptHasNoGraceLapseOrWarnings(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	ops := opsPlanAccount(t, fx, "paul@example.com")
	row := opsSponsoredRow(t, fx, ops)
	for i := range 5 {
		capsApp(t, fx, ops, "app"+string(rune('a'+i)))
	}
	if err := fx.st.PutCapState(capState{AccountID: ops.ID, Cap: capRunningThings, Level: levelOver, Used: 5, Limit: 1,
		FirstOver: planNow, GraceEnds: planNow, UpdatedAt: planNow}); err != nil {
		t.Fatal(err)
	}
	if fx.st.lapseEligible(row) {
		t.Fatal("ops's row is on the lapse path")
	}
	if lines, seen := fx.srv.planBanner(ops, RoleOwner, planNow); len(lines) != 0 || len(seen) != 0 {
		t.Fatalf("ops banner = %v", lines)
	}
	fx.srv.planGracePass(context.Background(), planNow)
	after, _ := fx.st.AccountPlan(ops.ID)
	if after.Revision != row.Revision || after.Throttle == nil || after.Disabled != nil {
		t.Fatalf("the grace pass touched the ops row: %+v", after)
	}
	states, _ := fx.st.CapStates(ops.ID)
	for _, st := range states {
		if st.UpdatedAt.After(planNow) || st.Cap != capRunningThings {
			t.Fatalf("the grace pass measured ops: %+v", st)
		}
	}
}

func TestPlanExemptPlanDoorRefuses(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	ops := opsPlanAccount(t, fx, "paul@example.com")
	token := planOperatorToken(t, fx, "ops@keymail.dev", "code-plan-exempt")
	status, out := getJSON(t, accountPlanURL(fx, ops.Sqid), token)
	if status != http.StatusConflict || out["error"] != planCopyExempt {
		t.Fatalf("GET ops plan = %d %v, want 409 %q", status, out, planCopyExempt)
	}
	status, out = postJSON(t, accountPlanURL(fx, ops.Sqid), map[string]any{"plan": "personal", "reason": "r"}, token)
	if status != http.StatusConflict || out["error"] != planCopyExempt {
		t.Fatalf("POST ops plan = %d %v, want 409 %q", status, out, planCopyExempt)
	}
	if row, _ := fx.st.AccountPlan(ops.ID); row != nil {
		t.Fatalf("refused POST wrote %+v", row)
	}
	if err := fx.srv.applyAccountPlan(context.Background(), ops, "personal", nil, 0, PlanSourceOperator, nil, "r", "x", planNow); err == nil {
		t.Fatal("a plan transition wrote ops's plan")
	}
	if row, _ := fx.st.AccountPlan(ops.ID); row != nil {
		t.Fatalf("a plan transition wrote %+v", row)
	}
	// Membership changes still work, and touch no plan row.
	if err := fx.srv.membershipTransition(context.Background(), ops, planNow, func(*sql.Tx) error { return nil }); err != nil {
		t.Fatalf("ops membership change: %v", err)
	}
	for _, s := range []string{planCopyExempt, billingCopy["notice.exempt"]} {
		if strings.Contains(s, "—") {
			t.Errorf("%q has an em dash", s)
		}
	}
	if planCopyExempt != strings.ToLower(planCopyExempt) || strings.HasSuffix(planCopyExempt, ".") {
		t.Errorf("door string %q is not lower case without a final full stop", planCopyExempt)
	}
}

func TestPlanExemptHasNoBilling(t *testing.T) {
	bf := newBillingFixture(t)
	bf.srv.billing.ready.Store(true)
	ops := opsPlanAccount(t, bf.consoleFixture, "paul@example.com")

	// The page: nothing to buy, whatever the row says.
	for _, row := range []*AccountPlanRow{nil, {Plan: "free", Source: PlanSourceDefault}, {Plan: "free", Source: PlanSourceSponsored}} {
		for _, owner := range []bool{true, false} {
			in := billingPageInput{Ready: true, Owner: owner, Exempt: true, Row: row}
			if st := decideBillingPage(in); st.Notice != "notice.exempt" || len(st.Offered) != 0 || st.OwnersOnly {
				t.Fatalf("exempt page (owner %v, row %+v) = %+v", owner, row, st)
			}
		}
	}
	in, err := bf.srv.billingPageInputFor(ops, RoleOwner, billingNow)
	if err != nil || !in.Exempt {
		t.Fatalf("ops page input = %+v, %v", in, err)
	}
	if in, _ := bf.srv.billingPageInputFor(bf.acct, RoleOwner, billingNow); in.Exempt {
		t.Fatal("another account's page is exempt")
	}

	// The doors: Checkout, change, renewal, seats, portal.
	c := signInPaul(t, bf.consoleFixture)
	csrf := sessionToken(t, bf.consoleFixture, c)
	for _, door := range []string{"checkout", "change", "renewal", "seats", "portal", "confirm"} {
		status, loc, _ := postForm(t, c, bf.ts.URL+"/a/"+ops.Sqid+"/billing/"+door,
			url.Values{"csrf": {csrf}, "plan": {"personal"}, "currency": {"usd"}, "renewal": {"stop"}})
		if status != http.StatusSeeOther || loc != billingPagePath(ops.Sqid) {
			t.Errorf("%s for ops = %d -> %q, want the billing page", door, status, loc)
		}
	}
	if team, err := bf.srv.billingTeam(ops); err != nil || team != nil {
		t.Fatalf("ops billing team = %+v, %v", team, err)
	}
	bf.fake.Lock()
	sent := bf.fake.Calls
	bf.fake.Unlock()
	if sent != 0 {
		t.Fatalf("the provider got %d requests for ops", sent)
	}
}

// ---- the guard ----------------------------------------------------------------

// planExemptSites are the functions that decide plans or billing for one
// account and must ask planExempt themselves.
var planExemptSites = []string{
	// Limits (req 1).
	"EnsureDefaultPlans", "publishAccountLimits", "EffectiveLimits",
	// Caps and lifecycle (req 2).
	"checkMemberCap", "pdfPlanCheck", "lapseEligible", "planBanner", "writePlanWarnings",
	"transitionAccountPlan", "membershipTransition",
	// Free accounts (req 3).
	"checkNewFreeAccount",
	// Billing (req 4).
	"billingPageInputFor",
	"billingTeam", "handleUpgrade", "billingOwner", "holdBilling",
	"openBillingProblemTx", "handleAPIBillingHouse",
	// The plan door (req 5).
	"accountPlanDoor",
}

// asksPlanExempt is whether fd's body names planExempt or the store's
// planExemptID.
func asksPlanExempt(fd *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fd, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && (id.Name == "planExempt" || id.Name == "planExemptID") {
			found = true
		}
		return !found
	})
	return found
}

// callsAny is whether fd calls a function or method named one of names.
func callsAny(fd *ast.FuncDecl, names ...string) bool {
	found := false
	ast.Inspect(fd, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return !found
		}
		switch fn := call.Fun.(type) {
		case *ast.Ident:
			found = found || slices.Contains(names, fn.Name)
		case *ast.SelectorExpr:
			found = found || slices.Contains(names, fn.Sel.Name)
		}
		return !found
	})
	return found
}

// buildsPlanCap is whether fd makes a planCapError.
func buildsPlanCap(fd *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fd, func(n ast.Node) bool {
		if cl, ok := n.(*ast.CompositeLit); ok {
			if id, ok := cl.Type.(*ast.Ident); ok && id.Name == "planCapError" {
				found = true
			}
		}
		return !found
	})
	return found
}

// planExemptFindings: every named site asks planExempt; every function that
// refuses with a plan cap or writes a limits record asks planExempt or
// reads EffectiveLimits (which asks it). It answers the findings and the
// sites it found.
func planExemptFindings(files map[string]*ast.File, sites []string) (findings, found []string) {
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := fd.Name.Name
			if slices.Contains(sites, name) {
				found = append(found, name)
				if !asksPlanExempt(fd) {
					findings = append(findings, name+" does not ask planExempt")
				}
				continue
			}
			if (buildsPlanCap(fd) || callsAny(fd, "PutLimits")) && !asksPlanExempt(fd) && !callsAny(fd, "EffectiveLimits") {
				findings = append(findings, name+" applies a plan without asking planExempt or EffectiveLimits")
			}
		}
	}
	sort.Strings(findings)
	return findings, found
}

// TestPlanExemptConsulted pins the one predicate (req 6): the limits, caps,
// lifecycle, free-account, billing and door paths all ask it, and any new
// cap refusal or limits write must too.
func TestPlanExemptConsulted(t *testing.T) {
	_, files := parsePackageSources(t)
	findings, found := planExemptFindings(files, planExemptSites)
	for _, f := range findings {
		t.Error(f)
	}
	for _, name := range planExemptSites {
		if !slices.Contains(found, name) {
			t.Errorf("%s is gone; update planExemptSites", name)
		}
	}
	fset, _ := parsePackageSources(t)
	planted := parsePlanted(t, fset, "planted.go", `
func (s *Server) checkNewThing(acct *Account) error { return &planCapError{msg: "x"} }
func (s *Server) publishSideways(ctx int) { plans.PutLimits(nil, nil, nil, "") }
func (s *Server) checkCounted(acct *Account) error { s.EffectiveLimits(acct); return &planCapError{msg: "x"} }
func (s *Server) EffectiveLimits(acct *Account) {}
`)
	got, _ := planExemptFindings(planted, planExemptSites)
	want := []string{
		"EffectiveLimits does not ask planExempt",
		"checkNewThing applies a plan without asking planExempt or EffectiveLimits",
		"publishSideways applies a plan without asking planExempt or EffectiveLimits",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("planted findings = %q, want %q", got, want)
	}
}

// ---- settlement: the limits record and cap rows ---------------------------

// failingDelete fails Delete of one key while fail is set.
type failingDelete struct {
	release.Store
	key  string
	fail *atomic.Bool
}

func (f failingDelete) Delete(ctx context.Context, key string) error {
	if key == f.key && f.fail.Load() {
		return errors.New("bucket unavailable")
	}
	return f.Store.Delete(ctx, key)
}

// TestPlanExemptSettleClearsLimitsAndCapRows: what a plan left on ops
// before the exemption, its limits record (limits, throttle, turned-off
// hosts) and its cap rows (warnings, banners), is gone after one limits
// pass. A failed step leaves settlement not done, and the next pass
// retries. The plan row stays.
func TestPlanExemptSettleClearsLimitsAndCapRows(t *testing.T) {
	fail := &atomic.Bool{}
	fail.Store(true)
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, WrapReleases: func(rs release.Store) release.Store {
		return failingDelete{Store: rs, key: plans.LimitsKey(opsSqid), fail: fail}
	}})
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	ctx := context.Background()
	ops := opsPlanAccount(t, fx, "paul@example.com")
	rowBefore := opsSponsoredRow(t, fx, ops)
	if err := fx.st.PutCapState(capState{AccountID: ops.ID, Cap: capEmail, Level: levelOver, Used: 200, Limit: 50,
		Period: capPeriod(capEmail, planNow), FirstOver: planNow, GraceEnds: planNow, UpdatedAt: planNow}); err != nil {
		t.Fatal(err)
	}
	if _, err := plans.PutLimits(ctx, fx.rel, &plans.Record{Account: ops.Sqid, CatalogID: "old", Plan: "free",
		Throttle: &plans.Throttle{Awake: true}, Disabled: []string{"blog.example.com"}}, ""); err != nil {
		t.Fatal(err)
	}

	// The bucket refuses the delete: not done, the record is still there.
	fx.srv.planLimitsPass(ctx, planNow)
	if fx.srv.planExemptSettled.Load() {
		t.Fatal("settlement finished with the limits record left")
	}
	if r, _ := readLimits(t, fx, ops.Sqid); r == nil {
		t.Fatal("setup: the failing delete removed the record")
	}

	// The next pass retries and finishes.
	fail.Store(false)
	fx.srv.planLimitsPass(ctx, planNow.Add(time.Minute))
	if !fx.srv.planExemptSettled.Load() {
		t.Fatal("settlement did not finish on the retry")
	}
	if r, _ := readLimits(t, fx, ops.Sqid); r != nil {
		t.Errorf("limits record left: %+v", r)
	}
	if states, _ := fx.st.CapStates(ops.ID); len(states) != 0 {
		t.Errorf("cap rows left: %+v", states)
	}
	if rowAfter, _ := fx.st.AccountPlan(ops.ID); rowAfter == nil || rowAfter.Revision != rowBefore.Revision {
		t.Errorf("the ops row changed: %+v, was %+v", rowAfter, rowBefore)
	}

	// Safe when nothing is left: a second settlement finishes.
	fx.srv.planExemptSettled.Store(false)
	fx.srv.planLimitsPass(ctx, planNow.Add(2*time.Minute))
	if !fx.srv.planExemptSettled.Load() {
		t.Fatal("a settlement with nothing to clear did not finish")
	}
}

// ---- round 1: the billing entry ---------------------------------------------

// opsBillingFixture is a billing fixture, ready, with Paul (ops's owner)
// signed in, and the ops account.
func opsBillingFixture(t *testing.T) (*billingFixture, *http.Client, string, *Account) {
	t.Helper()
	bf := newBillingFixture(t)
	bf.srv.billing.ready.Store(true)
	ops, err := bf.st.AccountByID(OpsAccountID)
	if err != nil || ops == nil {
		t.Fatalf("ops: %v", err)
	}
	c := signInPaul(t, bf.consoleFixture)
	return bf, c, sessionToken(t, bf.consoleFixture, c), ops
}

func providerCalls(bf *billingFixture) int {
	bf.fake.Lock()
	defer bf.fake.Unlock()
	return bf.fake.Calls
}

func TestPlanExemptConfirmSendsNoLeftCheckout(t *testing.T) {
	bf, c, csrf, ops := opsBillingFixture(t)
	// Left from before the exemption: a bound customer and a create sent
	// without an answer, which Confirm now would look for and resend.
	if err := bf.st.SetBillingCustomer(ops.ID, "cus_ops", billingNow); err != nil {
		t.Fatal(err)
	}
	ci := testIntent(ops.ID, "ci_ops")
	ci.CreatedAt, ci.FirstSentAt, ci.ExpiresAt = time.Now(), time.Now(), time.Now().Add(time.Hour)
	if err := bf.st.PutCheckoutIntent(ci); err != nil {
		t.Fatal(err)
	}
	status, loc, _ := postForm(t, c, bf.ts.URL+"/a/"+ops.Sqid+"/billing/confirm", url.Values{"csrf": {csrf}})
	if status != http.StatusSeeOther || loc != billingPagePath(ops.Sqid) {
		t.Fatalf("Confirm now for ops = %d -> %q, want the billing page", status, loc)
	}
	if n := providerCalls(bf); n != 0 {
		t.Fatalf("Confirm now for ops made %d provider requests", n)
	}
	if ci, _ := bf.st.CheckoutIntent(ops.ID); ci == nil || ci.State != intentCreating {
		t.Fatalf("the left intent was acted on: %+v", ci)
	}
}

func TestPlanExemptContinueRefuses(t *testing.T) {
	bf, c, _, ops := opsBillingFixture(t)
	ci := testIntent(ops.ID, "ci_ops")
	ci.State, ci.Session, ci.URL = intentOpen, "cs_ops", "https://checkout.example.test/c/cs_ops"
	ci.ExpiresAt = time.Now().Add(time.Hour)
	if err := bf.st.PutCheckoutIntent(ci); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/billing/continue", "/billing/done?session=cs_ops"} {
		status, loc, _ := get(t, c, bf.ts.URL+"/a/"+ops.Sqid+path)
		if status != http.StatusSeeOther || loc != billingPagePath(ops.Sqid) {
			t.Fatalf("%s for ops = %d -> %q, want the billing page", path, status, loc)
		}
	}
	if n := providerCalls(bf); n != 0 {
		t.Fatalf("Continue for ops made %d provider requests", n)
	}
}

// TestPlanExemptBillingHoldRefused: no billing hold can be had for ops, so
// no billing work (a pass, a webhook sync, an invite's seat) reaches it.
func TestPlanExemptBillingHoldRefused(t *testing.T) {
	bf, _, _, ops := opsBillingFixture(t)
	if _, release, err := bf.srv.holdBilling(ops); err != errBillingExempt {
		release()
		t.Fatalf("holdBilling(ops) = %v, want errBillingExempt", err)
	}
	h, release, err := bf.srv.holdBilling(bf.acct)
	defer release()
	if err != nil || h.sqid != bf.acct.Sqid {
		t.Fatalf("holdBilling(another) = %+v, %v", h, err)
	}
}

// billingDoorRoutes is every route registered under /a/{sqid}/billing/ in
// server.go, with its handler's name.
func billingDoorRoutes(t *testing.T, files map[string]*ast.File) map[string]string {
	t.Helper()
	out := map[string]string{}
	f := files["server.go"]
	if f == nil {
		t.Fatal("no server.go")
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "registerRoute" {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		pattern, err := strconv.Unquote(lit.Value)
		if err != nil || !strings.Contains(pattern, "/a/{sqid}/billing/") {
			return true
		}
		if h, ok := call.Args[1].(*ast.SelectorExpr); ok {
			out[pattern] = h.Sel.Name
		}
		return true
	})
	return out
}

// TestBillingDoorsEnterThroughBillingOwner: every billing door resolves its
// account through billingOwner, which refuses ops before anything else,
// and never through owner or account directly.
func TestBillingDoorsEnterThroughBillingOwner(t *testing.T) {
	_, files := parsePackageSources(t)
	routes := billingDoorRoutes(t, files)
	if len(routes) < 8 {
		t.Fatalf("found %d billing door routes, want at least 8: %v", len(routes), routes)
	}
	decls := map[string]*ast.FuncDecl{}
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv != nil {
				decls[fd.Name.Name] = fd
			}
		}
	}
	for pattern, name := range routes {
		fd := decls[name]
		if fd == nil {
			t.Errorf("%s: handler %s not found", pattern, name)
			continue
		}
		if !callsAny(fd, "billingOwner") || callsAny(fd, "owner", "account") {
			t.Errorf("%s: %s does not enter through billingOwner alone", pattern, name)
		}
	}
	if fd := decls["billingOwner"]; fd == nil || !asksPlanExempt(fd) {
		t.Error("billingOwner does not ask planExempt")
	}
}

// ---- round 2: no billing problem and no house flag for ops -------------------

// TestPlanExemptOpensNoBillingProblem: the webhook's two problem paths that
// run outside the billing hold (a subscription the provider no longer has,
// and a customer bound to no account) open nothing for ops, and the store's
// one problem-opening statement refuses it; other accounts still get theirs.
func TestPlanExemptOpensNoBillingProblem(t *testing.T) {
	bf := newBillingFixture(t)
	bf.ready(t)
	ctx := context.Background()
	ops, err := bf.st.AccountByID(OpsAccountID)
	if err != nil || ops == nil {
		t.Fatalf("ops: %v", err)
	}

	// Before the exemption: ops bought a plan, so its subscription is live.
	governOps(bf.consoleFixture)
	if err := bf.st.SetBillingCustomer(ops.ID, "cus_ops", billingNow); err != nil {
		t.Fatal(err)
	}
	live := testPersonalSub("sub_ops", "cus_ops", ops.Sqid, "active", nil)
	bf.put(live)
	if err := bf.srv.syncSubscription(ctx, "sub_ops", billingNow); err != nil {
		t.Fatal(err)
	}
	if b, _ := bf.st.BillingAccount(ops.ID); b == nil || b.Subscription != "sub_ops" || !liveState(b.State) {
		t.Fatalf("setup: ops billing row = %+v", b)
	}

	// The exemption ships; the provider loses the subscription, and an
	// unbound customer's subscription names ops.
	bf.st.planExemptID = OpsAccountID
	bf.fake.Lock()
	delete(bf.fake.Subs, "sub_ops")
	bf.fake.Unlock()
	if err := bf.srv.syncSubscription(ctx, "sub_ops", billingNow); err != nil {
		t.Fatal(err)
	}
	stranger := testPersonalSub("sub_stranger", "cus_stranger", ops.Sqid, "active", nil)
	bf.put(stranger)
	if err := bf.srv.syncSubscription(ctx, "sub_stranger", billingNow); err != nil {
		t.Fatal(err)
	}
	if opened, err := bf.st.OpenBillingProblem(ops.ID, "sub_x", problemOperationUnresolved, "x", billingNow); err != nil || opened {
		t.Fatalf("OpenBillingProblem(ops) = %v, %v", opened, err)
	}
	open, _ := bf.st.BillingProblems(false)
	for _, p := range open {
		if p.AccountID == ops.ID {
			t.Errorf("a problem was opened for ops: %+v", p)
		}
	}

	// Another account's problems still open.
	other := testPersonalSub("sub_other", "cus_other", bf.acct.Sqid, "active", nil)
	bf.put(other)
	if err := bf.srv.syncSubscription(ctx, "sub_other", billingNow); err != nil {
		t.Fatal(err)
	}
	if reasons, _ := bf.st.OpenBillingProblemReasons(bf.acct.ID); !slices.Contains(reasons, problemUnknownCustomer) {
		t.Fatalf("another account's unknown-customer problem = %v", reasons)
	}
}

func TestPlanExemptHouseDoorRefuses(t *testing.T) {
	bf := newBillingFixture(t)
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-house-exempt")
	status, out := postJSON(t, billingHouseURL(bf.consoleFixture), map[string]any{"account": opsSqid, "on": true, "note": "ours"}, op)
	if status != http.StatusConflict || out["error"] != planCopyExempt {
		t.Fatalf("house for ops = %d %v, want 409 %q", status, out, planCopyExempt)
	}
	if house, err := bf.st.BillingHouse(OpsAccountID); err != nil || house {
		t.Fatalf("ops marked as a house account: %v %v", house, err)
	}
}
