package console

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/usage"
)

// opShotPages is every operator page built so far, by its shot name.
// Task 14 adds the rest.
var opShotPages = []struct{ name, path string }{
	{"index", "/fleet/index"},
	{"dashboard", "/fleet"},
	{"boxes", "/fleet/boxes"},
	{"store", "/fleet/store"},
	{"people", "/fleet/people"},
	{"accounts", "/fleet/people?show=accounts"},
	{"activity", "/fleet/activity"},
	{"metrics", "/fleet/metrics"},
	{"alerts", "/fleet/alerts"},
	{"alerts-history", "/fleet/alerts/history"},
	{"economics", "/fleet/economics"},
	{"economics-accounts", "/fleet/economics/accounts"},
	{"architecture", "/fleet/architecture"},
	{"backups", "/fleet/backups"},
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

// TestOperatorScreenshots is a review aid, not acceptance: it renders every
// operator page on the seeded world at 1280, 1024 (the rail beside a
// narrow main column) and 390 px wide, light and dark, with headless
// Chromium, into $CONSOLE_OPS_SHOTS_DIR as <page>-<width>-<scheme>.png.
// $CONSOLE_OPS_SHOTS_PAGES, a comma-separated list of shot names, narrows
// it to those pages. It is skipped unless that directory is set and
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
	w := seedOperatorWorld(t, fx)
	seedOperatorShotExtras(t, fx)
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
	front := func(dark bool) *httptest.Server {
		proxy := httputil.NewSingleHostReverseProxy(target)
		director := proxy.Director
		proxy.Director = func(r *http.Request) {
			director(r)
			r.Header.Del("Accept-Encoding")
			r.Header.Del("Cookie")
			for _, c := range cookies {
				r.AddCookie(c)
			}
		}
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
	schemes := []struct {
		name string
		srv  *httptest.Server
	}{{"light", front(false)}, {"dark", front(true)}}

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
		for _, width := range []int{1280, 1024, 390} {
			for _, sc := range schemes {
				out := filepath.Join(dir, pg.name+"-"+strconv.Itoa(width)+"-"+sc.name+".png")
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				cmd := exec.CommandContext(ctx, chromium, "--headless=new", "--no-sandbox", "--disable-gpu", "--hide-scrollbars",
					"--user-data-dir="+filepath.Join(dir, "profile"), "--window-size="+strconv.Itoa(width)+",2000",
					"--screenshot="+out, sc.srv.URL+pg.path)
				msg, err := cmd.CombinedOutput()
				cancel()
				if err != nil {
					t.Fatalf("chromium %s: %v\n%s", out, err, msg)
				}
				if st, err := os.Stat(out); err != nil || st.Size() == 0 {
					t.Fatalf("no screenshot at %s: %v", out, err)
				}
			}
		}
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
