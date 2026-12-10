package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

var pdfRoutes = map[string]bool{
	"forms/chromium/convert/html":        true,
	"forms/chromium/convert/url":         true,
	"forms/chromium/convert/markdown":    true,
	"forms/chromium/screenshot/html":     true,
	"forms/chromium/screenshot/url":      true,
	"forms/chromium/screenshot/markdown": true,
	"forms/libreoffice/convert":          true,
	"forms/pdfengines/merge":             true,
	"forms/pdfengines/split":             true,
	"forms/pdfengines/flatten":           true,
	"forms/pdfengines/convert":           true,
	"forms/pdfengines/metadata/read":     true,
	"forms/pdfengines/metadata/write":    true,
	"forms/pdfengines/encrypt":           true,
	"forms/pdfengines/embed":             true,
}

func pdfRoute(wild string) (string, bool) {
	if !pdfRoutes[wild] {
		return "", false
	}
	return wild, true
}

type pdfOutcome string

const (
	pdfRendered    pdfOutcome = "rendered"
	pdfEngineError pdfOutcome = "engine_error"
	pdfRefused     pdfOutcome = "refused"
	pdfAborted     pdfOutcome = "aborted"
	pdfFailed      pdfOutcome = "failed"
)

// pdfReason says why the door refused a request (#1870). It is stored on
// refused rows only; every other outcome stores "". Rows from consoles
// before #1870 have "" too.
type pdfReason string

const (
	pdfReasonUnknownRoute    pdfReason = "unknown_route"
	pdfReasonWebhook         pdfReason = "webhook"
	pdfReasonUnconfigured    pdfReason = "unconfigured"
	pdfReasonTooLarge        pdfReason = "too_large"
	pdfReasonPlanCap         pdfReason = "plan_cap"
	pdfReasonAppInflight     pdfReason = "app_inflight"
	pdfReasonAccountInflight pdfReason = "account_inflight"
	pdfReasonRate            pdfReason = "rate"
	pdfReasonTotalInflight   pdfReason = "total_inflight"
)

// pdfRequestedRouteMax bounds the route stored for an unknown-route
// refusal, which the caller chose.
const pdfRequestedRouteMax = 100

// pdfRequestedRoute is what an unknown-route row stores as its route: the
// escaped path the caller asked for, printable ASCII only, at most
// pdfRequestedRouteMax bytes including a closing "..." when cut. It is a
// label for operators, never matched against pdfRoutes.
func pdfRequestedRoute(raw string) string {
	clean := strings.Map(func(r rune) rune {
		if r < 0x21 || r > 0x7e {
			return -1
		}
		return r
	}, raw)
	if len(clean) > pdfRequestedRouteMax {
		clean = clean[:pdfRequestedRouteMax-3] + "..."
	}
	return clean
}

type pdfRenderRow struct {
	Account, App, Credential, Route string
	Outcome                         pdfOutcome
	Reason                          pdfReason
	Status                          int
	BytesIn, BytesOut               int64
	Duration                        time.Duration
	At                              time.Time
}

