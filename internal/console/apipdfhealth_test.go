package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// pdfHealthEngine is a Gotenberg stand-in that answers /health and
// /version, counting /health, and refuses anything else.
func pdfHealthEngine(t *testing.T, health *atomic.Int64, renders *atomic.Int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			health.Add(1)
			io.WriteString(w, `{"status":"up"}`)
		case "/version":
			io.WriteString(w, "8.21.1\n")
		default:
			renders.Add(1)
			io.WriteString(w, "%PDF-")
		}
	}
}

func (fx *pdfDoorFixture) health(t *testing.T, method, token string) (int, map[string]string) {
	t.Helper()
	req, err := http.NewRequest(method, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/pdf/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatalf("health body %q: %v", data, err)
		}
	}
	return resp.StatusCode, out
}

func (fx *pdfDoorFixture) noRows(t *testing.T) {
	t.Helper()
	select {
	case row := <-fx.rows:
		t.Fatalf("health check recorded a row: %+v", row)
	default:
	}
	if n := countWhere(t, fx.st, "pdf_renders", "1 = 1"); n != 0 {
		t.Fatalf("pdf_renders rows = %d, want 0", n)
	}
}

// The health check takes the same credential as a render: the same 401,
// 403 and 404 without one, and no engine call or row either way.
func TestPDFHealthNeedsCredential(t *testing.T) {
	var health, renders atomic.Int64
	fx := newPDFDoorFixture(t, pdfHealthEngine(t, &health, &renders))
	if _, err := fx.st.CreateAppIn(OpsAccountID, "other", serviceMinter, time.Now()); err != nil {
		t.Fatal(err)
	}
	instance := serviceToken(t, fx.st, OpsAccountID, "instance", "shop", svcrole.Instance)
	otherApp := serviceToken(t, fx.st, OpsAccountID, "pdf-other", "other", svcrole.Service)
	for _, tc := range []struct {
		name, token string
		status      int
	}{{"none", "", 401}, {"bogus", "not-a-token", 401}, {"instance role", instance, 403}, {"another app's", otherApp, 404}} {
		t.Run(tc.name, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				status, _ := fx.health(t, method, tc.token)
				render := fx.requestAs(t, fx.sqid, "shop", tc.token, pdfHTMLRoute, nil, nil)
				io.Copy(io.Discard, render.Body)
				if status != tc.status || render.StatusCode != tc.status {
					t.Fatalf("%s health = %d, render = %d; want both %d", method, status, render.StatusCode, tc.status)
				}
			}
		})
	}
	if health.Load() != 0 || renders.Load() != 0 {
		t.Fatalf("engine calls without a credential: health %d, renders %d", health.Load(), renders.Load())
	}
	fx.noRows(t)
}

// The health check answers while every admission limit and the plan
// allowance would refuse a render, and spends none of them.
func TestPDFHealthCostsNothing(t *testing.T) {
	var health, renders atomic.Int64
	fx := newPDFDoorFixture(t, pdfHealthEngine(t, &health, &renders))
	acct := planAccount(t, fx.consoleFixture, 501)
	capsApp(t, fx.consoleFixture, acct, "shop")
	fx.sqid = acct.Sqid
	fx.token = serviceToken(t, fx.st, acct.ID, "pdf", "shop", svcrole.Service)
	fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 100)
	now := time.Now()
	recordPlanPDFs(t, fx.st, acct.Sqid, 200, now.UTC())
	before := countWhere(t, fx.st, "pdf_renders", "1 = 1")
	// One slot in total, held, and the account's only rate token spent.
	fx.srv.pdfLimiter = newPDFLimiter(pdfLimits{1, 1, 1, 1, 1})
	defer pdfAcquire(t, fx.srv.pdfLimiter, acct.Sqid+"/shop", now)()
	snapshot := func() (int, float64) {
		fx.srv.pdfLimiter.mu.Lock()
		defer fx.srv.pdfLimiter.mu.Unlock()
		a := fx.srv.pdfLimiter.accounts[acct.Sqid]
		return fx.srv.pdfLimiter.total, a.tokens
	}
	total, tokens := snapshot()
	for i := 0; i < 5; i++ {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			status, out := fx.health(t, method, fx.token)
			if status != 200 || out["door"] != "ok" || out["engine"] != "ok" || len(out) != 2 {
				t.Fatalf("%s health = %d %v", method, status, out)
			}
		}
	}
	if gotTotal, gotTokens := snapshot(); gotTotal != total || gotTokens != tokens {
		t.Fatalf("limiter moved: total %d→%d, tokens %v→%v", total, gotTotal, tokens, gotTokens)
	}
	if after := countWhere(t, fx.st, "pdf_renders", "1 = 1"); after != before {
		t.Fatalf("pdf_renders rows %d→%d", before, after)
	}
	select {
	case row := <-fx.rows:
		t.Fatalf("health check recorded a row: %+v", row)
	default:
	}
	if renders.Load() != 0 {
		t.Fatalf("health check rendered: %d", renders.Load())
	}
	// A render is still refused by the plan: the health check is not a
	// way around it.
	pdfWantError402 := fx.request(t, pdfHTMLRoute, nil, nil)
	io.Copy(io.Discard, pdfWantError402.Body)
	if pdfWantError402.StatusCode != 402 {
		t.Fatalf("render = %d, want 402", pdfWantError402.StatusCode)
	}
	fx.row(t, pdfRefused, 402)
}

