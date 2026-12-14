package console

// The analytics on-ramp (docs/superpowers/plans/2026-10-26-analytics-onramp.md):
// the Analytics tab's off state with its Turn on analytics button, the Create
// an app form's checkbox, and new accounts starting with analytics on.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

// The off state's own words (copy deck AN-C01 to AN-C04).
const (
	onrampOffLead   = "<strong>Analytics is off for this app.</strong>"
	onrampOffWhat   = "When analytics is on, the edge counts HTML page views and daily visitors. No JavaScript, no cookie, no stored IP."
	onrampTurnOn    = "Turn on analytics"
	onrampMemberOff = "An account owner can turn on analytics."
)

// onrampDataMarkers are the tab's data sections: the headline figures, the
// breakdown lists' empty rows, and the terminal hint under them.
var onrampDataMarkers = []string{"<dt>Page views</dt>", "Nothing yet.", ">Top pages</h3>", "carlos analytics --app titogo"}

// onrampRangePicker is the period picker, which shows in every state.
const onrampRangePicker = `<nav class="an-range" aria-label="Period">`

func TestAnalyticsTabOffStateOwner(t *testing.T) {
	fx, _ := instanceFixture(t, "code-onramp-tab-owner")
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-onramp-tab-owner-browser")

	status, _, body := get(t, c, fx.u("/apps/titogo/analytics"))
	if status != http.StatusOK {
		t.Fatalf("GET analytics = %d", status)
	}
	for _, want := range []string{onrampOffLead, onrampOffWhat, onrampTurnOn,
		`action="/a/` + fx.sqid + `/apps/titogo/analytics/setting"`,
		`name="count" value="edge"`, `name="back" value="analytics"`} {
		if !strings.Contains(body, want) {
			t.Errorf("off state (owner) missing %q", want)
		}
	}
	// It no longer sends the owner to Settings (AN-C05), and an app that
	// never counted shows no empty tables or chart (the range picker stays).
	for _, gone := range []string{"settings/errors-analytics", "Turn it on for this app in", onrampMemberOff,
		`role="img" aria-label="Page views"`} {
		if strings.Contains(body, gone) {
			t.Errorf("off state (owner) still shows %q", gone)
		}
	}
	for _, gone := range onrampDataMarkers {
		if strings.Contains(body, gone) {
			t.Errorf("off state with nothing counted shows the data section %q", gone)
		}
	}

	// The button saves through the existing door and comes back to the tab.
	form := url.Values{"csrf": {sessionToken(t, fx, c)}, "count": {"edge"}, "back": {"analytics"}}
	status, loc, _ := postForm(t, c, fx.u("/apps/titogo/analytics/setting"), form)
	if want := fx.path("/apps/titogo/analytics"); status != http.StatusSeeOther || loc != want {
		t.Fatalf("Turn on analytics = %d -> %q, want 303 to %q", status, loc, want)
	}
	res, err := telemetry.Resolve(context.Background(), fx.rel, fx.sqid, "titogo")
	if err != nil || res.Count != telemetry.CountEdge || res.CountFrom != "app" || res.DoorFrom != "default" {
		t.Fatalf("after Turn on analytics: %+v %v, want count edge from the app and the door untouched", res, err)
	}
	_, _, body = get(t, c, fx.ts.URL+loc)
	if !strings.Contains(body, analyticsTurnedOnFlash) {
		t.Errorf("the tab does not show %q after turning on", analyticsTurnedOnFlash)
	}
	// On: the off state goes and the data sections show, empty or not.
	if strings.Contains(body, onrampOffLead) || strings.Contains(body, onrampTurnOn) {
		t.Error("the off state still shows after turning on")
	}
	for _, want := range append([]string{onrampRangePicker}, onrampDataMarkers...) {
		if !strings.Contains(body, want) {
			t.Errorf("on: the tab is missing the data section %q", want)
		}
	}

	// A refusal comes back to the tab too, with its message.
	form = url.Values{"csrf": {sessionToken(t, fx, c)}, "count": {"bogus"}, "back": {"analytics"}}
	status, loc, _ = postForm(t, c, fx.u("/apps/titogo/analytics/setting"), form)
	if want := fx.path("/apps/titogo/analytics"); status != http.StatusSeeOther || loc != want {
		t.Fatalf("refused Turn on = %d -> %q, want 303 to %q", status, loc, want)
	}
	if _, _, body = get(t, c, fx.ts.URL+loc); !strings.Contains(body, "Choose edge or off for counting.") {
		t.Error("the tab does not show the refusal")
	}

	// back is a token, not a URL: anything else is the settings section.
	form = url.Values{"csrf": {sessionToken(t, fx, c)}, "count": {"edge"}, "back": {"https://example.com/"}}
	status, loc, _ = postForm(t, c, fx.u("/apps/titogo/analytics/setting"), form)
	if want := fx.path("/apps/titogo/settings/errors-analytics"); status != http.StatusSeeOther || loc != want {
		t.Fatalf("unknown back = %d -> %q, want 303 to %q", status, loc, want)
	}
}