func (s *Server) handleAPIPDF(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	now := time.Now()
	clientCtx := r.Context()
	principal, _ := principalFrom(r.Context())
	row := pdfRenderRow{Account: acct.Sqid, App: app, Credential: principal.Name, Outcome: pdfRefused, At: now}
	out := &pdfResponseWriter{ResponseWriter: w}
	var input *pdfRequestBody
	var watchdog *pdfIdleWatchdog
	defer func() {
		interrupted := recover()
		if interrupted != nil || clientCtx.Err() != nil {
			row.Outcome = pdfAborted
		}
		if watchdog != nil {
			if outcome := watchdog.stop(); outcome != "" {
				row.Outcome = outcome
			}
		}
		if row.Outcome != pdfRefused {
			row.Reason = ""
		}
		row.Status, row.BytesOut = out.status, out.bytes
		if input != nil {
			row.BytesIn = input.bytes.Load()
		}
		row.Duration = time.Since(now)
		// Recording must remain possible after the caller disconnects.
		s.recordPDF(context.WithoutCancel(clientCtx), row)
		if interrupted != nil {
			panic(interrupted)
		}
	}()

	// The mux decodes PathValue. Split the escaped path at the fixed route
	// prefix instead, so an escaped slash can never become an allowed route.
	parts := strings.SplitN(r.URL.EscapedPath(), "/", 8)
	raw := ""
	if len(parts) == 8 {
		raw = parts[7]
	}
	route, ok := pdfRoute(raw)
	if !ok {
		row.Route, row.Reason = pdfRequestedRoute(raw), pdfReasonUnknownRoute
		jsonError(out, http.StatusNotFound, pdfText("pdf.unknown_route"))
		return
	}
	row.Route = route
	for name := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), "gotenberg-webhook-") {
			row.Reason = pdfReasonWebhook
			jsonError(out, http.StatusBadRequest, pdfText("pdf.webhook"))
			return
		}
	}
	if s.cfg.PDFEngine == "" {
		row.Reason = pdfReasonUnconfigured
		jsonError(out, http.StatusServiceUnavailable, pdfText("pdf.unconfigured"))
		return
	}
	if r.ContentLength > 32<<20 {
		row.Reason = pdfReasonTooLarge
		jsonError(out, http.StatusRequestEntityTooLarge, pdfText("pdf.too_large"))
		return
	}
	if err := s.pdfPlanCheck(r.Context(), acct, now); err != nil {
		if isPlanCap(err) {
			row.Reason = pdfReasonPlanCap
			jsonError(out, http.StatusPaymentRequired, err.Error())
		} else {
			log.Printf("console: pdf plan check %s: %v", acct.Sqid, err)
			row.Outcome = pdfFailed
			jsonError(out, http.StatusBadGateway, planCheckFailedCopy)
		}
		return
	}
	release, refusal := s.pdfLimiter.acquire(acct.Sqid, app, now)
	if refusal != nil {
		row.Reason = refusal.Reason
		out.Header().Set("Retry-After", strconv.Itoa(refusal.RetryAfter))
		jsonError(out, refusal.Status, refusal.Msg)
		return
	}
	defer release()

	engine, err := url.Parse(s.cfg.PDFEngine)
	if err != nil || engine.Scheme != "http" || engine.Hostname() == "" {
		log.Printf("console: invalid PDF engine address")
		row.Outcome = pdfFailed
		jsonError(out, http.StatusBadGateway, pdfText("pdf.engine_down"))
		return
	}
	timeout := s.pdfTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	idle := s.pdfIdleTimeout
	if idle <= 0 {
		idle = 60 * time.Second
	}
	rc := http.NewResponseController(w)
	ctx, cancel := context.WithCancel(clientCtx)
	defer cancel()
	watchdog = newPDFIdleWatchdog(idle, func() {
		cancel()
		// Transport closes the request body on cancellation. Wake any
		// pending read (including Close's drain) before it can hold a slot.
		_ = rc.SetReadDeadline(time.Now())
	})
	defer watchdog.stop()
	out.rc, out.watchdog = rc, watchdog
	input = &pdfRequestBody{ReadCloser: http.MaxBytesReader(out, r.Body, 32<<20), rc: rc, watchdog: watchdog}
	r = r.Clone(ctx)
	r.Body = input
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	transport.ResponseHeaderTimeout = timeout
	defer transport.CloseIdleConnections()
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &url.URL{Scheme: engine.Scheme, Host: engine.Host, Path: "/" + route}
			pr.Out.Host = engine.Host
			pr.Out.Header = make(http.Header)
			for _, key := range []string{"Content-Type", "Content-Length", "Gotenberg-Output-Filename", "Gotenberg-Trace"} {
				if values := pr.In.Header.Values(key); len(values) != 0 {
					pr.Out.Header[key] = append([]string(nil), values...)
				}
			}
			// An absent User-Agent would make Transport add its own.
			pr.Out.Header["User-Agent"] = nil
			pr.Out.Trailer = nil
			pr.Out.Close = false
		},
		Transport: pdfRoundTripper(func(req *http.Request) (*http.Response, error) {
			resp, engineErr := transport.RoundTrip(req)
			if resp != nil {
				// Transport fills trailers on its response at EOF. Give the
				// proxy a separate response so those headers stay private.
				filtered := *resp
				filtered.Trailer = nil
				resp = &filtered
			}
			return resp, engineErr
		}),
		ModifyResponse: func(resp *http.Response) error {
			pdfFilterResponseHeaders(resp.Header)
			resp.Trailer = nil
			watchdog.progress()
			resp.Body = &pdfResponseBody{ReadCloser: resp.Body, remaining: 64 << 20, watchdog: watchdog}
			row.Outcome = pdfEngineError
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				row.Outcome = pdfRendered
			}
			return pdfExplainEngineError(resp)
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			var tooLarge *http.MaxBytesError
			var network net.Error
			switch {
			case input.tooLarge.Load() || errors.As(err, &tooLarge):
				row.Outcome, row.Reason = pdfRefused, pdfReasonTooLarge
				jsonError(w, http.StatusRequestEntityTooLarge, pdfText("pdf.too_large"))
			case watchdog.outcome() == pdfFailed:
				row.Outcome = pdfFailed
				jsonError(w, http.StatusGatewayTimeout, pdfText("pdf.engine_timeout"))
			case input.aborted.Load() || clientCtx.Err() == context.Canceled || watchdog.outcome() == pdfAborted:
				row.Outcome = pdfAborted
			case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &network) && network.Timeout()):
				row.Outcome = pdfFailed
				jsonError(w, http.StatusGatewayTimeout, pdfText("pdf.engine_timeout"))
			default:
				row.Outcome = pdfFailed
				jsonError(w, http.StatusBadGateway, pdfText("pdf.engine_down"))
			}
		},
	}
	proxy.ServeHTTP(out, r)
	if row.Outcome == pdfAborted {
		panic(http.ErrAbortHandler)
	}
	// Flush buffered bytes before releasing the slot or counting a render.
	// Keep the deadline for net/http's final chunked terminator too.
	if err := out.FlushError(); err != nil {
		row.Outcome = pdfAborted
		panic(http.ErrAbortHandler)
	}
}