func TestPDFHealthEngineStates(t *testing.T) {
	t.Run("not configured", func(t *testing.T) {
		fx := newPDFDoorFixture(t, nil)
		status, out := fx.health(t, http.MethodGet, fx.token)
		want := map[string]string{"door": "ok", "engine": "not_configured", "error": pdfText("pdf.unconfigured")}
		if status != 200 || !mapsEqual(out, want) {
			t.Fatalf("health = %d %v, want 200 %v", status, out, want)
		}
		fx.noRows(t)
	})
	t.Run("not answering", func(t *testing.T) {
		fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", http.StatusServiceUnavailable) })
		status, out := fx.health(t, http.MethodPost, fx.token)
		want := map[string]string{"door": "ok", "engine": "not_answering", "error": pdfText("pdf.engine_down")}
		if status != 200 || !mapsEqual(out, want) {
			t.Fatalf("health = %d %v, want 200 %v", status, out, want)
		}
		fx.noRows(t)
	})
	t.Run("unreachable", func(t *testing.T) {
		fx := newPDFDoorFixture(t, nil)
		fx.srv.cfg.PDFEngine = "http://127.0.0.1:1"
		status, out := fx.health(t, http.MethodGet, fx.token)
		if status != 200 || out["engine"] != "not_answering" || strings.Contains(out["error"], "127.0.0.1") {
			t.Fatalf("health = %d %v", status, out)
		}
	})
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// However many checks arrive, the engine is asked once per interval.
func TestPDFHealthSharesOneProbe(t *testing.T) {
	var health, renders atomic.Int64
	release := make(chan struct{})
	engine := pdfHealthEngine(t, &health, &renders)
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		<-release
		engine(w, r)
	})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if status, out := fx.health(t, http.MethodGet, fx.token); status != 200 || out["engine"] != "ok" {
				t.Errorf("health = %d %v", status, out)
			}
		}()
	}
	close(release)
	wg.Wait()
	for i := 0; i < 3; i++ {
		fx.health(t, http.MethodPost, fx.token)
	}
	if health.Load() != 1 {
		t.Fatalf("engine /health calls = %d, want 1", health.Load())
	}
	// Once the answer is older than the interval, the next check asks again.
	fx.srv.pdfLimiter.health.mu.Lock()
	fx.srv.pdfLimiter.health.at = time.Now().Add(-pdfHealthEvery)
	fx.srv.pdfLimiter.health.mu.Unlock()
	fx.health(t, http.MethodGet, fx.token)
	if health.Load() != 2 {
		t.Fatalf("engine /health calls after the interval = %d, want 2", health.Load())
	}
	fx.noRows(t)
}