func TestAnalyticsTabOffStateMember(t *testing.T) {
	fx, _ := instanceFixture(t, "code-onramp-tab-member")
	fx.setUser("alice@keymail.dev")
	m := newBrowser(t)
	signUp(t, fx, m, "code-onramp-tab-member-browser")

	status, _, body := get(t, m, fx.u("/apps/titogo/analytics"))
	if status != http.StatusOK {
		t.Fatalf("GET analytics = %d", status)
	}
	for _, want := range []string{onrampOffLead, onrampOffWhat, onrampMemberOff} {
		if !strings.Contains(body, want) {
			t.Errorf("off state (member) missing %q", want)
		}
	}
	for _, gone := range []string{onrampTurnOn, "/analytics/setting", "settings/errors-analytics"} {
		if strings.Contains(body, gone) {
			t.Errorf("off state (member) shows %q", gone)
		}
	}
	// The door itself is unchanged for a member: the owner gate's 404, even
	// with the tab's back token.
	form := url.Values{"csrf": {sessionToken(t, fx, m)}, "count": {"edge"}, "back": {"analytics"}}
	if status, loc, _ := postForm(t, m, fx.u("/apps/titogo/analytics/setting"), form); status != http.StatusNotFound || loc != "" {
		t.Fatalf("member Turn on = %d -> %q, want the owner gate's 404", status, loc)
	}
	if res, _ := telemetry.Resolve(context.Background(), fx.rel, fx.sqid, "titogo"); res.Count != telemetry.CountOff {
		t.Fatalf("a member turned analytics on: %+v", res)
	}
}

// Analytics off but counted earlier: the numbers stay, under the off state.
// Counted yesterday, switched off, nothing today: the default tab still has
// the range picker, and the wider window shows the counts.
func TestAnalyticsTabOffStateKeepsRangePickerForOlderData(t *testing.T) {
	fx, _ := instanceFixture(t, "code-onramp-tab-older")
	seedAnalytics(t, fx, seedTime().Add(-24*time.Hour))
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-onramp-tab-older-browser")
	_, _, body := get(t, c, fx.u("/apps/titogo/analytics"))
	for _, want := range []string{onrampOffLead, onrampTurnOn, onrampRangePicker, `<a href="?range=7d">`} {
		if !strings.Contains(body, want) {
			t.Errorf("off, data only before today: default tab missing %q", want)
		}
	}
	for _, gone := range onrampDataMarkers {
		if strings.Contains(body, gone) {
			t.Errorf("off, nothing today: default tab shows the data section %q", gone)
		}
	}
	_, _, body = get(t, c, fx.u("/apps/titogo/analytics?range=7d"))
	for _, want := range []string{onrampOffLead, onrampRangePicker, `<a href="?range=7d" aria-current="page">`,
		"<dt>Page views</dt>", "<dd>5</dd>", "/pricing"} {
		if !strings.Contains(body, want) {
			t.Errorf("?range=7d with older data: missing %q", want)
		}
	}
}

