package console

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

const systemAntivirusURL = "/api/cli/system/antivirus"

// systemArmed is a console with an engine wired and an operator who may act.
func systemArmed(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx, _, token, _ := storeArmed(t, code)
	fx.srv.cfg.StoreScanner = objstore.NewMemScanner()
	return fx, token
}

// Authority here is an ADDRESS, not a role. Admin reaches almost everything;
// enabling deployment-wide scanning starts reading tenant bytes across every
// store, and that is the deployment owner's call.
func TestSystemAntivirusNeedsOperator(t *testing.T) {
	fx, token := systemArmed(t, "code-sys-operator")
	fx.srv.cfg.StoreOperators = []string{"someone-else@keymail.dev"}

	status, out := postJSON(t, fx.ts.URL+systemAntivirusURL, map[string]any{"enabled": true}, token)
	if status != http.StatusForbidden {
		t.Fatalf("enable as a non-operator = %d %v, want 403", status, out)
	}
	if msg := str(t, out, "error"); !strings.Contains(msg, "CARLOS_STORE_OPERATORS") {
		t.Fatalf("error = %q, want the operator list named", msg)
	}

	status, out = getJSON(t, fx.ts.URL+systemAntivirusURL, token)
	if status != http.StatusForbidden {
		t.Fatalf("status as a non-operator = %d %v, want 403", status, out)
	}
}

// Enabling with no engine wired would record a control that cannot run, and
// `scan status` would then report health for a deployment where no sweep can
// happen — the class of lie this whole feature is careful about.
func TestSystemAntivirusEnableRefusesWithoutScanner(t *testing.T) {
	fx, token := systemArmed(t, "code-sys-nowire")
	fx.srv.cfg.StoreScanner = nil

	status, out := postJSON(t, fx.ts.URL+systemAntivirusURL, map[string]any{"enabled": true}, token)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("enable with no engine = %d %v, want 503", status, out)
	}
	if msg := str(t, out, "error"); !strings.Contains(msg, "CARLOS_CLAMD_ADDR") {
		t.Fatalf("error = %q, want the wiring variable named", msg)
	}
	if av, _, err := release.GetAntivirus(context.Background(), fx.rel); err != nil || av != nil {
		t.Fatalf("a refused enable still wrote a record: %+v, %v", av, err)
	}

	// Disabling is always allowed, engine or not: it is the way out of a bad
	// state, and a door that refused would strand whoever needed it.
	if s, o := postJSON(t, fx.ts.URL+systemAntivirusURL, map[string]any{"enabled": false}, token); s != http.StatusOK {
		t.Fatalf("disable with no engine = %d %v, want 200", s, o)
	}
}

// Wiring and policy are reported as separate facts, because they fail
// separately. Collapsing them into one "healthy" is how an operator ends up
// debugging the wrong half.
func TestSystemAntivirusStatusSeparatesWiringFromPolicy(t *testing.T) {
	fx, token := systemArmed(t, "code-sys-status")

	// Wired, no record: not enabled, and the reply says which is which.
	status, out := getJSON(t, fx.ts.URL+systemAntivirusURL, token)
	if status != http.StatusOK {
		t.Fatalf("status = %d %v", status, out)
	}
	if wired, _ := out["wired"].(bool); !wired {
		t.Fatalf("wired = %v, want true", out["wired"])
	}
	if enabled, _ := out["enabled"].(bool); enabled {
		t.Fatalf("enabled = %v with no record, want false", out["enabled"])
	}
	if str(t, out, "signature") == "" {
		t.Fatal("a wired engine reported no signature database")
	}

	// Enabled, engine gone: still enabled, but the engine error is visible.
	if s, o := postJSON(t, fx.ts.URL+systemAntivirusURL, map[string]any{"enabled": true}, token); s != http.StatusOK {
		t.Fatalf("enable = %d %v", s, o)
	}
	fx.srv.cfg.StoreScanner = nil
	_, out = getJSON(t, fx.ts.URL+systemAntivirusURL, token)
	if enabled, _ := out["enabled"].(bool); !enabled {
		t.Fatal("unwiring the engine changed the recorded policy")
	}
	if wired, _ := out["wired"].(bool); wired {
		t.Fatal("wired stayed true with no scanner")
	}
}

