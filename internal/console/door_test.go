package console

import (
	"io"
	"io/fs"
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
	pg("email-link-demo", "email_link", page{Title: demoClaimLinkTitle, LinkButton: demoClaimLinkButton})
	alert := func(name string, v alertDoorView) {
		pg(name, "alert_door", page{Title: alertPageCopy["door.title"], AlertDoor: &v})
	}
	alert("alert", alertDoorView{Heading: "Snooze disk nearly full on box-1", Body: "No emails about it until then.", Action: "/alerts/snooze/x",
		Buttons: []alertDoorButton{{Label: "1 hour", For: "1h"}, {Label: "1 day", For: "24h"}}})
	alert("alert-done", alertDoorView{Done: "Alerts to you@example.com are on."})
	alert("alert-refused", alertDoorView{Error: alertPageCopy["door.err.failed"]})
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
			for _, file := range []string{"carloku/mark.svg", "carloku/SchibstedGrotesk-Variable.woff2"} {
				if got := strings.Contains(body, assetURL(file)); got != (theme == themeCarloku) {
					t.Errorf("theme %q, %s: links %s = %v", theme, name, file, got)
				}
			}
			// The preload names the font too, so check the rendered rule itself.
			face := `src: url("` + assetURL("carloku/SchibstedGrotesk-Variable.woff2") + `") format("woff2")`
			if got := strings.Contains(body, face); got != (theme == themeCarloku) {
				t.Errorf("theme %q, %s: loads the brand font = %v", theme, name, got)
			}
			if strings.Contains(body, "ZgotmplZ") {
				t.Errorf("theme %q, %s: a value was refused by the template escaper", theme, name)
			}
			if signedIn := strings.Contains(body, `id="profile"`); signedIn != !(strings.HasPrefix(name, "home") || strings.HasPrefix(name, "check") || strings.HasPrefix(name, "email-link") || strings.HasPrefix(name, "alert")) {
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
		pages := doorPages(t, theme)
		for name, data := range footerTemplateCases() {
			var b strings.Builder
			data.Chrome = page{Brand: "Carloku", Theme: theme}
			data.Footer = demoClaimFooter{TermsURL: "https://example.com/terms"}
			if data.DemoName = "shop"; data.State == "claimed" {
				data.AccountSqid, data.ConsoleURL, data.SourceSteps = "k3x9", "/a/k3x9/apps/shop", claimSourceSteps("shop", "k3x9", "https://console.example.com")
			}
			data.DemoHost, data.TimeLeft = "shop-demo.example.com", "50 minutes left"
			if err := demoClaimPageTemplate.ExecuteTemplate(&b, "demo_claim.html", data); err != nil {
				t.Fatal(err)
			}
			pages["claim-"+strings.TrimPrefix(name, "template-")] = b.String()
		}
		for name, body := range pages {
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

// TestPagesKeepTheirURLToThemselves: a page's URL can hold a sign-in token or
// an approval code, and a themed page loads its face and mark from this
// origin, so no page sends more than the origin as Referer.
func TestPagesKeepTheirURLToThemselves(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.consoleTheme = themeCarloku
	c := signInPaul(t, fx)
	for _, path := range []string{fx.path("/apps/kass"), "/auth/cli?code=WXYZ-4823", "/sessions/approve?code=WXYZ-4823"} {
		resp, err := c.Get(fx.ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), assetURL("carloku/mark.svg")) {
			t.Errorf("GET %s: not a themed page", path)
		}
		if got := resp.Header.Get("Referrer-Policy"); got != "strict-origin" {
			t.Errorf("GET %s: Referrer-Policy %q", path, got)
		}
	}
}

// TestWorkspaceTheme: the workspace and operator pages wear the brand only on
// a console that asks for it, and never the doorway's parchment.
func TestWorkspaceTheme(t *testing.T) {
	for _, theme := range []string{"", themeCarloku} {
		fx := newConsoleFixture(t)
		fx.srv.consoleTheme = theme
		c := signInPaul(t, fx)
		if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
			t.Fatal(err)
		}
		for _, u := range []string{fx.u("/"), fx.u("/apps/kass"), fx.ts.URL + "/fleet", fx.ts.URL + "/fleet/index"} {
			status, _, body := get(t, c, u)
			if status != http.StatusOK {
				t.Fatalf("GET %s = %d", u, status)
			}
			face := `src: url("` + assetURL("carloku/SchibstedGrotesk-Variable.woff2") + `") format("woff2")`
			for _, want := range []string{face, `<img src="` + assetURL("carloku/mark.svg") + `"`} {
				if got := strings.Contains(body, want); got != (theme == themeCarloku) {
					t.Errorf("theme %q, %s: has %s = %v", theme, u, want, got)
				}
			}
			if strings.Contains(body, "--door-page") || strings.Contains(body, "ZgotmplZ") {
				t.Errorf("theme %q, %s: the doorway's ground, or a refused value", theme, u)
			}
		}
	}
}

// TestRowActionsSitAtTheRightEdge: a table column with no heading whose cells
// hold a form is a column of row actions, and carries the class that
// right-aligns it.
func TestRowActionsSitAtTheRightEdge(t *testing.T) {
	table := regexp.MustCompile(`(?s)<table.*?</table>`)
	files, err := fs.Glob(tmplFS, "templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	marked := 0
	for _, f := range files {
		raw, err := fs.ReadFile(tmplFS, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range table.FindAllString(string(raw), -1) {
			marked += strings.Count(m, `<td class="act">`)
			if strings.Contains(m, "<th></th>") && (strings.Contains(m, "<form") || strings.Contains(m, "<button")) {
				t.Errorf("%s: the actions column needs class=\"act\" on its heading and cells", f)
			}
			if strings.Count(m, `class="act"`)%2 != 0 {
				t.Errorf("%s: class=\"act\" is on the heading or the cells, not both", f)
			}
		}
	}
	if marked == 0 {
		t.Fatal("found no action columns")
	}
}
