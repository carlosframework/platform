package console

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestDemoClaimFooterPlainEmailEscaping(t *testing.T) {
	for _, address := range []string{"o'hara&team@example.com", "ops?subject=hello@example.com", "ops#tag@example.com", "ops%tag@example.com"} {
		t.Run(address, func(t *testing.T) {
			s, _, _ := claimTestServer(t)
			s.cfg.DemoAbuseAddress = address
			w := httptest.NewRecorder()
			s.demoClaimBrowserError(w, 403, demoClaimWrongSite)
			z := html.NewTokenizer(strings.NewReader(w.Body.String()))
			found := false
			for z.Next() != html.ErrorToken {
				token := z.Token()
				if token.Type != html.StartTagToken || token.Data != "a" {
					continue
				}
				for _, attr := range token.Attr {
					if attr.Key != "href" || !strings.HasPrefix(attr.Val, "mailto:") {
						continue
					}
					u, err := url.Parse(attr.Val)
					if err != nil || u.RawQuery != "" || u.Fragment != "" {
						t.Fatalf("mailto opens query or fragment: %q (%v)", attr.Val, err)
					}
					recipient, err := url.PathUnescape(strings.TrimPrefix(attr.Val, "mailto:"))
					if err != nil || recipient != address {
						t.Fatalf("recipient = %q, want %q (%v)", recipient, address, err)
					}
					if z.Next() != html.TextToken || z.Token().Data != address {
						t.Fatal("address text did not round-trip through HTML")
					}
					found = true
				}
			}
			if !found {
				t.Fatal("valid plain address was hidden")
			}
		})
	}
}
