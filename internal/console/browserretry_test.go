package console

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rolloutwords"
	"github.com/carlosframework/platform/internal/status"
)

const heldHost = "web.kass.carlosapp.dev"

func heldFixture(t *testing.T) *consoleFixture {
	t.Helper()
	fx := newConsoleFixture(t)
	fx.addRoute(t, registry.Route{Host: heldHost, App: "kass", Account: fx.sqid, Kind: "instance", Status: "ready", Version: "v2", Channel: "stable"})
	sibling(t, fx, "kass", heldHost, "stable")
	writeHeldBox(t, fx, heldHost, "kass", "v2")
	return fx
}

func TestInstancePageShowsInstalledServingAndTheHold(t *testing.T) {
	fx := heldFixture(t)
	c := signInPaul(t, fx)
	code, _, body := get(t, c, fx.u("/apps/kass/instances/"+heldHost))
	if code != http.StatusOK {
		t.Fatalf("page = %d", code)
	}
	for _, want := range []string{
		swapCopy.Installed, "<code>v2</code>", swapCopy.Serving, "<code>v1</code>", swapCopy.Hold,
		fmt.Sprintf(swapCopy.HoldText, "v2", rolloutwords.Reason(status.ReasonHealth), "v1"),
		fmt.Sprintf(swapCopy.PromoteRetry, "kass", "v2", "stable"),
		`action="/a/` + fx.sqid + `/apps/kass/instances/` + heldHost + `/retry"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

func TestInstancePageWithoutAReportIsUnchanged(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/apps/kass/instances/kass.carlosapp.dev"))
	if !strings.Contains(body, instanceCopy.Observed) || strings.Contains(body, swapCopy.Installed) {
		t.Fatal("a host with no rollout report must show the page as before")
	}
}

// A box that could not arm its scheduler reports only the installed build:
// the page keeps Installed, shows no serving build, no hold and no Retry.
func TestInstancePageOfAnUnavailableBoxShowsNoHoldAndNoRetry(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.addRoute(t, registry.Route{Host: heldHost, App: "kass", Account: fx.sqid, Kind: "instance", Status: "ready", Version: "v2", Channel: "stable"})
	sibling(t, fx, "kass", heldHost, "stable")
	box := status.CollectBox(nil, status.Probes{MachineID: "box1"}, time.Now())
	box.Metrics = &status.BoxMetrics{
		RouteVersions: map[string]string{heldHost: "v2"},
		Rollout:       &status.RolloutReport{Unavailable: "no-cgroup-delegation"},
	}
	if err := status.WriteBox(context.Background(), fx.rel, box); err != nil {
		t.Fatal(err)
	}
	c := signInPaul(t, fx)
	code, _, body := get(t, c, fx.u("/apps/kass/instances/"+heldHost))
	if code != http.StatusOK {
		t.Fatalf("page = %d", code)
	}
	if !strings.Contains(body, swapCopy.Installed) || !strings.Contains(body, "<code>v2</code>") {
		t.Error("an unavailable box's page must keep the installed build")
	}
	for _, bad := range []string{swapCopy.Hold, swapCopy.RetryButton, "/retry\"", "carlos promote --app"} {
		if strings.Contains(body, bad) {
			t.Errorf("an unavailable box's page must not show %q", bad)
		}
	}
}

func TestBrowserRetryConfirmsThenWrites(t *testing.T) {
	fx := heldFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	endpoint := fx.u("/apps/kass/instances/" + heldHost + "/retry")
	code, _, body := postForm(t, c, endpoint, url.Values{"csrf": {csrf}})
	title := strings.NewReplacer("{host}", heldHost, "{build}", "v2").Replace(swapCopy.RetryTitle)
	if code != http.StatusOK || !strings.Contains(body, title) {
		t.Fatalf("confirm = %d, lacks %q", code, title)
	}
	code, loc, _ := postGated(t, fx, c, endpoint, url.Values{"csrf": {csrf}, "confirmed": {"1"}})
	if code != http.StatusSeeOther || loc != fx.path("/apps/kass/instances/"+heldHost) {
		t.Fatalf("retry = %d -> %q", code, loc)
	}
	r := lastScoped(t, fx, "kass")
	if r.Scope.Kind != release.RestartScopeRetry || r.Scope.Value != heldHost {
		t.Fatalf("stored = %+v", r)
	}
	g, err := release.VerifyHostRetry(fx.pub, r.Scope.Signed, fx.sqid, "kass", heldHost, time.Now())
	if err != nil || g.Build != "v2" || g.Epoch != heldEpoch || g.Book != heldBook {
		t.Fatalf("signed grant = %+v, %v; want v2 at epoch %d of book %s", g, err, heldEpoch, heldBook)
	}
}

// The browser twin of TestAPIInstanceRetryWithNoKeyWritesNothing.
func TestBrowserRetryWithNoKeyWritesNothing(t *testing.T) {
	fx := heldFixture(t)
	fx.srv.cfg.Key = nil
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	code, _, body := postGated(t, fx, c, fx.u("/apps/kass/instances/"+heldHost+"/retry"), url.Values{"csrf": {csrf}, "confirmed": {"1"}})
	if code != http.StatusServiceUnavailable || !strings.Contains(body, browserRetryNoKey) {
		t.Fatalf("no key = %d, want 503 naming the missing key", code)
	}
	if g, found, _ := release.LoadRestartScopes(context.Background(), fx.rel, fx.sqid, "kass"); found && len(g.Requests) != 0 {
		t.Fatalf("a console with no key wrote %+v", g.Requests)
	}
}

func TestBrowserRetryRefusals(t *testing.T) {
	fx := heldFixture(t)
	c := signInPaul(t, fx)
	if code, _, _ := postForm(t, c, fx.u("/apps/kass/instances/"+heldHost+"/retry"), url.Values{"csrf": {"wrong"}}); code != http.StatusForbidden {
		t.Fatalf("bad csrf = %d", code)
	}
	csrf := sessionToken(t, fx, c)
	code, _, body := postForm(t, c, fx.u("/apps/kass/instances/nope.kass.carlosapp.dev/retry"), url.Values{"csrf": {csrf}, "confirmed": {"1"}})
	if code != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("unknown host = %d %q", code, body)
	}
}
