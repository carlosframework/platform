package pushsubmit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

const testToken = "c0ffee00deadbeef0badf00d5ca1ab1e0ddba11c0ffee00deadbeef0badf00d5"

// recorder is a Forwarder that records stamped requests and answers with
// status/ans/retry, or blocks until release is closed.
type recorder struct {
	mu      sync.Mutex
	calls   []SendRequest
	status  int
	ans     Answer
	retry   string
	err     error
	release chan struct{}
	entered chan struct{}
}

func (r *recorder) Send(ctx context.Context, req SendRequest) (int, Answer, string, error) {
	r.mu.Lock()
	r.calls = append(r.calls, req)
	rel, ent := r.release, r.entered
	r.mu.Unlock()
	if rel != nil {
		ent <- struct{}{}
		<-rel
	}
	if r.err != nil {
		return 0, Answer{}, "", r.err
	}
	if r.status == 0 {
		return http.StatusOK, Answer{Status: 200, APNsID: "0a6f8c1e-6c1b-4b8e-9d3c-2f0a1b2c3d4e"}, "", nil
	}
	return r.status, r.ans, r.retry, r.err
}

var route = registry.Route{Host: "lagged.equipo.oficina.works", Account: "abcxyz", App: "equipo"}

func mount(fwd Forwarder, paused func(string, string) bool) *http.ServeMux {
	mux := http.NewServeMux()
	Mount(mux, route, func() (string, error) { return "secret", nil }, fwd, paused)
	return mux
}

func body(extra map[string]any) []byte {
	m := map[string]any{
		"device_token": testToken, "topic": "works.oficina.equipo", "push_type": "alert", "priority": 10,
		"environment": "production", "payload": map[string]any{"aps": map[string]any{"alert": "zq-payload-canary"}},
	}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return b
}

func post(mux http.Handler, bearer string, b io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/push", b)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) Answer {
	t.Helper()
	var a Answer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	return a
}

// A body naming another account, app or host is stamped with the socket's
// route only (Review Focus 3).
func TestPushVerbStampsSocketRoute(t *testing.T) {
	rec := &recorder{}
	res := post(mount(rec, nil), "secret", bytes.NewReader(body(map[string]any{"account": "otheracct", "app": "docs", "host": "evil.example.com"})))
	if res.Code != 200 {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	if len(rec.calls) != 1 {
		t.Fatalf("%d calls", len(rec.calls))
	}
	c := rec.calls[0]
	if c.Account != "abcxyz" || c.App != "equipo" || c.Host != route.Host {
		t.Fatalf("stamped %s/%s/%s", c.Account, c.App, c.Host)
	}
	// The compacted payload is what is forwarded.
	if string(c.Payload) != `{"aps":{"alert":"zq-payload-canary"}}` {
		t.Fatalf("payload %s", c.Payload)
	}
	if a := decode(t, res); a.Status != 200 || a.APNsID == "" {
		t.Fatalf("answer %+v", a)
	}
}

func TestPushVerbBearer(t *testing.T) {
	rec := &recorder{}
	for _, c := range []struct {
		name   string
		token  func() (string, error)
		bearer string
	}{
		{"missing", func() (string, error) { return "secret", nil }, ""},
		{"wrong", func() (string, error) { return "secret", nil }, "nope"},
		{"empty token file", func() (string, error) { return "", nil }, ""},
		{"unreadable token file", func() (string, error) { return "", errors.New("gone") }, "secret"},
	} {
		mux := http.NewServeMux()
		Mount(mux, route, c.token, rec, nil)
		if res := post(mux, c.bearer, bytes.NewReader(body(nil))); res.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d", c.name, res.Code)
		}
	}
	if len(rec.calls) != 0 {
		t.Fatal("an unauthorized push was forwarded")
	}
}

// failReader fails the test if the verb reads the body.
type failReader struct{ t *testing.T }

func (f failReader) Read([]byte) (int, error) {
	f.t.Error("the body was read")
	return 0, io.EOF
}