func TestSystemAntivirusStatusReportsQueueAppsWithWork(t *testing.T) {
	fx, token := systemArmed(t, "code-sys-queue-depth")
	fx.srv.scanQueue.Bump(objstore.AppRef{Account: fixtureAcct, App: fixtureApp})
	fx.srv.scanQueue.Bump(objstore.AppRef{Account: fixtureAcct, App: "second"})

	status, out := getJSON(t, fx.ts.URL+systemAntivirusURL, token)
	if status != http.StatusOK {
		t.Fatalf("status = %d %v", status, out)
	}
	if got := int(out["queue_apps_with_work"].(float64)); got != 2 {
		t.Fatalf("queue_apps_with_work = %d, want 2", got)
	}
}

// The record is the audit trail: who turned it on, and when.
func TestSystemAntivirusRecordsWhoAndWhen(t *testing.T) {
	fx, token := systemArmed(t, "code-sys-audit")
	before := time.Now().Add(-time.Second)

	if s, o := postJSON(t, fx.ts.URL+systemAntivirusURL, map[string]any{"enabled": true}, token); s != http.StatusOK {
		t.Fatalf("enable = %d %v", s, o)
	}
	av, _, err := release.GetAntivirus(context.Background(), fx.rel)
	if err != nil || av == nil {
		t.Fatalf("record = %+v, %v", av, err)
	}
	if av.By != "alice@keymail.dev" {
		t.Fatalf("by = %q, want the operator who did it", av.By)
	}
	if av.At.Before(before) {
		t.Fatalf("at = %v, not stamped", av.At)
	}
}

// A body that says neither is a 400, not a guess. There is no safe default
// for a switch that decides whether tenant bytes get read.
func TestSystemAntivirusNeedsAnExplicitState(t *testing.T) {
	fx, token := systemArmed(t, "code-sys-explicit")

	status, out := postJSON(t, fx.ts.URL+systemAntivirusURL, map[string]any{}, token)
	if status != http.StatusBadRequest {
		t.Fatalf("empty body = %d %v, want 400", status, out)
	}
}

// A record this build cannot parse already stops every sweep — so `disable`
// refusing over it strands the operator in a state no door can leave. The one
// verb whose whole job is "stop" must not refuse for the reason it is needed,
// which is the same argument apiscan.go makes for revoke and enforce-off.
//
// `enable` still refuses: repairing by overwriting is a way OUT of a bad
// state, never a way into an enabled one.
func TestSystemAntivirusDisableRepairsAnUnreadableRecord(t *testing.T) {
	ctx := context.Background()
	fx, token := systemArmed(t, "code-sys-repair")

	if _, err := fx.rel.Put(ctx, release.SystemKey(release.AntivirusName),
		[]byte(`{"schema":99,"enabled":true}`), ""); err != nil {
		t.Fatal(err)
	}

	if s, o := postJSON(t, fx.ts.URL+systemAntivirusURL, map[string]any{"enabled": true}, token); s != http.StatusBadGateway {
		t.Fatalf("enable over an unreadable record = %d %v, want 502 — enabling must never guess", s, o)
	}
	if s, o := postJSON(t, fx.ts.URL+systemAntivirusURL, map[string]any{"enabled": false}, token); s != http.StatusOK {
		t.Fatalf("disable over an unreadable record = %d %v, want 200", s, o)
	}
	av, _, err := release.GetAntivirus(ctx, fx.rel)
	if err != nil || av == nil || av.Enabled {
		t.Fatalf("record after the repair = %+v, %v", av, err)
	}
	if av.By != "alice@keymail.dev" {
		t.Fatalf("by = %q, want the operator who repaired it", av.By)
	}
}

