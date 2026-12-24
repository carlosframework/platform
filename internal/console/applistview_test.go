package console

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestAppListGroupsRenderExpiryAndControls(t *testing.T) {
	expiry := time.Date(2026, 11, 7, 14, 0, 0, 0, time.UTC)
	all := []appRow{
		{App: "tmp-favourite", URL: "tmp-favourite.example.com", Verdict: "ok", VerdictLabel: "Deployed", Starred: true, ExpiresAt: expiry},
		{App: "permanent", URL: "permanent.example.com", Verdict: "ok", VerdictLabel: "Deployed", Version: "v7"},
		{App: "broken", URL: "broken.example.com", Verdict: "attention", VerdictLabel: "Needs attention", Needs: []needItem{{Lead: "broken", Line: "2 of 3 live copies aren't responding", Label: "Open broken", Href: "/a/example/apps/broken", Tone: "bad"}}},
		{App: "waiting", URL: "waiting.example.com", Verdict: "ok", VerdictLabel: "Deployed", Approval: true},
		{App: "draft", URL: "draft.example.com", Verdict: "notdeployed", VerdictLabel: "Not deployed yet", CanaryN: 1},
		{App: "tmp-other", Verdict: "ok", VerdictLabel: "Deployed", ExpiresAt: expiry},
		{App: "starred-draft", Verdict: "notdeployed", VerdictLabel: "Not deployed yet", Starred: true},
	}
	p := page{Account: &Account{Name: "Example"}, Nav: "/a/example", Base: "/a/tst", CSRF: "test-csrf", Role: RoleMember,
		Apps: all, AppListCopy: approvedAppListCopy}
	p.Needs, p.AppsHead = appsHead(all, true)
	p.StarredApps, p.DeployedApps, p.TemporaryApps, p.UndeployedApps = partitionApps(all)
	var out bytes.Buffer
	if err := templates.ExecuteTemplate(&out, "apps", p); err != nil {
		t.Fatal(err)
	}
	body := out.String()
	if strings.Contains(body, `action="/a/example/apps`) {
		t.Fatal("a form posts to the account's name, which can be ambiguous")
	}
	// The groups, in order, each with exactly its own apps and their count.
	var groups []string
	for _, g := range strings.Split(body, `<section class="app-group">`)[1:] {
		head := regexp.MustCompile(`<h2>([^<]*) <span class="soft">(\d+)</span></h2>`).FindStringSubmatch(g)
		if head == nil {
			t.Fatalf("a group has no heading: %.200s", g)
		}
		var n []string
		for _, m := range regexp.MustCompile(`data-app-name="([^"]*)"`).FindAllStringSubmatch(g, -1) {
			n = append(n, m[1])
		}
		groups = append(groups, head[1]+" "+head[2]+": "+strings.Join(n, ","))
	}
	want := []string{"Starred 2: tmp-favourite,starred-draft", "Deployed 3: broken,permanent,waiting", "Temporary apps 1: tmp-other", "Not deployed yet 1: draft"}
	if strings.Join(groups, "|") != strings.Join(want, "|") {
		t.Fatalf("groups = %q", groups)
	}
	row := func(app string) string {
		_, r, ok := strings.Cut(body, `data-app-name="`+app+`"`)
		if !ok {
			t.Fatalf("no row for %s", app)
		}
		r, _, _ = strings.Cut(r, "</li>")
		return r
	}
	for app, wants := range map[string][]string{
		"broken":        {`<span class="lamp lamp-bad">Needs attention</span>`},
		"waiting":       {`<span class="lamp lamp-wait">Approval wanted</span>`},
		"permanent":     {`<span class="lamp lamp-ok">Deployed</span>`, `</span>v7</span>`, `aria-label="Star permanent" aria-pressed="false"`, `name="starred" value="true"`},
		"tmp-favourite": {`action="/a/tst/apps/tmp-favourite/keep"`, `expires <time datetime="2026-11-07T14:00:00Z" title="2026-11-07 14:00 UTC">7 November</time>`, `aria-label="Unstar tmp-favourite" aria-pressed="true"`},
		"tmp-other":     {`action="/a/tst/apps/tmp-other/keep"`},
		"draft":         {`<span class="lamp lamp-off">Not deployed yet</span>`, `href="https://draft.example.com"`, "1 test version", "Open it to see how to deploy it"},
		"starred-draft": {`action="/a/tst/apps/starred-draft/star"`, `name="starred" value="false"`},
	} {
		r := row(app)
		for _, w := range append(wants, `name="csrf" value="test-csrf"`, `class="app-mark"`) {
			if !strings.Contains(r, w) {
				t.Errorf("%s: no %s in %s", app, w, r)
			}
		}
	}
	// The address is its own link with the way-out icon, outside the row's
	// facts; an app with no address has neither.
	for app, addr := range map[string]string{"permanent": "permanent.example.com", "tmp-other": "", "starred-draft": ""} {
		link, facts, ok := strings.Cut(row(app), `<div class="app-sub">`)
		if !ok {
			t.Fatalf("%s: the row has no facts", app)
		}
		facts, _, _ = strings.Cut(facts, "</div>")
		if strings.Contains(facts, "<a ") {
			t.Errorf("%s: the address is still among the facts: %s", app, facts)
		}
		want := `<a class="app-open" href="https://` + addr + `"><span>` + addr + `</span>` + string(iconExternalLink) + `</a>`
		if addr == "" && strings.Contains(link, "app-open") || addr != "" && !strings.Contains(link, want) {
			t.Errorf("%s: want address %q, got %s", app, addr, link)
		}
	}
	if strings.Contains(row("permanent"), "/keep") {
		t.Error("a permanent app offers Keep")
	}
	for _, w := range []string{"One thing needs you", "2 of 3 live copies aren&#39;t responding", `href="/a/example/apps/broken">Open broken</a>`, "<h1>1 of 7 apps needs you</h1>"} {
		if !strings.Contains(body, w) {
			t.Errorf("no %q", w)
		}
	}
	if strings.Contains(body, "—") {
		t.Error("an empty cell prints a dash")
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
		if got := !strings.Contains(out.String(), `id="app-no-matches"`); got != tc.hidden {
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

func TestAppRowStylesLeaveOtherPagesAlone(t *testing.T) {
	s := newShopFixture(t)
	_, _, body := get(t, s.c, s.u("/"))
	css := spacesRE.ReplaceAllString(body, " ")
	const rule = ".pagehead .wide-title"
	if n := strings.Count(css, rule); n != 1 {
		t.Fatalf("%s appears %d times, want once", rule, n)
	}
	i := strings.Index(css, rule)
	open := strings.LastIndex(css[:i], "@media")
	if !strings.HasPrefix(css[open:], "@media (max-width: 800px)") {
		t.Fatalf("%s sits in %.40s, want the 800px block", rule, css[open:])
	}
}
