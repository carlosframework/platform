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
