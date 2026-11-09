package console

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBrowserSecurityHeadersAcrossResponses(t *testing.T) {
	srv := newRedirectFixture(t, "https://console.example.test", []string{"dashboard.example.test"})
	for _, tc := range []struct {
		name, method, host, path string
		status                   int
	}{
		{"success", "GET", "console.example.test", "/healthz", 200},
		{"authentication refusal", "GET", "console.example.test", "/auth/cli/whoami", 401},
		{"missing asset", "GET", "console.example.test", "/static/unknown/missing.js", 404},
		{"redirect", "GET", "dashboard.example.test", "/healthz", 301},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveRedirect(t, srv, tc.method, tc.host, tc.path)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			for name, want := range map[string]string{
				"Content-Security-Policy":   "frame-ancestors 'none'; object-src 'none'; base-uri 'self'",
				"X-Frame-Options":           "DENY",
				"X-Content-Type-Options":    "nosniff",
				"Referrer-Policy":           "strict-origin-when-cross-origin",
				"Strict-Transport-Security": "max-age=86400",
			} {
				if got := rec.Header().Get(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
		})
	}
}

func TestBrowserSecurityHeadersHTTPOriginDoesNotEnableHSTS(t *testing.T) {
	srv := newRedirectFixture(t, "http://localhost:8080", nil)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("HTTP development origin received HSTS: %q", got)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("frame denial = %q", got)
	}
}
