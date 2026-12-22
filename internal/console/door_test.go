package console

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// doorPages renders every doorway page (templates/door.html) with neutral
// data on a console wearing theme.
func doorPages(t *testing.T, theme string) map[string]string {
	t.Helper()
	s := &Server{consoleTheme: theme}
	if theme == themeCarloku {
		s.consoleNameCfg = "Carloku"
	}
	now := time.Date(2026, 12, 22, 9, 41, 0, 0, time.UTC)
	base := func(title string) page { return page{Title: title, Address: "you@example.com", CSRF: "x"} }
	req := &CLIAuthRequest{UserCode: "WXYZ-4823", Label: "claude on laptop", RemoteAddr: "203.0.113.7", CreatedAt: now, ExpiresAt: now.Add(10 * time.Minute)}
	link := *req
	link.Purpose, link.LinkName = cliPurposeLink, "carlos.example.com"
	ap := &SessionApproval{IDHash: "ab", UserCode: "HJKM-2297", App: "shop", Host: "shop.example.com", Requester: "you@example.com",
		ClientIP: "203.0.113.7", CreatedAt: now, ExpiresAt: now.Add(10 * time.Minute)}
	av := func(title string) approveView { return approveView{page: base(title), C: approvePageCopy} }

	out := map[string]string{}
	add := func(name string, f func(w *httptest.ResponseRecorder)) {
		w := httptest.NewRecorder()
		f(w)
		if w.Code != 200 {
			t.Fatalf("%s = %d: %s", name, w.Code, w.Body)
		}
		out[name] = w.Body.String()
	}
	pg := func(name, tmpl string, p page) {
		add(name, func(w *httptest.ResponseRecorder) { s.render(w, 200, tmpl, p) })
	}
	pg("home", "home", page{Title: "Sign in"})
	pg("home-error", "home", page{Title: "Sign in", Prefill: "you@example", Banner: copyText("cli.signin_prompt"), Error: copyText("home.bad_address")})
	check := page{Title: copyText("check.title"), CheckSent: copyText("check.sent", "address", "you@example.com"), Prefill: "you@example.com"}
	pg("check", "check", check)
	check.CodeError = copyText("check.code_wrong")
	pg("check-error", "check", check)
	pg("email-link", "email_link", page{Title: copyText("link.title", "address", "you@example.com")})
	step := base(copyText("stepup.title"))
	step.CheckSent = copyText("stepup.sent", "address", "you@example.com")
	pg("stepup", "stepup_email", step)
	msg := base("Not found")
	msg.Msg = copyText("link.expired")
	pg("message", "message", msg)

	cli := func(name, tmpl string, p cliPage) {
		add(name, func(w *httptest.ResponseRecorder) { s.renderCLI(w, 200, tmpl, p) })
	}
	cli("cli", "cli_approve", cliPage{page: base("Approve"), Request: req, Days: 30, Started: 2 * time.Minute,
		Place: cliPlace{Text: "Dublin, Ireland", Attribution: "IP Geolocation by DB-IP", AttributionURL: "https://db-ip.com"}})
	cli("cli-bare", "cli_approve", cliPage{page: base("Approve")})
	cli("cli-link", "cli_approve", cliPage{page: base("Approve"), Request: &link, LinkAccounts: []Account{
		{Name: strings.Repeat("shop-", 12) + "one", Sqid: "cdef"}, {Name: strings.Repeat("shop-", 12) + "one", Sqid: "ghjk"}}})
	cli("cli-approved", "cli_decided", cliPage{page: base("Approved"), Label: "claude on laptop"})
	cli("cli-denied", "cli_decided", cliPage{page: base("Denied")})

	sess := func(name, tmpl string, v approveView) {
		add(name, func(w *httptest.ResponseRecorder) { s.renderApprove(w, 200, tmpl, v) })
	}
	v := av(copyApproveTitleSession)
	sess("session-bare", "session_approve", v)
	v.A, v.Stage, v.CanDeny, v.Chip, v.Command, v.Credential, v.What = ap, "requester", true, copyApproveChipYours, "bin/rails console", "claude on laptop", "Opens the session."
	sess("session", "session_approve", v)
	v.Msg, v.Done = "Go back to your terminal.", true
	v.Title = "Approved"
	sess("session-done", "session_decided", v)
	s.consoleNameCfg = "a-very-long-deployment-name-that-has-no-spaces-in-it"
	cli("long-name", "cli_approve", cliPage{page: base("Approve"), Request: &link})
	return out
}