// A paused app is refused before its body is read, with Retry-After 300
// (Review Focus 8).
func TestPausedAppRefusedBeforeBody(t *testing.T) {
	rec := &recorder{}
	paused := func(acct, app string) bool { return acct == "abcxyz" && app == "equipo" }
	res := post(mount(rec, paused), "secret", failReader{t})
	if res.Code != 429 || decode(t, res).Code != CodePaused || res.Header().Get("Retry-After") != "300" {
		t.Fatalf("%d %s %q", res.Code, res.Body, res.Header().Get("Retry-After"))
	}
	if len(rec.calls) != 0 {
		t.Fatal("a paused push was forwarded")
	}
	// Resumed, it goes.
	if res := post(mount(rec, func(string, string) bool { return false }), "secret", bytes.NewReader(body(nil))); res.Code != 200 {
		t.Fatalf("resumed: %d", res.Code)
	}
}

// MaxInFlightPerSocket per socket (429 RATE), MaxInFlight across sockets
// (503 PUSHER_UNAVAILABLE).
func TestPushVerbInFlightBounds(t *testing.T) {
	rec := &recorder{release: make(chan struct{}), entered: make(chan struct{}, MaxInFlight)}
	mux := mount(rec, nil)
	var wg sync.WaitGroup
	for range MaxInFlightPerSocket {
		wg.Add(1)
		go func() { defer wg.Done(); post(mux, "secret", bytes.NewReader(body(nil))) }()
	}
	for range MaxInFlightPerSocket {
		<-rec.entered
	}
	res := post(mux, "secret", bytes.NewReader(body(nil)))
	if res.Code != 429 || decode(t, res).Code != CodeRate || res.Header().Get("Retry-After") != "1" {
		t.Fatalf("over the socket's bound: %d %s", res.Code, res.Body)
	}
	// Other sockets fill the agent's bound.
	rest := MaxInFlight - MaxInFlightPerSocket
	for i := range rest {
		other := http.NewServeMux()
		rt := route
		rt.Host = "h" + strings.Repeat("x", i+1) + ".example.com"
		Mount(other, rt, func() (string, error) { return "secret", nil }, rec, nil)
		wg.Add(1)
		go func() { defer wg.Done(); post(other, "secret", bytes.NewReader(body(nil))) }()
	}
	for range rest {
		<-rec.entered
	}
	last := http.NewServeMux()
	rt := route
	rt.Host = "last.example.com"
	Mount(last, rt, func() (string, error) { return "secret", nil }, rec, nil)
	res = post(last, "secret", bytes.NewReader(body(nil)))
	close(rec.release)
	wg.Wait()
	if res.Code != 503 || decode(t, res).Code != CodePusherUnavailable || res.Header().Get("Retry-After") != "5" {
		t.Fatalf("over the agent's bound: %d %s", res.Code, res.Body)
	}
}

