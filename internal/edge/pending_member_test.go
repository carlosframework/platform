package edge

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// TestPendingHostMemberNudgesOnlyStaticParents (#1091): once a group member
// carries the apps domain, every unknown name under it gets the pending
// page, but only the names under a static wildcard parent (the ones it
// covered before) may wake the home map's early look. Each request is
// checked on its own: m.miss is drained after each, so a coalesced wake
// cannot hide one.
func TestPendingHostMemberNudgesOnlyStaticParents(t *testing.T) {
	s, other := domains.Sqid(2), domains.Sqid(3)
	static := s + ".apps.example.test"
	env := map[string]string{"CARLOS_WILDCARD_DOMAINS": static + ".", "PLATFORM_APPS_DOMAIN": "apps.example.test"}
	getenv := func(k string) string { return env[k] }
	for _, c := range []struct {
		name      string
		admission HAAdmission
		host      string
		nudge     bool
		status    int // 0: the pending 503
	}{
		// Ingress lowers an ASCII host first (lowerRequestHost), so upper
		// case is the same name. A trailing dot is a spelling the route
		// table never keys on: the plain unknown-host answer (no fallback
		// here: 404), and nothing wakes.
		{"member, upper case static parent", fleetAdmission{group: true}, "X." + static, true, 0},
		{"member, upper case apps domain only", fleetAdmission{group: true}, "Y." + other + ".APPS.example.test", false, 0},
		{"member, trailing dot", fleetAdmission{group: true}, "x." + static + ".", false, http.StatusNotFound},
		{"not a member, upper case", fleetAdmission{group: false}, "X." + static, true, 0},
		{"member, static parent", fleetAdmission{group: true}, "x." + static, true, 0},
		{"member, static parent with port", fleetAdmission{group: true}, "x." + static + ":443", true, 0},
		{"member, apps domain only", fleetAdmission{group: true}, "y." + other + ".apps.example.test", false, 0},
		{"member, apps domain only with port", fleetAdmission{group: true}, "y." + other + ".apps.example.test:443", false, 0},
		{"not a member, static parent", fleetAdmission{group: false}, "x." + static, true, 0},
		{"not a member, apps domain only", fleetAdmission{group: false}, "y." + other + ".apps.example.test", true, 0},
		{"no GroupMember, apps domain only", closedOnlyAdmission{}, "y." + other + ".apps.example.test", true, 0},
		{"no admission, apps domain only", nil, "y." + other + ".apps.example.test", true, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newHomeMap(release.NewDirStore(t.TempDir()), "box-a")
			e := &Edge{admission: c.admission}
			e.homes.Store(m)
			e.armPendingFromEnv(getenv)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "https://"+c.host+"/", nil)
			// As ServeHTTP and the plain-HTTP fallback do before routing.
			req.Host = lowerRequestHost(c.host)
			e.unknownHost(rec, req)
			want := c.status
			if want == 0 {
				want = http.StatusServiceUnavailable
			}
			if rec.Code != want {
				t.Fatalf("status %d, want %d", rec.Code, want)
			}
			woke := false
			select {
			case <-m.miss:
				woke = true
			default:
			}
			if woke != c.nudge {
				t.Fatalf("early look woken = %v, want %v", woke, c.nudge)
			}
		})
	}
}
