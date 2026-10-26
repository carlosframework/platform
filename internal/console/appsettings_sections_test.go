package console

import (
	"bytes"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestAppSettingsSectionRoutes(t *testing.T) {
	fx, _ := instanceFixture(t, "code-settings-sections")
	c := newBrowser(t)
	signUp(t, fx, c, "code-settings-sections-browser")

	for _, section := range []string{"general", "domains", "placement", "environments", "storage", "email",
		"features", "errors-analytics", "delete", "pipeline"} {
		status, _, body := get(t, c, fx.u("/apps/titogo/settings/"+section))
		if status != http.StatusOK {
			t.Errorf("GET settings/%s = %d, want 200: %s", section, status, body)
		}
	}
	_, _, general := get(t, c, fx.u("/apps/titogo/settings"))
	if !strings.Contains(general, `aria-label="Settings sections"`) {
		t.Fatal("Settings navigation missing")
	}
	got := settingsNavLabels(t, general)
	want := []string{"General", "Domains", "Placement", "Release pipeline", "Environments", "Storage",
		"Email", "Feature flags", "Errors and analytics", "Delete"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Settings navigation = %q, want %q", got, want)
	}
	if strings.Contains(general, ">Advanced</a>") {
		t.Fatal("Settings navigation still offers Advanced")
	}
	if strings.Contains(general, "Domains &amp; TLS") {
		t.Fatal("General still renders the Domains section")
	}
	_, _, domains := get(t, c, fx.u("/apps/titogo/settings/domains"))
	if !strings.Contains(domains, "Domains &amp; TLS") || strings.Contains(domains, "<h2>Identity</h2>") {
		t.Fatal("Domains does not render as an isolated section")
	}
	status, _, _ := get(t, c, fx.u("/apps/titogo/settings/not-a-section"))
	if status != http.StatusNotFound {
		t.Errorf("GET unknown settings section = %d, want 404", status)
	}
	// Advanced folded into General; its old URL answers with a redirect.
	status, loc, _ := get(t, c, fx.u("/apps/titogo/settings/advanced"))
	if status != http.StatusSeeOther || loc != fx.path("/apps/titogo/settings") {
		t.Errorf("GET settings/advanced = %d -> %q, want 303 to %q", status, loc, fx.path("/apps/titogo/settings"))
	}
	assertNonMember404(t, fx, "/apps/titogo/settings/advanced")
	assertNonMember404(t, fx, "/apps/titogo/settings/domains")
}

// settingsNavLabels is the link texts of the settings sidebar, in order.
func settingsNavLabels(t *testing.T, body string) []string {
	t.Helper()
	i := strings.Index(body, `<nav class="settings-nav"`)
	if i < 0 {
		t.Fatal("no settings sidebar")
	}
	nav := body[i:]
	j := strings.Index(nav, "</nav>")
	if j < 0 {
		t.Fatal("settings sidebar is not closed")
	}
	var labels []string
	for _, m := range regexp.MustCompile(`>([^<]+)</a>`).FindAllStringSubmatch(nav[:j], -1) {
		labels = append(labels, m[1])
	}
	return labels
}

func TestErrorsAndAnalyticsSection(t *testing.T) {
	fx, _ := instanceFixture(t, "code-settings-telemetry")
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-settings-telemetry-browser")

	_, _, general := get(t, c, fx.u("/apps/titogo/settings"))
	for _, gone := range []string{`/apps/titogo/errors/level"`, `/apps/titogo/analytics/setting"`} {
		if strings.Contains(general, gone) {
			t.Errorf("General still carries the form posting to %s", gone)
		}
	}
	if !strings.Contains(general, `/apps/titogo/control-plane/set"`) {
		t.Error("General does not carry the control-plane card Advanced used to")
	}
	status, _, section := get(t, c, fx.u("/apps/titogo/settings/errors-analytics"))
	if status != http.StatusOK {
		t.Fatalf("GET settings/errors-analytics = %d", status)
	}
	for _, want := range []string{`/apps/titogo/errors/level"`, `/apps/titogo/analytics/setting"`,
		"<h2>Errors</h2>", "<h2>Analytics</h2>", `aria-current="page">Errors and analytics</a>`} {
		if !strings.Contains(section, want) {
			t.Errorf("Errors and analytics section missing %q", want)
		}
	}
}

func TestTelemetrySavesReturnToTheirSection(t *testing.T) {
	fx, _ := instanceFixture(t, "code-settings-telemetry-save")
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-settings-telemetry-save-browser")
	csrf := sessionToken(t, fx, c)
	back := fx.path("/apps/titogo/settings/errors-analytics")

	for _, tc := range []struct {
		door  string
		form  url.Values
		flash string
	}{
		{"/apps/titogo/errors/level", url.Values{"level": {"warn"}}, "Errors now include warn lines and above for this app."},
		{"/apps/titogo/errors/level", url.Values{"level": {"bogus"}}, "Choose error or warn."},
		{"/apps/titogo/analytics/setting", url.Values{"count": {"edge"}, "door": {"on"}},
			"Analytics counting is now edge and the browser door on for this app."},
		{"/apps/titogo/analytics/setting", url.Values{"count": {"bogus"}}, "Choose edge or off for counting."},
	} {
		tc.form.Set("csrf", csrf)
		status, loc, body := postForm(t, c, fx.u(tc.door), tc.form)
		if status != http.StatusSeeOther || loc != back {
			t.Errorf("POST %s %v = %d -> %q, want 303 to %q: %s", tc.door, tc.form, status, loc, back, body)
			continue
		}
		_, _, page := get(t, c, fx.ts.URL+loc)
		if !strings.Contains(page, tc.flash) {
			t.Errorf("POST %s %v: the section does not show %q", tc.door, tc.form, tc.flash)
		}
	}

	// A member meets the owner gate's byte-identical 404 on both doors,
	// exactly as on an account that does not exist.
	fx.setUser("alice@keymail.dev")
	m := newBrowser(t)
	signUp(t, fx, m, "code-settings-telemetry-save-member")
	mcsrf := sessionToken(t, fx, m)
	for _, door := range []string{"/apps/titogo/errors/level", "/apps/titogo/analytics/setting"} {
		form := url.Values{"csrf": {mcsrf}, "level": {"warn"}, "count": {"edge"}}
		s1, l1, b1 := postForm(t, m, fx.u(door), form)
		s2, _, b2 := postForm(t, m, fx.ts.URL+"/a/zzzzzzzz"+door, form)
		if s1 != http.StatusNotFound || l1 != "" || s2 != http.StatusNotFound || b1 != b2 {
			t.Errorf("member POST %s = %d -> %q, unknown account = %d, identical = %v; want the byte-identical 404",
				door, s1, l1, s2, b1 == b2)
		}
	}
}

func TestTelemetryHintsLinkTheSection(t *testing.T) {
	fx, _ := instanceFixture(t, "code-settings-telemetry-hints")
	c := newBrowser(t)
	signUp(t, fx, c, "code-settings-telemetry-hints-browser")
	const section = `/apps/titogo/settings/errors-analytics"`

	_, _, errs := get(t, c, fx.u("/apps/titogo/errors"))
	if !strings.Contains(errs, "The level is set in <a href=") ||
		!strings.Contains(errs, section+">Settings, under Errors and analytics</a>.") {
		t.Errorf("Errors tab hint does not link the Errors and analytics section:\n%s", errs)
	}

	_, _, an := get(t, c, fx.u("/apps/titogo/analytics"))
	i := strings.Index(an, "Turn it on for this app in ")
	if i < 0 {
		t.Fatalf("Analytics tab (off) has no hint:\n%s", an)
	}
	hint, _, _ := strings.Cut(an[i:], "</p>")
	for _, want := range []string{section + ">Settings, under Errors and analytics</a>",
		"or for the whole account in the account's <a href=", `/settings">Settings</a>.`} {
		if !strings.Contains(hint, want) {
			t.Errorf("Analytics tab hint missing %q: %s", want, hint)
		}
	}
	if strings.Contains(hint, `/apps/titogo/settings">`) {
		t.Errorf("Analytics tab hint still links the app's General settings: %s", hint)
	}
}

func TestAppSettingsURL(t *testing.T) {
	if got := appSettingsURL("a b", "an/app", "general"); got != "/a/a%20b/apps/an%2Fapp/settings" {
		t.Errorf("general URL = %q", got)
	}
	if got := appSettingsURL("bab", "kass", "storage"); got != "/a/bab/apps/kass/settings/storage" {
		t.Errorf("storage URL = %q", got)
	}
}

func TestPipelineSettingsCanonicalSectionURL(t *testing.T) {
	fx, _ := instanceFixture(t, "code-settings-pipeline-section")
	c := newBrowser(t)
	signUp(t, fx, c, "code-settings-pipeline-section-browser")

	status, _, body := get(t, c, fx.u("/apps/titogo/settings/pipeline"))
	if status != http.StatusOK || !strings.Contains(body, "Release pipeline") {
		t.Fatalf("GET settings/pipeline = %d: %s", status, body)
	}
	status, loc, _ := get(t, c, fx.u("/apps/titogo/pipeline"))
	if status != http.StatusSeeOther || loc != fx.path("/apps/titogo/settings/pipeline") {
		t.Fatalf("legacy GET pipeline = %d -> %q, want 303 to the settings section", status, loc)
	}
	csrf := sessionToken(t, fx, c)
	status, _, body = postForm(t, c, fx.u("/apps/titogo/pipeline"), url.Values{
		"csrf": {csrf}, "action": {"add"}, "ch.0.name": {"edge"},
	})
	if status != http.StatusOK || !strings.Contains(body, `aria-label="Settings sections"`) ||
		!strings.Contains(body, `aria-current="page">Release pipeline</a>`) {
		t.Fatalf("pipeline draft rerender lost Settings navigation = %d: %s", status, body)
	}
	assertNonMember404(t, fx, "/apps/titogo/pipeline")
}

func TestSettingsValidationRetainsTypedValues(t *testing.T) {
	fx := newConsoleFixture(t)
	freshApp(t, fx, "sprout")
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	status, _, body := postForm(t, c, fx.u("/apps/sprout/rename"), url.Values{
		"csrf": {csrf}, "to": {"Still Typing"},
	})
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, `value="Still Typing"`) {
		t.Fatalf("rename refusal did not retain the typed name = %d: %s", status, body)
	}

	status, _, body = postForm(t, c, fx.u("/apps/sprout/domains/attach"), url.Values{
		"csrf": {csrf}, "host": {"not a host"}, "channel": {"canary/draft"},
	})
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, `value="not a host"`) ||
		!strings.Contains(body, `value="canary/draft"`) {
		t.Fatalf("domain refusal did not retain host and channel = %d: %s", status, body)
	}
}

