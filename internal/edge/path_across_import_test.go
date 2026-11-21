package edge

// Path routes across boxes (#186) and the import gate (seeded-instances spec
// §5.4; spec §7.6, Paul's ruling of 2026-11-21). A front's import gate
// covers its own route and its same-box prefixes, exactly as on one box
// (TestImportGateCoversPathRoutes). A prefix whose target is a tenant app on
// another box is a separate app: it keeps serving while the front imports.
// pathAcrossScene's boxes: the hub (A, the gated front), the tenant (B, the
// cross-box prefix's target) and the third (C, neither); A also serves
// here.example, the target of a same-box prefix.

import (
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/seeds"
)

const (
	acrossHere       = "here.example"
	acrossHerePrefix = "here"
)

// addSameBoxPrefix homes here.example on A (published as a route of its
// own) and adds the prefix here -> here.example to the hub's claim on every
// box, as Task 3 derives the rows.
func (s *pathAcrossScene) addSameBoxPrefix(t *testing.T) *acrossApp {
	t.Helper()
	here := newAcrossApp(t, "here-1")
	s.route(t, s.hub, acrossInstance(acrossHere, acrossAcct, "here", here.addr()))
	for _, be := range s.boxes() {
		s.path(t, be, acrossHub, acrossHerePrefix, acrossHere, acrossAcct, "hub")
	}
	s.publish(t, s.hub, acrossHere, acrossRouteEntry(acrossAcct, "here", 5))
	return here
}

// gateHubAcross swaps hub.example on A for a gated import row served by app,
// reloads A, and republishes A's edges-file row with the marks the shared
// predicates give the stored row, exactly as the edges-file writer does
// (TestEdgesFilePathMarksMatchPredicates). Returns the verify token.
func (s *pathAcrossScene) gateHubAcross(t *testing.T, app *acrossApp) string {
	t.Helper()
	token, hash, err := seeds.NewVerifyToken()
	if err != nil {
		t.Fatal(err)
	}
	gateForImport(t, s.hub.reg, acrossHub, app.addr(), hash, false)
	s.republishHub(t, 6)
	return token
}

// republishHub reloads A and publishes its hub.example row as the writer
// would for the row A now stores.
func (s *pathAcrossScene) republishHub(t *testing.T, stamp int) {
	t.Helper()
	s.reload(t, s.hub)
	stored, err := s.hub.reg.Get(acrossHub)
	if err != nil || stored == nil {
		t.Fatalf("get %s: %v %v", acrossHub, stored, err)
	}
	s.publish(t, s.hub, acrossHub, acrossEntry(acrossAcct, "hub", acrossAcct, "hub", stamp,
		registry.PathFront(*stored), registry.PathTarget(*stored)))
}

// wantImportRefusal fails unless res is the import gate's 503 (Retry-After 5,
// the gate's sentence), wherever it was answered.
func wantImportRefusal(t *testing.T, res acrossResp, what string) {
	t.Helper()
	if res.code != http.StatusServiceUnavailable || res.header.Get("Retry-After") != "5" || res.body != gateRefusal {
		t.Fatalf("%s: %d retry %q %q, want the import gate's 503", what, res.code, res.header.Get("Retry-After"), res.body)
	}
}