// Every admission refusal the door passes on records its own reason.
func TestPDFDoorLimiterRefusalReasons(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limits pdfLimits
		hold   string
		status int
		reason pdfReason
	}{
		{"total", pdfLimits{4, 60, 20, 1, 0}, "elsewhere/app", 503, pdfReasonTotalInflight},
		{"app", pdfLimits{1, 60, 20, 16, 0}, "/shop", 429, pdfReasonAppInflight},
		{"account", pdfLimits{4, 60, 20, 16, 1}, "/invoices", 429, pdfReasonAccountInflight},
		{"rate", pdfLimits{4, 1, 1, 16, 0}, "", 429, pdfReasonRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { t.Error("refusal reached engine") })
			fx.srv.pdfLimiter = newPDFLimiter(tc.limits)
			now := time.Now()
			switch {
			case tc.hold == "":
				// Spend the one token, then give the slot back.
				pdfAcquire(t, fx.srv.pdfLimiter, fx.sqid+"/shop", now)()
			case strings.HasPrefix(tc.hold, "/"):
				defer pdfAcquire(t, fx.srv.pdfLimiter, fx.sqid+tc.hold, now)()
			default:
				defer pdfAcquire(t, fx.srv.pdfLimiter, tc.hold, now)()
			}
			resp := fx.request(t, pdfHTMLRoute, nil, nil)
			io.Copy(io.Discard, resp.Body)
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.status)
			}
			if row := fx.row(t, pdfRefused, tc.status); row.Reason != tc.reason || row.Route != pdfHTMLRoute {
				t.Fatalf("row reason %q route %q, want %q", row.Reason, row.Route, tc.reason)
			}
		})
	}
}

