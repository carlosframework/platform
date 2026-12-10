package console

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

const pdfHTMLRoute = "forms/chromium/convert/html"

type pdfDoorFixture struct {
	*consoleFixture
	token string
	rows  chan pdfRenderRow
}

func newPDFDoorFixture(t *testing.T, engine http.HandlerFunc) *pdfDoorFixture {
	t.Helper()
	addr := ""
	if engine != nil {
		ts := httptest.NewServer(engine)
		t.Cleanup(ts.Close)
		addr = ts.URL
	}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{Tweak: func(cfg *Config) { cfg.PDFEngine = addr }})
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", serviceMinter, time.Now()); err != nil {
		t.Fatal(err)
	}
	rows := make(chan pdfRenderRow, 32)
	record := fx.srv.recordPDF
	fx.srv.recordPDF = func(ctx context.Context, row pdfRenderRow) {
		record(ctx, row)
		rows <- row
	}
	return &pdfDoorFixture{fx, serviceToken(t, fx.st, OpsAccountID, "pdf", "shop", svcrole.Service), rows}
}

func TestPDFDoorRecordsEveryRequest(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, "%PDF-invoice")
	})
	resp := fx.request(t, pdfHTMLRoute, strings.NewReader("invoice"), nil)
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	fx.row(t, pdfRendered, 200)
	pdfWantError(t, fx.request(t, "healthz", nil, nil), 404, "pdf.unknown_route")
	fx.row(t, pdfRefused, 404)
	for i := 0; i < 4; i++ {
		release, refusal := fx.srv.pdfLimiter.acquire(fx.sqid, "shop", time.Now())
		if refusal != nil {
			t.Fatalf("reserve slot: %+v", refusal)
		}
		defer release()
	}
	resp = fx.request(t, pdfHTMLRoute, nil, nil)
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	fx.row(t, pdfRefused, 429)

	rows, err := fx.st.db.Query(`SELECT account, app, credential, route, outcome, reason, status FROM pdf_renders ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for _, want := range []struct {
		route   string
		outcome pdfOutcome
		reason  pdfReason
		status  int
	}{{pdfHTMLRoute, pdfRendered, "", 200}, {"healthz", pdfRefused, pdfReasonUnknownRoute, 404}, {pdfHTMLRoute, pdfRefused, pdfReasonAppInflight, 429}} {
		if !rows.Next() {
			t.Fatalf("missing row for %d: %v", want.status, rows.Err())
		}
		var got pdfRenderRow
		if err := rows.Scan(&got.Account, &got.App, &got.Credential, &got.Route, &got.Outcome, &got.Reason, &got.Status); err != nil {
			t.Fatal(err)
		}
		if got.Account != fx.sqid || got.App != "shop" || got.Credential != "pdf" || got.Route != want.route || got.Outcome != want.outcome || got.Reason != want.reason || got.Status != want.status {
			t.Fatalf("stored request = %+v; want %+v", got, want)
		}
	}
	if rows.Next() {
		t.Fatal("extra request row")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if n, err := fx.st.AccountPDFRenders(t.Context(), fx.sqid, month); err != nil || n != 1 {
		t.Fatalf("count = %d, %v; want 1", n, err)
	}
}

func TestPDFDoorRecordsFailureDoesNotFailRequest(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "%PDF-invoice") })
	if _, err := fx.st.db.Exec(`DROP TABLE pdf_renders`); err != nil {
		t.Fatal(err)
	}
	resp := fx.request(t, pdfHTMLRoute, nil, nil)
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 || string(body) != "%PDF-invoice" {
		t.Fatalf("response = %d %q, %v", resp.StatusCode, body, err)
	}
	fx.row(t, pdfRendered, 200)
}

func (fx *pdfDoorFixture) request(t *testing.T, route string, body io.Reader, headers http.Header) *http.Response {
	t.Helper()
	return fx.requestAs(t, fx.sqid, "shop", fx.token, route, body, headers)
}

func (fx *pdfDoorFixture) requestAs(t *testing.T, account, app, token, route string, body io.Reader, headers http.Header) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, fx.ts.URL+"/api/cli/apps/"+account+"/"+app+"/pdf/"+route, body)
	if err != nil {
		t.Fatal(err)
	}
	if headers != nil {
		req.Header = headers.Clone()
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func pdfWantError(t *testing.T, resp *http.Response, status int, key string) {
	t.Helper()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("status %d body %q: %v", resp.StatusCode, data, err)
	}
	if resp.StatusCode != status || out["error"] != pdfCopy[key] {
		t.Fatalf("got %d %s, want %d %q", resp.StatusCode, data, status, pdfCopy[key])
	}
}

func (fx *pdfDoorFixture) row(t *testing.T, outcome pdfOutcome, status int) pdfRenderRow {
	t.Helper()
	select {
	case row := <-fx.rows:
		if row.Outcome != outcome || row.Status != status {
			t.Fatalf("row = %+v, want %s/%d", row, outcome, status)
		}
		if row.Account != fx.sqid || row.App != "shop" || row.Credential != "pdf" || row.At.IsZero() || row.Duration <= 0 {
			t.Fatalf("incomplete row: %+v", row)
		}
		return row
	case <-time.After(2 * time.Second):
		t.Fatal("no render row")
		return pdfRenderRow{}
	}
}

func TestPDFDoorForwardsAllowedRoute(t *testing.T) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("files", "index.html")
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(part, "<html><body>invoice</body></html>")
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	wantBody := append([]byte(nil), body.Bytes()...)
	type received struct {
		path, query, contentType string
		body                     []byte
	}
	got := make(chan received, 1)
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		got <- received{r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Content-Type"), data}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", `attachment; filename="invoice.pdf"`)
		w.Header().Set("Gotenberg-Trace", "render-trace")
		w.Header().Set("Set-Cookie", "engine-secret=yes")
		w.Header().Set("X-Engine-Internal", "secret")
		w.Header().Set("Trailer", "X-Engine-Trailer")
		io.WriteString(w, "%PDF-invoice")
		w.Header().Set("X-Engine-Trailer", "secret")
	})
	resp := fx.request(t, pdfHTMLRoute+"?secret=drop", &body, http.Header{"Content-Type": {form.FormDataContentType()}})
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || string(data) != "%PDF-invoice" || resp.Header.Get("Content-Type") != "application/pdf" || resp.Header.Get("Content-Disposition") != `attachment; filename="invoice.pdf"` || resp.Header.Get("Gotenberg-Trace") != "render-trace" {
		t.Fatalf("response = %d %v %q", resp.StatusCode, resp.Header, data)
	}
	if resp.Header.Get("Set-Cookie") != "" || resp.Header.Get("X-Engine-Internal") != "" || len(resp.Trailer) != 0 {
		t.Fatalf("engine headers leaked: %v / %v", resp.Header, resp.Trailer)
	}
	seen := <-got
	if seen.path != "/"+pdfHTMLRoute || seen.query != "" || seen.contentType != form.FormDataContentType() || !bytes.Equal(seen.body, wantBody) {
		t.Fatalf("engine request = %+v", seen)
	}
	row := fx.row(t, pdfOutcome("rendered"), 200)
	if row.Route != pdfHTMLRoute || row.BytesIn != int64(len(wantBody)) || row.BytesOut != int64(len(data)) {
		t.Fatalf("row = %+v", row)
	}
}

func TestPDFDoorRefusesUnlistedRoutes(t *testing.T) {
	var calls atomic.Int64
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	for _, route := range []string{"healthz", "health/", "version", "prometheus/metrics", "debug", "forms/chromium/convert/html/../../../health", "forms%2Fchromium%2Fconvert%2Fhtml", pdfHTMLRoute + "/", "forms//chromium/convert/html", "forms/chromium/convert/%68tml"} {
		t.Run(route, func(t *testing.T) {
			resp := fx.request(t, route, nil, nil)
			if strings.Contains(route, "..") || strings.Contains(route, "//") {
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					t.Fatalf("unclean path returned %d", resp.StatusCode)
				}
			} else {
				pdfWantError(t, resp, 404, "pdf.unknown_route")
			}
			if calls.Load() != 0 {
				t.Fatal("unlisted route reached engine")
			}
		})
	}
}

func TestPDFDoorRefusesWebhooks(t *testing.T) {
	var calls atomic.Int64
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	for _, name := range []string{"Gotenberg-Webhook-Url", "Gotenberg-Webhook-Error-Url", "gotenberg-webhook-method"} {
		pdfWantError(t, fx.request(t, pdfHTMLRoute, nil, http.Header{name: {"https://example.com/x"}}), 400, "pdf.webhook")
	}
	if calls.Load() != 0 {
		t.Fatal("webhook reached engine")
	}
}

func TestPDFDoorStripsOtherGotenbergHeaders(t *testing.T) {
	got := make(chan http.Header, 1)
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { got <- r.Header.Clone() })
	headers := http.Header{"Gotenberg-Output-Filename": {"invoice"}, "Gotenberg-Trace": {"trace"}, "Gotenberg-Foo": {"drop"}, "Cookie": {"session=secret"}, "X-Forwarded-For": {"10.0.0.1"}, "Forwarded": {"for=secret"}, "Accept-Encoding": {"gzip"}, "User-Agent": {"caller"}}
	resp := fx.request(t, pdfHTMLRoute, nil, headers)
	io.Copy(io.Discard, resp.Body)
	seen := <-got
	if seen.Get("Gotenberg-Output-Filename") != "invoice" || seen.Get("Gotenberg-Trace") != "trace" {
		t.Fatalf("allowed headers lost: %v", seen)
	}
	for _, key := range []string{"Gotenberg-Foo", "Authorization", "Cookie", "X-Forwarded-For", "Forwarded", "Accept-Encoding", "User-Agent"} {
		if seen.Get(key) != "" {
			t.Errorf("%s leaked: %v", key, seen)
		}
	}
}

type pdfGeneratedBytes struct{}

func (pdfGeneratedBytes) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

func TestPDFDoorBodyLimit(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body) })
	resp := fx.request(t, pdfHTMLRoute, io.LimitReader(pdfGeneratedBytes{}, 33<<20), nil)
	pdfWantError(t, resp, 413, "pdf.too_large")
	if row := fx.row(t, pdfOutcome("refused"), 413); row.Reason != pdfReasonTooLarge {
		t.Fatalf("reason = %q, want %q", row.Reason, pdfReasonTooLarge)
	}
}

func TestPDFDoorUnconfigured(t *testing.T) {
	fx := newPDFDoorFixture(t, nil)
	pdfWantError(t, fx.request(t, pdfHTMLRoute, nil, nil), 503, "pdf.unconfigured")
	fx.row(t, pdfOutcome("refused"), 503)
}

func TestPDFDoorEngineDown(t *testing.T) {
	fx := newPDFDoorFixture(t, nil)
	fx.srv.cfg.PDFEngine = pdfEngineDownURL(t)
	pdfWantError(t, fx.request(t, pdfHTMLRoute, nil, nil), 502, "pdf.engine_down")
	fx.row(t, pdfOutcome("failed"), 502)
}

// pdfEngineDownURL is an engine address that drops every connection for
// the life of the test. It holds its port: a closed server's port is free
// for any other test process on the machine to bind (an edge test's server
// once answered there with 404 "unknown host").
func pdfEngineDownURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if tc, ok := c.(*net.TCPConn); ok {
				tc.SetLinger(0) // reset, not a graceful close
			}
			c.Close()
		}
	}()
	return "http://" + ln.Addr().String()
}

func TestPDFDoorEngineTimeout(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { time.Sleep(150 * time.Millisecond) })
	fx.srv.pdfTimeout = 50 * time.Millisecond
	pdfWantError(t, fx.request(t, pdfHTMLRoute, nil, nil), 504, "pdf.engine_timeout")
	fx.row(t, pdfOutcome("failed"), 504)
}

func TestPDFDoorOtherAppOrAccount(t *testing.T) {
	var calls atomic.Int64
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	if _, err := fx.st.CreateAppIn(OpsAccountID, "blog", serviceMinter, time.Now()); err != nil {
		t.Fatal(err)
	}
	other := theirAccount(t, fx.consoleFixture)
	foreign := serviceToken(t, fx.st, other.ID, "foreign", "", svcrole.Admin)
	for _, tc := range []struct{ app, token string }{{"blog", fx.token}, {"shop", foreign}} {
		resp := fx.requestAs(t, fx.sqid, tc.app, tc.token, pdfHTMLRoute, nil, nil)
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 404 || string(data) != "404 page not found\n" {
			t.Fatalf("scope refusal = %d %q", resp.StatusCode, data)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("foreign token reached engine")
	}
}

func TestPDFDoorResponseLimit(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		io.CopyN(w, pdfGeneratedBytes{}, 65<<20)
	})
	resp := fx.request(t, pdfHTMLRoute, nil, nil)
	n, err := io.Copy(io.Discard, resp.Body)
	if err == nil || n != 64<<20 {
		t.Fatalf("output = %d bytes, err %v; want 64 MiB then abort", n, err)
	}
	row := fx.row(t, pdfOutcome("aborted"), 200)
	fx.wantSlotsFree(t)
	if row.BytesOut != n {
		t.Fatalf("row bytes = %d, sent %d", row.BytesOut, n)
	}
}

func TestPDFDoorEngineErrorsSayWhose(t *testing.T) {
	long := strings.Repeat("x", 900)
	for _, tc := range []struct {
		name, engine, retry string
		status              int
		want                string
	}{
		{"bad request", "Invalid form data: form field 'url' must be an http:// or https:// URL", "", 400,
			pdfText("pdf.engine_bad_request", "Invalid form data: form field 'url' must be an http:// or https:// URL")},
		{"page failed", "Invalid HTTP status code from resources:\n- https://shop.example/logo.png: 404\n", "", 409,
			pdfText("pdf.engine_page_failed", "Invalid HTTP status code from resources: - https://shop.example/logo.png: 404")},
		{"engine trouble", "Chromium crashed while processing the request. Retry, or reduce the workload if the problem persists.", "2", 503,
			pdfText("pdf.engine_unavailable", "Chromium crashed while processing the request. Retry, or reduce the workload if the problem persists")},
		{"controls and length", "bad\x1b[31m\tinput" + long, "", 400,
			pdfText("pdf.engine_bad_request", "bad[31m input"+long[:497-len("bad[31m input")]+"...")},
		{"empty reason", "", "", 409, pdfText("pdf.engine_page_failed", "Conflict")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
				w.Header().Set("Content-Disposition", "attachment")
				w.Header().Set("Gotenberg-Trace", "trace-1")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.engine)
			})
			resp := fx.request(t, pdfHTMLRoute, nil, nil)
			data, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]string
			if err := json.Unmarshal(data, &body); err != nil {
				t.Fatalf("body %q: %v", data, err)
			}
			if resp.StatusCode != tc.status || body["error"] != tc.want {
				t.Fatalf("got %d %q, want %d %q", resp.StatusCode, body["error"], tc.status, tc.want)
			}
			if got := resp.Header.Get("Retry-After"); got != tc.retry {
				t.Fatalf("Retry-After = %q, want %q", got, tc.retry)
			}
			if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") || resp.Header.Get("Content-Disposition") != "" || resp.Header.Get("Gotenberg-Trace") != "trace-1" {
				t.Fatalf("headers = %v", resp.Header)
			}
			fx.row(t, pdfEngineError, tc.status)
			fx.wantSlotsFree(t)
		})
	}
}

func TestPDFEngineReasonBound(t *testing.T) {
	for _, n := range []int{499, 500, 501, 4096} {
		got := pdfEngineReason([]byte(strings.Repeat("é", n)), 400)
		if len([]rune(got)) > 500 || (n > 500) != strings.HasSuffix(got, "...") {
			t.Fatalf("reason for %d runes = %d runes, %q...", n, len([]rune(got)), got[:10])
		}
	}
}

func TestPDFDoorOtherEngineErrorsPassThrough(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		io.WriteString(w, "Internal Server Error")
	})
	resp := fx.request(t, pdfHTMLRoute, nil, nil)
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 500 || string(data) != "Internal Server Error" {
		t.Fatalf("engine error = %d %q", resp.StatusCode, data)
	}
	fx.row(t, pdfEngineError, 500)
}

func TestPDFDoorAllowedRoutes(t *testing.T) {
	for _, route := range []string{
		"forms/chromium/convert/html", "forms/chromium/convert/url", "forms/chromium/convert/markdown",
		"forms/chromium/screenshot/html", "forms/chromium/screenshot/url", "forms/chromium/screenshot/markdown",
		"forms/libreoffice/convert", "forms/pdfengines/merge", "forms/pdfengines/split", "forms/pdfengines/flatten",
		"forms/pdfengines/convert", "forms/pdfengines/metadata/read", "forms/pdfengines/metadata/write", "forms/pdfengines/encrypt", "forms/pdfengines/embed",
	} {
		if got, ok := pdfRoute(route); !ok || got != route {
			t.Errorf("pdfRoute(%q) = %q, %v", route, got, ok)
		}
	}
	if len(pdfRoutes) != 15 {
		t.Fatalf("route count = %d", len(pdfRoutes))
	}
}

func TestPDFDoorExactLimits(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil || n != 32<<20 {
			t.Errorf("engine body = %d, %v", n, err)
		}
		w.Header().Set("Content-Type", "application/pdf")
		io.CopyN(w, pdfGeneratedBytes{}, 64<<20)
	})
	resp := fx.request(t, pdfHTMLRoute, io.LimitReader(pdfGeneratedBytes{}, 32<<20), nil)
	n, err := io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 || err != nil || n != 64<<20 {
		t.Fatalf("boundary response = %d, %d bytes, %v", resp.StatusCode, n, err)
	}
	row := fx.row(t, pdfOutcome("rendered"), 200)
	if row.BytesIn != 32<<20 || row.BytesOut != 64<<20 {
		t.Fatalf("boundary row = %+v", row)
	}
}

func TestPDFDoorReleasesOnClientGone(t *testing.T) {
	started := make(chan struct{})
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/pdf/"+pdfHTMLRoute, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+fx.token)
	finished := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		finished <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("engine never started")
	}
	cancel()
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("cancelled request succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("client did not stop")
	}
	fx.row(t, pdfOutcome("aborted"), 0)
	for i := 0; i < 4; i++ {
		defer pdfAcquire(t, fx.srv.pdfLimiter, fx.sqid+"/shop", time.Now())()
	}
}

func TestPDFDoorRoleGate(t *testing.T) {
	var calls atomic.Int64
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	instance := serviceToken(t, fx.st, OpsAccountID, "instance", "shop", svcrole.Instance)
	admin := serviceToken(t, fx.st, OpsAccountID, "admin", "shop", svcrole.Admin)
	for _, tc := range []struct {
		token  string
		status int
	}{{"", 401}, {instance, 403}, {admin, 200}} {
		resp := fx.requestAs(t, fx.sqid, "shop", tc.token, pdfHTMLRoute, nil, nil)
		io.Copy(io.Discard, resp.Body)
		if resp.StatusCode != tc.status {
			t.Fatalf("role gate = %d, want %d", resp.StatusCode, tc.status)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("engine calls = %d, want only admin", calls.Load())
	}
}

func TestPDFDoorFiltersInformationalHeaders(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "engine-secret=yes")
		w.Header().Set("Gotenberg-Trace", "trace")
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusOK)
	})
	hints := make(chan http.Header, 1)
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		Got1xxResponse: func(code int, h textproto.MIMEHeader) error {
			if code == http.StatusEarlyHints {
				hints <- http.Header(h).Clone()
			}
			return nil
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/pdf/"+pdfHTMLRoute, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+fx.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	select {
	case h := <-hints:
		if h.Get("Set-Cookie") != "" {
			t.Fatalf("informational headers leaked: %v", h)
		}
	case <-time.After(time.Second):
		t.Fatal("missing informational response")
	}
}

func TestPDFDoorClaimRecording(t *testing.T) {
	key := "route POST /api/cli/apps/{account}/{app}/pdf/{route...}"
	door := claimFixtures[key].door
	if door == nil {
		t.Fatal("PDF recording must be classified as an app-scoped writer")
	}
	for _, problem := range claimProbeCensus(claimFixtures, claimProbes) {
		t.Error(problem)
	}
	problems, writers := runClaimDoor(t, door)
	for _, problem := range problems {
		t.Error(problem)
	}
	for _, writer := range writers {
		if writer == "sql/pdf_renders" {
			return
		}
	}
	t.Fatal("claim fixture did not reach the PDF recording write")
}

func TestPDFDoorUnknownRoutesPreserveRate(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {})
	for i := 0; i < 25; i++ {
		pdfWantError(t, fx.request(t, "unlisted", nil, nil), 404, "pdf.unknown_route")
		fx.row(t, pdfRefused, 404)
	}
	resp := fx.request(t, pdfHTMLRoute, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("valid request status = %d", resp.StatusCode)
	}
	fx.row(t, pdfRendered, 200)
}

func TestPDFDoorCheapRefusalsBeforeLimiter(t *testing.T) {
	for _, tc := range []struct {
		name, route, key                 string
		status                           int
		reason                           pdfReason
		unconfigured, webhook, oversized bool
	}{
		{name: "unconfigured", route: pdfHTMLRoute, key: "pdf.unconfigured", status: 503, reason: pdfReasonUnconfigured, unconfigured: true},
		{name: "route", route: "unlisted", key: "pdf.unknown_route", status: 404, reason: pdfReasonUnknownRoute},
		{name: "webhook", route: pdfHTMLRoute, key: "pdf.webhook", status: 400, reason: pdfReasonWebhook, webhook: true},
		{name: "length", route: pdfHTMLRoute, key: "pdf.too_large", status: 413, reason: pdfReasonTooLarge, oversized: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
			if tc.unconfigured {
				fx.srv.cfg.PDFEngine = ""
			}
			fx.srv.pdfLimiter = newPDFLimiter(pdfLimits{1, 60, 1, 1, 1})
			defer pdfAcquire(t, fx.srv.pdfLimiter, fx.sqid+"/shop", time.Now())()
			req := httptest.NewRequest(http.MethodPost, "/api/cli/apps/"+fx.sqid+"/shop/pdf/"+tc.route, nil)
			req.Header.Set("Authorization", "Bearer "+fx.token)
			if tc.webhook {
				req.Header.Set("Gotenberg-Webhook-Url", "https://example.com")
			}
			if tc.oversized {
				req.ContentLength = 33 << 20
			}
			out := httptest.NewRecorder()
			fx.srv.ServeHTTP(out, req)
			pdfWantError(t, out.Result(), tc.status, tc.key)
			row := fx.row(t, pdfRefused, tc.status)
			wantRoute := pdfHTMLRoute
			if tc.route == "unlisted" {
				wantRoute = "unlisted"
			}
			if row.Reason != tc.reason || row.Route != wantRoute {
				t.Fatalf("row reason %q route %q, want %q %q", row.Reason, row.Route, tc.reason, wantRoute)
			}
			if calls.Load() != 0 {
				t.Fatal("cheap refusal reached engine")
			}
		})
	}
}

func TestPDFDoorLimiterRefusal(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { t.Error("refusal reached engine") })
	fx.srv.pdfLimiter = newPDFLimiter(pdfLimits{2, 60, 20, 3, 2})
	for i := 0; i < 2; i++ {
		defer pdfAcquire(t, fx.srv.pdfLimiter, fx.sqid+"/shop", time.Now())()
	}
	resp := fx.request(t, pdfHTMLRoute, nil, nil)
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "2" || body["error"] != pdfText("pdf.busy_app", 2) {
		t.Fatalf("response: %d %v %v", resp.StatusCode, resp.Header, body)
	}
	if row := fx.row(t, pdfRefused, 429); row.Reason != pdfReasonAppInflight {
		t.Fatalf("reason = %q", row.Reason)
	}
}

func TestPDFDoorSlowDownload(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		io.WriteString(w, "%PDF-")
		w.(http.Flusher).Flush()
		time.Sleep(150 * time.Millisecond)
		io.WriteString(w, "complete")
	})
	fx.srv.pdfTimeout = 50 * time.Millisecond
	resp := fx.request(t, pdfHTMLRoute, nil, nil)
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "%PDF-complete" {
		t.Fatalf("download = %q, %v", body, err)
	}
	fx.row(t, pdfRendered, 200)
}

func TestPDFDoorSlowUpload(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err == nil {
			w.Write(body)
		}
	})
	fx.srv.pdfTimeout = 50 * time.Millisecond
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() {
		defer writer.Close()
		io.WriteString(writer, "start")
		time.Sleep(150 * time.Millisecond)
		io.WriteString(writer, "finish")
	}()
	resp := fx.request(t, pdfHTMLRoute, reader, nil)
	body, err := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || err != nil || string(body) != "startfinish" {
		t.Fatalf("upload response = %d %q, %v", resp.StatusCode, body, err)
	}
	fx.row(t, pdfRendered, 200)
}

func (fx *pdfDoorFixture) wantSlotsFree(t *testing.T) {
	t.Helper()
	for i := 0; i < 4; i++ {
		defer pdfAcquire(t, fx.srv.pdfLimiter, fx.sqid+"/shop", time.Now())()
	}
}

func (fx *pdfDoorFixture) rawRequest(t *testing.T, size int) *net.TCPConn {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(fx.ts.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	tcp := conn.(*net.TCPConn)
	t.Cleanup(func() { tcp.Close() })
	if err := tcp.SetReadBuffer(1024); err != nil {
		t.Fatal(err)
	}
	if err := tcp.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(tcp, "POST /api/cli/apps/%s/shop/pdf/%s HTTP/1.1\r\nHost: console\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n", fx.sqid, pdfHTMLRoute, fx.token, size)
	if err != nil {
		t.Fatal(err)
	}
	return tcp
}

func TestPDFDoorIdleClientUpload(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body) })
	fx.srv.pdfIdleTimeout = 100 * time.Millisecond
	conn := fx.rawRequest(t, 100)
	if _, err := conn.Write([]byte("start")); err != nil {
		t.Fatal(err)
	}
	row := fx.row(t, pdfAborted, 0)
	if row.BytesIn != 5 {
		t.Fatalf("row = %+v", row)
	}
	fx.wantSlotsFree(t)
}

func TestPDFDoorIdleClientDownload(t *testing.T) {
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		io.CopyN(w, pdfGeneratedBytes{}, 32<<20)
	})
	fx.srv.pdfIdleTimeout = 100 * time.Millisecond
	conn := fx.rawRequest(t, 0)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	// Leave the body unread and the socket open until the slot is free.
	row := fx.row(t, pdfAborted, 200)
	if row.BytesOut == 0 || row.BytesOut >= 32<<20 {
		t.Fatalf("row = %+v", row)
	}
	fx.wantSlotsFree(t)
}

func TestPDFDoorIdleEngineUpload(t *testing.T) {
	stop := make(chan struct{})
	started := make(chan struct{})
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-stop
	})
	t.Cleanup(func() { close(stop) })
	fx.srv.pdfIdleTimeout = 100 * time.Millisecond
	conn := fx.rawRequest(t, 32<<20)
	done := make(chan struct{})
	go func() { defer close(done); io.CopyN(conn, pdfGeneratedBytes{}, 32<<20) }()
	t.Cleanup(func() { conn.Close(); <-done })
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("engine never started")
	}
	row := fx.row(t, pdfFailed, 504)
	if row.BytesIn == 0 || row.BytesIn >= 32<<20 {
		t.Fatalf("engine did not stall mid-upload: %+v", row)
	}
	fx.wantSlotsFree(t)
}

func TestPDFDoorIdleEngineDownload(t *testing.T) {
	stop := make(chan struct{})
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/pdf")
		io.WriteString(w, "%PDF-start")
		w.(http.Flusher).Flush()
		<-stop
	})
	t.Cleanup(func() { close(stop) })
	fx.srv.pdfIdleTimeout = 100 * time.Millisecond
	resp := fx.request(t, pdfHTMLRoute, strings.NewReader("input"), nil)
	row := fx.row(t, pdfFailed, 200)
	fx.wantSlotsFree(t)
	body, err := io.ReadAll(resp.Body)
	if err == nil || string(body) != "%PDF-start" || row.BytesOut != int64(len(body)) {
		t.Fatalf("body = %q, err = %v, row = %+v", body, err, row)
	}
}

func TestPDFDoorIdleProgress(t *testing.T) {
	for _, direction := range []string{"upload", "download"} {
		t.Run(direction, func(t *testing.T) {
			const chunks = 12
			const gap = 30 * time.Millisecond
			const idle = 200 * time.Millisecond
			want := strings.Repeat("progress", chunks)
			fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(r.Body)
				if err != nil {
					return
				}
				if direction == "upload" {
					w.Write(data)
					return
				}
				w.Header().Set("Content-Type", "application/pdf")
				for i := 0; i < chunks; i++ {
					if _, err := io.WriteString(w, "progress"); err != nil {
						return
					}
					w.(http.Flusher).Flush()
					time.Sleep(gap)
				}
			})
			fx.srv.pdfIdleTimeout = idle
			// A stale server-wide read deadline must not cap an active upload.
			fx.ts.Close()
			fx.ts = httptest.NewUnstartedServer(fx.srv)
			fx.ts.Config = NewHTTPServer(fx.srv)
			fx.ts.Config.ReadTimeout = idle
			fx.ts.Start()
			t.Cleanup(fx.ts.Close)
			var input io.Reader
			if direction == "upload" {
				reader, writer := io.Pipe()
				done := make(chan struct{})
				defer func() { reader.Close(); <-done }()
				go func() {
					defer close(done)
					defer writer.Close()
					for i := 0; i < chunks; i++ {
						if _, err := io.WriteString(writer, "progress"); err != nil {
							return
						}
						time.Sleep(gap)
					}
				}()
				input = reader
			}
			resp := fx.request(t, pdfHTMLRoute, input, nil)
			body, err := io.ReadAll(resp.Body)
			if resp.StatusCode != 200 || err != nil || string(body) != want {
				t.Fatalf("response = %d %q, %v", resp.StatusCode, body, err)
			}
			fx.row(t, pdfRendered, 200)
			fx.wantSlotsFree(t)
		})
	}
}

func TestPDFDoorExpiredUploadDoesNotResume(t *testing.T) {
	expired := make(chan struct{})
	watchdog := newPDFIdleWatchdog(time.Millisecond, func() { close(expired) })
	defer watchdog.stop()
	select {
	case <-expired:
	case <-time.After(time.Second):
		t.Fatal("watchdog did not expire")
	}
	body := &pdfRequestBody{
		ReadCloser: io.NopCloser(strings.NewReader("late bytes")),
		rc:         http.NewResponseController(httptest.NewRecorder()),
		watchdog:   watchdog,
	}
	var buf [32]byte
	if n, err := body.Read(buf[:]); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("expired upload resumed: %d bytes, %v", n, err)
	}
}

type pdfIdleTestReader func([]byte) (int, error)

func (read pdfIdleTestReader) Read(p []byte) (int, error) { return read(p) }

type pdfIdleTestWriter struct {
	*httptest.ResponseRecorder
	write func([]byte) (int, error)
}

func (w *pdfIdleTestWriter) Write(p []byte) (int, error) { return w.write(p) }
func (w *pdfIdleTestWriter) FlushError() error {
	_, err := w.write(nil)
	return err
}

func TestPDFDoorIdleClientTimeoutOrder(t *testing.T) {
	for _, direction := range []string{"upload", "download", "flush"} {
		for _, watchdogFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/watchdog-first=%t", direction, watchdogFirst), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					watchdog := newPDFIdleWatchdog(time.Second, func() {})
					defer watchdog.stop()
					// Dispatch the callback ourselves to cover both orderings,
					// including a socket timeout that returns before the callback.
					watchdog.timer.Stop()
					stall := func([]byte) (int, error) {
						watchdog.timer.Stop()
						time.Sleep(time.Second)
						if watchdogFirst {
							watchdog.expire()
						}
						return 0, os.ErrDeadlineExceeded
					}
					writer := &pdfIdleTestWriter{ResponseRecorder: httptest.NewRecorder(), write: stall}
					rc := http.NewResponseController(writer)
					var err error
					if direction == "upload" {
						body := &pdfRequestBody{ReadCloser: io.NopCloser(pdfIdleTestReader(stall)), rc: rc, watchdog: watchdog}
						_, err = body.Read(make([]byte, 1))
					} else {
						out := &pdfResponseWriter{ResponseWriter: writer, rc: rc, watchdog: watchdog}
						if direction == "download" {
							_, err = out.Write([]byte("x"))
						} else {
							err = out.FlushError()
						}
					}
					if !errors.Is(err, os.ErrDeadlineExceeded) {
						t.Fatalf("client I/O = %v, want timeout", err)
					}
					watchdog.expire()
					if got := watchdog.outcome(); got != pdfAborted {
						t.Fatalf("client stall = %q, want aborted", got)
					}
				})
			})
		}
	}
}

func TestPDFDoorIdleEngineAfterClientEOF(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		watchdog := newPDFIdleWatchdog(time.Second, func() {})
		defer watchdog.stop()
		body := &pdfRequestBody{
			ReadCloser: io.NopCloser(pdfIdleTestReader(func([]byte) (int, error) {
				time.Sleep(750 * time.Millisecond)
				return 0, io.EOF
			})),
			rc:       http.NewResponseController(httptest.NewRecorder()),
			watchdog: watchdog,
		}
		if _, err := body.Read(make([]byte, 1)); err != io.EOF {
			t.Fatal(err)
		}
		time.Sleep(250 * time.Millisecond)
		synctest.Wait()
		if got := watchdog.outcome(); got != "" {
			t.Fatalf("time waiting for the client charged to the engine: %q", got)
		}
		time.Sleep(750 * time.Millisecond)
		synctest.Wait()
		if got := watchdog.outcome(); got != pdfFailed {
			t.Fatalf("engine stall after upload = %q, want failed", got)
		}
	})
}

func TestPDFDoorRefusesAtCeiling(t *testing.T) {
	var calls atomic.Int32
	fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); io.WriteString(w, "%PDF-invoice") })
	acct := planAccount(t, fx.consoleFixture, 501)
	capsApp(t, fx.consoleFixture, acct, "shop")
	fx.sqid = acct.Sqid
	fx.token = serviceToken(t, fx.st, acct.ID, "pdf", "shop", svcrole.Service)
	fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 100)
	now := time.Now().UTC()
	recordPlanPDFs(t, fx.st, acct.Sqid, 200, now)
	// More than the default burst: refusals must leave every token available.
	for range 21 {
		resp := fx.request(t, pdfHTMLRoute, nil, nil)
		var body map[string]string
		err := json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 402 || body["error"] != pdfCapAt200 {
			t.Fatalf("refusal = %d %v, %v", resp.StatusCode, body, err)
		}
		if row := fx.row(t, pdfRefused, 402); row.Reason != pdfReasonPlanCap {
			t.Fatalf("reason = %q", row.Reason)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("plan refusal reached engine")
	}
	if got := countWhere(t, fx.st, "pdf_renders", "account = ? AND outcome = 'refused' AND status = 402", acct.Sqid); got != 21 {
		t.Fatalf("refused rows = %d", got)
	}
	fx.srv.pdfLimiter.mu.Lock()
	total, accounts := fx.srv.pdfLimiter.total, len(fx.srv.pdfLimiter.accounts)
	fx.srv.pdfLimiter.mu.Unlock()
	if total != 0 || accounts != 0 {
		t.Fatalf("refusals touched limiter: total %d, accounts %d", total, accounts)
	}
	// Cheap route refusal still wins over the exhausted plan.
	pdfWantError(t, fx.request(t, "healthz", nil, nil), 404, "pdf.unknown_route")
	fx.row(t, pdfRefused, 404)
	// A plan increase is effective immediately, with the full burst intact.
	fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 200)
	resp := fx.request(t, pdfHTMLRoute, nil, nil)
	_, err := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 || calls.Load() != 1 {
		t.Fatalf("larger plan = %d, calls %d, %v", resp.StatusCode, calls.Load(), err)
	}
	fx.row(t, pdfRendered, 200)
}

func TestPDFDoorPlanCheckFailure(t *testing.T) {
	for _, failure := range []string{"catalog", "count"} {
		t.Run(failure, func(t *testing.T) {
			var calls atomic.Int32
			fx := newPDFDoorFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
			acct := planAccount(t, fx.consoleFixture, 501)
			capsApp(t, fx.consoleFixture, acct, "shop")
			fx.sqid = acct.Sqid
			fx.token = serviceToken(t, fx.st, acct.ID, "pdf", "shop", svcrole.Service)
			fx.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 100)
			if failure == "catalog" {
				fx.srv.cfg.PlanCatalog.DefaultPlan = "missing"
			} else if _, err := fx.st.db.Exec(`DROP TABLE pdf_renders`); err != nil {
				t.Fatal(err)
			}
			resp := fx.request(t, pdfHTMLRoute, nil, nil)
			var body map[string]string
			err := json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusBadGateway || body["error"] != planCheckFailedCopy {
				t.Errorf("plan failure = %d %v, %v", resp.StatusCode, body, err)
			}
			fx.row(t, pdfFailed, http.StatusBadGateway)
			if calls.Load() != 0 {
				t.Error("failed plan check reached engine")
			}
			fx.srv.pdfLimiter.mu.Lock()
			total, accounts := fx.srv.pdfLimiter.total, len(fx.srv.pdfLimiter.accounts)
			fx.srv.pdfLimiter.mu.Unlock()
			if total != 0 || accounts != 0 {
				t.Errorf("failed plan check touched limiter: total %d, accounts %d", total, accounts)
			}
			if failure == "catalog" {
				if got := countWhere(t, fx.st, "pdf_renders", "account = ? AND outcome = 'failed' AND status = 502", acct.Sqid); got != 1 {
					t.Errorf("failed rows = %d", got)
				}
				if n, err := fx.st.AccountPDFRenders(t.Context(), acct.Sqid, pdfMonthStart(time.Now())); err != nil || n != 0 {
					t.Errorf("rendered count = %d, %v; want 0", n, err)
				}
			}
		})
	}
}