// The ruling, open gate and rollback's closed gate alike: on the front's box
// the front's own route and its same-box prefix are refused by the gate, as
// on main (and from B and C, which send them to A); the cross-box prefix is served by its tenant from every box (case
// 2 on A, case 3 on B, case 3 with a remote target on C), and never reaches
// the import's row. After commit everything routes as normal.
func TestImportGateLeavesCrossBoxPrefixesServing(t *testing.T) {
	s := newPathAcrossScene(t)
	here := s.addSameBoxPrefix(t)
	imported := newAcrossApp(t, "imported-1")
	token := s.gateHubAcross(t, imported)

	var tenantSeen []acrossSeen
	verified := 0
	during := func(when string) {
		t.Helper()
		// On the front's box: its own route and the same-box prefix stay
		// gated, every spelling.
		wantImportRefusal(t, s.get(t, s.hub, acrossHub, "/other"), when+": front's own route")
		for _, p := range []string{"/here/x", "//here/x", "/x/../here/x"} {
			wantImportRefusal(t, s.get(t, s.hub, acrossHub, p), when+": same-box prefix "+p)
		}
		// Landing elsewhere they reach the front's box, whose gate refuses
		// them.
		for _, be := range []*backhaulEdge{s.tenant, s.third} {
			wantImportRefusal(t, s.get(t, be, acrossHub, "/other"), when+": front's own route via "+be.box)
			wantImportRefusal(t, s.get(t, be, acrossHub, "/here/x"), when+": same-box prefix via "+be.box)
		}
		here.wantSeen(t)
		// The cross-box prefix keeps serving, from every box.
		for _, be := range s.boxes() {
			for _, p := range []string{"/acme/x", "//acme/x"} {
				s.get(t, be, acrossHub, p).want(t, http.StatusOK, "tenant-1|"+acrossHub+"|"+p)
				tenantSeen = append(tenantSeen, acrossSeen{acrossHub, p})
			}
		}
		s.tenantApp.wantSeen(t, tenantSeen...)
		s.hubApp.wantSeen(t)
		if n := len(imported.requests()); n != verified {
			t.Fatalf("%s: the import's row was reached %d times, want only the %d verify requests", when, n, verified)
		}
	}
	during("open gate")
	if n := s.dialsFrom(s.hub, acrossIPTenant); n == 0 {
		t.Fatal("the front's box never sent the cross-box prefix to the target's box")
	}

	// The verify token still opens only the import's own row, on the
	// front's box; the cross-box prefix is not the import's business.
	req, err := http.NewRequest(http.MethodGet, "https://"+acrossHub+"/up", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(ImportVerifyHeader, token)
	s.do(t, s.hub, req).want(t, http.StatusOK, "imported-1|"+acrossHub+"|/up")
	verified = 1

	// Rollback's closed gate holds the same line.
	if err := s.hub.reg.CloseImportGate(acrossHub, gateSeedID, 1); err != nil {
		t.Fatal(err)
	}
	s.republishHub(t, 7)
	during("closed gate")

	// Restore the legacy row: everything routes as normal.
	if err := s.hub.reg.RestoreImportRoute(acrossHub, gateSeedID); err != nil {
		t.Fatal(err)
	}
	s.republishHub(t, 8)
	s.get(t, s.hub, acrossHub, "/other").want(t, http.StatusOK, "hub-1|"+acrossHub+"|/other")
	s.get(t, s.hub, acrossHub, "/here/x").want(t, http.StatusOK, "here-1|"+acrossHub+"|/here/x")
	s.get(t, s.third, acrossHub, "/acme/x").want(t, http.StatusOK, "tenant-1|"+acrossHub+"|/acme/x")
}

// After commit the front, its same-box prefix and its cross-box prefix all
// route as normal, from every box.
func TestImportCommitRoutesPathsAcrossBoxes(t *testing.T) {
	s := newPathAcrossScene(t)
	here := s.addSameBoxPrefix(t)
	imported := newAcrossApp(t, "imported-1")
	s.gateHubAcross(t, imported)
	s.get(t, s.hub, acrossHub, "/acme/x").want(t, http.StatusOK, "tenant-1|"+acrossHub+"|/acme/x")

	if err := s.hub.reg.CommitImport(acrossHub, gateSeedID); err != nil {
		t.Fatal(err)
	}
	s.republishHub(t, 7)
	var importedSeen, hereSeen, tenantSeen []acrossSeen
	for _, be := range s.boxes() {
		s.get(t, be, acrossHub, "/other").want(t, http.StatusOK, "imported-1|"+acrossHub+"|/other")
		s.get(t, be, acrossHub, "/here/x").want(t, http.StatusOK, "here-1|"+acrossHub+"|/here/x")
		s.get(t, be, acrossHub, "/acme/y").want(t, http.StatusOK, "tenant-1|"+acrossHub+"|/acme/y")
		importedSeen = append(importedSeen, acrossSeen{acrossHub, "/other"})
		hereSeen = append(hereSeen, acrossSeen{acrossHub, "/here/x"})
		tenantSeen = append(tenantSeen, acrossSeen{acrossHub, "/acme/y"})
	}
	imported.wantSeen(t, importedSeen...)
	here.wantSeen(t, hereSeen...)
	s.tenantApp.wantSeen(t, append([]acrossSeen{{acrossHub, "/acme/x"}}, tenantSeen...)...)
	s.hubApp.wantSeen(t)
}
