package console

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// The digests are the claim page with no footer, retaken when the page itself,
// its script or the console chrome's CSS changes (the script tag carries the
// asset hash; last: the Apps rows and the week chart on narrow screens). With
// neither item configured (or both invalid) the page is these exact bytes.
const demoClaimFooterBaseStyleHash = "'sha256-F85mpXyR0/imHSsoSzzjlvoXJXD4L5W9dkaQ2m5yEqY='"

var demoClaimFooterBaseDigests = map[string]string{
	"template-zero":    "d6fb696cea12889a927fd05c2170c2a8ec241fc143b339c932c1e996d7d007df",
	"template-missing": "c58643b24c532c66ecc3df76a62f79ecdfdb9ddf4a12162addc026fde185b1f8",
	"template-error":   "c737697f4f5e0c50cc7b2dabcbd0e50867bec3bf06073cc705a5b6cc5cbdcd75",
	"template-claimed": "3293beed76cde0140449acde6ce210614e760648b651c081398fb44a37759038",
	"template-proof":   "bb8b0cb9f70c78022417f70dbe3879c7507b02869147ea122d4fdd9849db9600",
	"error-page":       "72de140c9077091882d8ae148b9ca192cf4a245f11346f7fa0353fde7a2e5eff",
	"get-claim":        "f3453372513f5689e2910bdc89b12c186180e8f006c86afd7677290e6a307409",
	"get-kept":         "6c1e2ac960f5c77edbf20eeb8e93ec6f3dbd1c1f5f5b1d69f677bd6a047f5457",
}

const (
	footerTerms = "https://carloku.example/terms/demos/"
	footerAbuse = "abuse@example.com"
)

var footerNonceRE = regexp.MustCompile(`(name="(?:nonce|csrf)" value=")[^"]*`)

func footerDigest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func footerTemplateCases() map[string]demoClaimPageData {
	cp := demoClaimBrowserCopy
	return map[string]demoClaimPageData{
		"template-zero":    {},
		"template-missing": {Copy: cp(), State: "missing"},
		"template-error":   {Copy: cp(), Error: "Cross-site request blocked."},
		"template-claimed": {Copy: cp(), State: "claimed", URL: "https://app.example.com"},
		"template-proof":   {Copy: cp(), State: "proof", HasIntent: true, CanClaim: true, EmailPending: true, Address: "a@example.com", Nonce: "n", CSRF: "c"},
	}
}

// footerPages renders every page the claim template serves, keyed like the
// base digests, with the nonces normalised.
func footerPages(t *testing.T, s *Server) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for name, data := range footerTemplateCases() {
		var b bytes.Buffer
		if err := demoClaimPageTemplate.ExecuteTemplate(&b, "demo_claim.html", data); err != nil {
			t.Fatal(err)
		}
		out[name] = b.Bytes()
	}
	w := httptest.NewRecorder()
	s.demoClaimBrowserError(w, 403, demoClaimWrongSite)
	out["error-page"] = w.Body.Bytes()
	b := &claimBrowser{t: t, s: s}
	out["get-claim"] = footerNonceRE.ReplaceAll(b.request("GET", "/demo/claim", nil).Body.Bytes(), []byte("$1X"))
	out["get-kept"] = footerNonceRE.ReplaceAll(b.request("GET", "/demo/claim/kept", nil).Body.Bytes(), []byte("$1X"))
	return out
}

func footerStyleHeaderMatches(t *testing.T, header, body string) {
	t.Helper()
	_, rest, _ := strings.Cut(body, "<style>")
	css, _, _ := strings.Cut(rest, "</style>")
	sum := sha256.Sum256([]byte(css))
	if want := "style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "';"; !strings.Contains(header, want) {
		t.Errorf("CSP does not carry the hash of the rendered style: %s", header)
	}
}

func TestDemoClaimFooterAbsentKeepsOldBytes(t *testing.T) {
	invalid := []struct{ terms, abuse string }{
		{"", ""},
		{"http://carloku.example/terms", "not an address"},
		{"https://", "a@b@example.com"},
		{"javascript:alert(1)", "<abuse@example.com>"},
		{"https://user:pw@carloku.example/terms", "abuse@example.com?cc=x@example.com"},
	}
	for _, c := range invalid {
		s, _, _ := claimTestServer(t)
		s.cfg.DemoTermsURL, s.cfg.DemoAbuseAddress = c.terms, c.abuse
		pages := footerPages(t, s)
		for name, want := range demoClaimFooterBaseDigests {
			if got := footerDigest(pages[name]); got != want {
				t.Errorf("%q/%q: %s changed with no valid footer: %s", c.terms, c.abuse, name, got)
			}
		}
		w := httptest.NewRecorder()
		s.demoClaimBrowserError(w, 403, demoClaimWrongSite)
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "style-src "+demoClaimFooterBaseStyleHash+";") {
			t.Errorf("%q/%q: base style hash changed: %s", c.terms, c.abuse, w.Header().Get("Content-Security-Policy"))
		}
		if bytes.Contains(pages["get-claim"], []byte("claim-footer")) {
			t.Errorf("%q/%q: footer rendered", c.terms, c.abuse)
		}
	}
}

