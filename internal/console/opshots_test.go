package console

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/usage"
)

// opShotPages is every operator page, by its shot name. The billing pages
// render because the screenshot console has billing on.
var opShotPages = []struct{ name, path string }{
	{"index", "/fleet/index"},
	{"dashboard", "/fleet"},
	{"boxes", "/fleet/boxes"},
	{"store", "/fleet/store"},
	{"people", "/fleet/people"},
	{"accounts", "/fleet/people?show=accounts"},
	{"fleet-accounts", "/fleet/accounts"},
	{"fleet-apps", "/fleet/apps"},
	{"activity", "/fleet/activity"},
	{"metrics", "/fleet/metrics"},
	{"alerts", "/fleet/alerts"},
	{"alerts-history", "/fleet/alerts/history"},
	{"economics", "/fleet/economics"},
	{"economics-accounts", "/fleet/economics/accounts"},
	{"architecture", "/fleet/architecture"},
	{"backups", "/fleet/backups"},
	{"legal", "/fleet/legal"},
	{"protection", "/fleet/protection"},
	{"person", "/fleet/people/ann@example.com"},
	{"billing", "/fleet/billing"},
	{"billing-accounts", "/fleet/billing/accounts"},
	{"billing-payments", "/fleet/billing/payments"},
}

// opShotsProxy fronts the console for the screenshot browser: every request
// carries the signed-in cookies in place of the browser's own, and asks for
// an uncompressed body so a dark shot can edit the page.
func opShotsProxy(target *url.URL, cookies []*http.Cookie) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		pr.Out.Host = pr.In.Host // SetURL would send the target's
		// Rewrite starts with the forwarding headers removed: carry the
		// client's through, and add its address to X-Forwarded-For.
		for _, name := range []string{"Forwarded", "X-Forwarded-Host", "X-Forwarded-Proto"} {
			if v, ok := pr.In.Header[name]; ok {
				pr.Out.Header[name] = v
			}
		}
		if ip, _, err := net.SplitHostPort(pr.In.RemoteAddr); err == nil {
			if prior := pr.In.Header["X-Forwarded-For"]; len(prior) > 0 {
				ip = strings.Join(prior, ", ") + ", " + ip
			}
			pr.Out.Header.Set("X-Forwarded-For", ip)
		}
		pr.Out.Header.Del("Accept-Encoding")
		pr.Out.Header.Del("Cookie")
		for _, c := range cookies {
			pr.Out.AddCookie(c)
		}
	}}
}

// TestOpShotsProxyRequestHeaders pins what the console receives through
// opShotsProxy: the browser's Host, the signed-in cookie alone, and the
// forwarding headers kept with the client's address appended.
func TestOpShotsProxyRequestHeaders(t *testing.T) {
	type seen struct {
		host, uri string
		header    http.Header
	}
	got := make(chan seen, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- seen{r.Host, r.RequestURI, r.Header.Clone()}
	}))
	defer upstream.Close()
	target, err := url.Parse(upstream.URL + "/base")
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(opShotsProxy(target, []*http.Cookie{{Name: "sid", Value: "signed-in"}}))
	defer front.Close()

	for _, tc := range []struct {
		name string
		in   http.Header
		want http.Header
	}{
		{
			name: "first proxy",
			in:   http.Header{},
			want: http.Header{"X-Forwarded-For": {"127.0.0.1"}},
		},
		{
			name: "behind another proxy",
			in: http.Header{
				"X-Forwarded-For":   {"203.0.113.9", "198.51.100.7"},
				"X-Forwarded-Host":  {"shop.example.com"},
				"X-Forwarded-Proto": {"https"},
				"Forwarded":         {"for=203.0.113.9"},
			},
			want: http.Header{
				"X-Forwarded-For":   {"203.0.113.9, 198.51.100.7, 127.0.0.1"},
				"X-Forwarded-Host":  {"shop.example.com"},
				"X-Forwarded-Proto": {"https"},
				"Forwarded":         {"for=203.0.113.9"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, front.URL+"/fleet?page=2", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "console.example.com"
			req.Header = tc.in.Clone()
			req.Header.Set("User-Agent", "shots")
			req.Header.Set("Accept-Encoding", "br")
			req.Header.Set("Cookie", "browser=own")
			req.Header.Set("Connection", "X-Hop")
			req.Header.Set("X-Hop", "dropped")
			req.Header.Set("X-Kept", "kept")
			resp, err := http.DefaultTransport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			r := <-got
			if r.host != "console.example.com" || r.uri != "/base/fleet?page=2" {
				t.Errorf("host %q uri %q", r.host, r.uri)
			}
			for name, want := range map[string]string{
				"Cookie":          "sid=signed-in",
				"Accept-Encoding": "gzip", // the proxy's transport asks for its own
				"User-Agent":      "shots",
				"X-Kept":          "kept",
				"X-Hop":           "",
			} {
				if v := r.header.Get(name); v != want {
					t.Errorf("%s = %q, want %q", name, v, want)
				}
			}
			for _, name := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded"} {
				if !slices.Equal(r.header[name], tc.want[name]) {
					t.Errorf("%s = %q, want %q", name, r.header[name], tc.want[name])
				}
			}
		})
	}
}

