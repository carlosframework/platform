package console

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/perf"
	"github.com/carlosframework/platform/internal/release"
)

// The perf middleware is wired in NewServer, so these run through the
// fixture's real Server: the same handler chain cmd/console serves.

// perfGet fetches u with c and returns the response with its body read
// and closed.
func perfGet(t *testing.T, c *http.Client, u string) (*http.Response, string) {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("GET %s: reading the body: %v", u, err)
	}
	return resp, string(body)
}

// waitPerfRequests blocks until the recorder holds at least n requests for
// screen (any method when method is ""), or fails the test after a bound.
// The middleware records a sample when the handler returns, which can be
// after the client has the whole response, so a test that reads the
// recorder right after a request must wait for that request's sample.
func waitPerfRequests(t *testing.T, srv *Server, screen, method string, n int) {
	t.Helper()
	count := func() (total int) {
		for _, g := range srv.PerfGroups() {
			if g.Screen == screen && (method == "" || g.Method == method) {
				total += g.Requests
			}
		}
		return total
	}
	deadline := time.Now().Add(10 * time.Second)
	for count() < n {
		if time.Now().After(deadline) {
			t.Fatalf("recorder has %d requests for %s %q after 10s, want %d: %+v", count(), method, screen, n, srv.PerfGroups())
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func findGroup(groups []perf.Group, screen string) *perf.Group {
	for i := range groups {
		if groups[i].Screen == screen {
			return &groups[i]
		}
	}
	return nil
}

var serverTimingApp = regexp.MustCompile(`^app;dur=[0-9.]+`)

func TestServerTimingOnAnAppPage(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	resp, _ := perfGet(t, c, fx.u("/apps/kass"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET app page = %d, want 200", resp.StatusCode)
	}
	st := resp.Header.Values("Server-Timing")
	if len(st) != 1 {
		t.Fatalf("Server-Timing headers = %q, want exactly one", st)
	}
	if !serverTimingApp.MatchString(st[0]) {
		t.Errorf("Server-Timing = %q, want it to start app;dur=", st[0])
	}
	if !strings.Contains(st[0], "render;dur=") {
		t.Errorf("Server-Timing = %q, want a render span", st[0])
	}
}

func TestPerfGroupsByPattern(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	perfGet(t, c, fx.u("/apps/kass"))
	waitPerfRequests(t, fx.srv, "GET /a/{sqid}/apps/{app}", "GET", 1)
	groups := fx.srv.PerfGroups()
	g := findGroup(groups, "GET /a/{sqid}/apps/{app}")
	if g == nil || g.Method != "GET" {
		t.Fatalf("no GET group for the app page pattern in %+v", groups)
	}
	for _, g := range groups {
		if strings.Contains(g.Screen, "kass") {
			t.Errorf("group screen %q carries a path segment", g.Screen)
		}
	}
}

func TestPerfGroupsMethodlessPattern(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	perfGet(t, c, fx.ts.URL+"/fleet/architecture")
	waitPerfRequests(t, fx.srv, "/fleet/architecture", "GET", 1)
	if g := findGroup(fx.srv.PerfGroups(), "/fleet/architecture"); g == nil {
		t.Fatalf("no group for /fleet/architecture in %+v", fx.srv.PerfGroups())
	}
}

func TestPerfGroupsNeverCarryPaths(t *testing.T) {
	fx := newConsoleFixture(t)
	c := newBrowser(t)
	perfGet(t, c, fx.ts.URL+"/invite/tok-abc123")
	perfGet(t, c, fx.ts.URL+"/no/such/path")
	waitPerfRequests(t, fx.srv, "GET /invite/{token}", "GET", 1)
	waitPerfRequests(t, fx.srv, "unmatched", "", 1)
	groups := fx.srv.PerfGroups()
	for _, g := range groups {
		if strings.Contains(g.Screen, "tok-abc123") || strings.Contains(g.Screen, "/no/such/path") {
			t.Errorf("group screen %q carries a path", g.Screen)
		}
	}
	if findGroup(groups, "unmatched") == nil {
		t.Errorf("no unmatched group in %+v", groups)
	}
	if findGroup(groups, "GET /invite/{token}") == nil {
		t.Errorf("no group for the invite pattern in %+v", groups)
	}
}

func TestHealthzIsNotMeasured(t *testing.T) {
	fx := newConsoleFixture(t)
	resp, _ := perfGet(t, newBrowser(t), fx.ts.URL+"/healthz")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200", resp.StatusCode)
	}
	if st := resp.Header.Values("Server-Timing"); len(st) != 0 {
		t.Errorf("/healthz carries Server-Timing %q, want none", st)
	}
	for _, g := range fx.srv.PerfGroups() {
		if strings.Contains(g.Screen, "healthz") {
			t.Errorf("/healthz was measured: group %+v", g)
		}
	}
}

func TestRenderTemplateErrorAnswers500(t *testing.T) {
	fx := newConsoleFixture(t)
	check := func(name string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: status = %d, want 500", name, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "<html") {
			t.Errorf("%s: body carries page chrome: %q", name, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	fx.srv.render(rec, http.StatusOK, "no-such-template", page{})
	check("render", rec)
	rec = httptest.NewRecorder()
	fx.srv.renderCLI(rec, http.StatusOK, "no-such-template", cliPage{})
	check("renderCLI", rec)
}

func TestCLIPagesAreTimed(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	resp, _ := perfGet(t, c, fx.ts.URL+"/settings")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /settings = %d, want 200", resp.StatusCode)
	}
	if st := resp.Header.Get("Server-Timing"); !strings.Contains(st, "render;dur=") {
		t.Errorf("Server-Timing = %q, want a render span", st)
	}
}

// failingWriter accepts headers but refuses every body write, as a
// connection the client has dropped does.
type failingWriter struct{ *httptest.ResponseRecorder }

var errClientGone = errors.New("client gone")

func (failingWriter) Write([]byte) (int, error) { return 0, errClientGone }

// A page that was never delivered must not count as served: render records
// the plan banner's notice only after a write that succeeded.
func TestRenderWriteErrorIsNotSuccess(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := overRow(t, fx)
	req := httptest.NewRequest(http.MethodGet, fx.u("/"), nil)
	p := fx.srv.accountPage(httptest.NewRecorder(), req, "paul@keymail.dev", "csrf", acct, RoleOwner)
	p.Title, p.Msg = "Apps", "ok"

	if err := fx.srv.writeTemplate(failingWriter{httptest.NewRecorder()}, http.StatusOK, "message", p); !errors.Is(err, errClientGone) {
		t.Fatalf("writeTemplate on a failing writer = %v, want %v", err, errClientGone)
	}
	fx.srv.render(failingWriter{httptest.NewRecorder()}, http.StatusOK, "message", p)
	if st, _ := capRow(t, fx, acct, capStorage); !st.NoticeAt.IsZero() {
		t.Fatalf("an undelivered page recorded notice: %v", st.NoticeAt)
	}
	// The control: the same page delivered does record it.
	fx.srv.render(httptest.NewRecorder(), http.StatusOK, "message", p)
	if st, _ := capRow(t, fx, acct, capStorage); st.NoticeAt.IsZero() {
		t.Fatal("a delivered page recorded no notice")
	}
}

// The app page's gate reads the console DB (session, membership, the
// app's claim) and Assemble reads the registry: both are db spans.
func TestServerTimingNamesDBAndRegistry(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	resp, _ := perfGet(t, c, fx.u("/apps/kass"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET app page = %d, want 200", resp.StatusCode)
	}
	if st := resp.Header.Get("Server-Timing"); !strings.Contains(st, "db;dur=") {
		t.Errorf("Server-Timing = %q, want a db span", st)
	}
}

// The registry read in Assemble is a db span of its own. The page test
// above cannot tell it from the gate's console-DB spans, so this one runs
// Assemble alone, on the fixture's own registry and store, under the perf
// middleware: the only db time the sample can carry is the registry's.
func TestAssembleTimesTheRegistryRead(t *testing.T) {
	fx := newConsoleFixture(t)
	var rec perf.Recorder
	mux := http.NewServeMux()
	mux.HandleFunc("GET /assemble", func(w http.ResponseWriter, r *http.Request) {
		if _, err := Assemble(r.Context(), fx.srv.cfg.Registry, fx.srv.cfg.Releases, fx.srv.cfg.ReleasePub, release.OpsAccount, []string{"kass"}, DNSTargets{}, nil); err != nil {
			t.Errorf("Assemble: %v", err)
		}
	})
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := httptest.NewRecorder()
	perf.Middleware(&rec, perf.Options{Logger: quiet})(mux).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/assemble", nil))
	ss := rec.Snapshot()
	if len(ss) != 1 {
		t.Fatalf("samples = %d, want 1", len(ss))
	}
	if _, ok := ss[0].Spans["db"]; !ok {
		t.Errorf("spans = %v, want a db span for the registry read", ss[0].Spans)
	}
	if st := w.Header().Get("Server-Timing"); !strings.Contains(st, "db;dur=") {
		t.Errorf("Server-Timing = %q, want a db span", st)
	}
}

// instancesOnlyTransport answers the instance-report contract with an
// empty list, standing in for an app host at the Config.AppClient seam.
type instancesOnlyTransport struct{}

func (instancesOnlyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path != InstancesPath {
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader("[]")),
		Request:    r,
	}, nil
}

// The Running tab's one call to an app host is a box span.
func TestRunningTabTimesTheAppHost(t *testing.T) {
	fx := newConsoleFixture(t)
	client := &http.Client{Transport: instancesOnlyTransport{}}
	fx.srv.instances = fx.srv.newInstanceFetcher(client, "http")
	fx.srv.instances.timeout = 100 * time.Millisecond
	c := signInPaul(t, fx)
	resp, _ := perfGet(t, c, fx.u("/apps/kass/instances"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET instances tab = %d, want 200", resp.StatusCode)
	}
	if st := resp.Header.Get("Server-Timing"); !strings.Contains(st, "box;dur=") {
		t.Errorf("Server-Timing = %q, want a box span", st)
	}
	// And the call is counted on that page's own sample, once.
	waitPerfRequests(t, fx.srv, "GET /a/{sqid}/apps/{app}/instances", "GET", 1)
	var found bool
	for _, smp := range fx.srv.perf.Snapshot() {
		if smp.Screen != "GET /a/{sqid}/apps/{app}/instances" {
			continue
		}
		found = true
		if smp.Calls["box"] != 1 {
			t.Errorf("instances tab calls = %v, want box 1", smp.Calls)
		}
	}
	if !found {
		t.Errorf("no sample for the instances tab in %+v", fx.srv.perf.Snapshot())
	}
}

// slowGetStore is a release store whose Get takes 160 ms once slow is set,
// longer than the 150 ms read budget. The account-manifest read on every
// app view is such a Get, so the page goes over budget.
type slowGetStore struct {
	release.Store
	slow atomic.Bool
}

func (s *slowGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.slow.Load() {
		time.Sleep(160 * time.Millisecond)
	}
	return s.Store.Get(ctx, key)
}

// An over-budget page reaches the console's own log: the console logs
// through the standard log package, and slog.Default writes through it,
// so no logger is configured. The warning names the route pattern, never
// the path, and a second slow request to the same route inside the
// minute adds no second line.
func TestOverBudgetPageIsLogged(t *testing.T) {
	rel := &slowGetStore{Store: release.NewDirStore(t.TempDir())}
	fx := newConsoleFixtureOn(t, true, rel)
	c := signInPaul(t, fx)

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	rel.slow.Store(true)

	for i := 0; i < 2; i++ {
		if resp, _ := perfGet(t, c, fx.u("/apps/kass")); resp.StatusCode != http.StatusOK {
			t.Fatalf("GET app page = %d, want 200", resp.StatusCode)
		}
	}

	out := buf.String()
	if n := strings.Count(out, "request over performance budget"); n != 1 {
		t.Errorf("over-budget warnings = %d, want 1; log:\n%s", n, out)
	}
	if !strings.Contains(out, `screen="GET /a/{sqid}/apps/{app}"`) {
		t.Errorf("warning does not name the route pattern; log:\n%s", out)
	}
	if strings.Contains(out, "kass") {
		t.Errorf("log carries a path segment; log:\n%s", out)
	}
}