type pdfRoundTripper func(*http.Request) (*http.Response, error)

func (f pdfRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type pdfRequestBody struct {
	io.ReadCloser
	bytes    atomic.Int64
	tooLarge atomic.Bool
	aborted  atomic.Bool
	rc       *http.ResponseController
	watchdog *pdfIdleWatchdog
}

func (b *pdfRequestBody) Read(p []byte) (n int, err error) {
	b.watchdog.clientStart()
	defer func() { b.watchdog.clientDone(err) }()
	if err = b.watchdog.readDeadline(b.rc, time.Now().Add(b.watchdog.idle)); err != nil {
		b.aborted.Store(true)
		return 0, err
	}
	n, err = b.ReadCloser.Read(p)
	if err == io.EOF {
		_ = b.watchdog.readDeadline(b.rc, time.Time{})
	} else if err != nil {
		b.aborted.Store(true)
	}
	b.bytes.Add(int64(n))
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		b.tooLarge.Store(true)
	}
	return n, err
}

type pdfResponseBody struct {
	io.ReadCloser
	remaining int64
	watchdog  *pdfIdleWatchdog
}

func (b *pdfResponseBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining == 0 {
		var probe [1]byte
		n, err := b.ReadCloser.Read(probe[:])
		if n != 0 {
			return 0, errors.New("console: PDF response exceeds 64 MiB")
		}
		return 0, err
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.ReadCloser.Read(p)
	b.remaining -= int64(n)
	if n > 0 {
		b.watchdog.progress()
	}
	return n, err
}

type pdfResponseWriter struct {
	http.ResponseWriter
	status   int
	bytes    int64
	rc       *http.ResponseController
	watchdog *pdfIdleWatchdog
}

func (w *pdfResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *pdfResponseWriter) WriteHeader(status int) {
	// ReverseProxy forwards informational responses before ModifyResponse.
	if status < 200 {
		pdfFilterResponseHeaders(w.Header())
	}
	if status >= 200 && w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *pdfResponseWriter) Write(p []byte) (n int, err error) {
	if w.watchdog != nil {
		w.watchdog.clientStart()
		defer func() { w.watchdog.clientDone(err) }()
		if err = w.writeDeadline(); err != nil {
			return 0, err
		}
	}
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err = w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *pdfResponseWriter) writeDeadline() error {
	err := w.rc.SetWriteDeadline(time.Now().Add(w.watchdog.idle))
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

func (w *pdfResponseWriter) FlushError() (err error) {
	w.watchdog.clientStart()
	defer func() { w.watchdog.clientDone(err) }()
	if err = w.writeDeadline(); err != nil {
		return err
	}
	err = w.rc.Flush()
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

// The engine owns the timer between client I/O calls. While a client read,
// write or flush is pending, the timer bounds that call instead. Completing
// client I/O records its timeout before returning ownership to the engine,
// which gets a fresh interval: time waiting for the client is not engine idle.
type pdfIdleWatchdog struct {
	mu       sync.Mutex
	idle     time.Duration
	deadline time.Time
	timer    *time.Timer
	cancel   func()
	clients  int
	expired  pdfOutcome
	stopped  bool
}

func newPDFIdleWatchdog(idle time.Duration, cancel func()) *pdfIdleWatchdog {
	w := &pdfIdleWatchdog{idle: idle, deadline: time.Now().Add(idle), cancel: cancel}
	w.timer = time.AfterFunc(idle, w.expire)
	return w
}

func (w *pdfIdleWatchdog) expire() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || w.expired != "" {
		return
	}
	// Reset can race an already dispatched callback. Recheck progress
	// under the same lock before cancelling a transfer.
	if left := time.Until(w.deadline); left > 0 {
		w.timer.Reset(left)
		return
	}
	w.expired = pdfFailed
	if w.clients > 0 {
		w.expired = pdfAborted
	}
	w.cancel()
}

// Serialize renewal with expiry so a late upload read cannot undo the
// deadline that wakes Transport's cancelled request-body reader.
func (w *pdfIdleWatchdog) readDeadline(rc *http.ResponseController, deadline time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.expired != "" || w.stopped {
		return context.Canceled
	}
	err := rc.SetReadDeadline(deadline)
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

func (w *pdfIdleWatchdog) progress() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.stopped && w.expired == "" && w.clients == 0 {
		w.deadline = time.Now().Add(w.idle)
		w.timer.Reset(w.idle)
	}
}

func (w *pdfIdleWatchdog) clientStart() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clients++
	if !w.stopped && w.expired == "" && w.clients == 1 {
		w.deadline = time.Now().Add(w.idle)
		w.timer.Reset(w.idle)
	}
}

func (w *pdfIdleWatchdog) clientDone(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clients--
	if w.stopped || w.expired != "" {
		return
	}
	// A socket deadline can beat the timer callback. Keep its attribution
	// even after the client call returns and Transport starts cleaning up.
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		w.expired = pdfAborted
		w.timer.Stop()
		w.cancel()
		return
	}
	if w.clients == 0 {
		w.deadline = time.Now().Add(w.idle)
		w.timer.Reset(w.idle)
	}
}