// Only the pusher's shapes pass back; anything else is 503
// PUSHER_UNAVAILABLE.
func TestPushVerbPassesOnlyPusherShapes(t *testing.T) {
	for _, c := range []struct {
		name      string
		status    int
		ans       Answer
		retry     string
		err       error
		want      int
		wantCode  string
		wantRetry string
	}{
		{"Apple's 410", 200, Answer{Status: 410, APNsID: "x", Reason: "Unregistered", Timestamp: 5}, "", nil, 200, "", ""},
		{"topic refused", 403, Answer{Code: CodeTopicNotAllowed}, "", nil, 403, CodeTopicNotAllowed, ""},
		{"environment", 403, Answer{Code: CodeEnvironmentNotArmed}, "", nil, 403, CodeEnvironmentNotArmed, ""},
		{"rate", 429, Answer{Code: CodeRate}, "1", nil, 429, CodeRate, "1"},
		{"rate, no Retry-After", 429, Answer{Code: CodeRate}, "", nil, 429, CodeRate, "1"},
		{"Apple down", 503, Answer{Code: CodeAPNsUnavailable}, "60", nil, 503, CodeAPNsUnavailable, "60"},
		{"Apple down, junk Retry-After", 503, Answer{Code: CodeAPNsUnavailable}, "soon", nil, 503, CodeAPNsUnavailable, "60"},
		{"dial failure", 0, Answer{}, "", errors.New("no socket"), 503, CodePusherUnavailable, "5"},
		{"a 200 with no Apple status", 200, Answer{}, "", nil, 503, CodePusherUnavailable, "5"},
		{"a 200 with a code", 200, Answer{Status: 200, Code: CodeRate}, "", nil, 503, CodePusherUnavailable, "5"},
		{"an unknown code", 403, Answer{Code: "SOMETHING_NEW"}, "", nil, 503, CodePusherUnavailable, "5"},
		{"a code at the wrong status", 400, Answer{Code: CodeRate}, "", nil, 503, CodePusherUnavailable, "5"},
		{"a 500 page", 500, Answer{}, "", nil, 503, CodePusherUnavailable, "5"},
		{"a 401", 401, Answer{Code: CodeBadRequest}, "", nil, 503, CodePusherUnavailable, "5"},
	} {
		rec := &recorder{status: c.status, ans: c.ans, retry: c.retry, err: c.err}
		res := post(mount(rec, nil), "secret", bytes.NewReader(body(nil)))
		a := decode(t, res)
		if res.Code != c.want || a.Code != c.wantCode || res.Header().Get("Retry-After") != c.wantRetry {
			t.Errorf("%s: %d %+v %q", c.name, res.Code, a, res.Header().Get("Retry-After"))
		}
		if c.want == 200 && (a != c.ans) {
			t.Errorf("%s: Apple's answer changed: %+v", c.name, a)
		}
	}
}

// Shape refusals in the agent, with no forward.
func TestPushVerbRefusesShapeBeforeForwarding(t *testing.T) {
	rec := &recorder{}
	mux := mount(rec, nil)
	for _, b := range [][]byte{
		body(map[string]any{"device_token": "abc"}),
		body(map[string]any{"push_type": "voip"}),
		body(map[string]any{"payload": []int{1}}),
		[]byte(`{"device_token":`),
		append(body(nil)[:1], append([]byte(`"pad":"`+strings.Repeat("x", MaxBody)+`",`), body(nil)[1:]...)...),
	} {
		if res := post(mux, "secret", bytes.NewReader(b)); res.Code != 400 || decode(t, res).Code != CodeBadRequest {
			t.Errorf("%d %s", res.Code, res.Body)
		}
	}
	big := body(map[string]any{"payload": map[string]any{"a": strings.Repeat("x", MaxPayload)}})
	if res := post(mux, "secret", bytes.NewReader(big)); res.Code != 400 || decode(t, res).Code != CodePayloadTooLarge {
		t.Errorf("too large: %d %s", res.Code, res.Body)
	}
	if len(rec.calls) != 0 {
		t.Fatalf("%d forwarded", len(rec.calls))
	}
}

// The agent half of Review Focus 5: nothing the verb logs (it logs
// nothing; this holds it to that) carries the token or the payload, on
// any path.
func TestPushNeverLogsTokenOrPayload(t *testing.T) {
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	for _, rec := range []*recorder{{}, {status: 503, ans: Answer{Code: CodeAPNsUnavailable}}, {err: errors.New("dial " + testToken)}} {
		mux := mount(rec, nil)
		post(mux, "secret", bytes.NewReader(body(nil)))
		post(mux, "secret", bytes.NewReader(body(map[string]any{"topic": testToken})))
		post(mux, "wrong", bytes.NewReader(body(nil)))
		res := post(mux, "secret", bytes.NewReader(body(nil)))
		if strings.Contains(res.Body.String(), testToken) || strings.Contains(res.Body.String(), "zq-payload-canary") {
			t.Fatalf("an answer carries the token or payload: %s", res.Body)
		}
	}
	if s := buf.String(); strings.Contains(s, testToken) || strings.Contains(s, "zq-payload-canary") {
		t.Fatalf("the log carries the token or payload: %q", s)
	}
}
