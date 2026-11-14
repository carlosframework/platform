package mailsubmit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// recorder is a Forwarder that records what it was asked and answers as
// told.
type recorder struct {
	mu         sync.Mutex
	calls      []SendRequest
	status     int
	ans        Answer
	retryAfter string
	err        error
}

func (f *recorder) Send(_ context.Context, req SendRequest) (int, Answer, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	if f.err != nil {
		return 0, Answer{}, "", f.err
	}
	return f.status, f.ans, f.retryAfter, nil
}

func (f *recorder) n() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

var routeA = registry.Route{Host: "a.shop.example.com", Account: "abcxyz", App: "docs"}

const goodRaw = "From: Docs <hello@docs.example.com>\r\nTo: x@example.org\r\nSubject: hi\r\n\r\nbody\r\n"

func mux(t *testing.T, rt registry.Route, token func() (string, error), fwd Forwarder) *http.ServeMux {
	t.Helper()
	m := http.NewServeMux()
	Mount(m, rt, token, fwd, func(string, string) bool { return true })
	return m
}

func staticToken(tok string) func() (string, error) {
	return func() (string, error) { return tok, nil }
}

func envelope(from string, to []string, raw string) string {
	b, _ := json.Marshal(map[string]any{"from": from, "to": to, "raw": base64.StdEncoding.EncodeToString([]byte(raw))})
	return string(b)
}

func post(m http.Handler, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/mail", strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, req)
	return w
}

func code(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var a Answer
	_ = json.Unmarshal(w.Body.Bytes(), &a)
	return a.Code
}

// Test 8.2: a message on host A's socket is stamped A, whatever the body
// says.
func TestMailVerbStampsSocketRoute(t *testing.T) {
	fwd := &recorder{status: 200, ans: Answer{MessageID: "m-1"}}
	m := mux(t, routeA, staticToken("tok"), fwd)
	var body map[string]any
	_ = json.Unmarshal([]byte(envelope("hello@docs.example.com", []string{"x@example.org"}, goodRaw)), &body)
	body["host"], body["account"], body["app"], body["sender"] = "b.other.example.com", "x", "y", "z"
	raw, _ := json.Marshal(body)
	w := post(m, "tok", string(raw))
	if w.Code != 200 {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if fwd.n() != 1 {
		t.Fatalf("forwarded %d times", fwd.n())
	}
	got := fwd.calls[0]
	if got.Account != "abcxyz" || got.App != "docs" || got.Host != "a.shop.example.com" {
		t.Fatalf("stamped %+v, want the socket's route", got)
	}
	if got.From != "hello@docs.example.com" || len(got.To) != 1 || string(got.Raw) != goodRaw {
		t.Fatalf("forwarded %+v", got)
	}
	var a Answer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || a.MessageID != "m-1" {
		t.Fatalf("answer %s", w.Body)
	}
}

// A route with no valid account is stamped with the ops account, by
// release.RouteAccount's rule, never left empty.
func TestMailVerbStampsRouteAccountRule(t *testing.T) {
	fwd := &recorder{status: 200, ans: Answer{MessageID: "m"}}
	m := mux(t, registry.Route{Host: "h.example.com", App: "docs"}, staticToken("tok"), fwd)
	post(m, "tok", envelope("a@b.example.com", []string{"x@example.org"}, goodRaw))
	if fwd.n() != 1 || fwd.calls[0].Account != release.OpsAccount {
		t.Fatalf("calls %+v, want the ops account", fwd.calls)
	}
}

func TestMailVerbAuth(t *testing.T) {
	fwd := &recorder{status: 200, ans: Answer{MessageID: "m"}}
	tok := "first"
	m := mux(t, routeA, func() (string, error) { return tok, nil }, fwd)
	body := envelope("a@docs.example.com", []string{"x@example.org"}, goodRaw)
	for _, bearer := range []string{"", "wrong", "first "} {
		if w := post(m, bearer, body); w.Code != http.StatusUnauthorized {
			t.Fatalf("bearer %q = %d, want 401", bearer, w.Code)
		}
	}
	// Not a Bearer header at all.
	req := httptest.NewRequest(http.MethodPost, "/v1/mail", strings.NewReader(body))
	req.Header.Set("Authorization", "first")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("a bare token = %d", w.Code)
	}
	if fwd.n() != 0 {
		t.Fatal("forwarded without a good bearer")
	}
	if w := post(m, "first", body); w.Code != 200 {
		t.Fatalf("the right bearer = %d", w.Code)
	}
	// The token is re-read per request: after a rotation the old one fails
	// and the new one works.
	tok = "second"
	if w := post(m, "first", body); w.Code != http.StatusUnauthorized {
		t.Fatalf("the rotated-out token = %d", w.Code)
	}
	if w := post(m, "second", body); w.Code != 200 {
		t.Fatalf("the rotated-in token = %d", w.Code)
	}
}

