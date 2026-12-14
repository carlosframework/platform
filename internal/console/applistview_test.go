package console

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestAppListGroupsRenderExpiryAndOwnerControls(t *testing.T) {
	expiry := time.Date(2026, 11, 7, 14, 0, 0, 0, time.UTC)
	starredTemp := appRow{App: "tmp-favourite", URL: "tmp-favourite.example.com", Verdict: "ok", Starred: true, ExpiresAt: expiry}
	attention := appRow{App: "broken", URL: "broken.example.com", Verdict: "attention", VerdictLabel: "Needs attention"}
	permanent := appRow{App: "permanent", URL: "permanent.example.com", Verdict: "ok", VerdictLabel: "Deployed"}
	undeployed := appRow{App: "draft", URL: "draft.example.com", Verdict: "notdeployed", VerdictLabel: "Not deployed yet", CanaryN: 1}
	temporary := appRow{App: "tmp-other", Verdict: "ok", ExpiresAt: expiry}
	starredDraft := appRow{App: "starred-draft", URL: "starred-draft.example.com", Verdict: "notdeployed", VerdictLabel: "Not deployed yet", Starred: true}
	all := []appRow{starredTemp, permanent, attention, undeployed, temporary, starredDraft}
	c := approvedAppListCopy
	c.Starred, c.Deployed, c.Temporary, c.NotDeployed = "starred-heading", "deployed-heading", "temporary-heading", "undeployed-heading"
	for _, owner := range []bool{false, true} {
		p := page{Account: &Account{Name: "Example"}, Nav: "/a/example", Base: "/a/tst", CSRF: "test-csrf", Role: RoleMember,
			Apps: all, AppListCopy: c, AppSummary: summarizeApps(all, c)}
		p.StarredApps, p.DeployedApps, p.TemporaryApps, p.UndeployedApps = partitionApps(all)
		if owner {
			p.Role = RoleOwner
		}
		var out bytes.Buffer
		if err := templates.ExecuteTemplate(&out, "apps", p); err != nil {
			t.Fatal(err)
		}
		body := out.String()
		if strings.Count(body, `class="app-mark"`) != 6 {
			t.Fatal("app identity marks missing from grouped lists")
		}
		if strings.Contains(body, `action="/a/example`) {
			t.Fatal("mutation uses ambiguous account name")
		}
		if !strings.Contains(body, `action="/a/tst/apps/tmp-favourite/star"`) {
			t.Fatal("star form lacks canonical account path")
		}
		if strings.Count(body, `data-app-row data-app-name=`) != 6 {
			t.Fatalf("wrong row count: %d", strings.Count(body, `data-app-row data-app-name=`))
		}
		// The never-deployed app has no star form and no status words; it
		// is a name to open.
		if strings.Contains(body, `/apps/draft/star"`) {
			t.Fatal("a never-deployed app carries a star form")
		}
		// A starred app sits in Starred whatever its state, with the star
		// form that unstars it.
		if i := strings.Index(body, `action="/a/tst/apps/starred-draft/star"`); i < 0 || !strings.Contains(body[i:i+400], `name="starred" value="false"`) {
			t.Fatal("a starred never-deployed app cannot be unstarred")
		}
		s0, a, b, cc := strings.Index(body, "starred-heading"), strings.Index(body, "deployed-heading"), strings.Index(body, "temporary-heading"), strings.Index(body, "undeployed-heading")
		if !(s0 >= 0 && s0 < a && a < b && b < cc) {
			t.Fatal("groups out of order")
		}
		// Each section holds exactly its own apps, in order.
		section := func(from, to string) string {
			i := strings.Index(body, from)
			j := len(body)
			if to != "" {
				j = strings.Index(body, to)
			}
			if i < 0 || j < i {
				t.Fatalf("section %q missing", from)
			}
			var n []string
			for _, m := range regexp.MustCompile(`data-app-name="([^"]*)"`).FindAllStringSubmatch(body[i:j], -1) {
				n = append(n, m[1])
			}
			return strings.Join(n, ",")
		}
		if got := section("starred-heading", "deployed-heading"); got != "tmp-favourite,starred-draft" {
			t.Fatalf("starred section = %q", got)
		}
		if got := section("deployed-heading", "temporary-heading"); got != "broken,permanent" {
			t.Fatalf("deployed section = %q", got)
		}
		if got := section("temporary-heading", "undeployed-heading"); got != "tmp-other" {
			t.Fatalf("temporary section = %q", got)
		}
		if got := section("undeployed-heading", ""); got != "draft" {
			t.Fatalf("undeployed section = %q", got)
		}
		// A never-deployed app keeps its address (a platform alias can
		// match the filter) and its test-version count.
		if !strings.Contains(body, `<span class="app-label">draft</span></a><a class="small app-undeployed-host" href="https://draft.example.com">draft.example.com</a><span class="chip chip-canary">1 test version</span>`) {
			t.Fatal("a never-deployed app lost its address or test-version count")
		}
		if !strings.Contains(body, `app-row app-row-attention" data-app-row data-app-name="broken"`) {
			t.Fatal("the app that needs attention is not marked")
		}
		if strings.Count(body, `datetime="2026-11-07T14:00:00Z"`) != 2 || !strings.Contains(body, `· expires <time`) {
			t.Fatal("temporary expiry missing, including starred temporary app")
		}
		for _, want := range []string{"1 needs attention", "3 deployed", "2 not deployed", c.Summary} {
			if !strings.Contains(body, want) {
				t.Fatalf("count line lacks %q", want)
			}
		}
		if strings.Contains(body, "—") {
			t.Fatal("an empty cell still prints a dash")
		}
		if got := strings.Count(body, `/extend"`); got != 0 {
			t.Fatalf("owner=%v: %d extension forms", owner, got)
		}
		if !strings.Contains(body, `aria-pressed="true"`) || !strings.Contains(body, `name="csrf" value="test-csrf"`) {
			t.Fatal("star state or CSRF absent")
		}
		// Every row of the Starred, Deployed and Temporary lists links to its
		// Analytics page; the compact Not deployed list does not.
		if got := strings.Count(body, `class="app-analytics"`); got != 5 {
			t.Fatalf("owner=%v: %d analytics links, want 5", owner, got)
		}
		if !strings.Contains(body, `href="/a/example/apps/broken/analytics" aria-label="`+c.AnalyticsFor("broken")+`"`) {
			t.Fatal("a row's analytics link lacks its address or its named label")
		}
		if strings.Contains(body, `/apps/draft/analytics"`) {
			t.Fatal("the Not deployed list links to analytics")
		}
		for _, want := range []string{
			`aria-label="` + c.UnstarFor("tmp-favourite") + `"`,
			`aria-label="` + c.StarFor("permanent") + `"`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("star button lacks %s", want)
			}
		}
	}
}

