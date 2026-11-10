package edge

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestUnavailableCarriesRetryAfterSiteAndBox(t *testing.T) {
	old := answerBoxTag.Load()
	t.Cleanup(func() { answerBoxTag.Store(old) })
	setAnswerBox("g-0123456789abcdef0")
	for _, tc := range []struct {
		name, site, wantSite string
		ra                   int
		wantRA               string
		header               bool
	}{
		{"body", "wake-failed", "wake-failed", 5, "5", false},
		{"header only", "pending-host", "pending-host", 5, "5", true},
		{"zero raised to one", "lb-health-not-ready", "lb-health-not-ready", 0, "1", false},
		{"negative raised to one", "x", "x", -3, "1", true},
		{"bad site", "Bad Site", "unnamed", 2, "2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			if tc.header {
				UnavailableHeader(rec, tc.site, tc.ra)
			} else {
				Unavailable(rec, tc.site, "busy", tc.ra)
			}
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status %d", rec.Code)
			}
			h := rec.Header()
			if h.Get("Retry-After") != tc.wantRA || h.Get(answerHeader) != tc.wantSite {
				t.Fatalf("Retry-After %q (want %q), %s %q (want %q)", h.Get("Retry-After"), tc.wantRA, answerHeader, h.Get(answerHeader), tc.wantSite)
			}
			// sha256("g-0123456789abcdef0")[:12], never the label itself.
			if got := h.Get(boxTagHeader); len(got) != 12 || got == "g-0123456789abcdef0" {
				t.Fatalf("%s %q", boxTagHeader, got)
			}
		})
	}
}

func TestUnavailableBoxTagIsStableAndAbsentWithoutALabel(t *testing.T) {
	old := answerBoxTag.Load()
	t.Cleanup(func() { answerBoxTag.Store(old) })
	answerBoxTag.Store(nil)
	rec := httptest.NewRecorder()
	Unavailable(rec, "x", "busy", 1)
	if got := rec.Header().Get(boxTagHeader); got != "" {
		t.Fatalf("no label, %s %q", boxTagHeader, got)
	}
	setAnswerBox("adi")
	a := httptest.NewRecorder()
	Unavailable(a, "x", "busy", 1)
	setAnswerBox("adi")
	b := httptest.NewRecorder()
	Unavailable(b, "x", "busy", 1)
	setAnswerBox("leo")
	c := httptest.NewRecorder()
	Unavailable(c, "x", "busy", 1)
	if a.Header().Get(boxTagHeader) != b.Header().Get(boxTagHeader) || a.Header().Get(boxTagHeader) == c.Header().Get(boxTagHeader) {
		t.Fatalf("tags: adi %q, adi %q, leo %q", a.Header().Get(boxTagHeader), b.Header().Get(boxTagHeader), c.Header().Get(boxTagHeader))
	}
}

// The demo's unavailable answers, plain and page, carry the headers too.
func TestDemoUnavailableCarriesRetryAfter(t *testing.T) {
	for name, serve := range map[string]func(http.ResponseWriter, *http.Request){
		"plain": func(w http.ResponseWriter, r *http.Request) {
			serveDemoPlain(w, r, http.StatusServiceUnavailable, "DEMO-UNAVAILABLE")
		},
		"unknown copy": func(w http.ResponseWriter, r *http.Request) { serveDemoPlain(w, r, 429, "NO-SUCH-COPY") },
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			serve(rec, httptest.NewRequest("GET", "http://demo.example.com/", nil))
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || rec.Header().Get(answerHeader) != "demo-unavailable" {
				t.Fatalf("status %d, Retry-After %q, %s %q", rec.Code, rec.Header().Get("Retry-After"), answerHeader, rec.Header().Get(answerHeader))
			}
		})
	}
}

// The demo API writer scrubs every other X-Carlos-* header; the helper's
// answer and box tag still reach the client (Astra R1 #2).
func TestDemoAPIUnavailableKeepsAnswerAndBox(t *testing.T) {
	old := answerBoxTag.Load()
	t.Cleanup(func() { answerBoxTag.Store(old) })
	setAnswerBox("g-0123456789abcdef0")
	rec := httptest.NewRecorder()
	dw := &demoAPIResponseWriter{ResponseWriter: rec, header: make(http.Header)}
	dw.Header().Set("X-Carlos-Holder", "g-other")
	demoAPIUnavailable(dw)
	h := rec.Header()
	if rec.Code != http.StatusServiceUnavailable || h.Get("Retry-After") != "2" || h.Get(answerHeader) != "demo-api-unavailable" || len(h.Get(boxTagHeader)) != 12 {
		t.Fatalf("status %d, headers %v", rec.Code, h)
	}
	if h.Get("X-Carlos-Holder") != "" {
		t.Fatalf("private header passed: %v", h)
	}
}