// Plan round 1 P2-6: an empty or unreadable token refuses everything,
// including a request that carries an empty bearer.
func TestMailVerbRefusesEmptyToken(t *testing.T) {
	for name, tr := range map[string]func() (string, error){
		"empty":      staticToken(""),
		"unreadable": func() (string, error) { return "", errors.New("env file gone") },
		"error with a value": func() (string, error) {
			return "tok", errors.New("partial read")
		},
	} {
		t.Run(name, func(t *testing.T) {
			fwd := &recorder{status: 200, ans: Answer{MessageID: "m"}}
			m := mux(t, routeA, tr, fwd)
			body := envelope("a@docs.example.com", []string{"x@example.org"}, goodRaw)
			for _, auth := range []string{"Bearer ", "Bearer", "", "Bearer tok", "Bearer anything"} {
				req := httptest.NewRequest(http.MethodPost, "/v1/mail", strings.NewReader(body))
				if auth != "" {
					req.Header.Set("Authorization", auth)
				}
				w := httptest.NewRecorder()
				m.ServeHTTP(w, req)
				if w.Code != http.StatusUnauthorized {
					t.Errorf("Authorization %q = %d, want 401", auth, w.Code)
				}
			}
			if fwd.n() != 0 {
				t.Fatalf("forwarded %d times", fwd.n())
			}
		})
	}
}

func TestMailVerbLimits(t *testing.T) {
	fwd := &recorder{status: 200, ans: Answer{MessageID: "m"}}
	m := mux(t, routeA, staticToken("tok"), fwd)
	many := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "x@example.org"
		}
		return out
	}
	big := strings.Repeat("a", MaxRaw+1)
	for name, body := range map[string]string{
		"raw over MaxRaw":    envelope("a@docs.example.com", []string{"x@example.org"}, big),
		"51 recipients":      envelope("a@docs.example.com", many(51), goodRaw),
		"no recipients":      envelope("a@docs.example.com", nil, goodRaw),
		"an empty recipient": envelope("a@docs.example.com", []string{"x@example.org", " "}, goodRaw),
		"no from":            envelope("", []string{"x@example.org"}, goodRaw),
		"empty raw":          envelope("a@docs.example.com", []string{"x@example.org"}, ""),
		"bad base64":         `{"from":"a@docs.example.com","to":["x@example.org"],"raw":"!!!not base64"}`,
		"not JSON":           `from=a`,
		"body over MaxBody":  `{"from":"a@docs.example.com","to":["x@example.org"],"raw":"` + strings.Repeat("A", MaxBody+8) + `"}`,
	} {
		w := post(m, "tok", body)
		if w.Code != http.StatusBadRequest || code(t, w) != CodeBadRequest {
			t.Errorf("%s: %d %s, want 400 BAD_REQUEST", name, w.Code, w.Body)
		}
	}
	if fwd.n() != 0 {
		t.Fatalf("forwarded %d bad requests", fwd.n())
	}
	// The boundaries themselves are accepted.
	if w := post(m, "tok", envelope("a@docs.example.com", many(50), strings.Repeat("a", MaxRaw))); w.Code != 200 {
		t.Fatalf("50 recipients and MaxRaw bytes = %d %s", w.Code, w.Body)
	}
}

