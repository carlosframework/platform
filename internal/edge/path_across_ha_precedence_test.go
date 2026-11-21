package edge

// Whole-branch review R1 P1-2: a selected target's HA identity is used only
// under a front route. A catch-all or an attached alias that inherits a
// prefix map is not a front route (spec §5.3), so when its prefix selects a
// local HA target T, region HA is judged under the request's own name, as on
// main, and the ownership block still sends another account's exact name to
// its own box: T's HA handling (a refusal, a front forward) never answers
// for that name first. pathAcrossHAScene's boxes: B serves T (born-HA) and
// the shared front; C serves another account's exact other.example.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// sharedFrontOnTenant gives B a front for other.example that is not a front
// route and whose prefix acme selects T here: a catch-all *.example of
// wild.example (wildcard), or other.example as an attached alias of
// prim.example (alias). Either way the front's own app is returned.
func (s *pathAcrossHAScene) sharedFrontOnTenant(t *testing.T, kind, other string) *acrossApp {
	t.Helper()
	const primary = "prim.example"
	app := newAcrossApp(t, "prim-1")
	s.route(t, s.tenant, acrossInstance(primary, acrossAcct, "prim", app.addr()))
	alias := registry.RouteAlias{Alias: other, Host: primary, Account: acrossAcct, App: "prim"}
	if kind == "wildcard" {
		alias.Alias = "*.example"
	}
	if err := s.tenant.reg.UpsertAlias(alias); err != nil {
		t.Fatal(err)
	}
	s.path(t, s.tenant, primary, acrossPrefix, acrossTenant, acrossAcct, "prim")
	sel := s.tenant.edge.selectUpstream(httptest.NewRequest(http.MethodGet, "https://"+other+"/acme/x", nil), other, "/acme/x")
	if !sel.OK || !sel.LocalTarget || sel.Up.route.Host != acrossTenant || sel.FrontAccount != "" {
		t.Fatalf("fixture: %s on B does not select the local HA target through a non-front name: %+v", other, sel)
	}
	return app
}

// The catch-all and attached-alias precedence tests (TestPathAcross
// WildcardDoesNotBeatExactName, TestPathAcrossAttachedAliasDoesNotBeatExactName)
// with T born-HA on B: once refusing (blocked) and once front-forwarding
// (its lease on A, the projection's pool not B's row's). A front route's prefix to T gets
// T's dispatch (the control); another account's exact name reaching B
// through the catch-all or the alias goes to its own box C, and T's HA
// handling never runs for it.
func TestPathAcrossHATargetDoesNotBeatExactName(t *testing.T) {
	const other = "other.example"
	for _, kind := range []string{"wildcard", "alias"} {
		for _, mode := range []string{"refuses", "forwards"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				// forwards: A holds T's lease and B's HA projection places T
				// in another pool than B's row, so T's dispatch on B would
				// front-forward to A; refuses: B holds it but T is in B's
				// blocked set, so T's dispatch would answer 503.
				holder := "betty"
				if mode == "forwards" {
					holder = "annie"
				}
				s := newPathAcrossHAScene(t, acrossHAOpts{target: true, tHolder: holder})
				if mode == "forwards" {
					moved := acrossHARoute(acrossTenant, "tenant", "ha-moved")
					s.lookups[s.tenant].set(acrossTenant, moved)
				}
				s.ca.publish(t, s.store, other)
				otherApp := newAcrossApp(t, "other-1")
				s.route(t, s.third, acrossInstance(other, acrossOther, "other", otherApp.addr()))
				s.publish(t, s.third, other, acrossRouteEntry(acrossOther, "other", 5))
				primApp := s.sharedFrontOnTenant(t, kind, other)
				if mode == "refuses" {
					block(s.tenant, acrossTenant)
				}
				// Control: T's own dispatch on B is armed.
				res := s.get(t, s.tenant, acrossHub, "/acme/control")
				if mode == "refuses" && res.code != http.StatusServiceUnavailable {
					t.Fatalf("control: a front route's prefix to blocked T answered %d %q, want T's HA refusal", res.code, res.body)
				}
				if mode == "forwards" && s.forwardsTo(acrossIPHub) != 1 {
					t.Fatalf("control: a front route's prefix to T made %d front forwards to A, want 1", s.forwardsTo(acrossIPHub))
				}
				forwards := s.forwardsAny()
				s.acts[s.tenant].mu.Lock()
				s.acts[s.tenant].asked = nil
				s.acts[s.tenant].mu.Unlock()

				s.get(t, s.tenant, other, "/acme/x").want(t, http.StatusOK, "other-1|"+other+"|/acme/x")
				otherApp.wantSeen(t, acrossSeen{other, "/acme/x"})
				primApp.wantSeen(t)
				s.tenantApp.wantSeen(t)
				asked, _, _ := s.acts[s.tenant].record()
				wantNames(t, "routes B's forwarder was asked about", asked)
				if n := s.forwardsAny() - forwards; n != 0 {
					t.Fatalf("%d front forwards for %s, want 0", n, other)
				}
				if n := s.dialsFrom(s.tenant, acrossIPThird); n < 1 {
					t.Fatalf("B dialled C %d times, want the backhaul to %s's owner", n, other)
				}
			})
		}
	}
}