func TestBucketlessSettingsSectionsExplainConfiguration(t *testing.T) {
	for section, want := range map[string]string{
		"storage":  "no deployment bucket on this host — this console cannot serve object storage",
		"email":    "no deployment bucket on this host — this console cannot serve email",
		"features": "no deployment bucket on this host — this console cannot read features",
	} {
		p := page{
			Title: "Settings", AppName: "sprout", ActiveTab: "settings", SettingsSection: section,
			Account: &Account{Name: "paul@example.com", Sqid: "bab"},
			Detail:  &AppView{App: "sprout"}, Settings: &SettingsView{NoBucket: true},
		}
		var buf bytes.Buffer
		if err := templates.ExecuteTemplate(&buf, "app_settings", p); err != nil {
			t.Fatalf("render %s: %v", section, err)
		}
		body := buf.String()
		if !strings.Contains(body, want) || strings.Contains(body, "Please try again") {
			t.Fatalf("bucketless %s section is not explicit: %s", section, body)
		}
	}
}

// TestSettingsSectionsReadOnlyWhatTheyShow: each section is built from only
// the parts settingsSectionReadsFor names for it, so the template must
// render every section with nothing else filled in. A section that starts
// reading .Settings without its record fails here on the nil pointer
// rather than in production; and the slim sections stay slim.
func TestSettingsSectionsReadOnlyWhatTheyShow(t *testing.T) {
	for section := range appSettingsSections {
		if section == "pipeline" {
			continue // its own page, handlePipelineSettingsPage
		}
		reads := settingsSectionReadsFor(section)
		p := page{
			Title: "Settings", AppName: "shop", ActiveTab: "settings", Role: RoleOwner,
			Account: &Account{Name: "ops", Sqid: "bab"}, Base: "/a/bab", Nav: "/a/bab",
			Detail: &AppView{App: "shop"},
		}
		setAppSettingsSection(&p, section)
		if reads.record() {
			p.Settings = &SettingsView{}
		}
		var buf bytes.Buffer
		if err := templates.ExecuteTemplate(&buf, "app_settings", p); err != nil {
			t.Errorf("section %s renders from %+v only: %v", section, reads, err)
		}
	}
	for _, section := range []string{"placement", "errors-analytics", "delete"} {
		if settingsSectionReadsFor(section).record() {
			t.Errorf("section %s builds the whole settings record it never shows", section)
		}
	}
	if r := settingsSectionReadsFor("general"); r != (settingsSectionReads{deployEmpty: true, swap: true}) {
		t.Errorf("general reads %+v, want the never-shipped check and the swap policy only", r)
	}
	for section, want := range map[string]settingsSectionReads{
		"domains":      {domains: true, gates: true},
		"environments": {envs: true},
		"storage":      {store: true},
		"email":        {mail: true},
		"features":     {features: true},
	} {
		if got := settingsSectionReadsFor(section); got != want {
			t.Errorf("%s reads %+v, want %+v", section, got, want)
		}
	}
	if r := settingsSectionReadsFor("errors-analytics"); !r.telemetry || r.swap || r.placement {
		t.Errorf("errors-analytics reads %+v, want telemetry only", r)
	}
	if r := settingsSectionReadsFor("placement"); !r.placement || r.telemetry || r.swap {
		t.Errorf("placement reads %+v, want its registry read only", r)
	}
}
