package edge

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoBannerTerms(t *testing.T) {
	baseline, err := os.ReadFile("testdata/demo_banner_without_terms.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, value, link string }{
		{"unset", "", ""},
		{"valid", "https://example.com/terms/demos/", `<a class="carlos-demo-terms" href="https://example.com/terms/demos/" target="_blank" rel="noopener noreferrer">Demo terms</a>`},
		{"escaping", `https://example.com/terms?q="<yes>"&other='ok'`, `<a class="carlos-demo-terms" href="https://example.com/terms?q=&#34;&lt;yes&gt;&#34;&amp;other=&#39;ok&#39;" target="_blank" rel="noopener noreferrer">Demo terms</a>`},
		{"http", "http://example.com/terms", ""},
		{"relative", "/terms", ""},
		{"protocol-relative", "//example.com/terms", ""},
		{"javascript", "javascript:alert(1)", ""},
		{"userinfo", "https://user:pass@example.com/terms", ""},
		{"empty-userinfo", "https://@example.com/terms", ""},
		{"hostless", "https:///terms", ""},
		{"opaque", "https:example.com/terms", ""},
		{"backslash", `https://example.com\@evil.example/terms`, ""},
		{"whitespace", "https://example.com/terms x", ""},
		{"newline", "https://example.com/\nterms", ""},
		{"unicode-space", "https://example.com/\u00a0terms", ""},
		{"bad-escape", "https://example.com/%zz", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CARLOS_DEMO_TERMS_URL", tc.value)
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(old)
			reg, err := registry.Open(t.TempDir() + "/registry.db")
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			e, err := New(reg, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.link == "" && e.demoTermsURL != "" {
				t.Fatalf("invalid URL accepted: %q", e.demoTermsURL)
			}
			markup, err := demoBannerMarkup("shop.example.com", "https://console.example.com", e.demoTermsURL, 0)
			if err != nil {
				t.Fatal(err)
			}
			if tc.link == "" {
				if markup != string(baseline) {
					t.Fatal("unset/invalid terms changed banner bytes")
				}
				if tc.value != "" && strings.Count(logs.String(), "CARLOS_DEMO_TERMS_URL") != 1 {
					t.Fatalf("expected one config warning: %s", logs.String())
				}
			} else if !strings.Contains(markup, tc.link) || !strings.Contains(markup, ">Report abuse</a>") {
				t.Fatalf("missing links: %s", markup)
			}
			// Rendering does not trust a directly supplied invalid setting either.
			direct, err := demoBannerMarkup("shop.example.com", "https://console.example.com", tc.value, 0)
			if err != nil || direct != markup {
				t.Fatalf("direct configuration differs: %v", err)
			}
		})
	}
}

func TestDemoBannerTermsProxy(t *testing.T) {
	e := &Edge{demoReportOrigin: "https://console.example.com", demoTermsURL: "https://example.com/terms"}
	proxy := e.demoProxy(&httputil.ReverseProxy{Transport: demoBannerRoundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader("<body>app</body>"))}, nil
	})}, registry.Route{Host: "shop.example.com"})
	resp, err := proxy.Transport.RoundTrip(httptest.NewRequest("GET", "https://shop.example.com", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `href="https://example.com/terms"`) {
		t.Fatal("terms URL lost in proxy wiring")
	}
}
