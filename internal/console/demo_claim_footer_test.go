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
// asset hash; last: transfers in added input[type=password] and
// input[type=tel] to the base field rule and .fields.transfer-code to the
// chrome). With neither item configured (or both invalid) the page is these
// exact bytes.
const demoClaimFooterBaseStyleHash = "'sha256-7q3zbfiuptyu4TrodShxHjIorWpZHCDE1Ttybl1oBa0='"

var demoClaimFooterBaseDigests = map[string]string{
	"template-zero":    "6b418048663c40f00c749a0202a8e3752b6b0fcf820b606ca59fdf8e6253f430",
	"template-missing": "78679223a3719d79fd0cabc02539a65d47c64e3b149707937ac502461ffa614d",
	"template-error":   "71583ddb81e8a03df60c344ce5173516af22e643eebd16b0cc3638416604854a",
	"template-claimed": "272af385f1a1d3b2acf7a870e4cca9babd1ef2925c05a80eb4cac0f11a92fd6a",
	"template-proof":   "1d0628158086c3e7809e178abe6b0bb967f156941870df3857b4f3d072c9aee4",
	"error-page":       "a604db285dc57fa714752792c1785d8bf15b74fefb7be04fef7df9defae8874c",
	"get-claim":        "439774122013c11d9fabd124cba894656bcfbda1d64b0ddf319dc545e91f09a0",
	"get-kept":         "1001a4196bda860b1dd5e31ae348593d1a0a1935676710197cdbc2c816c59329",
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