func TestPDFRequestedRoute(t *testing.T) {
	long := strings.Repeat("a", 300)
	for _, tc := range []struct{ in, want string }{
		{"health", "health"},
		{"forms%2Fchromium", "forms%2Fchromium"},
		{"he\x00al\x1bth\r\n \t\x7f", "health"},
		{"héalth", "halth"},
		{long, long[:pdfRequestedRouteMax-3] + "..."},
		{"", ""},
	} {
		if got := pdfRequestedRoute(tc.in); got != tc.want {
			t.Errorf("pdfRequestedRoute(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if len(pdfRequestedRoute(tc.in)) > pdfRequestedRouteMax {
			t.Errorf("pdfRequestedRoute(%q) is over the cap", tc.in)
		}
	}
}

// A console from before #1870 has pdf_renders without reason: opening it
// adds the column, keeps the old rows (reason ""), and an INSERT naming
// the old columns, as an older console rolled back to would run, still
// works.
func TestPDFRendersReasonMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	const oldInsert = `INSERT INTO pdf_renders (account, app, credential, route, outcome, status, bytes_in, bytes_out, duration_ms, at) VALUES ('bab', 'shop', 'pdf', '', 'refused', 404, 0, 0, 1, ?)`
	for _, stmt := range []string{`CREATE TABLE pdf_renders (
  id          INTEGER PRIMARY KEY,
  account     TEXT NOT NULL,
  app         TEXT NOT NULL,
  credential  TEXT NOT NULL,
  route       TEXT NOT NULL,
  outcome     TEXT NOT NULL,
  status      INTEGER NOT NULL,
  bytes_in    INTEGER NOT NULL,
  bytes_out   INTEGER NOT NULL,
  duration_ms INTEGER NOT NULL,
  at          INTEGER NOT NULL
);`, oldInsert} {
		if _, err := old.Exec(stmt, time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.db.Exec(oldInsert, time.Now().Unix()); err != nil {
		t.Fatalf("old console's insert after the migration: %v", err)
	}
	if err := st.RecordPDFRender(t.Context(), pdfRenderRow{Account: "bab", App: "shop", Credential: "pdf", Route: "health", Outcome: pdfRefused, Reason: pdfReasonUnknownRoute, Status: 404, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	stats, err := st.PDFRenderStats(t.Context(), time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	reasons, sources := stats.ByReason, stats.BySource
	if len(reasons) != 2 || reasons[0] != (pdfReasonCount{"", 2}) || reasons[1] != (pdfReasonCount{pdfReasonUnknownRoute, 1}) {
		t.Fatalf("by reason = %+v", reasons)
	}
	if len(sources) != 2 || sources[0].Count != 2 || sources[0].Reason != "" || sources[1].Route != "health" {
		t.Fatalf("by app = %+v", sources)
	}
}

// The by-app breakdown lists at most pdfRefusedSourcesMax groups, largest
// first, and counts refused rows only.
func TestPDFRefusedBreakdownBounds(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	for i := 0; i < pdfRefusedSourcesMax+5; i++ {
		for j := 0; j <= i; j++ {
			row := pdfRenderRow{Account: "bab", App: "shop", Credential: "pdf", Route: "r" + strings.Repeat("x", i), Outcome: pdfRefused, Reason: pdfReasonUnknownRoute, Status: 404, At: now}
			if err := fx.st.RecordPDFRender(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := fx.st.RecordPDFRender(t.Context(), pdfRenderRow{Account: "bab", App: "shop", Outcome: pdfRendered, Route: pdfHTMLRoute, At: now}); err != nil {
		t.Fatal(err)
	}
	stats, err := fx.st.PDFRenderStats(t.Context(), now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	reasons, sources := stats.ByReason, stats.BySource
	if stats.Refused != reasons[0].Count || stats.Rendered != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	if len(reasons) != 1 || reasons[0].Count != int64((pdfRefusedSourcesMax+5)*(pdfRefusedSourcesMax+6)/2) {
		t.Fatalf("by reason = %+v", reasons)
	}
	if len(sources) != pdfRefusedSourcesMax || sources[0].Count != pdfRefusedSourcesMax+5 || sources[len(sources)-1].Count != 6 {
		t.Fatalf("by app = %d groups, first %+v, last %+v", len(sources), sources[0], sources[len(sources)-1])
	}
}

// A demo app's renders are refused (409); its health check is refused the
// same way on both methods, so the check never calls that door healthy.
func TestPDFHealthDemoAppParity(t *testing.T) {
	var health, renders atomic.Int64
	fx := newPDFDoorFixture(t, pdfHealthEngine(t, &health, &renders))
	if _, err := fx.st.db.Exec(`UPDATE apps SET demo_id = 'demo-1' WHERE account_id = ? AND app = 'shop'`, OpsAccountID); err != nil {
		t.Fatal(err)
	}
	render := fx.request(t, pdfHTMLRoute, nil, nil)
	io.Copy(io.Discard, render.Body)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if status, _ := fx.health(t, method, fx.token); status != http.StatusConflict || render.StatusCode != http.StatusConflict {
			t.Fatalf("%s health = %d, render = %d; want both 409", method, status, render.StatusCode)
		}
	}
	if health.Load() != 0 || renders.Load() != 0 {
		t.Fatalf("demo app reached the engine: health %d, renders %d", health.Load(), renders.Load())
	}
	fx.noRows(t)
}

// While a probe is out, later checks wait for its answer rather than ask
// again, and a waiter whose caller hangs up returns at once.
func TestPDFEngineCheckWaitersShareTheProbe(t *testing.T) {
	var health atomic.Int64
	asked := make(chan struct{}, 1)
	release := make(chan struct{})
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			health.Add(1)
			asked <- struct{}{}
			<-release
		}
		io.WriteString(w, "8.21.1")
	}))
	defer engine.Close()
	var c pdfEngineCheck
	first := make(chan error, 1)
	go func() { first <- c.check(t.Context(), engine.URL) }()
	<-asked // the first probe is now in flight
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.check(gone, engine.URL); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter = %v, want context.Canceled", err)
	}
	second := make(chan error, 1)
	go func() { second <- c.check(t.Context(), engine.URL) }()
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("first = %v", err)
	}
	if err := <-second; err != nil {
		t.Fatalf("waiter = %v", err)
	}
	if health.Load() != 1 {
		t.Fatalf("engine /health calls = %d, want 1", health.Load())
	}
	// Another address is never answered from this one's cache.
	if err := c.check(t.Context(), "http://127.0.0.1:1"); err == nil {
		t.Fatal("a different, dead address was answered from the cache")
	}
}