func TestAnalyticsTabOffStateKeepsCountedData(t *testing.T) {
	fx, _ := instanceFixture(t, "code-onramp-tab-data")
	seedAnalytics(t, fx, seedTime())
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-onramp-tab-data-browser")
	_, _, body := get(t, c, fx.u("/apps/titogo/analytics"))
	for _, want := range []string{onrampOffLead, onrampTurnOn, "<dt>Page views</dt>", "/pricing", `aria-label="Page views per hour, UTC"`} {
		if !strings.Contains(body, want) {
			t.Errorf("off with counted data: missing %q", want)
		}
	}
}

func TestAnalyticsWindowHasData(t *testing.T) {
	if (analyticsWindow{}).HasData() {
		t.Error("an empty window has data")
	}
	var w analyticsWindow
	w.Sum.Events = map[string]int64{"signup": 1}
	if !w.HasData() {
		t.Error("a window holding only a named event has no data")
	}
}

// setAccountAnalytics writes the fixture account's analytics default.
func setAccountAnalytics(t *testing.T, fx *consoleFixture, count string) {
	t.Helper()
	if err := telemetry.Update(context.Background(), fx.rel, telemetry.AccountKey(fx.sqid), func(st *telemetry.Settings) {
		mergeAnalytics(st, count, "")
	}); err != nil {
		t.Fatal(err)
	}
}

// appAnalyticsObject reports whether the app has its own telemetry object.
func appAnalyticsObject(t *testing.T, fx *consoleFixture, app string) bool {
	t.Helper()
	st, etag, err := telemetry.Read(context.Background(), fx.rel, telemetry.AppKey(fx.sqid, app))
	if err != nil {
		t.Fatal(err)
	}
	return etag != "" || st.Analytics != nil
}

const (
	onrampCheckbox      = `<input type="checkbox" name="count" value="edge"`
	onrampHiddenOff     = `<input type="hidden" name="count" value="off">`
	onrampMakeDefault   = "Make this the account default"
	onrampDefaultOn     = "This account's default is on."
	onrampDefaultOff    = "This account's default is off."
	onrampOnlyOwnerNote = "Only an owner can change this."
)

func TestNewAppFormAnalyticsFollowsAccount(t *testing.T) {
	fx, _ := instanceFixture(t, "code-onramp-form")
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-onramp-form-owner")

	checkbox := func(body string) string {
		at := strings.Index(body, onrampCheckbox)
		if at < 0 {
			t.Fatalf("the create form has no analytics checkbox:\n%s", body)
		}
		tag, _, _ := strings.Cut(body[at:], ">")
		return tag
	}
	// No account setting: the built-in default, off, and the box unticked.
	_, _, body := get(t, c, fx.u("/apps/new"))
	if tag := checkbox(body); strings.Contains(tag, "checked") || strings.Contains(tag, "disabled") {
		t.Errorf("default off: owner's checkbox = %s, want unticked and enabled", tag)
	}
	for _, want := range []string{onrampDefaultOff, onrampHiddenOff, onrampMakeDefault,
		`formaction="/a/` + fx.sqid + `/analytics/setting"`, `name="back" value="new-app"`,
		"The account default also applies to every existing app without its own setting."} {
		if !strings.Contains(body, want) {
			t.Errorf("owner's create form missing %q", want)
		}
	}
	// Enter in the name field presses the first submit button: Create app.
	if strings.Index(body, ">Create app</button>") > strings.Index(body, onrampMakeDefault) {
		t.Error("Make this the account default comes before Create app, so Enter would press it")
	}

	setAccountAnalytics(t, fx, telemetry.CountEdge)
	_, _, body = get(t, c, fx.u("/apps/new"))
	if tag := checkbox(body); !strings.Contains(tag, "checked") {
		t.Errorf("default on: owner's checkbox = %s, want ticked", tag)
	}
	if !strings.Contains(body, onrampDefaultOn) {
		t.Errorf("default on: form missing %q", onrampDefaultOn)
	}

	// A member sees the account's choice and cannot change it.
	fx.setUser("alice@keymail.dev")
	m := newBrowser(t)
	signUp(t, fx, m, "code-onramp-form-member")
	_, _, body = get(t, m, fx.u("/apps/new"))
	if tag := checkbox(body); !strings.Contains(tag, "checked") || !strings.Contains(tag, "disabled") {
		t.Errorf("member's checkbox = %s, want ticked and disabled", tag)
	}
	if !strings.Contains(body, onrampOnlyOwnerNote) {
		t.Errorf("member's form missing %q", onrampOnlyOwnerNote)
	}
	for _, gone := range []string{onrampHiddenOff, onrampMakeDefault, "formaction="} {
		if strings.Contains(body, gone) {
			t.Errorf("member's form shows %q", gone)
		}
	}
}

