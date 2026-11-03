package console

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

func settingsMethodsFixture(t *testing.T) (*consoleFixture, *http.Client) {
	t.Helper()
	fx := newConsoleFixture(t)
	if _, err := fx.st.EnsureUser("a@example.test", time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if err := migrateSignInMethods(fx.st.db); err != nil {
		t.Fatal(err)
	}
	raw, err := fx.st.CreateSessionMethod("a@example.test", "", MethodEmail, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c := newBrowser(t)
	u, err := url.Parse(fx.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	c.Jar.SetCookies(u, []*http.Cookie{{Name: sessionCookie, Value: raw, Path: "/"}})
	return fx, c
}

func settingsMethodsBody(t *testing.T, fx *consoleFixture, c *http.Client) string {
	t.Helper()
	status, _, body := get(t, c, fx.ts.URL+"/settings")
	if status != http.StatusOK {
		t.Fatalf("GET /settings = %d", status)
	}
	return body
}

func settingsMethodsSection(t *testing.T, body string) string {
	t.Helper()
	start := strings.Index(body, "<h2>"+copyText("methods.heading")+"</h2>")
	end := strings.Index(body, "<h2>Command-line access</h2>")
	if start < 0 || end <= start {
		t.Fatal("sign-in methods must appear before Command-line access")
	}
	return body[start:end]
}

func TestSettingsListsMethods(t *testing.T) {
	fx, c := settingsMethodsFixture(t)
	added := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	if _, _, err := fx.st.ResolveSignIn(MethodKeymail, "a@example.test", added); err != nil {
		t.Fatal(err)
	}
	used := time.Date(2026, 11, 4, 0, 30, 0, 0, time.FixedZone("UTC+2", 2*60*60))
	if _, _, err := fx.st.ResolveSignIn(MethodKeymail, "a@example.test", used); err != nil {
		t.Fatal(err)
	}
	section := settingsMethodsSection(t, settingsMethodsBody(t, fx, c))
	for _, want := range []string{
		copyText("methods.lede", "address", "a@example.test"),
		copyText("methods.kind_email"), copyText("methods.kind_keymail"),
		copyText("methods.col_method"), copyText("methods.col_identity"),
		copyText("methods.col_added"), copyText("methods.col_used"),
		"<td>a@example.test</td>", `<td class="added">1 Nov 2026</td>`,
		`<td class="added">2 Nov 2026</td>`, "<td>3 Nov 2026</td>",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("methods section missing %q", want)
		}
	}
	if strings.Contains(section, "<button") || strings.Contains(section, "<form") {
		t.Error("methods section must be read-only")
	}
}

func TestSettingsMethodsNeverUsed(t *testing.T) {
	fx, c := settingsMethodsFixture(t)
	section := settingsMethodsSection(t, settingsMethodsBody(t, fx, c))
	if !strings.Contains(section, copyText("methods.never_used")) {
		t.Error("unused method missing approved never-used text")
	}
}

func TestSettingsMethodsOnlyOwn(t *testing.T) {
	fx, c := settingsMethodsFixture(t)
	if _, _, err := fx.st.ResolveSignIn(MethodEmail, "b@example.test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.db.Exec(`INSERT INTO sign_in_methods
(kind, subject, address, label, added_at) VALUES ('keymail', 'alias@example.test', 'a@example.test', 'unused label', 1)`); err != nil {
		t.Fatal(err)
	}
	body := settingsMethodsBody(t, fx, c)
	section := settingsMethodsSection(t, body)
	if strings.Contains(body, "b@example.test") {
		t.Error("another person's method appeared on settings")
	}
	if !strings.Contains(section, "<td>alias@example.test</td>") || strings.Contains(section, "unused label") {
		t.Error("method identity must use its subject")
	}
}

func TestSettingsMethodsExcludeRemoved(t *testing.T) {
	fx, c := settingsMethodsFixture(t)
	if _, err := fx.st.db.Exec(`INSERT INTO sign_in_methods
(kind, subject, address, added_at, removed_at) VALUES ('keymail', 'removed@example.test', 'a@example.test', 1, 2)`); err != nil {
		t.Fatal(err)
	}
	body := settingsMethodsBody(t, fx, c)
	settingsMethodsSection(t, body)
	if strings.Contains(body, "removed@example.test") {
		t.Error("removed method appeared on settings")
	}
}

func TestSettingsMethodsDatesDoNotWrap(t *testing.T) {
	fx, c := settingsMethodsFixture(t)
	body := settingsMethodsBody(t, fx, c)
	section := settingsMethodsSection(t, body)
	if !strings.Contains(section, "<div class=\"tablewrap\">\n<table class=\"methods\">") {
		t.Error("methods table needs its class inside a tablewrap")
	}
	if !strings.Contains(body, ".methods td:nth-child(3), .methods td:nth-child(4) { white-space: nowrap; }") {
		t.Error("rendered layout must keep both method date cells on one line")
	}
}

func TestSettingsMethodsHideAddedOnPhones(t *testing.T) {
	fx, c := settingsMethodsFixture(t)
	body := settingsMethodsBody(t, fx, c)
	section := settingsMethodsSection(t, body)
	if !strings.Contains(section, `<th class="added">`+copyText("methods.col_added")+`</th>`) {
		t.Error("Added header needs the phone visibility class")
	}
	if !strings.Contains(section, `<td class="added">1 Nov 2026</td>`) {
		t.Error("Added cells need the phone visibility class")
	}
	phoneRule := regexp.MustCompile(`(?s)@media\s*\(max-width:\s*40rem\)\s*\{(?:[^{}]|\{[^{}]*\})*?table\.methods\s+\.added\s*\{\s*display:\s*none;\s*\}`)
	if !phoneRule.MatchString(body) {
		t.Error("rendered layout must hide methods Added cells inside the 40rem phone breakpoint")
	}
}

func TestSettingsMethodsReadErrorKeepsCLIAccess(t *testing.T) {
	fx, c := settingsMethodsFixture(t)
	if _, err := fx.st.db.Exec(`DROP TABLE sign_in_methods`); err != nil {
		t.Fatal(err)
	}
	body := settingsMethodsBody(t, fx, c)
	if strings.Contains(body, copyText("methods.heading")) {
		t.Error("failed methods query must omit the section")
	}
	if !strings.Contains(body, "<h2>Command-line access</h2>") {
		t.Error("failed methods query hid Command-line access")
	}
}