// TestDoorPages: every page a person passes through outside an account is one
// doorway card, and the brand appears only on a console that asks for it.
func TestDoorPages(t *testing.T) {
	for _, theme := range []string{"", themeCarloku} {
		for name, body := range doorPages(t, theme) {
			if strings.Count(body, `<body class="door">`) != 1 || strings.Count(body, `<div class="door-card">`) != 1 || strings.Count(body, "<h1") != 1 {
				t.Errorf("theme %q, %s: not one doorway card with one heading", theme, name)
			}
			for _, file := range []string{"carloku/mark.svg", "carloku/Geologica-Variable.woff2"} {
				if got := strings.Contains(body, assetURL(file)); got != (theme == themeCarloku) {
					t.Errorf("theme %q, %s: links %s = %v", theme, name, file, got)
				}
			}
			// The preload names the font too, so check the rendered rule itself.
			face := `src: url("` + assetURL("carloku/Geologica-Variable.woff2") + `") format("woff2")`
			if got := strings.Contains(body, face); got != (theme == themeCarloku) {
				t.Errorf("theme %q, %s: loads the brand font = %v", theme, name, got)
			}
			if strings.Contains(body, "ZgotmplZ") {
				t.Errorf("theme %q, %s: a value was refused by the template escaper", theme, name)
			}
			if signedIn := strings.Contains(body, `id="profile"`); signedIn != !(strings.HasPrefix(name, "home") || strings.HasPrefix(name, "check") || name == "email-link") {
				t.Errorf("theme %q, %s: profile menu = %v", theme, name, signedIn)
			}
		}
	}
}

func TestParseConsoleTheme(t *testing.T) {
	for raw, want := range map[string]string{"": "", " ": "", "carloku": themeCarloku} {
		if got, err := parseConsoleTheme(raw); err != nil || got != want {
			t.Errorf("parseConsoleTheme(%q) = %q, %v", raw, got, err)
		}
	}
	if _, err := parseConsoleTheme("carlokuu"); err == nil {
		t.Error("an unknown theme was accepted")
	}
}

// TestDoorPreview writes every doorway page to $CONSOLE_DOOR_PREVIEW_DIR, for
// looking at in a browser. Skipped unless that is set.
func TestDoorPreview(t *testing.T) {
	dir := os.Getenv("CONSOLE_DOOR_PREVIEW_DIR")
	if dir == "" {
		t.Skip("CONSOLE_DOOR_PREVIEW_DIR is not set")
	}
	static, err := filepath.Abs("static")
	if err != nil {
		t.Fatal(err)
	}
	hashed := regexp.MustCompile(`/static/[0-9a-f]{12}/`)
	for _, theme := range []string{"", themeCarloku} {
		for name, body := range doorPages(t, theme) {
			if theme == "" {
				name = "neutral-" + name
			}
			body = hashed.ReplaceAllLiteralString(body, "file://"+static+"/")
			if err := os.WriteFile(filepath.Join(dir, name+".html"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestDoorPagesKeepTheirURLToThemselves: a sign-in token and an approval code
// ride in a doorway page's URL, so the page's own requests must not carry it.
// The origin still goes, for the forms' origin checks.
func TestDoorPagesKeepTheirURLToThemselves(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.consoleTheme = themeCarloku
	policy := func(c *http.Client, path string) string {
		t.Helper()
		resp, err := c.Get(fx.ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if door := strings.Contains(string(body), `<body class="door">`); door != (path != "/settings") {
			t.Fatalf("GET %s: a doorway page = %v", path, door)
		}
		return resp.Header.Get("Referrer-Policy")
	}
	if got := policy(newBrowser(t), "/"); got != doorReferrerPolicy {
		t.Errorf("signed-out front page: Referrer-Policy %q", got)
	}
	c, _ := signInAs(t, fx, "you@example.com", "code-door-referrer")
	for path, want := range map[string]string{
		"/auth/cli?code=WXYZ-4823":         doorReferrerPolicy,
		"/sessions/approve?code=WXYZ-4823": doorReferrerPolicy,
		"/settings":                        defaultReferrerPolicy,
	} {
		if got := policy(c, path); got != want {
			t.Errorf("GET %s: Referrer-Policy %q, want %q", path, got, want)
		}
	}
	// The emailed link's confirm page and any other: the rule is the body.
	for _, stricter := range []string{"no-referrer", "origin"} {
		h := http.Header{"Referrer-Policy": {stricter}}
		doorReferrer(h, doorBody)
		if got := h.Get("Referrer-Policy"); got != stricter {
			t.Errorf("a handler's %q became %q", stricter, got)
		}
	}
	h := http.Header{"Referrer-Policy": {defaultReferrerPolicy}}
	doorReferrer(h, []byte(doorPages(t, themeCarloku)["email-link"]))
	if got := h.Get("Referrer-Policy"); got != doorReferrerPolicy {
		t.Errorf("the emailed link's page: Referrer-Policy %q", got)
	}
}