func TestNewAppAnalyticsChoice(t *testing.T) {
	fx, _ := instanceFixture(t, "code-onramp-create")
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-onramp-create-owner")
	csrf := sessionToken(t, fx, c)
	create := func(c *http.Client, csrf, name string, count ...string) (int, string) {
		form := url.Values{"csrf": {csrf}, "name": {name}}
		for _, v := range count {
			form.Add("count", v)
		}
		status, loc, _ := postForm(t, c, fx.u("/apps/new"), form)
		return status, loc
	}
	created := func(name string) bool {
		has, err := fx.st.HasAppIn(OpsAccountID, name)
		if err != nil {
			t.Fatal(err)
		}
		return has
	}

	// The account default is off (no setting). Ticked: the app's own edge.
	if st, loc := create(c, csrf, "shop-on", "edge", "off"); st != http.StatusSeeOther || loc != fx.path("/apps/shop-on") {
		t.Fatalf("owner create ticked = %d -> %q", st, loc)
	}
	if res, _ := telemetry.Resolve(context.Background(), fx.rel, fx.sqid, "shop-on"); res.Count != telemetry.CountEdge || res.CountFrom != "app" {
		t.Errorf("ticked over an off default: %+v, want edge from the app", res)
	}
	// Unticked matches the default: nothing written, the app follows.
	if st, _ := create(c, csrf, "shop-off", "off"); st != http.StatusSeeOther || !created("shop-off") {
		t.Fatalf("owner create unticked = %d", st)
	}
	if appAnalyticsObject(t, fx, "shop-off") {
		t.Error("a choice matching the account default wrote an app setting")
	}

	// Default on: unticked gives the app its own off; ticked writes nothing.
	setAccountAnalytics(t, fx, telemetry.CountEdge)
	create(c, csrf, "shop-quiet", "off")
	if res, _ := telemetry.Resolve(context.Background(), fx.rel, fx.sqid, "shop-quiet"); res.Count != telemetry.CountOff || res.CountFrom != "app" {
		t.Errorf("unticked over an on default: %+v, want off from the app", res)
	}
	create(c, csrf, "shop-follow", "edge", "off")
	if !created("shop-follow") || appAnalyticsObject(t, fx, "shop-follow") {
		t.Error("ticked over an on default wrote an app setting, or created nothing")
	}

	// A member: no field (the disabled box) or the account's own choice
	// creates and writes nothing; a different choice is refused up front.
	fx.setUser("alice@keymail.dev")
	m := newBrowser(t)
	signUp(t, fx, m, "code-onramp-create-member")
	mcsrf := sessionToken(t, fx, m)
	for _, tc := range []struct {
		name  string
		count []string
	}{{"member-plain", nil}, {"member-same", []string{"edge"}}} {
		if st, loc := create(m, mcsrf, tc.name, tc.count...); st != http.StatusSeeOther || loc != fx.path("/apps/"+tc.name) {
			t.Fatalf("member create %s = %d -> %q", tc.name, st, loc)
		}
		if appAnalyticsObject(t, fx, tc.name) {
			t.Errorf("member create %s wrote an app setting", tc.name)
		}
	}
	st, loc := create(m, mcsrf, "member-other", "off")
	if st != http.StatusSeeOther || loc != fx.path("/apps/new") {
		t.Fatalf("member create with a different choice = %d -> %q, want 303 back to the form", st, loc)
	}
	if created("member-other") {
		t.Fatal("a member's different analytics choice still created the app")
	}
	if _, _, body := get(t, m, fx.ts.URL+loc); !strings.Contains(body, newAppAnalyticsNotOwnerFlash) {
		t.Errorf("the form does not show %q", newAppAnalyticsNotOwnerFlash)
	}
}

