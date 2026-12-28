package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/plans"
)

// The media allowance (spec §7.3): media_minutes_month, handled as
// pdf_renders_month is. The figures are mediajobs' charges: a done job
// w × source_ms, any other settled job w × charged_ms, w in tenths (video
// 10, audio 1), counted in the UTC month the job ended.

// mediaCatalogFixture is plans' media fixture: the example catalog with
// Free 30, Personal 600, Community 1,200 and Business 12,000 media
// minutes, and a media pack of 1,000 on every paid plan. mediaBookFixture
// prices it (USD 1200 / EUR 1000 / GBP 900 cents, provisional).
const (
	mediaCatalogFixture = "../plans/testdata/media-catalog.json"
	mediaBookFixture    = "../plans/testdata/media-pricebook.json"
)

func mediaPlanCatalog(t *testing.T) *plans.Catalog {
	t.Helper()
	c, err := plans.LoadCatalog(mediaCatalogFixture)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// mediaLimitCatalog is the example catalog (no media pack) with every
// plan's media_minutes_month at limit.
func mediaLimitCatalog(t *testing.T, limit int) *plans.Catalog {
	t.Helper()
	cat := examplePlanCatalog(t)
	for name, p := range cat.Plans {
		p.Limits.MediaMinutesMonth = limit
		cat.Plans[name] = p
	}
	return cat
}

// chargeMedia writes a settled media_jobs row for account that ended at
// ended: a done row charged w × sourceMS, any other w × chargedMS.
func chargeMedia(t *testing.T, st *Store, account, id, state, preset string, sourceMS, chargedMS int64, ended time.Time) {
	t.Helper()
	if _, err := st.db.Exec(`INSERT INTO media_jobs
		(account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at,
		 execution_id, settled, source_ms, charged_ms, ended_at)
		VALUES (?, 'shop', 'inc', ?, 'uploads/a.mov', 'e', 1, ?, 'short', 'b', ?, ?, 'x', 1, ?, ?, ?)`,
		account, id, preset, state, ended.Add(-time.Hour).UnixMilli(), sourceMS, chargedMS, ended.UnixMilli()); err != nil {
		t.Fatal(err)
	}
}

const videoMinute = int64(60_000)

func TestMediaAllowance(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	ctx := t.Context()
	allowance := func(sqid string) int64 {
		t.Helper()
		n, err := fx.srv.mediaAllowance(ctx, sqid)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	fx.srv.cfg.PlanCatalog = mediaLimitCatalog(t, 600)
	if got := allowance(acct.Sqid); got != 600 {
		t.Errorf("limit 600: %d", got)
	}
	if got := allowance(fx.sqid); got != 0 {
		t.Errorf("exempt ops account: %d, want 0 (no limit)", got)
	}
	fx.srv.cfg.PlanCatalog = mediaLimitCatalog(t, 0)
	if got := allowance(acct.Sqid); got != 0 {
		t.Errorf("zero limit: %d", got)
	}

	// The fixture's plan values, a pack on top, and a sponsored account.
	fx.srv.cfg.PlanCatalog = mediaPlanCatalog(t)
	if got := allowance(acct.Sqid); got != 30 {
		t.Errorf("free: %d, want 30", got)
	}
	if _, err := fx.st.SetAccountPlan(acct.ID, "personal", map[string]int{"media": 2}, PlanSourceOperator, nil, "test", "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := allowance(acct.Sqid); got != 2600 {
		t.Errorf("personal with two media packs: %d, want 2600", got)
	}
	sponsored := sponsorUnlimited()
	if _, err := fx.st.SetAccountPlan(acct.ID, "free", nil, PlanSourceSponsored, &sponsored, "test", "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := allowance(acct.Sqid); got != 0 {
		t.Errorf("sponsored: %d, want 0 (no limit)", got)
	}
	if got := sponsorUnlimited().MediaMinutesMonth; got != sponsorMost {
		t.Errorf("sponsored media limit = %d", got)
	}

	// No catalog: the deployment's one figure.
	fx.srv.cfg.PlanCatalog = nil
	fx.srv.cfg.MediaLimits.AccountMinutes = 45
	if got := allowance(acct.Sqid); got != 45 {
		t.Errorf("no catalog, account_minutes=45: %d", got)
	}
	if got := allowance(fx.sqid); got != 0 {
		t.Errorf("exempt ops account with no catalog: %d", got)
	}
}

func TestMediaCapLevels(t *testing.T) {
	for used, want := range map[int64]capLevel{0: levelOK, 479: levelOK, 480: levelWarn, 600: levelWarn, 601: levelOver,
		1199: levelOver, 1200: levelCeiling, 5000: levelCeiling} {
		if got := levelOf(capMedia, used, 600); got != want {
			t.Errorf("used %d of 600: %s, want %s", used, got, want)
		}
	}
	// A local December clock is still November in UTC.
	now := time.Date(2026, 12, 1, 0, 30, 0, 0, time.FixedZone("east", 3600))
	if got := capPeriod(capMedia, now); got != "2026-11" {
		t.Errorf("period = %s", got)
	}
	if got, end := graceEnd(capMedia, now), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC); !got.Equal(end) {
		t.Errorf("grace end = %s", got)
	}
	if !hasCeiling(capMedia) || leftoverCap(capMedia) {
		t.Error("media is a monthly cap with a ceiling")
	}
	for i, c := range capOrder {
		if c == capPDF && (i+1 >= len(capOrder) || capOrder[i+1] != capMedia) {
			t.Errorf("capOrder %v: media does not follow PDFs", capOrder)
		}
	}
}

func TestMeasureCapsMedia(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	ctx := t.Context()
	today := time.Now().UTC()
	month := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	next := month.AddDate(0, 1, 0)
	// The next month locally is still this month in UTC.
	now := time.Date(next.Year(), next.Month(), 1, 0, 30, 0, 0, time.FixedZone("east", 3600))

	// This month: a 10-minute video done, and an audio job that failed
	// after 6 minutes of engine time (0.6 allowance minutes). 10.6 rounds
	// up to 11.
	chargeMedia(t, fx.st, acct.Sqid, "v10", "done", media.PresetVideo720p, 10*videoMinute, 99*videoMinute, month)
	chargeMedia(t, fx.st, acct.Sqid, "a6", "failed", media.PresetAudioAAC, 99*videoMinute, 6*videoMinute, now)
	// Not this month's: ended a second before it, or after midnight on
	// its last day (Review Focus 4: charged in the month it ended).
	chargeMedia(t, fx.st, acct.Sqid, "before", "done", media.PresetVideo720p, 7*videoMinute, 0, month.Add(-time.Second))
	chargeMedia(t, fx.st, acct.Sqid, "after", "done", media.PresetVideo720p, 5*videoMinute, 0, next.Add(30*time.Second))
	// Another account's job, and a running job's reservation, are not
	// charged to this one.
	chargeMedia(t, fx.st, fx.sqid, "other", "done", media.PresetVideo720p, 40*videoMinute, 0, month)
	if _, err := fx.st.db.Exec(`INSERT INTO media_jobs (account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket,
		state, submitted_at, execution_id, granted_s, deadline_s, task_stopped) VALUES (?, 'shop', 'inc', 'run', 'k', 'e', 1,
		'video-720p', 'short', 'b', 'running', ?, 'x', 600, 900, 0)`, acct.Sqid, month.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	l := &plans.Limits{MediaMinutesMonth: 600}
	got, errs := fx.srv.measureCaps(ctx, acct, l, now)
	if len(errs) != 0 || got[capMedia] != (capMeasure{Used: 11, Limit: 600}) {
		t.Fatalf("measure = %v, %v", got, errs)
	}
	// The door's own figure agrees.
	if n, err := fx.srv.media.ChargedMinutes(ctx, acct.Sqid, pdfMonthStart(now)); err != nil || n != 11 {
		t.Fatalf("door figure = %d, %v", n, err)
	}
	// Into the next month, only the job that ended there.
	got, _ = fx.srv.measureCaps(ctx, acct, l, next.Add(time.Minute))
	if got[capMedia] != (capMeasure{Used: 5, Limit: 600}) {
		t.Fatalf("next month = %v", got[capMedia])
	}
	got, errs = fx.srv.measureCaps(ctx, acct, &plans.Limits{}, now)
	if len(got) != 0 || len(errs) != 0 {
		t.Fatalf("zero limit = %v, %v", got, errs)
	}

	// The grace pass stores the row, at the level levelOf gives.
	fx.srv.cfg.PlanCatalog = mediaLimitCatalog(t, 12)
	if err := fx.srv.planGraceAccount(ctx, acct, now); err != nil {
		t.Fatal(err)
	}
	rows, err := fx.st.CapStates(acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	var row *capState
	for i := range rows {
		if rows[i].Cap == capMedia {
			row = &rows[i]
		}
	}
	if row == nil || row.Used != 11 || row.Limit != 12 || row.Level != levelWarn || row.Period != capPeriod(capMedia, now) {
		t.Fatalf("media row = %+v", row)
	}

	if _, err := fx.st.db.Exec(`DROP TABLE media_jobs`); err != nil {
		t.Fatal(err)
	}
	got, errs = fx.srv.measureCaps(ctx, acct, l, now)
	if _, ok := got[capMedia]; ok || errs[capMedia] == nil {
		t.Fatalf("failed measure = %v, %v", got, errs)
	}
}

func TestMediaCapNotices(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	now := time.Now().UTC()
	date := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC).Format("2 January 2006")
	for _, tc := range []struct {
		used, limit int64
		banner, cli string
	}{
		{9600, 12000,
			"This account has used 9,600 of 12,000 media minutes this month. If it goes over, nothing changes during the grace period.",
			"this account has used 9,600 of 12,000 media minutes this month"},
		{601, 600,
			"This account is over its media allowance: 601 of 600 media minutes this month. At twice the allowance, new conversions are refused until " + date + ". Buy a media pack or move to a larger plan for more.",
			"this account is over its media allowance: 601 of 600 media minutes this month. at twice the allowance, new conversions are refused until " + date + ". buy a media pack or move to a larger plan for more"},
		{1200, 600,
			"This account has used twice its media allowance this month. New conversions are refused until the 1st of the UTC month, or until it buys a media pack or moves to a larger plan.",
			"this account has used twice its media allowance this month. new conversions are refused until the 1st of the UTC month, or until it buys a media pack or moves to a larger plan"},
	} {
		t.Run(fmt.Sprint(tc.used), func(t *testing.T) {
			fx.srv.cfg.PlanCatalog = mediaLimitCatalog(t, int(tc.limit))
			st := evaluateCap(nil, capMedia, tc.used, tc.limit, now)
			st.AccountID = acct.ID
			if err := fx.st.PutCapState(st); err != nil {
				t.Fatal(err)
			}
			lines, _ := fx.srv.planBanner(context.Background(), acct, RoleOwner, now)
			if len(lines) != 1 || lines[0] != tc.banner {
				t.Errorf("banner = %q, want %q", lines, tc.banner)
			}
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set(planWarningsAccept, "1")
			w := httptest.NewRecorder()
			fx.srv.writePlanWarnings(w, req, Principal{}, acct)
			if got := w.Header().Values(planWarningHeader); len(got) != 1 || got[0] != tc.cli {
				t.Errorf("CLI header = %q, want %q", got, tc.cli)
			}
		})
	}
	// A bigger plan lifts the refusal at once; a new month drops the row.
	fx.srv.cfg.PlanCatalog = mediaLimitCatalog(t, 1200)
	if lines, _ := fx.srv.planBanner(context.Background(), acct, RoleOwner, now); strings.Contains(strings.Join(lines, " "), "twice its media allowance") {
		t.Errorf("larger plan still refuses: %q", lines)
	}
	next := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	if lines, _ := fx.srv.planBanner(context.Background(), acct, RoleOwner, next); len(lines) != 0 {
		t.Errorf("stale banner = %q", lines)
	}
	if got := usagePhrase(planNotice{Cap: capMedia, Used: 12001, Limit: 12000}); got != "12,001 of 12,000 media minutes this month" {
		t.Errorf("usage = %q", got)
	}
}

// TestMediaCapEmails: the owners' notice email says what the door does.
// Over the allowance it names the refusal date; at twice the allowance it
// says new conversions are refused, never the generic "Nothing changes"
// (Astra T6 P2 2).
func TestMediaCapEmails(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	fx.srv.cfg.PlanCatalog = mediaLimitCatalog(t, 600)
	now := time.Now().UTC()
	date := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC).Format("2 January 2006")
	for _, tc := range []struct {
		used int64
		line string
	}{
		{601, "- This account is over its media allowance: 601 of 600 media minutes this month. At twice the allowance, new conversions are refused until " + date + ". Buy a media pack or move to a larger plan for more."},
		{1200, "- This account has used twice its media allowance this month. New conversions are refused until the 1st of the UTC month, or until it buys a media pack or moves to a larger plan."},
	} {
		t.Run(fmt.Sprint(tc.used), func(t *testing.T) {
			st := evaluateCap(nil, capMedia, tc.used, 600, now)
			st.AccountID = acct.ID
			_, body := fx.srv.planNoticeEmail(context.Background(), acct, []capState{st}, fx.srv.planStage(context.Background(), acct, now))
			lines := strings.Split(body, "\n")
			if len(lines) < 3 || lines[2] != tc.line {
				t.Fatalf("email body:\n%s\nwant line 3 %q", body, tc.line)
			}
			if strings.Contains(body, "Nothing changes") {
				t.Errorf("the email says nothing changes:\n%s", body)
			}
		})
	}
}

// mediaSponsorCatalog is the media fixture catalog with
// sponsor_accounts_before at cutoff.
func mediaSponsorCatalog(t *testing.T, cutoff time.Time) *plans.Catalog {
	t.Helper()
	b, err := os.ReadFile(mediaCatalogFixture)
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

// putPlanRow persists an account_plans row as an older console wrote it.
func putPlanRow(t *testing.T, st *Store, id int64, source string, sponsored plans.Limits, reason, by string) {
	t.Helper()
	sj, err := json.Marshal(sponsored)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO account_plans
 (account_id, plan, packs, seats, source, sponsored, reason, revision, updated_by, updated_at)
 VALUES (?, 'free', '{}', 0, ?, ?, ?, 1, ?, ?)`, id, source, string(sj), reason, by, planNow.Add(-24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
}

// preMediaLaunch is the launch figures as a console before media
// conversion wrote them; prePDFLaunch as one before the PDF service.
func preMediaLaunch() plans.Limits {
	l := sponsorUnlimited()
	l.MediaMinutesMonth = 0
	return l
}

func prePDFLaunch() plans.Limits {
	l := preMediaLaunch()
	l.PDFRendersMonth = 0
	return l
}

type planRowSnap struct {
	sponsored string
	revision  int64
	updated   int64
}

func planRowsNow(t *testing.T, st *Store) map[int64]planRowSnap {
	t.Helper()
	rows, err := st.db.Query(`SELECT account_id, sponsored, revision, updated_at FROM account_plans`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64]planRowSnap{}
	for rows.Next() {
		var id int64
		var r planRowSnap
		if err := rows.Scan(&id, &r.sponsored, &r.revision, &r.updated); err != nil {
			t.Fatal(err)
		}
		out[id] = r
	}
	return out
}

// TestLaunchSponsorshipCarriesMedia (Astra T6 P2 3): a launch sponsorship
// persisted before media_minutes_month existed gets the launch file's
// media figure at the next start, so the account keeps no limit instead
// of Free's 30; one persisted before pdf_renders_month existed gets PDFs
// and media (fix round 2), instead of Free's 100 PDFs; a deliberate
// override is left alone; a second start changes nothing.
func TestLaunchSponsorshipCarriesMedia(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := t.Context()
	cat := mediaSponsorCatalog(t, sponsorCutoffAt)
	free := cat.Plans["free"]
	free.Limits.PDFRendersMonth = 100 // the flagship's Free
	cat.Plans["free"] = free
	fx.srv.cfg.PlanCatalog = cat

	launch := planAccount(t, fx, 501)    // written by the launch rule before media
	older := planAccount(t, fx, 502)     // written before the PDF service too
	operator := planAccount(t, fx, 503)  // an operator sponsorship of the same figures
	changed := planAccount(t, fx, 504)   // a launch row someone changed since
	withMedia := planAccount(t, fx, 505) // a launch row already naming media
	putPlanRow(t, fx.st, launch.ID, PlanSourceSponsored, preMediaLaunch(), planSponsorReason, planDefaultActor)
	putPlanRow(t, fx.st, older.ID, PlanSourceSponsored, prePDFLaunch(), planSponsorReason, planDefaultActor)
	putPlanRow(t, fx.st, operator.ID, PlanSourceSponsored, preMediaLaunch(), "launch partner", "ops@example.com")
	edited := preMediaLaunch()
	edited.RunningThings = 50
	putPlanRow(t, fx.st, changed.ID, PlanSourceSponsored, edited, planSponsorReason, planDefaultActor)
	set := preMediaLaunch()
	set.MediaMinutesMonth = 600
	putPlanRow(t, fx.st, withMedia.ID, PlanSourceSponsored, set, planSponsorReason, planDefaultActor)
	// Before the PDF service: an operator's sponsorship of the launch
	// figures, a launch row someone edited, and one whose PDF figure was
	// set on purpose. All are left alone.
	prePDFOperator := planAccount(t, fx, 506)
	putPlanRow(t, fx.st, prePDFOperator.ID, PlanSourceSponsored, prePDFLaunch(), "launch partner", "ops@example.com")
	prePDFEdited := planAccount(t, fx, 507)
	pe := prePDFLaunch()
	pe.IdleSeconds = 600
	putPlanRow(t, fx.st, prePDFEdited.ID, PlanSourceSponsored, pe, planSponsorReason, planDefaultActor)
	pdfSet := planAccount(t, fx, 508)
	ps := preMediaLaunch()
	ps.PDFRendersMonth = 5000
	putPlanRow(t, fx.st, pdfSet.ID, PlanSourceSponsored, ps, planSponsorReason, planDefaultActor)
	pdfLimit := func(a *Account) int {
		t.Helper()
		l, err := fx.srv.EffectiveLimits(a)
		if err != nil || l == nil {
			t.Fatalf("limits %s: %+v, %v", a.Sqid, l, err)
		}
		return l.PDFRendersMonth
	}
	if got := pdfLimit(older); got != 100 {
		t.Fatalf("fixture: the pre-PDF row gives %d PDFs, want Free's 100", got)
	}

	allowance := func(a *Account) int64 {
		t.Helper()
		n, err := fx.srv.mediaAllowance(ctx, a.Sqid)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := allowance(launch); got != 30 {
		t.Fatalf("fixture: the pre-change row gives %d media minutes, want Free's 30", got)
	}
	before := planRowsNow(t, fx.st)

	if n, err := SettleLaunchSponsorship(fx.st, cat, planNow); err != nil || n != 0 {
		t.Fatalf("settle = %d, %v; want 0 newly sponsored", n, err)
	}
	after := planRowsNow(t, fx.st)
	row, err := fx.st.AccountPlan(launch.ID)
	if err != nil || row == nil || row.Sponsored == nil || *row.Sponsored != sponsorUnlimited() ||
		row.Revision != 2 || row.Source != PlanSourceSponsored || row.Reason != planSponsorReason || row.UpdatedBy != planDefaultActor {
		t.Fatalf("carried launch row = %+v, %v", row, err)
	}
	if got := allowance(launch); got != 0 {
		t.Errorf("carried launch account: %d media minutes, want 0 (no limit)", got)
	}
	row, _ = fx.st.AccountPlan(older.ID)
	if row == nil || row.Sponsored == nil || *row.Sponsored != sponsorUnlimited() || row.Revision != 2 {
		t.Fatalf("carried pre-PDF row = %+v, want PDFs and media added", row)
	}
	if got, media := pdfLimit(older), allowance(older); got != sponsorMost || media != 0 {
		t.Errorf("carried pre-PDF account: %d PDFs, %d media minutes; want unlimited", got, media)
	}
	for name, a := range map[string]*Account{"operator": operator, "changed": changed, "with media": withMedia,
		"pre-PDF operator": prePDFOperator, "pre-PDF edited": prePDFEdited, "PDFs set": pdfSet} {
		if after[a.ID] != before[a.ID] {
			t.Errorf("%s row changed: %+v, was %+v", name, after[a.ID], before[a.ID])
		}
	}
	if got := allowance(operator); got != 30 {
		t.Errorf("operator sponsorship: %d, want its own figures (Free's 30)", got)
	}
	if got := pdfLimit(prePDFOperator); got != 100 {
		t.Errorf("pre-PDF operator sponsorship: %d PDFs, want its own figures (Free's 100)", got)
	}

	// The publish pass sends the carried figures to the account's record.
	fx.srv.planLimitsPass(ctx, planNow)
	if rec, _ := readLimits(t, fx, launch.Sqid); rec == nil || rec.Revision != 2 || rec.Limits.MediaMinutesMonth != sponsorMost {
		t.Fatalf("published record = %+v", rec)
	}

	// Twice: nothing changes.
	settled := planRowsNow(t, fx.st)
	if n, err := SettleLaunchSponsorship(fx.st, cat, planNow.Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("second settle = %d, %v", n, err)
	}
	tx, err := fx.st.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	n, err := carryLaunchFiguresTx(context.Background(), tx, sponsorUnlimited(), planSponsorReason, planDefaultActor, planNow.Add(2*time.Hour))
	if cerr := tx.Commit(); err != nil || cerr != nil || n != 0 {
		t.Fatalf("second carry = %d, %v, %v", n, err, cerr)
	}
	for id, r := range planRowsNow(t, fx.st) {
		if r != settled[id] {
			t.Errorf("account %d changed on a second start: %+v, was %+v", id, r, settled[id])
		}
	}
}

// The carry runs with no cutoff too (those rows still sponsor), and
// passes the host-claim store's SQL gate.
func TestLaunchSponsorshipCarriesMediaWithoutCutoffAndUnderTheGate(t *testing.T) {
	s := openGatedStore(t)
	if err := s.CreateAccount(501, domains.Sqid(501), "acct", "owner@example.com", time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	putPlanRow(t, s, 501, PlanSourceSponsored, preMediaLaunch(), planSponsorReason, planDefaultActor)
	if n, err := SettleLaunchSponsorship(s, mediaPlanCatalog(t), planNow); err != nil || n != 0 {
		t.Fatalf("settle without a cutoff = %d, %v", n, err)
	}
	if row, err := s.AccountPlan(501); err != nil || row == nil || row.Sponsored == nil || *row.Sponsored != sponsorUnlimited() {
		t.Fatalf("row = %+v, %v", row, err)
	}
}

// TestLaunchCarryAndRuleAreOneTransaction (Task 6 fix round 2, Astra's
// open P2): the stored rule is an old console's, without the PDF and media
// figures. `console member` materializes an account created before the
// cutoff at the point between carrying the launch rows and writing the
// rule, were those two transactions (launchSettledHook). It must end with
// the current unlimited figures, like every launch-sponsored account,
// before plans serve.
func TestLaunchCarryAndRuleAreOneTransaction(t *testing.T) {
	for _, name := range []string{"with a cutoff", "without a cutoff"} {
		t.Run(name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			ctx := t.Context()
			cat := mediaSponsorCatalog(t, sponsorCutoffAt)
			if name == "without a cutoff" {
				cat = mediaPlanCatalog(t)
			}
			// What an older console recorded: the rule and one launch row,
			// both with the figures of their day.
			old, err := json.Marshal(prePDFLaunch())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fx.st.db.Exec(`INSERT INTO plan_launch_sponsorship (id, cutoff, plan, sponsored, reason, updated_by, updated_at)
 VALUES (1, ?, 'free', ?, ?, ?, ?)`, sponsorCutoffAt.Unix(), string(old), planSponsorReason, planDefaultActor, planNow.Add(-24*time.Hour).Unix()); err != nil {
				t.Fatal(err)
			}
			// An account inserted under that rule gets its launch row.
			existing := planAccount(t, fx, 501)
			if row, _ := fx.st.AccountPlan(existing.ID); row == nil || row.Sponsored == nil || *row.Sponsored != prePDFLaunch() {
				t.Fatalf("fixture: launch row under the old rule = %+v", row)
			}
			// Minted by the CLI before the cutoff, its manifest not yet
			// materialized.
			early := sponsorCutoffAt.Add(-time.Minute)
			if err := WriteAccountManifest(ctx, fx.rel, 601, domains.Sqid(601), "late", early); err != nil {
				t.Fatal(err)
			}
			ran := false
			launchSettledHook = func() {
				ran = true
				if _, err := MaterializeAccounts(ctx, fx.rel, fx.st); err != nil {
					t.Error(err)
				}
			}
			t.Cleanup(func() { launchSettledHook = nil })
			if _, err := SettleLaunchSponsorship(fx.st, cat, planNow); err != nil {
				t.Fatal(err)
			}
			if !ran {
				t.Fatal("the hook did not run")
			}
			want := sponsorUnlimited()
			if row, err := fx.st.AccountPlan(existing.ID); err != nil || row == nil || row.Sponsored == nil || *row.Sponsored != want {
				t.Fatalf("existing launch row = %+v, %v", row, err)
			}
			row, err := fx.st.AccountPlan(601)
			if name == "without a cutoff" {
				// No rule: the late account has no launch row to be stale.
				if err != nil || row != nil {
					t.Fatalf("materialized with the rule cleared = %+v, %v", row, err)
				}
				return
			}
			if err != nil || row == nil || row.Source != PlanSourceSponsored || row.Sponsored == nil || *row.Sponsored != want {
				t.Fatalf("account materialized between the steps = %+v, %v; want the current launch figures", row, err)
			}
			// And the next start finds nothing left to do.
			if n, err := SettleLaunchSponsorship(fx.st, cat, planNow.Add(time.Hour)); err != nil || n != 0 {
				t.Fatalf("restart = %d, %v", n, err)
			}
		})
	}
}

// Each launchCarried entry sets exactly the field its key names.
func TestLaunchCarriedKeysMatchTheirFields(t *testing.T) {
	for _, c := range launchCarried {
		var l plans.Limits
		c.set(&l, sponsorUnlimited())
		b, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		if _, ok := m[c.key]; !ok || len(m) != 1 {
			t.Errorf("%s sets %s", c.key, b)
		}
	}
}

// TestMediaCapsCountAbove1080pTwice (Paul's option A, 2026-11-20; spec
// §11 A7): the cap measure and the door read one weighted figure, so 10
// minutes of 4K count 20 media minutes, and an account with a limit of
// 10 is refused at the door with plan_limit on the weighted figure.
func TestMediaCapsCountAbove1080pTwice(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	ctx := t.Context()
	now := time.Now().UTC()
	if _, err := fx.st.db.Exec(`INSERT INTO media_jobs
		(account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at,
		 execution_id, settled, source_ms, charged_ms, ended_at, weight_tenths)
		VALUES (?, 'shop', 'inc', '4k', 'uploads/a.mov', 'e', 1, 'video-720p', 'long', 'b', 'done', ?, 'x', 1, ?, 1, ?, 20)`,
		acct.Sqid, now.Add(-time.Hour).UnixMilli(), 10*videoMinute, now.Add(-time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	got, errs := fx.srv.measureCaps(ctx, acct, &plans.Limits{MediaMinutesMonth: 10}, now)
	if len(errs) != 0 || got[capMedia] != (capMeasure{Used: 20, Limit: 10}) {
		t.Fatalf("measure = %v, %v", got, errs)
	}
	fx.srv.cfg.PlanCatalog = mediaLimitCatalog(t, 10)
	ref, err := fx.srv.mediaFairUse(ctx, acct, now)
	if err != nil {
		t.Fatal(err)
	}
	if ref == nil || ref.Status != http.StatusPaymentRequired || ref.Code != "plan_limit" || ref.Msg != capMessage("cli.cap.media_minutes", 20, 10) {
		t.Fatalf("door = %+v, want 402 plan_limit at 20 of 10", ref)
	}
}
