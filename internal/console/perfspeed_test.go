package console

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/perf"
)

func TestConsoleSpeedRowsFormat(t *testing.T) {
	rows := consoleSpeedRows([]perf.Group{
		{Screen: "GET /a", Method: "GET", P50: 12.4, P95: 151.6, Requests: 3, Over: 1, Warm: 2, WarmOver: 1, Cold: 1, Calls: map[string]int{"s3": 7}},
		{Screen: "POST /b", Method: "POST", P50: 0.4, P95: 2, Requests: 1},
	})
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want 2", rows)
	}
	want := consoleSpeedRow{Screen: "GET /a", Method: "GET", Route: "GET /a", Requests: 3, Over: 1, Warm: 2, WarmOver: 1, Cold: 1, S3: 7, P50: "12 ms", P95: "152 ms"}
	if rows[0] != want {
		t.Errorf("row 0 = %+v, want %+v", rows[0], want)
	}
	if rows[1].Screen != "POST /b" || rows[1].S3 != 0 || rows[1].P50 != "0 ms" || rows[1].P95 != "2 ms" {
		t.Errorf("row 1 = %+v, want order kept, no s3 calls, 0 ms / 2 ms", rows[1])
	}
}

// The Route cell carries the method beside the pattern, once: GET and
// HEAD on one GET pattern, and a method-less pattern's methods, are
// different rows and must read differently.
func TestConsoleSpeedRouteShowsTheMethod(t *testing.T) {
	for _, c := range []struct{ screen, method, want string }{
		{"GET /a/{sqid}/apps/{app}", "GET", "GET /a/{sqid}/apps/{app}"},
		{"GET /a/{sqid}/apps/{app}", "HEAD", "GET /a/{sqid}/apps/{app} (HEAD)"},
		{"POST /a/{sqid}/apps/{app}/promote", "POST", "POST /a/{sqid}/apps/{app}/promote"},
		{"/fleet/architecture", "GET", "GET /fleet/architecture"},
		{"/fleet/architecture", "POST", "POST /fleet/architecture"},
		{"unmatched", "OTHER", "OTHER unmatched"},
		{"GET example.com/x", "GET", "GET example.com/x"},
		{"example.com/x", "GET", "GET example.com/x"},
	} {
		if got := consoleSpeedRoute(c.screen, c.method); got != c.want {
			t.Errorf("consoleSpeedRoute(%q, %q) = %q, want %q", c.screen, c.method, got, c.want)
		}
	}
}

// On the page: a GET and a HEAD of one GET route are two rows that read
// differently, and a method-less route's row names its method.
func TestFleetMetricsSpeedRowsNameTheMethod(t *testing.T) {
	fx := newConsoleFixture(t)
	c := operatorBrowser(t, fx)
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		req, _ := http.NewRequest(m, fx.ts.URL+"/fleet/architecture", nil)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		// The sample lands when the handler returns, which can be after the
		// client has its response (a closed body never waits for it), and
		// the metrics page reads whatever has landed.
		waitPerfRequests(t, fx.srv, "/fleet/architecture", m, 1)
	}
	status, _, body := get(t, c, fx.ts.URL+"/fleet/metrics")
	if status != 200 {
		t.Fatalf("/fleet/metrics = %d: %s", status, body)
	}
	for _, want := range []string{"<td>GET /fleet/architecture</td>", "<td>HEAD /fleet/architecture</td>"} {
		if !strings.Contains(body, want) {
			t.Errorf("/fleet/metrics lacks %q", want)
		}
	}
	if strings.Contains(body, "GET GET ") {
		t.Errorf("/fleet/metrics doubles a method prefix")
	}
}