func TestDemoClaimFooterItems(t *testing.T) {
	termsLink := `<a href="` + footerTerms + `" target="_blank" rel="noopener noreferrer">Demo terms</a>`
	abuseLine := `Report abuse: <a href="mailto:` + footerAbuse + `">` + footerAbuse + `</a>`
	for _, c := range []struct {
		name, terms, abuse   string
		wantTerms, wantAbuse bool
	}{
		{"both", footerTerms, footerAbuse, true, true},
		{"terms only", footerTerms, "", true, false},
		{"abuse only", "", footerAbuse, false, true},
		{"terms with invalid abuse", footerTerms, "abuse example.com", true, false},
		{"abuse with invalid terms", "http://carloku.example/terms", footerAbuse, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, _ := claimTestServer(t)
			s.cfg.DemoTermsURL, s.cfg.DemoAbuseAddress = c.terms, c.abuse
			b := &claimBrowser{t: t, s: s}
			pages := map[string]*httptest.ResponseRecorder{
				"claim": b.request("GET", "/demo/claim", nil),
				"kept":  b.request("GET", "/demo/claim/kept", nil),
				"error": httptest.NewRecorder(),
			}
			s.demoClaimBrowserError(pages["error"], 403, demoClaimWrongSite)
			for name, w := range pages {
				body := w.Body.String()
				if got := strings.Contains(body, termsLink); got != c.wantTerms {
					t.Errorf("%s: terms link present = %v", name, got)
				}
				if got := strings.Contains(body, abuseLine); got != c.wantAbuse {
					t.Errorf("%s: abuse line present = %v", name, got)
				}
				if strings.Count(body, `<footer class="claim-footer">`) != 1 || strings.Count(body, "<script") != 1 || strings.Contains(body, " style=") {
					t.Errorf("%s: want one footer, one script, no inline styles", name)
				}
				if i, j := strings.Index(body, `<footer class="claim-footer">`), strings.Index(body, "</main>"); i < 0 || j < i || strings.Index(body, "<main") > i {
					t.Errorf("%s: footer must sit inside main", name)
				}
				if strings.Contains(w.Header().Get("Content-Security-Policy"), demoClaimFooterBaseStyleHash) {
					t.Errorf("%s: footer styles need their own CSP hash", name)
				}
				footerStyleHeaderMatches(t, w.Header().Get("Content-Security-Policy"), body)
				if !strings.Contains(w.Header().Get("Content-Security-Policy"), "style-src 'sha256-") || strings.Contains(w.Header().Get("Content-Security-Policy"), "unsafe-inline") {
					t.Errorf("%s: CSP widened: %s", name, w.Header().Get("Content-Security-Policy"))
				}
			}
		})
	}
}

func TestDemoClaimFooterPagesEveryState(t *testing.T) {
	s, _, _ := claimTestServer(t)
	s.cfg.DemoTermsURL, s.cfg.DemoAbuseAddress = footerTerms, footerAbuse
	for name, body := range footerPages(t, s) {
		if !bytes.Contains(body, []byte(`Report abuse: <a href="mailto:abuse@example.com">`)) && !strings.HasPrefix(name, "template-") {
			t.Errorf("%s: no footer", name)
		}
	}
}