func TestSystemPDFStatus(t *testing.T) {
	const path = "/api/cli/system/pdf"
	t.Run("healthy and deployment summary", func(t *testing.T) {
		var health, version atomic.Int32
		engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
				t.Errorf("engine request = %s, auth %q", r.Method, r.Header.Get("Authorization"))
			}
			switch r.URL.Path {
			case "/health":
				health.Add(1)
				io.WriteString(w, `{ "status": "up" }`)
			case "/version":
				version.Add(1)
				io.WriteString(w, "8.21.1\n")
			default:
				t.Errorf("unexpected engine path %q", r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		defer engine.Close()
		fx, token := systemArmed(t, "code-pdf-status")
		fx.srv.cfg.PDFEngine = engine.URL
		fx.srv.pdfLimiter = newPDFLimiter(pdfLimits{3, 90, 30, 12, 0})
		now := time.Now()
		defer pdfAcquire(t, fx.srv.pdfLimiter, "acct", now)()
		for _, row := range []pdfRenderRow{
			{Account: fixtureAcct, App: fixtureApp, Outcome: pdfRendered, At: now},
			{Account: "other", App: "shop", Outcome: pdfRendered, At: now},
			{Account: fixtureAcct, App: fixtureApp, Outcome: pdfRefused, At: now},
			{Account: fixtureAcct, App: fixtureApp, Outcome: pdfEngineError, At: now},
			{Account: fixtureAcct, App: fixtureApp, Outcome: pdfFailed, At: now},
			{Account: fixtureAcct, App: fixtureApp, Outcome: pdfAborted, At: now},
			{Account: fixtureAcct, App: fixtureApp, Outcome: pdfRendered, At: now.Add(-25 * time.Hour)},
			{Account: fixtureAcct, App: fixtureApp, Outcome: pdfRefused, At: now.Add(-25 * time.Hour)},
			{Account: fixtureAcct, App: fixtureApp, Outcome: pdfFailed, At: now.Add(-25 * time.Hour)},
			// #1870: refusals with a reason, beside the one above from a
			// console before it (reason ""), and one outside the window.
			{Account: fixtureAcct, App: fixtureApp, Credential: "pdf", Route: "health", Outcome: pdfRefused, Reason: pdfReasonUnknownRoute, Status: 404, At: now},
			{Account: fixtureAcct, App: fixtureApp, Credential: "pdf", Route: "health", Outcome: pdfRefused, Reason: pdfReasonUnknownRoute, Status: 404, At: now},
			{Account: fixtureAcct, App: fixtureApp, Credential: "pdf", Route: pdfHTMLRoute, Outcome: pdfRefused, Reason: pdfReasonRate, Status: 429, At: now},
			{Account: fixtureAcct, App: fixtureApp, Credential: "pdf", Route: pdfHTMLRoute, Outcome: pdfRefused, Reason: pdfReasonPlanCap, Status: 402, At: now.Add(-25 * time.Hour)},
		} {
			if err := fx.st.RecordPDFRender(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		status, out := getJSON(t, fx.ts.URL+path, token)
		source := func(credential, reason, route string, n float64) map[string]any {
			return map[string]any{"account": fixtureAcct, "app": fixtureApp, "credential": credential, "reason": reason, "route": route, "count": n}
		}
		want := map[string]any{"configured": true, "addr": engine.URL, "healthy": true, "version": "8.21.1", "error": "", "rendered_24h": float64(2), "refused_24h": float64(4), "failed_24h": float64(3),
			"limits":  map[string]any{"app_inflight": float64(3), "account_inflight": float64(0), "per_minute": float64(90), "burst": float64(30), "total_inflight": float64(12)},
			"running": float64(1),
			"refused_by_reason_24h": []any{
				map[string]any{"reason": "unknown_route", "count": float64(2)},
				map[string]any{"reason": "", "count": float64(1)},
				map[string]any{"reason": "rate", "count": float64(1)},
			},
			"refused_by_app_24h": []any{
				source("pdf", "unknown_route", "health", 2),
				source("", "", "", 1),
				source("pdf", "rate", pdfHTMLRoute, 1),
			}}
		if status != http.StatusOK || !reflect.DeepEqual(out, want) {
			t.Fatalf("status = %d, body = %#v; want 200, %#v", status, out, want)
		}
		if health.Load() != 1 || version.Load() != 1 {
			t.Fatalf("engine requests: health=%d version=%d", health.Load(), version.Load())
		}
	})
	t.Run("database error is generic", func(t *testing.T) {
		fx, token := systemArmed(t, "code-pdf-db-error")
		if _, err := fx.st.db.Exec(`DROP TABLE pdf_renders`); err != nil {
			t.Fatal(err)
		}
		status, out := getJSON(t, fx.ts.URL+path, token)
		if status != http.StatusInternalServerError || !reflect.DeepEqual(out, map[string]any{"error": "internal error"}) {
			t.Fatalf("database error = %d %v, want 500 with generic error", status, out)
		}
	})
	t.Run("unconfigured", func(t *testing.T) {
		fx, token := systemArmed(t, "code-pdf-unconfigured")
		status, out := getJSON(t, fx.ts.URL+path, token)
		want := map[string]any{"configured": false, "addr": "", "healthy": false, "version": "", "error": "", "rendered_24h": float64(0), "refused_24h": float64(0), "failed_24h": float64(0),
			"limits":  map[string]any{"app_inflight": float64(4), "account_inflight": float64(8), "per_minute": float64(60), "burst": float64(20), "total_inflight": float64(16)},
			"running": float64(0), "refused_by_reason_24h": []any{}, "refused_by_app_24h": []any{}}
		if status != http.StatusOK || !reflect.DeepEqual(out, want) {
			t.Fatalf("status = %d, body = %#v; want 200, %#v", status, out, want)
		}
	})
	t.Run("operator only", func(t *testing.T) {
		var calls atomic.Int32
		engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
		defer engine.Close()
		fx, token := systemArmed(t, "code-pdf-operator")
		fx.srv.cfg.PDFEngine = engine.URL
		fx.srv.cfg.StoreOperators = []string{"someone-else@keymail.dev"}
		if status, out := getJSON(t, fx.ts.URL+path, token); status != http.StatusForbidden {
			t.Fatalf("non-operator = %d %v, want 403", status, out)
		}
		service := serviceToken(t, fx.st, OpsAccountID, "pdf-status", fixtureApp, svcrole.Service)
		status, out := getJSON(t, fx.ts.URL+path, service)
		avStatus, _ := getJSON(t, fx.ts.URL+systemAntivirusURL, service)
		if status != avStatus || status != http.StatusForbidden {
			t.Fatalf("Service token = %d %v; antivirus = %d, want matching 403", status, out, avStatus)
		}
		if calls.Load() != 0 {
			t.Fatalf("unauthorized requests contacted engine %d times", calls.Load())
		}
	})
	for _, failedPath := range []string{"/health", "/version"} {
		t.Run(failedPath+" fails", func(t *testing.T) {
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == failedPath {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				io.WriteString(w, "ok")
			}))
			defer engine.Close()
			fx, token := systemArmed(t, "code-pdf-failed")
			fx.srv.cfg.PDFEngine = engine.URL
			status, out := getJSON(t, fx.ts.URL+path, token)
			if status != http.StatusOK || out["configured"] != true || out["healthy"] != false || out["error"] == "" {
				t.Fatalf("failed engine = %d %v", status, out)
			}
		})
	}
	t.Run("unreachable", func(t *testing.T) {
		engine := httptest.NewServer(http.NotFoundHandler())
		engine.Close()
		fx, token := systemArmed(t, "code-pdf-unreachable")
		fx.srv.cfg.PDFEngine = engine.URL
		status, out := getJSON(t, fx.ts.URL+path, token)
		if status != http.StatusOK || out["configured"] != true || out["healthy"] != false || out["error"] == "" {
			t.Fatalf("unreachable engine = %d %v", status, out)
		}
	})
	t.Run("five second budget includes version body", func(t *testing.T) {
		engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/version" {
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}
		}))
		defer engine.Close()
		fx, token := systemArmed(t, "code-pdf-timeout")
		fx.srv.cfg.PDFEngine = engine.URL
		start := time.Now()
		status, out := getJSON(t, fx.ts.URL+path, token)
		if elapsed := time.Since(start); elapsed < 4*time.Second || elapsed > 7*time.Second {
			t.Errorf("timeout took %s, want 5s", elapsed)
		}
		if status != http.StatusOK || out["healthy"] != false || out["error"] == "" {
			t.Fatalf("timeout = %d %v", status, out)
		}
	})
}