func (w *pdfIdleWatchdog) outcome() pdfOutcome {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.expired
}

func (w *pdfIdleWatchdog) stop() pdfOutcome {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	w.timer.Stop()
	return w.expired
}

// pdfEngineErrorKeys are the engine answers the door rewords (#1816), so
// the caller can tell its own input (400), its own page (409) and the
// engine's trouble (503) apart. Other statuses pass through as sent.
var pdfEngineErrorKeys = map[int]string{
	http.StatusBadRequest:         "pdf.engine_bad_request",
	http.StatusConflict:           "pdf.engine_page_failed",
	http.StatusServiceUnavailable: "pdf.engine_unavailable",
}

// pdfExplainEngineError replaces a 400, 409 or 503 engine body with the
// door's JSON error carrying the engine's reason. A 503 gains the same
// Retry-After as the door's own busy refusal.
func pdfExplainEngineError(resp *http.Response) error {
	key, ok := pdfEngineErrorKeys[resp.StatusCode]
	if !ok {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"error": pdfText(key, pdfEngineReason(raw, resp.StatusCode))})
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Del("Content-Disposition")
	resp.Header.Set("Content-Type", "application/json")
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	if resp.StatusCode == http.StatusServiceUnavailable {
		resp.Header.Set("Retry-After", "2")
	}
	return nil
}

// pdfEngineReason turns an engine's plain-text error into one line for the
// door's message: control characters dropped, whitespace runs folded to a
// space, a final full stop dropped (the message adds its own), at most 500
// characters including a closing "..." when cut.
func pdfEngineReason(raw []byte, status int) string {
	text := strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(string(raw), ""))
	text = strings.TrimRight(strings.Join(strings.Fields(text), " "), ". ")
	if text == "" {
		return http.StatusText(status)
	}
	if runes := []rune(text); len(runes) > 500 {
		text = string(runes[:497]) + "..."
	}
	return text
}

func pdfFilterResponseHeaders(header http.Header) {
	for key := range header {
		switch http.CanonicalHeaderKey(key) {
		case "Content-Type", "Content-Disposition", "Gotenberg-Trace":
		default:
			delete(header, key)
		}
	}
}
