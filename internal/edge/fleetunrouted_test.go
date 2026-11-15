package edge

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carlosframework/platform/internal/tunnelclient"
)

// #1008 witness finding 2: during a drain or detach the hub forwards a
// relabelled record to this box before its next reconcile mints the route.
// A request the hub delivered over this fleet box's channel, for a host the
// box does not route, answers 503 with Retry-After: 2, never a 404 a client
// may cache. Every other caller keeps today's answer: a stranger, a static
// `carlos route -tunnel` channel (the tunnel mark without the fleet
// channel's), and a fleet-channel request for a host under a platform
// domain, which keeps the pending page.
func TestFleetChannelUnroutedHostIsA503(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "app.test")
	e.platformDomains = []string{"apps.test"}
	fleet := tunnelclient.Mark(MarkFleetChannel(e))
	for _, c := range []struct {
		name, url string
		h         http.Handler
		status    int
		retry     string
		answer    string
	}{
		{"fleet channel", "http://moved.test/", fleet, http.StatusServiceUnavailable, "2", "fleet-unrouted"},
		{"stranger", "http://moved.test/", e, http.StatusNotFound, "", ""},
		{"static tunnel channel", "http://moved.test/", tunnelclient.Mark(e), http.StatusNotFound, "", ""},
		{"fleet mark without the tunnel's", "http://moved.test/", MarkFleetChannel(e), http.StatusNotFound, "", ""},
		{"fleet channel, platform domain", "http://new.apps.test/", fleet, http.StatusServiceUnavailable, "5", "pending-host"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c.h.ServeHTTP(w, httptest.NewRequest("GET", c.url, nil))
			if w.Code != c.status || w.Header().Get("Retry-After") != c.retry || w.Header().Get(answerHeader) != c.answer {
				t.Fatalf("got %d Retry-After %q answer %q, want %d %q %q", w.Code, w.Header().Get("Retry-After"), w.Header().Get(answerHeader), c.status, c.retry, c.answer)
			}
		})
	}
	// A host this box routes is served as before over the fleet channel.
	w := httptest.NewRecorder()
	fleet.ServeHTTP(w, httptest.NewRequest("GET", "http://app.test/", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("routed host over the fleet channel: %d, want 200", w.Code)
	}
}

// The refusal's log throttle is keyed by a fixed name, not the remote host:
// many distinct unrouted hosts leave one entry in the throttle map.
func TestFleetUnroutedLogKeyIsBounded(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "app.test")
	fleet := tunnelclient.Mark(MarkFleetChannel(e))
	for _, h := range []string{"a.test", "b.test", "c.test", "d.test"} {
		fleet.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://"+h+"/", nil))
	}
	e.logMu.Lock()
	defer e.logMu.Unlock()
	if len(e.logN) != 1 || e.logN["fleet-unrouted"] != 4 {
		t.Fatalf("throttle map %v, want one fleet-unrouted entry counting 4", e.logN)
	}
}
