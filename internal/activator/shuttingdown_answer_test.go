package activator

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A request that meets a shutdown (errShuttingDown, #292) is answered like a
// closed admission: 503, Retry-After: 10, no-store and the approved
// "unavailable" copy, with no holder named. It is not a wake failure, so it
// logs no wake line. Before this, it fell to serveWakeError's default: 503
// "instance failed to wake" with no Retry-After, on every edge restart
// (region HA spec §25.1, plan Task 0).
func TestShuttingDownAnswersRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name      string
		forwarded bool
	}{{"direct", false}, {"forwarded hop", true}} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.forwarded {
				asForwarded(t)
			}
			b := &fakeBackend{}
			a := New(Config{}, b, nil)
			a.mu.Lock()
			a.shuttingDown = true
			a.mu.Unlock()

			var logs bytes.Buffer
			prev, flags := log.Writer(), log.Flags()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })

			rt := testRoute("shop.example.com")
			rt.HA = tc.forwarded
			w := httptest.NewRecorder()
			a.ServeHTTP(w, httptest.NewRequest("GET", "https://"+rt.Host+"/", nil), rt,
				http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("proxied during shutdown") }))

			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("status %d", w.Code)
			}
			if got := w.Header().Get("Retry-After"); got != "10" {
				t.Fatalf("Retry-After %q", got)
			}
			if got := w.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control %q", got)
			}
			if got := w.Body.String(); got != "This service is unavailable. Try again later.\n" {
				t.Fatalf("body %q", got)
			}
			if got := w.Header().Get(holderHeader); got != "" {
				t.Fatalf("holder named during shutdown: %q", got)
			}
			if strings.Contains(logs.String(), "activator: wake") {
				t.Fatalf("logged as a wake failure: %s", logs.String())
			}
			if b.acquires != 0 || b.restores != 0 {
				t.Fatal("tenant work during shutdown")
			}
		})
	}
}