func TestNewAppMakeAccountDefault(t *testing.T) {
	fx, _ := instanceFixture(t, "code-onramp-default")
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-onramp-default-owner")
	for _, tc := range []struct {
		count []string
		want  string
		flash string
	}{
		{[]string{"edge", "off"}, telemetry.CountEdge, analyticsAccountDefaultOnFlash},
		{[]string{"off"}, telemetry.CountOff, analyticsAccountDefaultOffFlash},
	} {
		// The whole create form, posted to the account door by the button's
		// formaction: name and region ride along and are ignored.
		form := url.Values{"csrf": {sessionToken(t, fx, c)}, "name": {"shop"}, "count": tc.count, "back": {"new-app"}}
		status, loc, _ := postForm(t, c, fx.u("/analytics/setting"), form)
		if status != http.StatusSeeOther || loc != fx.path("/apps/new") {
			t.Fatalf("Make this the account default = %d -> %q, want 303 to the form", status, loc)
		}
		def, err := fx.srv.accountAnalyticsDefault(context.Background(), fx.sqid)
		if err != nil || def.Count != tc.want || def.CountFrom != "account" {
			t.Errorf("account default = %+v %v, want %s from the account", def, err, tc.want)
		}
		if _, _, body := get(t, c, fx.ts.URL+loc); !strings.Contains(body, tc.flash) {
			t.Errorf("the form does not show %q", tc.flash)
		}
	}
	if has, _ := fx.st.HasAppIn(OpsAccountID, "shop"); has {
		t.Error("Make this the account default created the app")
	}
}

func TestNewAppAnalyticsWriteFailureSaysSo(t *testing.T) {
	fx, _ := instanceFixture(t, "code-onramp-fail")
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-onramp-fail-owner")
	fx.srv.cfg.Releases = &hookStore{Store: fx.rel, failPut: map[string]int{telemetry.AppKey(fx.sqid, "shop"): -1}}
	form := url.Values{"csrf": {sessionToken(t, fx, c)}, "name": {"shop"}, "count": {"edge", "off"}}
	status, loc, _ := postForm(t, c, fx.u("/apps/new"), form)
	if status != http.StatusSeeOther || loc != fx.path("/apps/shop") {
		t.Fatalf("create = %d -> %q, want the app created anyway", status, loc)
	}
	want := "Created app shop, but its analytics setting could not be saved. Set it in Settings, under Errors and analytics."
	if _, _, body := get(t, c, fx.ts.URL+loc); !strings.Contains(body, want) {
		t.Errorf("the app page does not say %q", want)
	}
	if res, _ := telemetry.Resolve(context.Background(), fx.rel, fx.sqid, "shop"); res.CountFrom == "app" {
		t.Errorf("the failed write left an app setting: %+v", res)
	}
}

func TestNewAccountStartsWithAnalyticsOn(t *testing.T) {
	fx, _ := instanceFixture(t, "code-onramp-account")
	fx.setUser("newcomer@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-onramp-account-newcomer") // no membership: landing mints one
	accts, err := fx.st.AccountsFor("newcomer@keymail.dev")
	if err != nil || len(accts) != 1 {
		t.Fatalf("newcomer's accounts = %v %v, want the one minted", accts, err)
	}
	st, _, err := telemetry.Read(context.Background(), fx.rel, telemetry.AccountKey(accts[0].Sqid))
	if err != nil || st.Analytics == nil || st.Analytics.Count != telemetry.CountEdge || st.Analytics.Door != "" {
		t.Fatalf("new account's telemetry = %+v %v, want count edge and nothing else", st.Analytics, err)
	}
	// An account that already existed is unchanged: no object written.
	if st, etag, _ := telemetry.Read(context.Background(), fx.rel, telemetry.AccountKey(fx.sqid)); etag != "" || st.Analytics != nil {
		t.Errorf("the existing account gained an analytics setting: %+v", st.Analytics)
	}
}

