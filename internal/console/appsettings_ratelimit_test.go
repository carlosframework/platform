package console

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/ratelimit"
)

// rlSettingsFixture is the API tests' rate-limit fixture (app shop, one
// instance at rlHost, member alice) with a signed-up browser for alice and
// its CSRF token.
func rlSettingsFixture(t *testing.T, code string) (*consoleFixture, *http.Client, string) {
	t.Helper()
	fx, _ := rateLimitFixture(t, code)
	fx.setUser("alice@example.com")
	c := newBrowser(t)
	signUp(t, fx, c, code+"-browser")
	return fx, c, sessionToken(t, fx, c)
}

func rlSettingsRecord(t *testing.T, fx *consoleFixture) *provision.Record {
	t.Helper()
	return rlRecord(t, fx)
}

func rlForm(csrf, action string, kv ...string) url.Values {
	v := url.Values{"csrf": {csrf}, "host": {rlHost}, "action": {action}}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

func TestAppSettingsRateLimitForm(t *testing.T) {
	fx, c, csrf := rlSettingsFixture(t, "code-settings-rl")
	page := fx.u("/apps/shop/settings/domains")
	_, _, body := get(t, c, page)
	for _, want := range []string{
		"<h2>Rate limit</h2>",
		"Turns away the addresses sending the most at once, and only while the instance is busy. The backstop is the exception: it stops a flood from one address at any time.",
		"Busy at (requests in flight)",
		"Per address while busy (requests in flight)",
		"Backstop (requests a second per address)",
		"Backstop burst",
		"Path rules, such as different numbers for /api/, are set with carlos ratelimit.",
		"Reset to defaults",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("settings page lacks %q: %s", want, body)
		}
	}

	status, loc, _ := postForm(t, c, fx.u("/apps/shop/ratelimit"),
		rlForm(csrf, "set", "busy_at", "", "client_share", "", "rate", "500", "burst", ""))
	if status != http.StatusSeeOther || loc != fx.path("/apps/shop/settings/domains") {
		t.Fatalf("set = %d -> %q", status, loc)
	}
	rec := rlSettingsRecord(t, fx)
	if rec.RateLimit == nil || !reflect.DeepEqual(*rec.RateLimit, ratelimit.Settings{Rule: ratelimit.Rule{Rate: 500}}) {
		t.Fatalf("stored rate limit = %+v, want rate 500 only", rec.RateLimit)
	}
	_, _, body = get(t, c, page)
	if !strings.Contains(body, "Rate limit saved on a.shop.example.com.") || !strings.Contains(body, `value="500"`) {
		t.Fatalf("after set: %s", body)
	}
	events, _ := fx.st.Events(OpsAccountID, "shop", 20)
	var sawSet bool
	for _, e := range events {
		if e.Detail == "rate limit set on a.shop.example.com (console)" {
			sawSet = true
		}
	}
	if !sawSet {
		t.Fatalf("no audit row for the set: %+v", events)
	}

	// All four fields filled in.
	postForm(t, c, fx.u("/apps/shop/ratelimit"),
		rlForm(csrf, "set", "busy_at", "32", "client_share", "4", "rate", "100", "burst", "200"))
	want := ratelimit.Settings{BusyAt: 32, Rule: ratelimit.Rule{ClientShare: 4, Rate: 100, Burst: 200}}
	if rec := rlSettingsRecord(t, fx); rec.RateLimit == nil || !reflect.DeepEqual(*rec.RateLimit, want) {
		t.Fatalf("stored rate limit = %+v, want %+v", rec.RateLimit, want)
	}

	status, _, _ = postForm(t, c, fx.u("/apps/shop/ratelimit"), rlForm(csrf, "clear"))
	if status != http.StatusSeeOther {
		t.Fatalf("clear = %d", status)
	}
	if rec := rlSettingsRecord(t, fx); rec.RateLimit != nil {
		t.Fatalf("rate limit after clear = %+v, want nil", rec.RateLimit)
	}
	_, _, body = get(t, c, page)
	if !strings.Contains(body, "Rate limit back to defaults on a.shop.example.com.") {
		t.Fatalf("after clear: %s", body)
	}
	events, _ = fx.st.Events(OpsAccountID, "shop", 20)
	var sawClear bool
	for _, e := range events {
		if e.Detail == "rate limit cleared on a.shop.example.com (console)" {
			sawClear = true
		}
	}
	if !sawClear {
		t.Fatalf("no audit row for the clear: %+v", events)
	}
}

