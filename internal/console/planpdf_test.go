package console

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/plans"
)

const pdfCapAt200 = "this account has rendered 200 PDFs this month, twice its monthly limit of 100. rendering starts again on the 1st of the UTC month, or move to a larger plan"
const pdfCeilingBanner = "This account has used twice its PDF allowance this month. New PDFs are refused until the 1st of the UTC month, or until it moves to a larger plan."

func pdfPlanCatalog(t *testing.T, limit int) *plans.Catalog {
	t.Helper()
	cat := examplePlanCatalog(t)
	for name, p := range cat.Plans {
		p.Limits.PDFRendersMonth = limit
		cat.Plans[name] = p
	}
	return cat
}

func recordPlanPDFs(t *testing.T, st *Store, account string, n int, at time.Time) {
	t.Helper()
	for range n {
		if err := st.RecordPDFRender(t.Context(), pdfRenderRow{Account: account, App: "shop", Outcome: pdfRendered, Status: 200, At: at}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPDFPlanCheck(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	now := time.Now().UTC()
	fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 100)
	recordPlanPDFs(t, fx.st, acct.Sqid, 199, now)
	if err := fx.srv.pdfPlanCheck(t.Context(), acct, now); err != nil {
		t.Fatalf("199 renders: %v", err)
	}
	recordPlanPDFs(t, fx.st, acct.Sqid, 1, now)
	var capErr *planCapError
	if err := fx.srv.pdfPlanCheck(t.Context(), acct, now); !errors.As(err, &capErr) || capErr.Error() != pdfCapAt200 {
		t.Fatalf("200 renders: %v", err)
	}
	next := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	if err := fx.srv.pdfPlanCheck(t.Context(), acct, next); err != nil {
		t.Fatalf("new month: %v", err)
	}
	fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 101)
	if err := fx.srv.pdfPlanCheck(t.Context(), acct, now); err != nil {
		t.Fatalf("larger plan: %v", err)
	}
	fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 0)
	if err := fx.srv.pdfPlanCheck(t.Context(), acct, now); err != nil {
		t.Fatalf("zero limit: %v", err)
	}
	fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, math.MaxInt)
	if err := fx.srv.pdfPlanCheck(t.Context(), acct, now); err != nil {
		t.Fatalf("large limit: %v", err)
	}
	fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 100)
	ops, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	recordPlanPDFs(t, fx.st, ops.Sqid, 500, now)
	if err := fx.srv.pdfPlanCheck(t.Context(), ops, now); err != nil {
		t.Fatalf("exempt: %v", err)
	}
	fx.srv.cfg.PlanCatalog = nil
	if err := fx.srv.pdfPlanCheck(t.Context(), acct, now); err != nil {
		t.Fatalf("no catalog: %v", err)
	}
	if got := sponsorUnlimited().PDFRendersMonth; got != sponsorMost {
		t.Fatalf("sponsored PDF limit = %d", got)
	}
}

func TestPDFCapLevels(t *testing.T) {
	for used, want := range map[int64]capLevel{79: levelOK, 80: levelWarn, 100: levelWarn, 101: levelOver, 199: levelOver, 200: levelCeiling} {
		if got := levelOf(capPDF, used, 100); got != want {
			t.Errorf("used %d: %s, want %s", used, got, want)
		}
	}
	now := time.Date(2026, 12, 1, 0, 30, 0, 0, time.FixedZone("east", 3600))
	if got := capPeriod(capPDF, now); got != "2026-11" {
		t.Errorf("period = %s", got)
	}
	end := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if got := graceEnd(capPDF, now); !got.Equal(end) {
		t.Errorf("grace end = %s", got)
	}
}

func TestMeasureCapsPDF(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	// The next month locally is still this month in UTC.
	today := time.Now().UTC()
	now := time.Date(today.Year(), today.Month()+1, 1, 0, 30, 0, 0, time.FixedZone("east", 3600))
	month := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	recordPlanPDFs(t, fx.st, acct.Sqid, 3, month)
	recordPlanPDFs(t, fx.st, acct.Sqid, 2, month.Add(-time.Second))
	recordPlanPDFs(t, fx.st, fx.sqid, 4, month)
	for _, outcome := range []pdfOutcome{pdfRefused, pdfFailed, pdfAborted, pdfEngineError} {
		if err := fx.st.RecordPDFRender(t.Context(), pdfRenderRow{Account: acct.Sqid, App: "shop", Outcome: outcome, At: now}); err != nil {
			t.Fatal(err)
		}
	}
	l := &plans.Limits{PDFRendersMonth: 100}
	got, errs := fx.srv.measureCaps(t.Context(), acct, l, now)
	if len(errs) != 0 || got[capPDF] != (capMeasure{Used: 3, Limit: 100}) {
		t.Fatalf("measure = %v, %v", got, errs)
	}
	got, errs = fx.srv.measureCaps(t.Context(), acct, &plans.Limits{}, now)
	if len(got) != 0 || len(errs) != 0 {
		t.Fatalf("zero limit = %v, %v", got, errs)
	}
	if _, err := fx.st.db.Exec(`DROP TABLE pdf_renders`); err != nil {
		t.Fatal(err)
	}
	got, errs = fx.srv.measureCaps(t.Context(), acct, l, now)
	if _, ok := got[capPDF]; ok || errs[capPDF] == nil {
		t.Fatalf("failed measure = %v, %v", got, errs)
	}
	fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 100)
	if err := fx.srv.pdfPlanCheck(t.Context(), acct, now); err == nil || isCap(err) {
		t.Fatalf("failed count = %v", err)
	}
}

