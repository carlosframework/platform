package console

// The analytics switch, at both ends: the CLI's telemetry PUT (which now
// accepts the analytics half and bumps the serial, because a box acts on
// it) and the two settings pages' owner-only forms.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
	"github.com/carlosframework/platform/internal/telemetry"
)

func TestAPITelemetryPutSetsAnalytics(t *testing.T) {
	fx, _ := instanceFixture(t, "code-analytics-set")
	op := serviceToken(t, fx.st, OpsAccountID, "ops", "titogo", svcrole.Operate)
	put := func(body string) (int, string) {
		st, _, b := rawReq(t, http.MethodPut, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/titogo/telemetry", op, body)
		return st, b
	}
	if st, b := put(`{"analytics":{"count":"edge"}}`); st != 200 {
		t.Fatalf("count=edge: %d %s", st, b)
	}
	r, _ := telemetry.Resolve(context.Background(), fx.rel, fx.sqid, "titogo")
	if r.Count != "edge" || r.CountFrom != "app" || r.Door != "on" {
		t.Fatalf("resolved = %+v", r)
	}
	if st, _ := put(`{"analytics":{"count":"browser"}}`); st != 400 {
		t.Fatal("reserved mode must be refused for now")
	}
	if st, _ := put(`{"analytics":{"door":"sideways"}}`); st != 400 {
		t.Fatal("bad door")
	}
	if st, _ := put(`{"analytics":{"door":"off"},"errors":{"log_level":"warn"}}`); st != 200 {
		t.Fatal("both halves in one PUT")
	}
	r, _ = telemetry.Resolve(context.Background(), fx.rel, fx.sqid, "titogo")
	if r.Door != "off" || r.LogLevel != "warn" || r.Count != "edge" {
		t.Fatalf("after both: %+v", r)
	}
	// The serial moved: boxes converge on it.
	if doc, _, err := release.ReadSerial(context.Background(), fx.rel); err != nil || doc.Serial == 0 {
		t.Fatalf("serial not bumped: %+v %v", doc, err)
	}
}

func TestSettingsPagesShowAnalyticsSwitch(t *testing.T) {
	fx, _ := instanceFixture(t, "code-analytics-page")
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-analytics-signin")
	status, _, body := get(t, c, fx.u("/apps/titogo/settings"))
	if status != 200 || !strings.Contains(body, "analytics/setting") || !strings.Contains(body, "currently off, from the default") {
		t.Fatalf("app settings: %d", status)
	}
	// Post the account-level switch on; the app page shows it inherited.
	status, _, _ = postForm(t, c, fx.u("/analytics/setting"), url.Values{"csrf": {sessionToken(t, fx, c)}, "count": {"edge"}, "door": {"on"}})
	if status != 303 {
		t.Fatalf("account switch: %d", status)
	}
	_, _, body = get(t, c, fx.u("/apps/titogo/settings"))
	if !strings.Contains(body, "currently edge, from the account") {
		t.Fatal("inheritance not shown")
	}
}
