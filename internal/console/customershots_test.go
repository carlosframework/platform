package console

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/telemetry"
)

// customerShotPages is the customer console's main pages, by shot name;
// paths are under the account.
var customerShotPages = []struct{ name, path string }{
	{"apps", "/"},
	{"overview", "/apps/kass"},
	{"instances", "/apps/kass/instances"},
	{"releases", "/apps/kass/releases"},
	{"logs", "/apps/kass/logs"},
	{"errors", "/apps/kass/errors"},
	{"analytics", "/apps/kass/analytics"},
	{"app-settings", "/apps/kass/settings"},
	{"new-app", "/apps/new"},
	{"team", "/team"},
	{"domains", "/domains"},
	{"account-settings", "/settings"},
	{"trash", "/trash"},
	{"shop", "/apps/shop"},
	{"shop-releases", "/apps/shop/releases"},
	{"shop-running", "/apps/shop/instances"},
	{"draft", "/apps/draft"},
	{"availability", "/apps/kass/availability"},
	{"protection", "/apps/kass/protection"},
	{"activity", "/apps/kass/activity"},
	{"settings-domains", "/apps/kass/settings/domains"},
	{"settings-pipeline", "/apps/kass/settings/pipeline"},
	{"settings-environments", "/apps/kass/settings/environments"},
	{"settings-errors", "/apps/kass/settings/errors-analytics"},
	{"settings-delete", "/apps/kass/settings/delete"},
}

// seedShotApps gives the account an app in each state the list shows, beside
// the fixture's kass: shop has three copies reporting, blog sleeps, tmp-demo
// is temporary and draft was never deployed.
func seedShotApps(t *testing.T, fx *consoleFixture) {
	t.Helper()
	for _, app := range []string{"shop", "blog", "draft"} {
		freshApp(t, fx, app)
	}
	tempApp(t, fx, "tmp-demo", time.Now().Add(50*time.Hour))
	units := map[string]metrics.UnitSample{}
	for _, r := range []registry.Route{
		{Host: "shop.example.com", App: "shop"}, {Host: "eu.shop.example.com", App: "shop"}, {Host: "us.shop.example.com", App: "shop"},
		{Host: "blog.example.com", App: "blog", Hibernate: true}, {Host: "tmp-demo.example.com", App: "tmp-demo"},
	} {
		r.Account, r.Kind, r.Status, r.Unit = fx.sqid, "instance", "ready", r.Host+".service"
		r.Channel, r.Version, r.ServingVersion, r.DNSStatus = "stable", "v7", "v7", "pointing"
		fx.addRoute(t, r)
		if !r.Hibernate {
			units[r.Unit] = metrics.UnitSample{CPUFrac: p(0.12), MemBytes: pi64(41 << 20)}
		}
	}
	sweep(t, fx.rel, "box-console", units)
	fx.srv.metricsCache = metricsCache{} // sign-in read it before the sweep
	for _, v := range []string{"v6", "v7"} {
		shipVersion(t, fx, "shop", v)
		for _, ch := range []string{"edge", "beta", "stable"} {
			seedChannel(t, fx, "shop", ch, v)
		}
	}
	seedAppAnalytics(t, fx, fx.sqid, "shop", seedTime())
	if err := telemetry.Update(context.Background(), fx.rel, telemetry.AppKey(fx.sqid, "shop"), func(st *telemetry.Settings) {
		st.Analytics = &telemetry.Analytics{Count: telemetry.CountEdge}
	}); err != nil {
		t.Fatal(err)
	}
}

// TestCustomerScreenshots is a review aid, not acceptance: it renders the
// customer console's main pages at 1280 and 390 px wide, light and dark,
// into $CONSOLE_CUSTOMER_SHOTS_DIR as <page>-<width>-<scheme>.png.
// $CONSOLE_CUSTOMER_SHOTS_PAGES narrows it to a comma-separated list, and
// $CONSOLE_SHOTS_THEME sets the brand (shotTheme). It is skipped unless the
// directory is set and chromium is on the PATH.
func TestCustomerScreenshots(t *testing.T) {
	dir := os.Getenv("CONSOLE_CUSTOMER_SHOTS_DIR")
	if dir == "" {
		t.Skip("CONSOLE_CUSTOMER_SHOTS_DIR is not set")
	}
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no chromium on the PATH")
	}
	fx := releasesPageFixture(t)
	shotTheme(t, fx.srv)
	c := signInPaul(t, fx)
	fx.addRoute(t, registry.Route{Host: "web-1.example.com", App: "kass", Account: fx.sqid, Kind: "instance", Status: "ready"})
	seedShotApps(t, fx)
	postForm(t, c, fx.u("/apps/shop/star"), url.Values{"csrf": {sessionToken(t, fx, c)}, "starred": {"true"}})
	target, err := url.Parse(fx.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	cookies := c.Jar.Cookies(target)
	want := os.Getenv("CONSOLE_CUSTOMER_SHOTS_PAGES")
	for _, scheme := range []string{"light", "dark"} {
		srv := shotFront(t, target, cookies, scheme == "dark")
		base := srv.URL + strings.TrimPrefix(fx.u(""), fx.ts.URL)
		for _, pg := range customerShotPages {
			if want != "" && !strings.Contains(","+want+",", ","+pg.name+",") {
				continue
			}
			for _, width := range []int{1280, 390} {
				opShoot(t, chromium, dir, filepath.Join(dir, pg.name+"-"+strconv.Itoa(width)+"-"+scheme+".png"), base+pg.path, width, 1500)
			}
		}
	}
}
