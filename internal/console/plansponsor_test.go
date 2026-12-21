package console

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/ratelimit"
)

// Accounts that existed when plans went on are sponsored with no limits
// (Paul, 2026-10-31): sponsor_accounts_before in the catalog, settled at
// the console's start before it serves (SettleLaunchSponsorship).

// sponsorCatalog is the example catalog with sponsor_accounts_before set
// to cutoff, in whole seconds.
func sponsorCatalog(t *testing.T, cutoff time.Time) *plans.Catalog {
	t.Helper()
	b, err := os.ReadFile(exampleCatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Replace(string(b), `"default_plan": "free",`,
		`"default_plan": "free", "sponsor_accounts_before": "`+cutoff.UTC().Format(time.RFC3339)+`",`, 1)
	c, err := plans.ParseCatalog([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// sponsorCutoffAt is the cutoff most tests use: an hour before planNow.
// planAccount's accounts (created 2023) and the fixture's ops account
// (created when the test starts, 2026) are before it.
var sponsorCutoffAt = planNow.Add(-time.Hour)

// newPlanAccount is planAccount created at created.
func newPlanAccount(t *testing.T, fx *consoleFixture, id int64, created time.Time) *Account {
	t.Helper()
	sqid := domains.Sqid(id)
	if err := fx.st.CreateAccount(id, sqid, "acct", "owner"+sqid+"@example.com", created); err != nil {
		t.Fatal(err)
	}
	acct, err := fx.st.AccountBySqid(sqid)
	if err != nil || acct == nil {
		t.Fatalf("account %s: %v", sqid, err)
	}
	return acct
}

func markDeleted(t *testing.T, fx *consoleFixture, acct *Account) {
	t.Helper()
	if _, err := fx.st.db.Exec(`UPDATE accounts SET deleted_at = ? WHERE id = ?`, planNow.Unix(), acct.ID); err != nil {
		t.Fatal(err)
	}
}

func TestSponsorUnlimitedOverflowsNothing(t *testing.T) {
	l := sponsorUnlimited()
	// Every count and size: the grace levels (limit*4, 2*limit) and the
	// mail pause (2*limit) stay in range.
	for c, v := range map[capID]int64{
		capRunningThings: int64(l.RunningThings), capAwakeHours: int64(l.AwakeHoursMonth),
		capBandwidth: l.BandwidthBytesMonth, capStorage: l.StorageBytes, capEmail: int64(l.EmailPerDay),
	} {
		if v <= 0 || v > math.MaxInt64/4 {
			t.Errorf("%s = %d, outside (0, MaxInt64/4]", c, v)
		}
		if got := levelOf(c, 1<<40, v); got != levelOK {
			t.Errorf("%s: level at a large real usage = %v", c, got)
		}
		if got := levelOf(c, v+1, v); got != levelOver {
			t.Errorf("%s: level just over the limit = %v (an overflow reads as under)", c, got)
		}
	}
	for name, v := range map[string]int64{"sidecars_per_app": int64(l.SidecarsPerApp), "disk_bytes": l.DiskBytes} {
		if v <= 0 || v > math.MaxInt64/4 {
			t.Errorf("%s = %d, outside (0, MaxInt64/4]", name, v)
		}
	}
	if at := planMailPauseAt(&l, plans.Limits{}); at != 2*int64(l.EmailPerDay) || at <= 0 {
		t.Errorf("mail pause at %d, want 2 x %d", at, l.EmailPerDay)
	}
	// The box turns idle_seconds into a duration (internal/host planIdleFor).
	if d := time.Duration(l.IdleSeconds) * time.Second; d <= 0 || d/time.Second != time.Duration(l.IdleSeconds) {
		t.Errorf("idle_seconds %d overflows a duration: %v", l.IdleSeconds, d)
	}
	if d := time.Duration(l.HistoryDays) * 24 * time.Hour; d <= 0 || d/(24*time.Hour) != time.Duration(l.HistoryDays) {
		t.Errorf("history_days %d overflows a duration: %v", l.HistoryDays, d)
	}
	if l.MinScheduleSeconds != 1 || l.MemoryTier != plans.MemoryDefault ||
		!l.StorageSelfServe || !l.CustomDomains || !l.Fleets {
		t.Errorf("schedule, tier or switches not the most generous: %+v", l)
	}
	for name, v := range map[string]int{"rate_client_share": l.RateClientShare, "rate_per_second": l.RatePerSecond, "rate_burst": l.RateBurst} {
		if v != ratelimit.MaxValue {
			t.Errorf("%s = %d, want ratelimit.MaxValue %d", name, v, ratelimit.MaxValue)
		}
	}
	// A plan carrying exactly these limits is one the catalog accepts.
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plans.ParseCatalog([]byte(`{"version": "v", "default_plan": "all", "plans": {"all": {"paid": false, "limits": ` + string(raw) + `}}}`)); err != nil {
		t.Errorf("the catalog refuses the unlimited limits: %v", err)
	}
	// Merged over every plan of the example catalog, nothing is held back.
	cat := examplePlanCatalog(t)
	for name, p := range cat.Plans {
		got, err := cat.Effective(name, nil, &l)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want := l
		// A rate field the plan leaves at zero has no ceiling at all, which
		// is more generous still (generousRate).
		if p.Limits.RateClientShare == 0 {
			want.RateClientShare = got.RateClientShare
		}
		if p.Limits.RatePerSecond == 0 {
			want.RatePerSecond = got.RatePerSecond
		}
		if p.Limits.RateBurst == 0 {
			want.RateBurst = got.RateBurst
		}
		// Zero also means no limit for hourly email and media minutes.
		if p.Limits.EmailPerHour == 0 {
			want.EmailPerHour = 0
		}
		if p.Limits.MediaMinutesMonth == 0 {
			want.MediaMinutesMonth = 0
		}
		if got != want {
			t.Errorf("%s: effective %+v, want %+v", name, got, want)
		}
	}
}

// TestSettleLaunchSponsorship: the start sponsors every account created
// before the cutoff with no plan row, and nothing else; from the first
// read on, such an account's limits are the sponsored ones, never the
// default plan's; the first limits pass publishes them; a second start
// changes nothing.
func TestSettleLaunchSponsorship(t *testing.T) {
	fx := newConsoleFixture(t)
	cat := sponsorCatalog(t, sponsorCutoffAt)
	ctx := context.Background()
	old := planAccount(t, fx, 501)
	assigned := planAccount(t, fx, 502)
	if _, err := fx.st.SetAccountPlan(assigned.ID, "personal", nil, PlanSourceOperator, nil, "upgraded", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	assignedRow, _ := fx.st.AccountPlan(assigned.ID)
	gone := planAccount(t, fx, 503)
	markDeleted(t, fx, gone)
	fresh := newPlanAccount(t, fx, 504, sponsorCutoffAt) // at the cutoff: not before it
	ops := opsPlanAccount(t, fx, "paul@example.com")
	if !ops.CreatedAt.Before(sponsorCutoffAt) || !fx.st.planExempt(ops.ID) {
		t.Fatalf("fixture: ops created %v, exempt %v", ops.CreatedAt, fx.st.planExempt(ops.ID))
	}

	n, err := SettleLaunchSponsorship(fx.st, cat, planNow)
	if err != nil || n != 1 {
		t.Fatalf("settle = %d, %v; want 1 account", n, err)
	}
	row, err := fx.st.AccountPlan(old.ID)
	if err != nil || row == nil {
		t.Fatalf("old account row: %+v, %v", row, err)
	}
	unlimited := sponsorUnlimited()
	if row.Plan != "free" || row.Source != PlanSourceSponsored || row.Reason != planSponsorReason ||
		row.UpdatedBy != planDefaultActor || row.Revision != 1 || row.Sponsored == nil || *row.Sponsored != unlimited {
		t.Fatalf("old account row = %+v", row)
	}
	if got, _ := fx.st.AccountPlan(assigned.ID); got == nil || got.Revision != assignedRow.Revision || got.Source != PlanSourceOperator {
		t.Fatalf("an account with a plan of its own changed: %+v, was %+v", got, assignedRow)
	}
	for name, a := range map[string]*Account{"created at the cutoff": fresh, "deleted": gone, "ops": ops} {
		if got, _ := fx.st.AccountPlan(a.ID); got != nil {
			t.Fatalf("%s got a row: %+v", name, got)
		}
	}

	// The server the start then builds sees the sponsorship on its first
	// read: the old account never meets the free plan's caps.
	fx.srv.cfg.PlanCatalog = cat
	if l, err := fx.srv.EffectiveLimits(old); err != nil || l == nil || l.RunningThings != unlimited.RunningThings {
		t.Fatalf("old account's effective limits = %+v, %v", l, err)
	}
	for i := range 5 {
		capsApp(t, fx, old, fmt.Sprintf("app%d", i))
	}
	if err := fx.srv.checkRunningThings(ctx, old, addsApp("another")); err != nil {
		t.Fatalf("running-things check past the free plan's 3: %v", err)
	}
	fx.srv.planLimitsPass(ctx, planNow)
	rec, _ := readLimits(t, fx, old.Sqid)
	if rec == nil || rec.Source != PlanSourceSponsored || rec.Revision != row.Revision ||
		rec.Limits.RunningThings != unlimited.RunningThings || rec.Limits.IdleSeconds != unlimited.IdleSeconds {
		t.Fatalf("old account's record = %+v", rec)
	}
	if got, _ := fx.st.AccountPlan(fresh.ID); got == nil || got.Source != PlanSourceDefault {
		t.Fatalf("the account created at the cutoff after the pass = %+v, want the default plan", got)
	}

	// A second start sponsors nothing and rewrites nothing.
	if n, err := SettleLaunchSponsorship(fx.st, cat, planNow.Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("second settle = %d, %v", n, err)
	}
	if again, _ := fx.st.AccountPlan(old.ID); again == nil || again.Revision != row.Revision {
		t.Fatalf("the second start rewrote the sponsored row: %+v, was %+v", again, row)
	}
}

func TestSettleLaunchSponsorshipNothingToDo(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	for name, cat := range map[string]*plans.Catalog{"no catalog": nil, "no cutoff": examplePlanCatalog(t)} {
		if n, err := SettleLaunchSponsorship(fx.st, cat, planNow); err != nil || n != 0 {
			t.Fatalf("%s: %d, %v", name, n, err)
		}
	}
	if row, _ := fx.st.AccountPlan(acct.ID); row != nil {
		t.Fatalf("row written: %+v", row)
	}
}

// A cutoff after the start would let an account be created before it
// while the console serves; it is refused and nothing is written.
func TestSettleLaunchSponsorshipRefusesAFutureCutoff(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	_, err := SettleLaunchSponsorship(fx.st, sponsorCatalog(t, planNow.Add(time.Second)), planNow)
	if err == nil || !strings.Contains(err.Error(), "after the console's start") {
		t.Fatalf("future cutoff = %v, want a refusal", err)
	}
	if row, _ := fx.st.AccountPlan(acct.ID); row != nil {
		t.Fatalf("row written: %+v", row)
	}
	// The cutoff at the start itself is fine.
	if n, err := SettleLaunchSponsorship(fx.st, sponsorCatalog(t, planNow), planNow); err != nil || n != 1 {
		t.Fatalf("cutoff at the start = %d, %v", n, err)
	}
}

// failPlanWrite makes the store refuse every plan row write for accountID
// (a disk-full INSERT, say) until the returned func is called.
func failPlanWrite(t *testing.T, fx *consoleFixture, accountID int64) func() {
	t.Helper()
	name := fmt.Sprintf("fail_plan_%d", accountID)
	if _, err := fx.st.db.Exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON account_plans
 WHEN NEW.account_id = %d BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`, name, accountID)); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := fx.st.db.Exec(`DROP TRIGGER ` + name); err != nil {
			t.Fatal(err)
		}
	}
}

// One transaction: a failed write leaves no account sponsored, and the
// next start writes them all.
func TestSettleLaunchSponsorshipIsOneTransaction(t *testing.T) {
	fx := newConsoleFixture(t)
	cat := sponsorCatalog(t, sponsorCutoffAt)
	first := planAccount(t, fx, 501)
	stuck := planAccount(t, fx, 502)
	heal := failPlanWrite(t, fx, stuck.ID)
	if _, err := SettleLaunchSponsorship(fx.st, cat, planNow); err == nil {
		t.Fatal("settled with a write failing")
	}
	for _, a := range []*Account{first, stuck} {
		if row, _ := fx.st.AccountPlan(a.ID); row != nil {
			t.Fatalf("%s has a row after a failed settlement: %+v", a.Sqid, row)
		}
	}
	heal()
	if n, err := SettleLaunchSponsorship(fx.st, cat, planNow); err != nil || n != 2 {
		t.Fatalf("retry = %d, %v; want 2", n, err)
	}
}

// The settlement and the insert rule pass the host-claim store's SQL gate.
func TestLaunchSponsorshipUnderTheGate(t *testing.T) {
	s := openGatedStore(t)
	if err := s.CreateAccount(501, domains.Sqid(501), "acct", "owner@example.com", time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	if n, err := SettleLaunchSponsorship(s, sponsorCatalog(t, sponsorCutoffAt), planNow); err != nil || n != 1 {
		t.Fatalf("under the gate = %d, %v", n, err)
	}
	// And an insert under the gate applies the rule.
	if _, err := s.EnsureAccount(502, domains.Sqid(502), "late", time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	if row, err := s.AccountPlan(502); err != nil || row == nil || row.Source != PlanSourceSponsored {
		t.Fatalf("inserted under the gate = %+v, %v", row, err)
	}
}

// sponsorFixtureAccount sponsors the fixture's own account (ops, governed)
// as the start would.
func sponsorFixtureAccount(t *testing.T, fx *consoleFixture) {
	t.Helper()
	governOps(fx) // the fixture account is ops
	cat := sponsorCatalog(t, time.Now().Add(time.Hour))
	if _, err := SettleLaunchSponsorship(fx.st, cat, time.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.PlanCatalog = cat
	if sp, err := fx.srv.planSponsored(&Account{ID: OpsAccountID}); err != nil || !sp {
		t.Fatalf("fixture account sponsored = %v, %v", sp, err)
	}
}

// Paul, 2026-10-31: a sponsored account is exempt from the daemon and
// always-on refusals on shared boxes.
func TestSponsoredAccountShipsADaemon(t *testing.T) {
	fx, token := daemonFixture(t, "code-sponsor-daemon")
	sponsorFixtureAccount(t, fx)
	if status, out := shipDaemon(t, fx, token, "dmn00010"); status != http.StatusCreated {
		t.Fatalf("daemon ship on a sponsored account = %d %v", status, out)
	}
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	for name, err := range map[string]error{
		"version":   fx.srv.checkDaemonVersion(context.Background(), acct, "relayapp", "dmn00010"),
		"always on": fx.srv.checkAlwaysOnCreate(acct, "relayapp"),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if guard, err := fx.srv.rollbackDaemonGuard(context.Background(), acct, "relayapp", "edge"); err != nil || guard != nil {
		t.Errorf("rollback guard = %v, %v; want none", guard != nil, err)
	}
}

func TestSponsoredAccountSidecarsMayStayAwake(t *testing.T) {
	fx, token := instanceFixture(t, "code-sponsor-alwayson")
	enableSidecars(t, fx, "titogo", titoSidecarManifest())
	sponsorFixtureAccount(t, fx)
	status, _, out := rawReq(t, http.MethodPut, sidecarEnableURL(fx, "bab", "titogo"), token, `{"hibernate":false}`)
	if status != http.StatusOK {
		t.Fatalf("hibernate:false on a sponsored account = %d %s", status, out)
	}
	if h := sidecarHibernate(t, fx); h == nil || *h {
		t.Fatalf("hibernate = %v, want false", h)
	}
}

// An account on the default plan is still refused (the control).
func TestDefaultPlanAccountStillRefusedADaemon(t *testing.T) {
	fx, token := daemonFixture(t, "code-sponsor-daemon-control")
	governOps(fx)
	fx.srv.cfg.PlanCatalog = sponsorCatalog(t, sponsorCutoffAt)
	if _, err := fx.st.EnsureDefaultPlans("free", planNow); err != nil {
		t.Fatal(err)
	}
	if status, out := shipDaemon(t, fx, token, "dmn00011"); status != http.StatusConflict || out["code"] != "cap" {
		t.Fatalf("daemon ship on the default plan = %d %v, want 409 cap", status, out)
	}
}

// The billing page writes the sponsorship's figure as "Unlimited".
func TestBillingShowsTheSponsorshipAsUnlimited(t *testing.T) {
	sponsored := sponsorUnlimited()
	l, err := sponsorCatalog(t, sponsorCutoffAt).Effective("free", nil, &sponsored)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, inc := range planIncludes(l, 0) {
		got = append(got, inc.Text)
	}
	want := []string{"Unlimited apps", "Unlimited disk per app", "Unlimited PDFs a month", "Custom domains"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("includes = %q, want %q", got, want)
	}
	// A plan with a media limit (Free's 30) shows the sponsorship's as
	// Unlimited; one with none (the example catalog) has nothing to show.
	ml, err := mediaSponsorCatalog(t, sponsorCutoffAt).Effective("free", nil, &sponsored)
	if err != nil {
		t.Fatal(err)
	}
	if inc := planIncludes(ml, 0); !slices.ContainsFunc(inc, func(i billingInclude) bool { return i.Text == "Unlimited media minutes a month" }) {
		t.Fatalf("media includes = %+v", inc)
	}
	if u := useOfLimit(map[capID]int64{capRunningThings: 4}, capRunningThings, int64(l.RunningThings)); u == nil || u.Text != "You use 4" {
		t.Fatalf("use = %+v", u)
	}
	if u := useOfLimit(map[capID]int64{capStorage: 1 << 30}, capStorage, l.StorageBytes); u == nil || u.Text != "You use 1 GB" {
		t.Fatalf("storage use = %+v", u)
	}
	// An ordinary limit is unchanged.
	if u := useOfLimit(map[capID]int64{capRunningThings: 2}, capRunningThings, 3); u == nil || u.Text != "2 of 3 used" {
		t.Fatalf("ordinary use = %+v", u)
	}
}

// assertSponsorInvariant checks THE INVARIANT (plansponsor.go) on st with
// the rule for cutoff recorded: no live, non-exempt account created before
// the cutoff is without a plan row.
func assertSponsorInvariant(t *testing.T, st *Store, cutoff time.Time) {
	t.Helper()
	rows, err := st.db.Query(`SELECT sqid FROM accounts WHERE deleted_at = 0 AND id != ? AND created_at < ?
 AND id NOT IN (SELECT account_id FROM account_plans)`, st.planExemptID, cutoff.Unix())
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var sqid string
		if err := rows.Scan(&sqid); err != nil {
			t.Fatal(err)
		}
		t.Errorf("account %s was created before the cutoff and is visible without a plan row", sqid)
	}
}

func assertSponsoredRow(t *testing.T, st *Store, id int64) {
	t.Helper()
	row, err := st.AccountPlan(id)
	if err != nil || row == nil || row.Source != PlanSourceSponsored || row.Reason != planSponsorReason ||
		row.Sponsored == nil || *row.Sponsored != sponsorUnlimited() {
		t.Fatalf("account %d row = %+v, %v; want the launch sponsorship", id, row, err)
	}
}

// Astra R2 finding 1: a CLI mint captures a creation time before the
// cutoff but publishes its manifest after the start's settlement. Whoever
// materializes it (the server the start then builds, or `console member`'s
// MaterializeAccounts) inserts it with its sponsored row in the same
// commit; the limits pass then gives it no default row; and a later start
// keeps it.
func TestLateManifestIsSponsoredWhereverItIsMaterialized(t *testing.T) {
	fx := newConsoleFixture(t)
	cat := sponsorCatalog(t, sponsorCutoffAt)
	ctx := context.Background()
	if _, err := SettleLaunchSponsorship(fx.st, cat, planNow); err != nil {
		t.Fatal(err)
	}
	assertSponsorInvariant(t, fx.st, sponsorCutoffAt)
	early := sponsorCutoffAt.Add(-time.Minute)

	// Published after the settlement, materialized by a server built on
	// the same store, as serve() builds one.
	if err := WriteAccountManifest(ctx, fx.rel, 601, domains.Sqid(601), "late one", early); err != nil {
		t.Fatal(err)
	}
	cfg := fx.srv.cfg
	cfg.PlanCatalog = cat
	srv, err := NewServer(cfg, fx.st)
	if err != nil {
		t.Fatal(err)
	}
	assertSponsoredRow(t, fx.st, 601)
	assertSponsorInvariant(t, fx.st, sponsorCutoffAt)

	// Published later still, materialized as `console member` does.
	if err := WriteAccountManifest(ctx, fx.rel, 602, domains.Sqid(602), "late two", early); err != nil {
		t.Fatal(err)
	}
	if _, err := MaterializeAccounts(ctx, fx.rel, fx.st); err != nil {
		t.Fatal(err)
	}
	assertSponsoredRow(t, fx.st, 602)
	assertSponsorInvariant(t, fx.st, sponsorCutoffAt)

	// The limits pass gives neither a default row, and publishes both.
	srv.planLimitsPass(ctx, planNow)
	for _, id := range []int64{601, 602} {
		assertSponsoredRow(t, fx.st, id)
		if rec, _ := readLimits(t, fx, domains.Sqid(id)); rec == nil || rec.Source != PlanSourceSponsored {
			t.Fatalf("account %d record = %+v", id, rec)
		}
	}
	// A restart: nothing changes, and the rule is still recorded.
	if n, err := SettleLaunchSponsorship(fx.st, cat, planNow.Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("restart settle = %d, %v", n, err)
	}
	if r, err := launchRuleOn(fx.st.db); err != nil || r == nil || r.cutoff != sponsorCutoffAt.Unix() {
		t.Fatalf("rule after restart = %+v, %v", r, err)
	}
	// An account minted after the cutoff gets nothing from the rule.
	if err := WriteAccountManifest(ctx, fx.rel, 603, domains.Sqid(603), "new", planNow); err != nil {
		t.Fatal(err)
	}
	if _, err := MaterializeAccounts(ctx, fx.rel, fx.st); err != nil {
		t.Fatal(err)
	}
	if row, _ := fx.st.AccountPlan(603); row != nil {
		t.Fatalf("an account after the cutoff got %+v at insert", row)
	}
}

// A start with plans off clears the rule, so an account materialized
// while plans are off gets no row; the next start with the cutoff
// sponsors it before it serves.
func TestRestartWithPlansOffThenOn(t *testing.T) {
	fx := newConsoleFixture(t)
	cat := sponsorCatalog(t, sponsorCutoffAt)
	ctx := context.Background()
	if _, err := SettleLaunchSponsorship(fx.st, cat, planNow); err != nil {
		t.Fatal(err)
	}
	if _, err := SettleLaunchSponsorship(fx.st, nil, planNow); err != nil { // plans off
		t.Fatal(err)
	}
	if r, err := launchRuleOn(fx.st.db); err != nil || r != nil {
		t.Fatalf("rule with plans off = %+v, %v; want none", r, err)
	}
	if err := WriteAccountManifest(ctx, fx.rel, 601, domains.Sqid(601), "while off", sponsorCutoffAt.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := MaterializeAccounts(ctx, fx.rel, fx.st); err != nil {
		t.Fatal(err)
	}
	if row, _ := fx.st.AccountPlan(601); row != nil {
		t.Fatalf("plans off, but the insert wrote %+v", row)
	}
	if n, err := SettleLaunchSponsorship(fx.st, cat, planNow); err != nil || n != 1 {
		t.Fatalf("plans back on = %d, %v", n, err)
	}
	assertSponsoredRow(t, fx.st, 601)
	assertSponsorInvariant(t, fx.st, sponsorCutoffAt)
	// A refused start clears the rule too.
	if _, err := SettleLaunchSponsorship(fx.st, sponsorCatalog(t, planNow.Add(time.Hour)), planNow); err == nil {
		t.Fatal("future cutoff settled")
	}
	if r, _ := launchRuleOn(fx.st.db); r != nil {
		t.Fatalf("rule after a refused start = %+v", r)
	}
}

// The console's own mint applies the rule in CreateAccount's commit, and
// an insert whose sponsored row cannot be written leaves no account
// behind: the two are one commit.
func TestAccountInsertAndItsSponsorshipAreOneCommit(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := SettleLaunchSponsorship(fx.st, sponsorCatalog(t, sponsorCutoffAt), planNow); err != nil {
		t.Fatal(err)
	}
	minted := newPlanAccount(t, fx, 601, sponsorCutoffAt.Add(-time.Second))
	assertSponsoredRow(t, fx.st, minted.ID)
	if after := newPlanAccount(t, fx, 602, sponsorCutoffAt); after != nil {
		if row, _ := fx.st.AccountPlan(after.ID); row != nil {
			t.Fatalf("an account at the cutoff got %+v at insert", row)
		}
	}

	heal := failPlanWrite(t, fx, 603)
	if _, err := fx.st.EnsureAccount(603, domains.Sqid(603), "x", sponsorCutoffAt.Add(-time.Hour)); err == nil {
		t.Fatal("materialized with its sponsored row failing")
	}
	if err := fx.st.CreateAccount(603, domains.Sqid(603), "x", "owner@example.com", sponsorCutoffAt.Add(-time.Hour)); err == nil {
		t.Fatal("minted with its sponsored row failing")
	}
	if a, _, _ := fx.st.AccountAnyBySqid(domains.Sqid(603)); a != nil {
		t.Fatalf("the account is visible without its row: %+v", a)
	}
	heal()
	if _, err := fx.st.EnsureAccount(603, domains.Sqid(603), "x", sponsorCutoffAt.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	assertSponsoredRow(t, fx.st, 603)
	assertSponsorInvariant(t, fx.st, sponsorCutoffAt)
}

func TestLaunchSponsorshipCarriesEmailPerHour(t *testing.T) {
	fx := newConsoleFixture(t)
	cat := draftFreeStorageCatalog(t)
	fx.srv.cfg.PlanCatalog = cat
	newlySponsored := planAccount(t, fx, 501)
	existing := planAccount(t, fx, 502)
	free := newPlanAccount(t, fx, 503, cat.SponsorCutoff())
	operator := planAccount(t, fx, 504)
	billing := planAccount(t, fx, 505)
	edited := planAccount(t, fx, 506)

	old := sponsorUnlimited()
	old.EmailPerHour = 0 // omitted from the original launch rows
	putPlanRow(t, fx.st, existing.ID, PlanSourceSponsored, old, planSponsorReason, planDefaultActor)
	putPlanRow(t, fx.st, operator.ID, PlanSourceSponsored, old, "custom", "ops@example.com")
	putPlanRow(t, fx.st, billing.ID, PlanSourceBilling, old, planSponsorReason, planDefaultActor)
	custom := old
	custom.EmailPerHour = 12
	putPlanRow(t, fx.st, edited.ID, PlanSourceSponsored, custom, planSponsorReason, planDefaultActor)
	before := planRowsNow(t, fx.st)

	if _, err := SettleLaunchSponsorship(fx.st, cat, planNow); err != nil {
		t.Fatal(err)
	}
	for acct, want := range map[*Account]int{
		newlySponsored: sponsorMost, existing: sponsorMost, free: 5,
		operator: 5, billing: 5, edited: 12,
	} {
		l, err := fx.srv.EffectiveLimits(acct)
		if err != nil || l == nil || l.EmailPerHour != want {
			t.Errorf("account %d: limits %+v, %v, want %d emails per hour", acct.ID, l, err, want)
		}
	}
	after := planRowsNow(t, fx.st)
	if after[existing.ID].revision != before[existing.ID].revision+1 {
		t.Error("migration did not bump the launch row's revision for publication")
	}
	for _, acct := range []*Account{operator, billing, edited} {
		if after[acct.ID] != before[acct.ID] {
			t.Errorf("rewrote account %d", acct.ID)
		}
	}
	if _, err := SettleLaunchSponsorship(fx.st, cat, planNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if planRowsNow(t, fx.st)[existing.ID] != after[existing.ID] {
		t.Error("second start rewrote the migrated row")
	}
}
