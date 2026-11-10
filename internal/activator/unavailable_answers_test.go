package activator

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// #421 finding 1: the two wake-error answers that went out with no
// Retry-After (a rootfs row refused before the lease, and any other wake
// failure) carry one now, and every wake-error 503 names its site.
func TestWakeErrorAnswersCarryRetryAfterAndSite(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		site string
	}{
		{"rootfs not admitted", fmt.Errorf("%w: the staged manifest names another digest", errRootfsNotAdmitted), "rootfs-not-admitted"},
		{"other wake failure", errors.New("open directory /opt/carlos/versions/g3r1: read-only file system"), "wake-failed"},
		{"wake timeout", errWakeTimeout, "wake-timeout"},
		{"fenced", ErrFenced, "maintenance"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			(&Service{}).serveWakeError(w, httptest.NewRequest("GET", "/", nil), registry.Route{Host: "shop.example.com"}, tc.err)
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || w.Header().Get("X-Carlos-Answer") != tc.site {
				t.Fatalf("%d, Retry-After %q, X-Carlos-Answer %q (want %s)", w.Code, w.Header().Get("Retry-After"), w.Header().Get("X-Carlos-Answer"), tc.site)
			}
		})
	}
}
