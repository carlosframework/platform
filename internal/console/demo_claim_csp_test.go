package console

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestDemoClaimPageFormOrigin(t *testing.T) {
	s, _, _ := claimTestServer(t)
	for _, base := range []string{"https://keymail.example:8443/deployment/?ignored=1", "http://127.0.0.1:12345", "https://keymail.example"} {
		s.km = NewKeymail(base, s.cfg.Origin)
		b := &claimBrowser{t: t, s: s}
		w := b.request("GET", "/demo/claim", nil)
		u, _ := url.Parse(base)
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "form-action 'self' "+u.Scheme+"://"+u.Host+";") {
			t.Errorf("wrong origin for %s: %s", base, w.Header().Get("Content-Security-Policy"))
		}
	}
	w := httptest.NewRecorder()
	s.demoClaimBrowserError(w, 403, demoClaimWrongSite)
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "form-action 'self';") {
		t.Fatal("error page widened form policy")
	}
}

func TestDemoClaimPageConsoleChrome(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("claimant@example.com", MethodEmail, true)
	w := b.request("GET", "/demo/claim", nil)
	body := w.Body.String()
	for _, want := range []string{"<header>", "<style>", "--rst-bg:", "color-scheme: light dark", "system-ui"} {
		if !strings.Contains(body, want) {
			t.Errorf("claim page missing shared chrome %q", want)
		}
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "style-src 'sha256-") {
		t.Error("shared inline style must have a CSP hash")
	}
	_, rest, _ := strings.Cut(body, "<style>")
	css, _, _ := strings.Cut(rest, "</style>")
	sum := sha256.Sum256([]byte(css))
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'") {
		t.Error("style hash does not match the rendered bytes")
	}
	if strings.Count(body, "<script") != 1 || strings.Contains(body, "Bricolage") {
		t.Error("unexpected script or font")
	}
}

func TestDemoClaimRefusalBrand(t *testing.T) {
	s, _, token := claimTestServer(t)
	s.consoleNameCfg = "Claim test console"
	b := newClaimBrowser(t, s, token)
	b.login("claimant@example.com", MethodKeymail, true)
	w := b.request("POST", "/demo/claim/select", url.Values{"nonce": {"stale"}, "csrf": {b.session}})
	if w.Code != 403 {
		t.Fatalf("refusal status = %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), s.consoleNameCfg) || strings.Contains(w.Body.String(), "CARLOS console") {
		t.Fatal("claim refusal did not use the deployment brand")
	}
	if strings.Contains(w.Body.String(), "claimant@example.com") || strings.Contains(w.Body.String(), "/logout") {
		t.Fatal("claim refusal should retain signed-out chrome")
	}
}

func TestDemoClaimPageRejectsUnsafeFormOrigin(t *testing.T) {
	s, _, _ := claimTestServer(t)
	for _, base := range []string{"https://*.example.com", "https://*", "https://keymail.dev;sandbox", "https://a'b", "https://a,b", "https://:443"} {
		s.km = NewKeymail(base, s.cfg.Origin)
		b := &claimBrowser{t: t, s: s}
		w := b.request("GET", "/demo/claim", nil)
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "form-action 'self';") {
			t.Errorf("unsafe form origin for %q", base)
		}
	}
}

