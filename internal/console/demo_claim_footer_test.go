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

// The digests are the claim page with no footer, retaken when the page itself
// or its script changes (the script tag carries the asset hash; last: the
// claim-picker-rows review fixes). With neither item configured (or both
// invalid) the page is these exact bytes.
const demoClaimFooterBaseStyleHash = "'sha256-jbEMQSC7VKnO3PowM9lc1xx5+TuvoIMmes/XPpn9IEM='"

var demoClaimFooterBaseDigests = map[string]string{
	"template-zero":    "307ae622a5541a738bd6d7117eaf00c2058afbc914e9a0f2e48157b3983356f2",
	"template-missing": "c54a88efef115981799be2d80c0c47326d1fc2e7407cbcd6c96793be1026d8e1",
	"template-error":   "bc32157b2db3b29a739b840e0e9fc6c77c1ed9f7e93341b2a8caa06d41c6cf79",
	"template-claimed": "fe5aef8746a63ac522ee05652393de418ced5bebc3b2e6894a0f7c4484fa070d",
	"template-proof":   "3c22418e10842d8cfad9a96518e011de43bf6c780b4db67546c2760c6dd81318",
	"error-page":       "d503dc9f496c8eaa8cf34e0ed15862ddf11ac91125d7dfc3451da6f8b13ab0ac",
	"get-claim":        "0d044d6e85e3f8db1a33c19e5e3844f76c7fe6dad9a1fd70da71a9aaeeca00e5",
	"get-kept":         "b7b65fb23266019375e2ec0a8764f15183fcc3450b0f69d0d3c5b218345bc6c5",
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