// operatorBrowser is a browser signed in as an operator through a session
// minted straight in the store, so nothing is recorded in the perf recorder
// before the page under test.
func operatorBrowser(t *testing.T, fx *consoleFixture) *http.Client {
	t.Helper()
	raw, err := fx.st.CreateSession("paul@keymail.dev", "tok-"+t.Name(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	c := newBrowser(t)
	u, _ := url.Parse(fx.ts.URL)
	c.Jar.SetCookies(u, []*http.Cookie{{Name: sessionCookie, Value: raw, Path: "/"}})
	return c
}

func TestFleetMetricsShowsConsoleSpeed(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := get(t, c, fx.u("/apps/kass")); status != 200 {
		t.Fatalf("app page = %d, want 200", status)
	}
	waitPerfRequests(t, fx.srv, "GET /a/{sqid}/apps/{app}", "GET", 1)
	status, _, body := get(t, c, fx.ts.URL+"/fleet/metrics")
	if status != 200 {
		t.Fatalf("/fleet/metrics = %d: %s", status, body)
	}
	for _, want := range []string{"Console speed", "Over 150 ms", "GET /a/{sqid}/apps/{app}"} {
		if !strings.Contains(body, want) {
			t.Errorf("/fleet/metrics missing %q in:\n%s", want, body)
		}
	}
	if strings.Contains(body, "No requests measured since the console started.") {
		t.Errorf("/fleet/metrics shows the empty state with requests measured")
	}
	if strings.Contains(body, `/apps/kass"`) {
		t.Errorf("/fleet/metrics carries a path, not a route pattern")
	}
}

func TestFleetMetricsConsoleSpeedEmptyState(t *testing.T) {
	fx := newConsoleFixture(t)
	c := operatorBrowser(t, fx)
	if g := fx.srv.PerfGroups(); len(g) != 0 {
		t.Fatalf("setup recorded %+v before the metrics page; the empty state needs an empty recorder", g)
	}
	status, _, body := get(t, c, fx.ts.URL+"/fleet/metrics")
	if status != 200 {
		t.Fatalf("/fleet/metrics = %d: %s", status, body)
	}
	if !strings.Contains(body, "No requests measured since the console started.") {
		t.Errorf("first /fleet/metrics lacks the empty state:\n%s", body)
	}
	// The metrics GET is measured once it has rendered, so the next view has a row.
	waitPerfRequests(t, fx.srv, "GET /fleet/metrics", "GET", 1)
	_, _, again := get(t, c, fx.ts.URL+"/fleet/metrics")
	if strings.Contains(again, "No requests measured since the console started.") {
		t.Errorf("second /fleet/metrics still shows the empty state")
	}
	if !strings.Contains(again, "GET /fleet/metrics") {
		t.Errorf("second /fleet/metrics lacks its own route row:\n%s", again)
	}
}

// The pages table holds GET and HEAD, the changes table POST, PUT, PATCH
// and DELETE, each in the groups' order; a change row carries its
// over-budget count. OPTIONS, CONNECT and OTHER have no budget and are in
// neither table.
func TestConsoleSpeedTablesSplitPagesAndChanges(t *testing.T) {
	pages, changes := consoleSpeedTables([]perf.Group{
		{Screen: "POST /a", Method: "POST", P95: 900, Requests: 2, Writes: 2, WriteOver: 1, Over: 1},
		{Screen: "/x", Method: "OPTIONS", P95: 900, Requests: 1},
		{Screen: "GET /b", Method: "GET", P95: 600, Requests: 2, Cold: 2, ColdOver: 1, Over: 1},
		{Screen: "/x", Method: "CONNECT", P95: 50, Requests: 1},
		{Screen: "/c", Method: "PUT", P95: 40, Requests: 1, Writes: 1},
		{Screen: "/c", Method: "PATCH", P95: 30, Requests: 1, Writes: 1},
		{Screen: "unmatched", Method: "OTHER", P95: 20, Requests: 1},
		{Screen: "/c", Method: "DELETE", P95: 10, Requests: 1, Writes: 1},
		{Screen: "GET /b", Method: "HEAD", P95: 1, Requests: 1, Warm: 1},
	})
	var got []string
	for _, r := range pages {
		got = append(got, r.Route)
	}
	if want := []string{"GET /b", "GET /b (HEAD)"}; !slices.Equal(got, want) {
		t.Errorf("pages = %q, want %q", got, want)
	}
	got = nil
	for _, r := range changes {
		got = append(got, r.Route)
	}
	if want := []string{"POST /a", "PUT /c", "PATCH /c", "DELETE /c"}; !slices.Equal(got, want) {
		t.Errorf("changes = %q, want %q", got, want)
	}
	if pages[0].Cold != 2 || pages[0].ColdOver != 1 || changes[0].WriteOver != 1 {
		t.Errorf("pages[0] = %+v, changes[0] = %+v, want the cold and write over counts kept", pages[0], changes[0])
	}
}

// On the page: a write is a row of the Changes table, not of the pages
// table, and an OPTIONS, which has no budget, is in neither.
func TestFleetMetricsListsWritesUnderChanges(t *testing.T) {
	fx := newConsoleFixture(t)
	c := operatorBrowser(t, fx)
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodOptions} {
		req, _ := http.NewRequest(m, fx.ts.URL+"/fleet/architecture", nil)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		waitPerfRequests(t, fx.srv, "/fleet/architecture", m, 1)
	}
	status, _, body := get(t, c, fx.ts.URL+"/fleet/metrics")
	if status != 200 {
		t.Fatalf("/fleet/metrics = %d: %s", status, body)
	}
	pages, changes, ok := strings.Cut(body, `id="console-changes"`)
	if !ok {
		t.Fatalf("/fleet/metrics has no Changes section:\n%s", body)
	}
	if !strings.Contains(pages, "<td>GET /fleet/architecture</td>") || strings.Contains(pages, "<td>POST /fleet/architecture</td>") {
		t.Errorf("the pages table should list the GET and not the POST:\n%s", pages)
	}
	if !strings.Contains(changes, "<td>POST /fleet/architecture</td>") || strings.Contains(changes, "<td>GET /fleet/architecture</td>") {
		t.Errorf("the Changes table should list the POST and not the GET:\n%s", changes)
	}
	if strings.Contains(body, "<td>OPTIONS /fleet/architecture</td>") {
		t.Errorf("/fleet/metrics lists the OPTIONS, which has no budget:\n%s", body)
	}
	if !strings.Contains(pages, "<th co-m-hide>Warm</th><th co-m-subval>Over 150 ms</th><th co-m-hide>Cold</th><th co-m-hide>Over 500 ms</th>") {
		t.Errorf("the pages table lacks the warm and cold columns:\n%s", pages)
	}
}