func TestPDFCapBanner(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 100)
	now := time.Now().UTC()
	st := evaluateCap(nil, capPDF, 200, 100, now)
	st.AccountID = acct.ID
	if err := fx.st.PutCapState(st); err != nil {
		t.Fatal(err)
	}
	lines, _ := fx.srv.planBanner(context.Background(), acct, RoleOwner, now)
	if len(lines) != 1 || lines[0] != pdfCeilingBanner {
		t.Fatalf("banner = %q", lines)
	}
	if got := usagePhrase(planNotice{Cap: capPDF, Used: 200, Limit: 100}); got != "200 of 100 PDFs this month" {
		t.Fatalf("usage = %q", got)
	}
	next := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	if lines, _ := fx.srv.planBanner(context.Background(), acct, RoleOwner, next); len(lines) != 0 {
		t.Fatalf("stale banner = %q", lines)
	}
	fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 200)
	lines, _ = fx.srv.planBanner(context.Background(), acct, RoleOwner, now)
	if strings.Contains(strings.Join(lines, " "), pdfCeilingBanner) {
		t.Fatalf("larger plan still refuses: %q", lines)
	}
}

func TestPDFPlanCheckUnlimitedSkipsCount(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	if _, err := fx.st.db.Exec(`DROP TABLE pdf_renders`); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{sponsorMost - 1, sponsorMost, sponsorMost + 1} {
		fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, limit)
		err := fx.srv.pdfPlanCheck(t.Context(), acct, time.Now())
		if limit < sponsorMost {
			if err == nil || isCap(err) {
				t.Errorf("finite limit did not count: %v", err)
			}
		} else if err != nil {
			t.Errorf("unlimited limit %d counted: %v", limit, err)
		}
	}
}

func TestPDFCapNotices(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 100)
	for _, tc := range []struct {
		used        int64
		banner, cli string
	}{
		{101,
			"This account is over its PDF allowance: 101 of 100 PDFs this month. At twice the allowance, new PDFs are refused until %s. Move to a larger plan for more.",
			"this account is over its PDF allowance: 101 of 100 PDFs this month. at twice the allowance, new PDFs are refused until %s. move to a larger plan for more"},
		{200, pdfCeilingBanner,
			"this account has used twice its PDF allowance this month. new PDFs are refused until the 1st of the UTC month, or until it moves to a larger plan"},
	} {
		t.Run(fmt.Sprint(tc.used), func(t *testing.T) {
			now := time.Now().UTC()
			st := evaluateCap(nil, capPDF, tc.used, 100, now)
			st.AccountID = acct.ID
			if err := fx.st.PutCapState(st); err != nil {
				t.Fatal(err)
			}
			banner, cli := tc.banner, tc.cli
			if tc.used == 101 {
				date := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC).Format("2 January 2006")
				banner, cli = fmt.Sprintf(banner, date), fmt.Sprintf(cli, date)
			}
			lines, _ := fx.srv.planBanner(context.Background(), acct, RoleOwner, now)
			if len(lines) != 1 || lines[0] != banner {
				t.Errorf("banner = %q, want %q", lines, banner)
			}
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set(planWarningsAccept, "1")
			w := httptest.NewRecorder()
			fx.srv.writePlanWarnings(w, req, Principal{}, acct)
			if got := w.Header().Values(planWarningHeader); len(got) != 1 || got[0] != cli {
				t.Errorf("CLI header = %q, want %q", got, cli)
			}
		})
	}
	// A local December clock is still November in UTC.
	now := time.Date(2026, 12, 1, 0, 30, 0, 0, time.FixedZone("east", 3600))
	n := planNotice{Cap: capPDF, Used: 101, Limit: 100, Level: levelOver, GraceEnds: graceEnd(capPDF, now)}
	for _, surface := range []string{"banner", "cli"} {
		if got := planNoticeText(n, surface); !strings.Contains(got, "until 1 December 2026") {
			t.Errorf("%s reset date = %q", surface, got)
		}
	}
	n.Used, n.Level, n.Stage = 200, levelCeiling, "pdf_refused"
	if got := planNoticeText(n, "email"); got != "- 200 of 100 PDFs this month, over the limit. Nothing changes until 1 December 2026." {
		t.Errorf("generic email changed: %q", got)
	}
}