func TestDemoClaimFooterEscapesValues(t *testing.T) {
	// The template escapes on its own, whatever the validators let through.
	var b bytes.Buffer
	data := demoClaimPageData{Copy: demoClaimBrowserCopy(), Footer: demoClaimFooter{TermsURL: `https://example.com/t?a=1&b="<x>"`, Abuse: `a"><script>alert(1)</script>@example.com`}}
	if err := demoClaimPageTemplate.ExecuteTemplate(&b, "demo_claim.html", data); err != nil {
		t.Fatal(err)
	}
	body := b.String()
	if strings.Contains(body, "<script>alert") || strings.Contains(body, `"<x>"`) || strings.Contains(body, `a"><`) {
		t.Fatal("configured values reached the page unescaped")
	}
	if !strings.Contains(body, `&amp;b=`) {
		t.Error("ampersand in the URL not escaped")
	}

	// Through the server, a valid URL carrying & and ' stays inert.
	s, _, _ := claimTestServer(t)
	s.cfg.DemoTermsURL = "https://carloku.example/terms?a=1&b='x'"
	s.cfg.DemoAbuseAddress = footerAbuse
	w := httptest.NewRecorder()
	s.demoClaimBrowserError(w, 403, demoClaimWrongSite)
	_, rest, _ := strings.Cut(w.Body.String(), `<footer class="claim-footer">`)
	foot, _, _ := strings.Cut(rest, "</footer>")
	if !strings.Contains(foot, `/terms?a=1&amp;b=%27x%27"`) || strings.Contains(foot, "'") {
		t.Errorf("URL not escaped in footer: %s", foot)
	}
}

func TestDemoClaimFooterTermsURLValidation(t *testing.T) {
	good := []string{
		"https://carloku.example/terms/demos/",
		"https://carloku.example",
		"https://carloku.example:8443/terms?a=1#top",
		"https://sub.carloku.example/a%20b",
		"https://carloku.example/café", "https://carloku.example/<x>", "https://carloku.example/\"", "https://carloku.example/`",
		"https://carloku.example/" + strings.Repeat("a", 2100),
	}
	bad := []string{
		"", " ", "http://carloku.example/terms", "ftp://carloku.example", "//carloku.example/terms",
		"/terms", "terms", "mailto:abuse@example.com", "javascript:alert(1)", "data:text/html,x",
		"https:carloku.example", "https:///terms", "https://", "https://:443/terms",
		"https://user@carloku.example/", "https://user:pw@carloku.example/", "https://@carloku.example/",
		"https://carloku.example\\terms", "https://carloku.example/te rms", " https://carloku.example/",
		"https://carloku.example/\n", "https://carloku.example/\x00", "https://carloku.example/\t",
		"https://carloku.example/\u00a0", "https://carloku.example/\u2028", "https://carloku.example/%zz",
		"https://carloku.example:port/",
	}
	for _, v := range good {
		if !ValidDemoTermsURL(v) {
			t.Errorf("rejected %q", v)
		}
	}
	for _, v := range bad {
		if ValidDemoTermsURL(v) {
			t.Errorf("accepted %q", v)
		}
	}
}

func TestDemoClaimFooterAbuseAddressValidation(t *testing.T) {
	good := []string{"abuse@example.com", "abuse+demo@example.com", "a.b_c-d@sub.example.co.uk", "abuse@localhost", "o'hara&team@example.com", "abuse?cc=x@example.com", "abuse?subject=x@example.com", "abuse%0d@example.com"}
	bad := []string{
		"", " ", "abuse", "@example.com", "abuse@", "a@b@example.com", "abuse @example.com", "abuse@exam ple.com",
		" abuse@example.com", "abuse@example.com ", "abuse@example.com\n", "abuse@example.com\x00",
		"<abuse@example.com>", "Abuse <abuse@example.com>", "abuse@example.com>", "\"abuse\"@example.com",
		"abuse@example.com?cc=x@example.com",
		"abuse@example.com&bcc=x@example.com", "abuse@example.com#x", "abuse,x@example.com",
		"abuse;x@example.com", "abuse\\@example.com", "abuse@exa_mple.com", "abuse@-example.com", "abuse@example..com",
		".abuse@example.com", "abuse.@example.com", "a..b@example.com", "abuse@example.com.", "abuse@[127.0.0.1]",
		"abuse@exämple.com", "mailto:abuse@example.com", "abuse@example.com\u00a0",
		strings.Repeat("a", 65) + "@example.com",
		"a@" + strings.Repeat("b", 64) + ".example.com",
		"a@" + strings.Repeat("b.", 125) + "com",
	}
	for _, v := range good {
		if !ValidDemoAbuseAddress(v) {
			t.Errorf("rejected %q", v)
		}
	}
	for _, v := range bad {
		if ValidDemoAbuseAddress(v) {
			t.Errorf("accepted %q", v)
		}
	}
}

func TestDemoClaimFooterCopy(t *testing.T) {
	c := demoClaimBrowserCopy()
	if c["footerTerms"] != "Demo terms" || c["footerAbuse"] != "Report abuse: " {
		t.Fatalf("footer copy = %q, %q", c["footerTerms"], c["footerAbuse"])
	}
	for _, v := range []string{c["footerTerms"], c["footerAbuse"]} {
		if strings.ContainsAny(v, "—–") {
			t.Errorf("dash in copy %q", v)
		}
	}
}