func TestMailVerbPassesThroughAnswers(t *testing.T) {
	body := envelope("a@docs.example.com", []string{"x@example.org"}, goodRaw)
	fwd := &recorder{status: 429, ans: Answer{Code: CodeCapReached}, retryAfter: "3600"}
	w := post(mux(t, routeA, staticToken("tok"), fwd), "tok", body)
	if w.Code != 429 || w.Header().Get("Retry-After") != "3600" || code(t, w) != CodeCapReached {
		t.Fatalf("got %d %q %s", w.Code, w.Header().Get("Retry-After"), w.Body)
	}
	for _, c := range []struct {
		status int
		code   string
	}{{403, CodeFromNotAllowed}, {403, CodeRouteNotOnBox}, {403, CodeSubmissionOff}, {400, CodeRejected}, {429, CodePaused}, {429, CodeRate}, {503, CodeMailerUnavailable}} {
		w := post(mux(t, routeA, staticToken("tok"), &recorder{status: c.status, ans: Answer{Code: c.code}}), "tok", body)
		if w.Code != c.status || code(t, w) != c.code {
			t.Errorf("%d %s came back as %d %s", c.status, c.code, w.Code, w.Body)
		}
	}
	// A transport error, an unexpected status, a 200 with no id or a
	// refusal with no code is MAILER_UNAVAILABLE.
	for name, f := range map[string]*recorder{
		"dial error":     {err: errors.New("connection refused")},
		"404":            {status: 404, ans: Answer{Code: "x"}},
		"500":            {status: 500, ans: Answer{Code: "x"}},
		"200 with no id": {status: 200},
		"403 no code":    {status: 403},
	} {
		w := post(mux(t, routeA, staticToken("tok"), f), "tok", body)
		if w.Code != 503 || code(t, w) != CodeMailerUnavailable {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

// The verb is POST only; nothing else is served.
func TestMailVerbIsPostOnly(t *testing.T) {
	m := mux(t, routeA, staticToken("tok"), &recorder{status: 200, ans: Answer{MessageID: "m"}})
	req := httptest.NewRequest(http.MethodGet, "/v1/mail", nil)
	req.Header.Set("Authorization", "Bearer tok")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET = %d", w.Code)
	}
}

// blockingForwarder holds every send until released.
type blockingForwarder struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingForwarder) Send(context.Context, SendRequest) (int, Answer, string, error) {
	b.started <- struct{}{}
	<-b.release
	return 200, Answer{MessageID: "m"}, "", nil
}

// One control socket has at most MaxInFlightPerSocket messages in the
// agent at once; the next is 429 RATE, Retry-After 1, and is not forwarded.
// Another socket is not held up by it.
func TestMailVerbBoundsInFlightPerSocket(t *testing.T) {
	fwd := &blockingForwarder{started: make(chan struct{}, 8), release: make(chan struct{})}
	m := mux(t, routeA, staticToken("tok"), fwd)
	body := envelope("a@docs.example.com", []string{"x@example.org"}, goodRaw)
	var wg sync.WaitGroup
	for i := 0; i < MaxInFlightPerSocket; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); post(m, "tok", body) }()
		<-fwd.started
	}
	over := make(chan *httptest.ResponseRecorder, 1)
	go func() { over <- post(m, "tok", body) }()
	var w *httptest.ResponseRecorder
	select {
	case w = <-over:
	case <-time.After(3 * time.Second):
		close(fwd.release)
		t.Fatal("a send over the bound was forwarded and is waiting on the mailer")
	}
	if w.Code != http.StatusTooManyRequests || code(t, w) != CodeRate || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("over the bound: %d %s %q", w.Code, w.Body, w.Header().Get("Retry-After"))
	}
	other := &blockingForwarder{started: make(chan struct{}, 1), release: make(chan struct{})}
	close(other.release)
	if w := post(mux(t, registry.Route{Host: "b.example.com", Account: "abcxyz", App: "docs"}, staticToken("tok"), other), "tok", body); w.Code != 200 {
		t.Fatalf("another socket was held up: %d", w.Code)
	}
	close(fwd.release)
	wg.Wait()
	if w := post(m, "tok", body); w.Code != 200 {
		t.Fatalf("after the in-flight sends finished: %d", w.Code)
	}
}

// readCounter is a request body that counts the bytes read from it.
type readCounter struct {
	io.Reader
	n int
}

func (r *readCounter) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.n += n
	return n, err
}

// Fable P2-9: an app that is not switched is answered 403 SUBMISSION_OFF
// before a byte of its body is read, and the mailer is never asked.
func TestVerbRefusesAnUnswitchedAppBeforeTheBody(t *testing.T) {
	fwd := &recorder{status: 200, ans: Answer{MessageID: "m"}}
	for name, switched := range map[string]func(string, string) bool{
		"off":       func(string, string) bool { return false },
		"no switch": nil,
	} {
		m := http.NewServeMux()
		Mount(m, routeA, staticToken("tok"), fwd, switched)
		body := &readCounter{Reader: strings.NewReader(envelope("hello@docs.example.com", []string{"x@example.org"}, goodRaw))}
		req := httptest.NewRequest(http.MethodPost, "/v1/mail", body)
		req.Header.Set("Authorization", "Bearer tok")
		w := httptest.NewRecorder()
		m.ServeHTTP(w, req)
		var ans Answer
		_ = json.Unmarshal(w.Body.Bytes(), &ans)
		if w.Code != http.StatusForbidden || ans.Code != CodeSubmissionOff {
			t.Errorf("%s: %d %s, want 403 SUBMISSION_OFF", name, w.Code, w.Body.String())
		}
		if body.n != 0 {
			t.Errorf("%s: %d body bytes read", name, body.n)
		}
	}
	if fwd.n() != 0 {
		t.Fatalf("the mailer was asked %d times", fwd.n())
	}
}

// Fable P2-9: at most MaxInFlight messages in the agent from every socket
// together; the next is 503 MAILER_UNAVAILABLE.
func TestVerbGlobalInFlightBound(t *testing.T) {
	for i := 0; i < MaxInFlight; i++ {
		globalInflight <- struct{}{}
	}
	defer func() {
		for i := 0; i < MaxInFlight; i++ {
			<-globalInflight
		}
	}()
	fwd := &recorder{status: 200, ans: Answer{MessageID: "m"}}
	w := post(mux(t, routeA, staticToken("tok"), fwd), "tok", envelope("hello@docs.example.com", []string{"x@example.org"}, goodRaw))
	var ans Answer
	_ = json.Unmarshal(w.Body.Bytes(), &ans)
	if w.Code != http.StatusServiceUnavailable || ans.Code != CodeMailerUnavailable || fwd.n() != 0 {
		t.Fatalf("with the agent full: %d %s, %d sends", w.Code, w.Body.String(), fwd.n())
	}
}