// The page edits the four numbers and nothing else: path rules stay as the
// CLI left them through a set, and only Reset drops them.
func TestAppSettingsRateLimitKeepsPaths(t *testing.T) {
	fx, c, csrf := rlSettingsFixture(t, "code-settings-rl-paths")
	rec := rlSettingsRecord(t, fx)
	rec.RateLimit = &ratelimit.Settings{BusyAt: 10, Paths: []ratelimit.PathRule{
		{Prefix: "/api/", Rule: ratelimit.Rule{Rate: 77}},
		{Prefix: "/static/", Rule: ratelimit.Rule{Burst: 77}},
	}}
	_, etag, err := provision.GetRecordETag(context.Background(), fx.rel, "bab", "shop", rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	if err := provision.UpdateRecord(context.Background(), fx.rel, *rec, etag); err != nil {
		t.Fatal(err)
	}
	// Each rule reads in full with its resolved numbers (the defaults fill
	// what it leaves out), so a rule that sets only its rate cannot look like
	// one that sets only its burst.
	_, _, body := get(t, c, fx.u("/apps/shop/settings/domains"))
	for _, line := range []string{
		"/api/  16 in flight per address when busy, backstop 77 a second, bursts of 1000",
		"/static/  16 in flight per address when busy, backstop 300 a second, bursts of 77",
	} {
		if !strings.Contains(body, "<li>"+line+"</li>") {
			t.Fatalf("page lacks the path line %q: %s", line, body)
		}
	}

	// Under a plan the lines show what the edge applies: clamped.
	fx.srv.cfg.PlanCatalog = rlCatalog(t)
	governOps(fx) // the fixture account is ops
	_, _, body = get(t, c, fx.u("/apps/shop/settings/domains"))
	if want := "<li>/api/  8 in flight per address when busy, backstop 77 a second, bursts of 1000</li>"; !strings.Contains(body, want) {
		t.Fatalf("page lacks the clamped line %q: %s", want, body)
	}
	fx.srv.cfg.PlanCatalog = nil

	paths := rec.RateLimit.Paths
	postForm(t, c, fx.u("/apps/shop/ratelimit"),
		rlForm(csrf, "set", "busy_at", "", "client_share", "", "rate", "300", "burst", ""))
	want := ratelimit.Settings{Rule: ratelimit.Rule{Rate: 300}, Paths: paths}
	if got := rlSettingsRecord(t, fx); got.RateLimit == nil || !reflect.DeepEqual(*got.RateLimit, want) {
		t.Fatalf("stored = %+v, want %+v", got.RateLimit, want)
	}

	// Every field empty keeps the path rules too.
	postForm(t, c, fx.u("/apps/shop/ratelimit"),
		rlForm(csrf, "set", "busy_at", "", "client_share", "", "rate", "", "burst", ""))
	want = ratelimit.Settings{Paths: paths}
	if got := rlSettingsRecord(t, fx); got.RateLimit == nil || !reflect.DeepEqual(*got.RateLimit, want) {
		t.Fatalf("stored = %+v, want %+v", got.RateLimit, want)
	}

	postForm(t, c, fx.u("/apps/shop/ratelimit"), rlForm(csrf, "clear"))
	if got := rlSettingsRecord(t, fx); got.RateLimit != nil {
		t.Fatalf("clear left %+v", got.RateLimit)
	}
}

func TestAppSettingsRateLimitOverCeiling(t *testing.T) {
	fx, c, csrf := rlSettingsFixture(t, "code-settings-rl-ceiling")
	fx.srv.cfg.PlanCatalog = rlCatalog(t)
	governOps(fx) // the fixture account is ops

	status, loc, _ := postForm(t, c, fx.u("/apps/shop/ratelimit"),
		rlForm(csrf, "set", "busy_at", "", "client_share", "", "rate", "500", "burst", ""))
	if status != http.StatusSeeOther || loc != fx.path("/apps/shop/settings/domains") {
		t.Fatalf("over-ceiling set = %d -> %q", status, loc)
	}
	_, _, body := get(t, c, fx.u("/apps/shop/settings/domains"))
	if !strings.Contains(body, "The backstop rate can be at most 400 on this account&#39;s plan.") {
		t.Fatalf("page lacks the ceiling sentence: %s", body)
	}
	if rec := rlSettingsRecord(t, fx); rec.RateLimit != nil {
		t.Fatalf("an over-ceiling value was stored: %+v", rec.RateLimit)
	}

	// At the ceiling is fine.
	postForm(t, c, fx.u("/apps/shop/ratelimit"),
		rlForm(csrf, "set", "busy_at", "", "client_share", "", "rate", "400", "burst", ""))
	if rec := rlSettingsRecord(t, fx); rec.RateLimit == nil || rec.RateLimit.Rate != 400 {
		t.Fatalf("stored = %+v, want rate 400", rec.RateLimit)
	}
}

func TestAppSettingsRateLimitNeedsCSRF(t *testing.T) {
	fx, c, _ := rlSettingsFixture(t, "code-settings-rl-csrf")
	status, _, body := postForm(t, c, fx.u("/apps/shop/ratelimit"),
		rlForm("not-the-token", "set", "rate", "500"))
	if status != http.StatusForbidden || !strings.Contains(body, "Cross-site request blocked.") {
		t.Fatalf("got %d %s", status, body)
	}
	if rec := rlSettingsRecord(t, fx); rec.RateLimit != nil {
		t.Fatalf("a refused post stored %+v", rec.RateLimit)
	}
}

// The rate-limit door is not an oracle either: a signed-in browser that
// belongs to no account here gets the account family's 404, byte for byte what
// a nonexistent account answers, and the record is untouched.
func TestAppSettingsRateLimitIsNotAnOracle(t *testing.T) {
	fx, _ := rateLimitFixture(t, "code-settings-rl-stranger")
	stranger := newBrowser(t)
	fx.setUser("eve@example.com") // signs up into an account of her own
	signUp(t, fx, stranger, "code-settings-rl-stranger-browser")
	csrf := sessionToken(t, fx, stranger)

	form := rlForm(csrf, "set", "rate", "500")
	ghost, _, missing := postForm(t, stranger, fx.ts.URL+"/a/zzzzz/apps/shop/ratelimit", form)
	if ghost != http.StatusNotFound {
		t.Fatalf("the yardstick is not a 404: nonexistent account = %d", ghost)
	}
	status, loc, body := postForm(t, stranger, fx.u("/apps/shop/ratelimit"), form)
	if status != http.StatusNotFound {
		t.Fatalf("rate limit POST as a non-member = %d -> %q, want 404", status, loc)
	}
	if body != missing {
		t.Fatalf("a non-member's 404 differs from a nonexistent account's:\n%q\nvs\n%q", body, missing)
	}
	if rec := rlSettingsRecord(t, fx); rec.RateLimit != nil {
		t.Fatalf("a stranger set a rate limit: %+v", rec.RateLimit)
	}
}
