package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// lastScoped reads the newest request in the app's narrowed log.
func lastScoped(t *testing.T, fx *consoleFixture, app string) release.RestartRequest {
	t.Helper()
	g, found, err := release.LoadRestartScopes(context.Background(), fx.rel, fx.sqid, app)
	if err != nil || !found || len(g.Requests) == 0 {
		t.Fatalf("restart scopes = %+v, %v, %v", g, found, err)
	}
	return g.Requests[len(g.Requests)-1]
}

func writeHeldBox(t *testing.T, fx *consoleFixture, host, app, build string) {
	t.Helper()
	box := status.CollectBox(nil, status.Probes{MachineID: "box1"}, time.Now())
	box.Metrics = &status.BoxMetrics{Rollout: &status.RolloutReport{Hosts: map[string]status.HostRollout{
		host: {Account: fx.sqid, App: app, Installed: build, Serving: "v1", Good: "v1", Awake: true, HeldBy: build, Reason: status.ReasonHealth},
	}}}
	if err := status.WriteBox(context.Background(), fx.rel, box); err != nil {
		t.Fatal(err)
	}
}

func TestAPIInstanceRetryWritesARetryRequest(t *testing.T) {
	fx := newConsoleFixture(t)
	const host = "web.kass.carlosapp.dev"
	sibling(t, fx, "kass", host, "stable")
	token := cliToken(t, fx, "paul@keymail.dev", "code-host-retry")
	u := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/instances/" + host + "/retry"

	if code, _, body := rawReq(t, http.MethodPost, u, token, `{}`); code != http.StatusConflict || !strings.Contains(body, fmt.Sprintf(apiRetryNotHeld, host)) {
		t.Fatalf("no report = %d %s, want 409 naming %s as not held", code, body, host)
	}
	writeHeldBox(t, fx, host, "kass", "v2")
	code, _, body := rawReq(t, http.MethodPost, u, token, `{}`)
	if code != http.StatusOK {
		t.Fatalf("retry = %d %s", code, body)
	}
	var out struct{ ID, Version, Host string }
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.Version != "v2" || out.Host != host || out.ID == "" {
		t.Fatalf("answer = %s", body)
	}
	if r := lastScoped(t, fx, "kass"); r.Scope.Kind != release.RestartScopeRetry || r.Scope.Value != host || r.ID != out.ID {
		t.Fatalf("stored = %+v", r)
	}
	if n := serial(t, fx); n != 1 {
		t.Fatalf("serial = %d", n)
	}
	code, _, body = rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/instances/nope.kass.carlosapp.dev/retry", token, `{}`)
	if code != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("unknown host = %d %q", code, body)
	}
}

func TestAPIInstanceRetryIgnoresAnotherAppsReport(t *testing.T) {
	fx := newConsoleFixture(t)
	const host = "web.kass.carlosapp.dev"
	sibling(t, fx, "kass", host, "stable")
	writeHeldBox(t, fx, host, "otherapp", "z2")
	token := cliToken(t, fx, "paul@keymail.dev", "code-host-retry-x")
	u := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/instances/" + host + "/retry"
	if code, _, body := rawReq(t, http.MethodPost, u, token, `{}`); code != http.StatusConflict || !strings.Contains(body, fmt.Sprintf(apiRetryNotHeld, host)) {
		t.Fatalf("another app's hold = %d %s, want 409 naming %s as not held", code, body, host)
	}
}

// A box that could not arm its scheduler reports no per-host state: its view is
// built with Unavailable and no HeldBy, so the host is not held. This pins that
// whole path to the 409. It cannot tell retryHostBuild's own Unavailable check
// from the HeldBy check, because loadBoxJoin never builds a view carrying both;
// the check is a guard for a join that someday does.
func TestAPIInstanceRetryRefusesAnUnavailableBox(t *testing.T) {
	fx := newConsoleFixture(t)
	const host = "web.kass.carlosapp.dev"
	sibling(t, fx, "kass", host, "stable")
	box := status.CollectBox(nil, status.Probes{MachineID: "box1"}, time.Now())
	box.Metrics = &status.BoxMetrics{
		RouteVersions: map[string]string{host: "v2"},
		Rollout:       &status.RolloutReport{Unavailable: "no-deploy-store"},
	}
	if err := status.WriteBox(context.Background(), fx.rel, box); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-host-retry-u")
	u := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/instances/" + host + "/retry"
	code, _, body := rawReq(t, http.MethodPost, u, token, `{}`)
	if code != http.StatusConflict || !strings.Contains(body, fmt.Sprintf(apiRetryNotHeld, host)) {
		t.Fatalf("unavailable box = %d %s, want 409 naming %s as not held", code, body, host)
	}
}

// A box that reports the host and holds nothing back: there is nothing to
// retry, and no request may be written.
func TestAPIInstanceRetryRefusesAHostThatIsNotHeld(t *testing.T) {
	fx := newConsoleFixture(t)
	const host = "web.kass.carlosapp.dev"
	sibling(t, fx, "kass", host, "stable")
	box := status.CollectBox(nil, status.Probes{MachineID: "box1"}, time.Now())
	box.Metrics = &status.BoxMetrics{Rollout: &status.RolloutReport{Hosts: map[string]status.HostRollout{
		host: {Account: fx.sqid, App: "kass", Installed: "v2", Serving: "v2", Good: "v2", Awake: true},
	}}}
	if err := status.WriteBox(context.Background(), fx.rel, box); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-host-retry-n")
	u := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/instances/" + host + "/retry"
	code, _, body := rawReq(t, http.MethodPost, u, token, `{}`)
	if code != http.StatusConflict || !strings.Contains(body, fmt.Sprintf(apiRetryNotHeld, host)) {
		t.Fatalf("a healthy host = %d %s, want 409 naming %s as not held", code, body, host)
	}
	if g, found, _ := release.LoadRestartScopes(context.Background(), fx.rel, fx.sqid, "kass"); found && len(g.Requests) != 0 {
		t.Fatalf("a retry was written for a host that is not held: %+v", g.Requests)
	}
}
