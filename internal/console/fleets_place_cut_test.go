package console

// apps place is cut once the hostname history is active or invalidated
// (nearest-region never-reuse plan, Task 9; spec §5): every entry point
// answers S3 before the registry is opened or anything is written. Before
// activation it works as today, and placement at app creation stays.

import (
	"html"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

func TestPlaceRefusedAfterActivation(t *testing.T) {
	for _, mode := range []string{provision.HostsModeActive, provision.HostsModeInvalidated} {
		t.Run(mode, func(t *testing.T) {
			fx, token := placeFixture(t, "code-place-cut-"+mode)
			forceHostsState(t, fx.srv, provision.HostsState{Mode: mode, Examined: []string{"fleet:pi"}})
			// A registry nobody can open: a door that opened it would answer
			// that, not S3.
			good := fx.srv.cfg.Registry
			fx.srv.cfg.Registry = filepath.Join(t.TempDir(), "missing", "registry.db")

			status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/titogo/place", map[string]string{"target": "fleet/pi"}, token)
			if status != http.StatusConflict || out["error"] != msgPlacementFixed {
				t.Fatalf("API place = %d %v, want 409 S3", status, out)
			}

			fx.srv.cfg.Registry = good
			c := newBrowser(t)
			signUp(t, fx, c, "code-place-cut-browser-"+mode)
			csrf := sessionToken(t, fx, c)
			fx.srv.cfg.Registry = filepath.Join(t.TempDir(), "missing", "registry.db")
			if status, _, _ := postForm(t, c, fx.u("/apps/titogo/place"), url.Values{"csrf": {csrf}, "target": {"fleet/pi"}}); status != http.StatusSeeOther {
				t.Fatalf("app place page = %d, want 303", status)
			}
			fx.srv.cfg.Registry = good
			if _, _, body := get(t, c, fx.u("/apps/titogo/settings/placement")); !strings.Contains(body, html.EscapeString(msgPlacementFixed)) {
				t.Fatalf("no S3 flash on the app page:\n%s", body)
			}
			if status, _, _ := postForm(t, c, fx.u("/fleets/pi/place"), url.Values{"csrf": {csrf}, "app": {"titogo"}}); status != http.StatusSeeOther {
				t.Fatalf("fleet place page = %d, want 303", status)
			}
			if _, _, body := get(t, c, fx.u("/fleets/pi")); !strings.Contains(body, html.EscapeString(msgPlacementFixed)) {
				t.Fatalf("no S3 flash on the fleet page:\n%s", body)
			}
			fx.srv.cfg.Registry = good
			assertPlacement(t, fx, "")
		})
	}
	t.Run("incomplete", func(t *testing.T) {
		fx, token := placeFixture(t, "code-place-cut-incomplete")
		if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/titogo/place", map[string]string{"target": "fleet/pi"}, token); status != http.StatusOK {
			t.Fatalf("API place before activation = %d %v, want 200", status, out)
		}
		assertPlacement(t, fx, "fleet/pi")
	})
	t.Run("placement at create stays", func(t *testing.T) {
		fx, token := placeFixture(t, "code-place-cut-create")
		forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"fleet:pi"}})
		if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", map[string]string{"name": "placed", "place": "fleet/pi"}, token); status != http.StatusOK {
			t.Fatalf("app create with --place once active = %d %v, want 200", status, out)
		}
	})
	t.Run("mode unreadable", func(t *testing.T) {
		// Astra branch r1, P1 4: an active history whose mode cannot be
		// read refuses placement, before the registry or any write.
		fx, token := placeFixture(t, "code-place-cut-unreadable")
		bucket := wrapBucket(fx)
		forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"fleet:pi"}})
		fx.srv.hosts.reset()
		bucket.setHook(failNth("get", provision.HostsModeKey, 1, true))
		status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/titogo/place", map[string]string{"target": "fleet/pi"}, token)
		bucket.setHook(nil)
		if status != http.StatusServiceUnavailable || out["error"] != placeInstancesFailed {
			t.Fatalf("API place with the mode unreadable = %d %v, want 503", status, out)
		}
		assertPlacement(t, fx, "")
	})
}
