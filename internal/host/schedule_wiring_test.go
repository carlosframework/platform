package host

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// A tick's outcome is read from the handler's own answer, so the mapping from
// "what the activator wrote" to "what the policy sees" is the whole contract
// of this leg: an app's 503 must retry as an app 503, while the activator's
// own wake refusal must retry as a wake failure — same retry, different
// member-facing status.
func TestDeliverViaHandlerMapsWakeRefusals(t *testing.T) {
	cases := []struct {
		status  int
		body    string
		want    int
		wantErr string
	}{
		{204, "", 204, ""},
		{503, "instance failed to wake\n", 0, "instance failed to wake"},
		{503, "instance is waking; retry shortly\n", 0, "instance is waking; retry shortly"},
		{503, "instance is waking elsewhere; retry shortly\n", 0, "instance is waking elsewhere"},
		{503, "app says no", 503, ""},
		{500, "instance blew up", 500, ""}, // only a 503 is a wake refusal
	}
	for _, c := range cases {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			w.Write([]byte(c.body))
		})
		req := httptest.NewRequest("POST", "http://a.bab.oncarlos.com/jobs/x", nil)
		got, err := deliverVia(context.Background(), h, registry.Route{Host: "a.bab.oncarlos.com"}, req)
		if got != c.want || (err == nil) != (c.wantErr == "") || (err != nil && !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%d %q → %d %v; want %d %q", c.status, c.body, got, err, c.want, c.wantErr)
		}
	}
}

// A handler that writes a body without WriteHeader has answered 200 — the
// recorder must say so, or every well-behaved app that just writes its
// response would be recorded as "0 (app refused)".
func TestDeliverViaImplicit200(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ok"))
	})
	req := httptest.NewRequest("POST", "http://a.bab.oncarlos.com/jobs/x", nil)
	got, err := deliverVia(context.Background(), h, registry.Route{Host: "a.bab.oncarlos.com"}, req)
	if got != 200 || err != nil {
		t.Fatalf("implicit 200 → %d %v", got, err)
	}
}

// A tick that ran past its deadline is the context's error, not the 502 the
// proxy writes on the way out: the runner maps DeadlineExceeded to ErrTimeout,
// which is the one outcome that does NOT retry (the job may still be running).
func TestDeliverViaReportsContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel() // the handler runs long; the deadline fires under it
		w.WriteHeader(http.StatusBadGateway)
	})
	req := httptest.NewRequest("POST", "http://a.bab.oncarlos.com/jobs/x", nil)
	got, err := deliverVia(ctx, h, registry.Route{Host: "a.bab.oncarlos.com"}, req)
	if got != 0 || err != context.Canceled {
		t.Fatalf("cancelled ctx → %d %v; want 0 context.Canceled", got, err)
	}
}

// A tick has nowhere to go on an addr-backed route: the delivery leg dials the
// instance's own unix socket on purpose (spec §6.3 — never the public edge), so
// a route with no socket is an error, not a dial to an empty path.
func TestActivatorDelivererRefusesSocketlessRoute(t *testing.T) {
	req := httptest.NewRequest("POST", "http://a.bab.oncarlos.com/jobs/x", nil)
	got, err := activatorDeliverer{}.Deliver(context.Background(), registry.Route{Host: "a.bab.oncarlos.com"}, req)
	if got != 0 || err == nil || !strings.Contains(err.Error(), "no socket") {
		t.Fatalf("socketless route → %d %v; want 0 and a no-socket error", got, err)
	}
}

// The recorder is a ResponseWriter the activator writes through, so it must
// keep the headers the activator sets (Retry-After on a wake refusal) without
// panicking on a nil map, and must keep only the FIRST line of a body of any
// size — a tick's response body is never read, only classified.
func TestStatusRecorderHeadersAndFirstLine(t *testing.T) {
	rec := &statusRecorder{}
	rec.Header().Set("Retry-After", "5")
	rec.WriteHeader(503)
	rec.Write([]byte("instance is waking; retry shortly\n"))
	rec.Write([]byte(strings.Repeat("x", 1<<20)))
	rec.WriteHeader(200) // a second WriteHeader is a no-op, as on a real writer
	if rec.status != 503 {
		t.Fatalf("status = %d, want 503", rec.status)
	}
	if got := rec.firstLine(); got != "instance is waking; retry shortly" {
		t.Fatalf("firstLine = %q", got)
	}
	if got := rec.Header().Get("Retry-After"); got != "5" {
		t.Fatalf("Retry-After = %q", got)
	}
}