// The read-only status doors answer either operator list: a deployment
// system operator (CARLOS_SYSTEM_OPERATORS) runs the platform and needs to
// see whether its services work, without holding the store operator's
// authority to change scanning. The doors that change scanning stay the
// store operator's alone.
func TestSystemStatusDoorsAdmitEitherOperator(t *testing.T) {
	doors := []struct {
		name, path, word string
		handler          func(*Server, http.ResponseWriter, *http.Request)
	}{
		{"pdf", "/api/cli/system/pdf", "pdf status", (*Server).handleAPISystemPDFGet},
		{"media", "/api/cli/system/media", "media status", (*Server).handleAPISystemMediaGet},
		{"antivirus", systemAntivirusURL, "antivirus status", (*Server).handleAPISystemAntivirusGet},
	}
	for _, door := range doors {
		t.Run(door.name, func(t *testing.T) {
			t.Run("system operator", func(t *testing.T) {
				fx, token := systemArmed(t, "code-sys-read-system")
				fx.srv.cfg.StoreOperators = []string{"someone-else@keymail.dev"}
				fx.srv.cfg.SystemOperators = []string{"Alice@Keymail.dev"}
				if status, out := getJSON(t, fx.ts.URL+door.path, token); status != http.StatusOK {
					t.Fatalf("system operator = %d %v, want 200", status, out)
				}
			})
			t.Run("store operator", func(t *testing.T) {
				fx, token := systemArmed(t, "code-sys-read-store")
				if status, out := getJSON(t, fx.ts.URL+door.path, token); status != http.StatusOK {
					t.Fatalf("store operator = %d %v, want 200", status, out)
				}
			})
			t.Run("member", func(t *testing.T) {
				fx, token := systemArmed(t, "code-sys-read-member")
				fx.srv.cfg.StoreOperators = []string{"someone-else@keymail.dev"}
				fx.srv.cfg.SystemOperators = []string{"someone-else@keymail.dev"}
				status, out := getJSON(t, fx.ts.URL+door.path, token)
				if status != http.StatusForbidden {
					t.Fatalf("member = %d %v, want 403", status, out)
				}
				msg := str(t, out, "error")
				if !strings.Contains(msg, door.word) || strings.Contains(msg, "changing") ||
					!strings.Contains(msg, "CARLOS_SYSTEM_OPERATORS") || !strings.Contains(msg, "CARLOS_STORE_OPERATORS") {
					t.Fatalf("member refusal = %q, want it about %s naming both lists", msg, door.word)
				}
			})
			t.Run("non-person", func(t *testing.T) {
				fx, _ := systemArmed(t, "code-sys-read-nonperson")
				stranger := httptest.NewRecorder()
				http.NotFound(stranger, httptest.NewRequest(http.MethodGet, door.path, nil))
				for _, p := range []*Principal{
					nil,
					{Kind: PrincipalService, Address: "alice@keymail.dev"},
					{Kind: PrincipalLink, Address: "alice@keymail.dev"},
				} {
					fx.srv.cfg.StoreOperators = []string{"alice@keymail.dev"}
					fx.srv.cfg.SystemOperators = []string{"alice@keymail.dev"}
					req := httptest.NewRequest(http.MethodGet, door.path, nil)
					if p != nil {
						req = req.WithContext(context.WithValue(req.Context(), cliRouteKey{}, *p))
					}
					rec := httptest.NewRecorder()
					door.handler(fx.srv, rec, req)
					if rec.Code != http.StatusNotFound || rec.Body.String() != stranger.Body.String() {
						t.Fatalf("non-person %+v = %d %q, want a stranger's 404", p, rec.Code, rec.Body.String())
					}
				}
			})
		})
	}
}