// A filter that keeps only starred apps still hides "No apps match";
// one that keeps nothing shows it.
func TestAppListNoMatchesCountsStarred(t *testing.T) {
	c := approvedAppListCopy
	for _, tc := range []struct {
		rows   []appRow
		hidden bool
	}{
		{[]appRow{{App: "fav", Verdict: "ok", Starred: true}}, true},
		{nil, false},
	} {
		p := page{Account: &Account{Name: "Example"}, Nav: "/a/example", Base: "/a/tst", CSRF: "test-csrf", Role: RoleMember,
			Apps: []appRow{{App: "fav", Verdict: "ok", Starred: true}}, AppListCopy: c}
		p.StarredApps, p.DeployedApps, p.TemporaryApps, p.UndeployedApps = partitionApps(tc.rows)
		var out bytes.Buffer
		if err := templates.ExecuteTemplate(&out, "apps", p); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), `id="app-no-matches" role="status" hidden`); got != tc.hidden {
			t.Fatalf("rows=%d: no-matches hidden=%v, want %v", len(tc.rows), got, tc.hidden)
		}
	}
}

func TestAppExpiryControlsOnlyInSettings(t *testing.T) {
	fx := newConsoleFixture(t)
	expiry := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	tempApp(t, fx, "tmp-settings", expiry)
	if err := fx.st.AddMember(OpsAccountID, "member@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	owner, _ := signInAs(t, fx, "paul@keymail.dev", "expiry-settings-owner")
	member, _ := signInAs(t, fx, "member@keymail.dev", "expiry-settings-member")
	action := `action="` + fx.path("/apps/tmp-settings/extend") + `"`
	for _, c := range []struct {
		name   string
		client *http.Client
		path   string
		want   bool
	}{
		{"owner settings", owner, "/apps/tmp-settings/settings", true},
		{"member settings", member, "/apps/tmp-settings/settings", false},
		{"owner index", owner, "/", false},
		{"permanent settings", owner, "/apps/kass/settings", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, _, body := get(t, c.client, fx.u(c.path))
			if status != http.StatusOK {
				t.Fatalf("status=%d", status)
			}
			if strings.Contains(body, action) != c.want {
				t.Fatalf("expiry form present=%v, want %v", strings.Contains(body, action), c.want)
			}
			if c.want && !strings.Contains(body, `name="csrf"`) {
				t.Fatal("expiry form has no CSRF token")
			}
		})
	}
}