// seedOperatorShotExtras gives the moved pages something to show: an
// hour of one box's metrics with a unit, the economics fixture
// (seedEconomicsGolden) and a bill on file for this month.
func seedOperatorShotExtras(t *testing.T, fx *consoleFixture) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	chunk := metrics.RawChunk{V: 1, Box: "box-1", Hour: metrics.HourOf(now)}
	for i := 0; i < 12; i++ {
		f := float64(i)
		chunk.Samples = append(chunk.Samples, metrics.Sample{
			At:   now.Add(-time.Duration(12-i) * 4 * time.Minute),
			Host: metrics.HostSample{CPUFrac: p(0.2 + 0.03*f), MemFrac: p(0.4 + 0.01*f), DiskFrac: p(0.55)},
			Units: map[string]metrics.UnitSample{
				"carlos-app@shop.example.com.service": {CPUFrac: p(0.05 + 0.01*f), MemBytes: pi64(180 << 20)},
			},
		})
	}
	if err := metrics.WriteRaw(ctx, fx.rel, chunk); err != nil {
		t.Fatal(err)
	}
	seedEconomicsGolden(t, fx)
	month := usage.MonthOf(now)
	putStoreJSON(t, fx.rel, economics.BillKey(month), economics.Bill{Schema: 1, Month: month, TotalUSD: 12.5,
		Services: map[string]float64{"EC2": 10, "S3": 2.5}, Source: economics.SourceManual})
	// /fleet/backups: a partial read with a healthy region and one with
	// failures, quiet boxes and an unreadable record.
	failing := fbFailing()
	failing.UnreadableBoxes = []string{"box-7"}
	primeFleetBackups(fx.srv, fleetBackupsView{GeneratedAt: fbPageNow, Loaded: true,
		Regions: []fleetBackupsRegion{fbHealthy(), failing}})
}

// opShotHeight is the browser window's height for a page shot: tall enough
// that every operator page stacked at 320 px is whole, but Alerts, whose
// rule forms run past what Chromium will draw; its connectors and signing
// key, the parts with rows, are near the top.
const opShotHeight = 9000

// opShoot renders url width x height px wide into out with headless
// Chromium, and fails the test when no picture comes back.
func opShoot(t *testing.T, chromium, dir, out, url string, width, height int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, chromium, "--headless=new", "--no-sandbox", "--disable-gpu", "--hide-scrollbars",
		"--user-data-dir="+filepath.Join(dir, "profile"), "--window-size="+strconv.Itoa(width)+","+strconv.Itoa(height),
		"--screenshot="+out, url)
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("chromium %s: %v\n%s", out, err, msg)
	}
	if st, err := os.Stat(out); err != nil || st.Size() == 0 {
		t.Fatalf("no screenshot at %s: %v", out, err)
	}
}