// failTelemetryStore refuses every write of an account's telemetry object.
type failTelemetryStore struct{ release.Store }

func (f failTelemetryStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if strings.HasPrefix(key, "accounts/") && strings.HasSuffix(key, "/telemetry.json") {
		return "", errors.New("telemetry put refused")
	}
	return f.Store.Put(ctx, key, body, ifMatch)
}

// A new account whose analytics setting cannot be written is not reported as
// created: the same failure answer as any other post-manifest failure, and no
// membership is published. Existing accounts are untouched.
func TestNewAccountFailsWhenAnalyticsCannotBeStarted(t *testing.T) {
	fx, _ := instanceFixture(t, "code-onramp-account-fail")
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-onramp-account-fail-owner")
	before, err := fx.st.AccountsFor("paul@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.Releases = failTelemetryStore{fx.rel}
	form := url.Values{"csrf": {sessionToken(t, fx, c)}, "name": {"second"}}
	status, loc, _ := postForm(t, c, fx.ts.URL+"/accounts/new", form)
	if status != http.StatusInternalServerError || strings.Contains(loc, "/a/") {
		t.Fatalf("create account = %d -> %q, want the failure answer", status, loc)
	}
	after, err := fx.st.AccountsFor("paul@keymail.dev")
	if err != nil || len(after) != len(before) {
		t.Fatalf("accounts after the failed create = %d, want %d (%v)", len(after), len(before), err)
	}
	if _, etag, _ := telemetry.Read(context.Background(), fx.rel, telemetry.AccountKey(fx.sqid)); etag != "" {
		t.Error("the existing account gained a telemetry object")
	}
}

// The CLI door: the same rules, with the choice echoed back.
func TestAPICreateAppAnalytics(t *testing.T) {
	fx, member := instanceFixture(t, "code-onramp-api")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-onramp-api-owner")
	create := func(token, body string) (int, map[string]any) {
		status, _, raw := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", token, body)
		var out map[string]any
		_ = json.Unmarshal([]byte(raw), &out)
		return status, out
	}
	// Owner, default off: --analytics gives the app its own edge.
	st, out := create(owner, `{"name":"api-on","analytics":"edge"}`)
	if st != http.StatusOK || out["analytics"] != "edge" || out["analytics_from"] != "app" {
		t.Fatalf("owner --analytics = %d %v", st, out)
	}
	// Owner, --no-analytics matches the default: nothing written.
	st, out = create(owner, `{"name":"api-off","analytics":"off"}`)
	if st != http.StatusOK || out["analytics"] != "off" || out["analytics_from"] != "default" || appAnalyticsObject(t, fx, "api-off") {
		t.Fatalf("owner --no-analytics = %d %v", st, out)
	}
	// No flag: follows the account, and the echo says so.
	st, out = create(member, `{"name":"api-plain"}`)
	if st != http.StatusOK || out["analytics"] != "off" || out["analytics_from"] != "default" {
		t.Fatalf("member, no flag = %d %v", st, out)
	}
	// A member asking for something else is refused before the claim.
	st, out = create(member, `{"name":"api-member","analytics":"edge"}`)
	if st != http.StatusForbidden || out["error"] != newAppAnalyticsNotOwnerMsg {
		t.Fatalf("member --analytics = %d %v, want 403 %q", st, out, newAppAnalyticsNotOwnerMsg)
	}
	if has, _ := fx.st.HasAppIn(OpsAccountID, "api-member"); has {
		t.Fatal("the refused create still claimed the name")
	}
	if st, _ = create(owner, `{"name":"api-bad","analytics":"browser"}`); st != http.StatusBadRequest {
		t.Fatalf("analytics=browser = %d, want 400", st)
	}
}