func TestDemoClaimMobileMarkup(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	check := func(body string) {
		t.Helper()
		for _, want := range []string{
			demoClaimEmailIntro, demoClaimSigninPrompt,
			`<label for="email">Your email address</label>`,
			`id="email" name="email" type="email" autocomplete="email" autocapitalize="off" spellcheck="false" inputmode="email" required`,
			`<a href="/?next=%2Fdemo%2Fclaim">Sign in</a>`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %q", want)
			}
		}
		if strings.Contains(body, "Sign in to continue") || strings.Contains(body, " style=") || strings.Count(body, "<script") != 1 {
			t.Error("old sign-in copy, inline styles or extra script")
		}
	}
	check(b.request("GET", "/demo/claim", nil).Body.String())
	if w := b.post("/demo/claim/prove", url.Values{"email": {"reader@example.com"}}); w.Code != 303 {
		t.Fatalf("email proof: %d", w.Code)
	}
	w := b.request("GET", "/demo/claim", nil)
	body := w.Body.String()
	check(body)
	for _, want := range []string{
		"We sent a six-digit code to reader@example.com. It works for 15 minutes.",
		`<label for="code">Code</label>`,
		`id="code" name="code" inputmode="numeric" autocomplete="one-time-code" pattern="[0-9]{6}" required`,
		`<details class="claim-email-change"><summary>use a different address</summary>`,
		`<button type="submit" data-working="Checking your email address…" class="btn-secondary">Continue</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("pending code missing %q", want)
		}
	}
	if strings.Count(body, `action="/demo/claim/prove"`) != 2 || strings.Index(body, `id="code"`) > strings.Index(body, `id="email"`) {
		t.Error("code must precede the reachable secondary email form")
	}
	_, rest, _ := strings.Cut(body, "<style>")
	css, _, _ := strings.Cut(rest, "</style>")
	sum := sha256.Sum256([]byte(css))
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "style-src 'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"';") {
		t.Error("pending code style hash does not match rendered bytes")
	}
}

func TestDemoClaimCommandMarkup(t *testing.T) {
	p := demoClaimPageData{State: "claimed", Copy: demoClaimBrowserCopy(), AccountSqid: "byv", SourceSteps: claimSourceSteps("kept", "byv", "https://console.example.com")}
	var body strings.Builder
	if err := demoClaimPageTemplate.ExecuteTemplate(&body, "demo_claim.html", p); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<p>Sign in to the console with the CLI.</p>`,
		`<pre><code id="claim-cli-command">` + strings.ReplaceAll(p.SourceSteps[0].Command, "'", "&#39;") + `</code></pre>`,
		`data-copy="Copy" data-copied="Copied" aria-live="polite" hidden>Copy</button>`,
	} {
		if !strings.Contains(body.String(), want) {
			t.Errorf("missing %q", want)
		}
	}
	js, err := staticFS.ReadFile("static/demo_claim.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(js), "innerHTML") || strings.Index(string(js), "history.replaceState") > strings.Index(string(js), "navigator.clipboard") {
		t.Error("clipboard must follow fragment clearing and use textContent")
	}
}

// TestDemoClaimPageThemed: the brand's CSS is part of the inline style, so a
// themed console's pages carry their own hash and may load the brand's face
// and mark, and nothing wider.
func TestDemoClaimPageThemed(t *testing.T) {
	for _, terms := range []string{"", "https://example.com/terms"} {
		t.Run("terms "+terms, func(t *testing.T) { testDemoClaimPageThemed(t, terms) })
	}
}

func testDemoClaimPageThemed(t *testing.T, terms string) {
	s, _, token := claimTestServer(t)
	s.consoleTheme, s.cfg.DemoTermsURL = "carloku", terms
	b := newClaimBrowser(t, s, token)
	w := b.request("GET", "/demo/claim", nil)
	refused := httptest.NewRecorder()
	s.demoClaimBrowserError(refused, 403, demoClaimWrongSite)
	for name, w := range map[string]*httptest.ResponseRecorder{"claim": w, "refused": refused} {
		body, csp := w.Body.String(), w.Header().Get("Content-Security-Policy")
		if strings.Contains(body, "https://example.com/terms") != (terms != "") {
			t.Errorf("%s: the footer does not follow the setting", name)
		}
		if !strings.Contains(body, "Schibsted Grotesk") || !strings.Contains(body, "carloku/mark") {
			t.Errorf("%s: no brand on the page", name)
		}
		_, rest, _ := strings.Cut(body, "<style>")
		css, _, _ := strings.Cut(rest, "</style>")
		sum := sha256.Sum256([]byte(css))
		if want := "style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'; font-src 'self'; img-src 'self'; form-action"; !strings.Contains(csp, want) {
			t.Errorf("%s: CSP %q does not carry %q", name, csp, want)
		}
	}
}