// seedOperatorShotRows gives the lists that are empty on the seeded world
// a row or two: a published DPA accepted for shop (Legal), and protection
// counts for shop and notes (Protection).
func seedOperatorShotRows(t *testing.T, fx *consoleFixture, w operatorWorld) {
	t.Helper()
	docID, lhID := dpaWorld(t, fx)
	if _, err := fx.st.AcceptDPA(t.Context(), DPAAcceptance{AccountID: w.shop.ID, DocumentID: docID, LetterheadID: lhID,
		LegalName: "Example Hosting Limited", Address: "1 Main Street", Country: "IE", SignerName: "Ann Example",
		SignerRole: "Director", AcceptedBy: "ann@example.com", AcceptedIP: "127.0.0.1", AcceptedAt: w.now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	fpGuard(t, fx.rel, "box-1", "shop.example.com", w.shop.Sqid, "shop", 400, 18, 6)
	fpGuard(t, fx.rel, "box-1", "notes.example.com", w.notes.Sqid, "notes", 120, 3, 0)
}

// shotFront serves the console at target for the screenshot browser, signed
// in with cookies. The dark one marks every HTML page data-theme="dark".
func shotFront(t *testing.T, target *url.URL, cookies []*http.Cookie, dark bool) *httptest.Server {
	t.Helper()
	proxy := opShotsProxy(target, cookies)
	if dark {
		proxy.ModifyResponse = func(resp *http.Response) error {
			if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
				return nil
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				return err
			}
			body = bytes.Replace(body, []byte(`<html lang="en"`), []byte(`<html lang="en" data-theme="dark"`), 1)
			resp.Body = io.NopCloser(bytes.NewReader(body))
			resp.ContentLength = int64(len(body))
			resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
			return nil
		}
	}
	srv := httptest.NewServer(proxy)
	t.Cleanup(srv.Close)
	return srv
}

// shotTheme puts $CONSOLE_SHOTS_THEME on a screenshot console, with the
// name a branded deployment gives it. Unset is the neutral look.
func shotTheme(t *testing.T, s *Server) {
	t.Helper()
	theme, err := parseConsoleTheme(os.Getenv("CONSOLE_SHOTS_THEME"))
	if err != nil {
		t.Fatal(err)
	}
	if s.consoleTheme = theme; theme == themeCarloku {
		s.consoleNameCfg = "Carloku"
	}
}

// TestOperatorScreenshots is a review aid, not acceptance: it renders every
// operator page on the seeded world at 1280, 1024 (the rail beside a
// narrow main column), 390 and 320 px wide, light and dark, with headless
// Chromium, into $CONSOLE_OPS_SHOTS_DIR as <page>-<width>-<scheme>.png.
// $CONSOLE_OPS_SHOTS_PAGES, a comma-separated list of shot names, narrows
// it to those pages, and $CONSOLE_SHOTS_THEME sets the brand (shotTheme).
// It is skipped unless that directory is set and
// chromium is on the PATH.
//
// Two servers on 127.0.0.1 stand in front of the console: each adds Paul's
// session cookie to every request, and the dark one also marks every HTML
// page data-theme="dark", which day.css honours, so the dark shot does not
// depend on the machine's colour scheme.
func TestOperatorScreenshots(t *testing.T) {
	dir := os.Getenv("CONSOLE_OPS_SHOTS_DIR")
	if dir == "" {
		t.Skip("CONSOLE_OPS_SHOTS_DIR is not set")
	}
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no chromium on the PATH")
	}
	fx := newConsoleFixture(t)
	shotTheme(t, fx.srv)
	enableBilling(t, fx.srv)
	w := seedOperatorWorld(t, fx)
	seedOperatorShotExtras(t, fx)
	seedOperatorShotRows(t, fx, w)
	// A deploy burst of ann's on shop, so Activity shows a fold and the
	// dashboard her merged ship and promote.
	for i, r := range []Activity{
		{Action: "env-set", Detail: "Set API_URL"},
		{Action: "env-set", Detail: "Set FEATURE_FLAGS"},
		{Action: "ship", Detail: "shipped v42 (cli)"},
		{Action: "promote", Detail: "promoted v42 to canary/eu (cli)"},
	} {
		if err := fx.st.RecordActivity(w.shop.ID, "shop", "ann@example.com", r, w.now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	target, err := url.Parse(fx.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	cookies := w.c.Jar.Cookies(target)
	if len(cookies) == 0 {
		t.Fatal("the signed-in browser holds no cookie")
	}
	schemes := []struct {
		name string
		srv  *httptest.Server
	}{{"light", shotFront(t, target, cookies, false)}, {"dark", shotFront(t, target, cookies, true)}}

	only := map[string]bool{}
	for _, name := range strings.Split(os.Getenv("CONSOLE_OPS_SHOTS_PAGES"), ",") {
		if name = strings.TrimSpace(name); name != "" {
			only[name] = true
		}
	}
	for _, pg := range opShotPages {
		if len(only) > 0 && !only[pg.name] {
			continue
		}
		for _, width := range []int{1280, 1024, 390, 320} {
			for _, sc := range schemes {
				out := filepath.Join(dir, pg.name+"-"+strconv.Itoa(width)+"-"+sc.name+".png")
				opShoot(t, chromium, dir, out, sc.srv.URL+pg.path, width, opShotHeight)
			}
		}
	}
	if len(only) > 0 && !only["dashboard"] {
		return
	}
	light, err := os.ReadFile(filepath.Join(dir, "dashboard-1280-light.png"))
	if err != nil {
		t.Fatal(err)
	}
	dark, err := os.ReadFile(filepath.Join(dir, "dashboard-1280-dark.png"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(light, dark) {
		t.Error("the light and dark dashboard shots are the same image")
	}
}

// TestOperatorBusinessShots takes the dashboard with a populated Business
// row (four paying accounts, costs gathered) at 1280, 390 and 320 wide
// into CONSOLE_OPS_SHOTS_DIR, as dashboard-business-WIDTH-light.png.
func TestOperatorBusinessShots(t *testing.T) {
	dir := os.Getenv("CONSOLE_OPS_SHOTS_DIR")
	if dir == "" {
		t.Skip("CONSOLE_OPS_SHOTS_DIR is not set")
	}
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no chromium on the PATH")
	}
	fx, _ := dashMarginWorld(t, overviewNow.Add(-time.Hour))
	c := signInOperator(t, fx)
	target, err := url.Parse(fx.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(opShotsProxy(target, c.Jar.Cookies(target)))
	t.Cleanup(srv.Close)
	for _, width := range []int{1280, 390, 320} {
		opShoot(t, chromium, dir, filepath.Join(dir, "dashboard-business-"+strconv.Itoa(width)+"-light.png"), srv.URL+"/fleet", width, 2400)
	}
}

// TestOperatorBillingShots takes the three Billing pages with a populated
// world (four paying accounts, a payment, costs gathered) at 1280, 390 and
// 320 wide into CONSOLE_OPS_SHOTS_DIR, as billing-populated-PAGE-WIDTH-light.png,
// so their lists can be checked with rows in them.
func TestOperatorBillingShots(t *testing.T) {
	dir := os.Getenv("CONSOLE_OPS_SHOTS_DIR")
	if dir == "" {
		t.Skip("CONSOLE_OPS_SHOTS_DIR is not set")
	}
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no chromium on the PATH")
	}
	fx, _ := dashMarginWorld(t, overviewNow.Add(-time.Hour))
	c := signInOperator(t, fx)
	target, err := url.Parse(fx.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(opShotsProxy(target, c.Jar.Cookies(target)))
	t.Cleanup(srv.Close)
	for _, pg := range []struct{ name, path string }{
		{"billing", "/fleet/billing"},
		{"billing-accounts", "/fleet/billing/accounts"},
		{"billing-payments", "/fleet/billing/payments"},
	} {
		for _, width := range []int{1280, 390, 320} {
			out := filepath.Join(dir, "billing-populated-"+pg.name+"-"+strconv.Itoa(width)+"-light.png")
			opShoot(t, chromium, dir, out, srv.URL+pg.path, width, 6000)
		}
	}
}

// TestOperatorBusinessUnreadableShots takes the dashboard with Billing's
// inputs unreadable (the Business band's four cells all Not available yet)
// at 390 and 720 wide (just above 44rem) as
// dashboard-business-unreadable-WIDTH-light.png.
func TestOperatorBusinessUnreadableShots(t *testing.T) {
	dir := os.Getenv("CONSOLE_OPS_SHOTS_DIR")
	if dir == "" {
		t.Skip("CONSOLE_OPS_SHOTS_DIR is not set")
	}
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no chromium on the PATH")
	}
	fx, _ := overviewFixture(t)
	if _, err := fx.st.db.Exec(`DROP TABLE billing_arr_daily`); err != nil {
		t.Fatal(err)
	}
	c := signInOperator(t, fx)
	target, err := url.Parse(fx.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(opShotsProxy(target, c.Jar.Cookies(target)))
	t.Cleanup(srv.Close)
	for _, width := range []int{390, 720} {
		opShoot(t, chromium, dir, filepath.Join(dir, "dashboard-business-unreadable-"+strconv.Itoa(width)+"-light.png"), srv.URL+"/fleet", width, 1600)
	}
}