// Widening the status doors must not widen the doors that change scanning:
// a system operator who is not a store operator is refused there with the
// original sentence.
func TestSystemScanningWritesStayStoreOperatorOnly(t *testing.T) {
	const want = "changing deployment-wide scanning needs a deployment operator (CARLOS_STORE_OPERATORS)"
	fx, token := systemArmed(t, "code-sys-write-system")
	fx.srv.cfg.StoreOperators = []string{"someone-else@keymail.dev"}
	fx.srv.cfg.SystemOperators = []string{"alice@keymail.dev"}
	for _, door := range []struct {
		path string
		body map[string]any
	}{
		{systemAntivirusURL, map[string]any{"enabled": true}},
		{systemAntivirusURL, map[string]any{"enabled": false}},
		{systemAntivirusURL + "/rotate-webhook-key", map[string]any{}},
	} {
		status, out := postJSON(t, fx.ts.URL+door.path, door.body, token)
		if status != http.StatusForbidden || str(t, out, "error") != want {
			t.Fatalf("POST %s %v as a system operator = %d %v, want 403 %q", door.path, door.body, status, out, want)
		}
	}
	av, _, err := release.GetAntivirus(context.Background(), fx.srv.cfg.Releases)
	if err != nil || av != nil {
		t.Fatalf("antivirus record after refusals = %+v, %v; want none", av, err)
	}
}
