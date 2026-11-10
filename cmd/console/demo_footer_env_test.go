package main

import "testing"

func TestDemoClaimFooterEnv(t *testing.T) {
	for _, tc := range []struct{ name, terms, abuse, wantTerms, wantAbuse string }{
		{"valid", "https://example.com/terms", "abuse@example.com", "https://example.com/terms", "abuse@example.com"},
		{"unset", "", "", "", ""},
		{"invalid", "http://example.com/terms", "abuse@example.com?cc=x@example.com", "", ""},
		{"spaces", " https://example.com/terms\n", "abuse@example.com ", "", ""},
		{"independent", "http://example.com/terms", "abuse@example.com", "", "abuse@example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			terms, abuse := demoClaimFooterEnv(func(k string) string {
				return map[string]string{"CARLOS_DEMO_TERMS_URL": tc.terms, "CARLOS_DEMO_ABUSE_ADDRESS": tc.abuse}[k]
			})
			if terms != tc.wantTerms || abuse != tc.wantAbuse {
				t.Fatalf("settings = %q %q; want %q %q", terms, abuse, tc.wantTerms, tc.wantAbuse)
			}
		})
	}
}
