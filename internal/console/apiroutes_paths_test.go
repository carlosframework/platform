package console

import (
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// TestRoutesListingOmitsOrphanPathRows: since path routes across boxes
// (#186, spec §5.1) the reconcile pass derives a path-routed host's rows on
// every box, including boxes that do not serve the host. Such a row is
// stamped to the caller's own account and app, so the tenancy compare lets
// it through; only the host filter keeps a prefix off a listing whose
// routes do not include its host. The listing shows prefixes under the
// routes it answers with and nothing else (plan R1 P3-12).
func TestRoutesListingOmitsOrphanPathRows(t *testing.T) {
	fx, token := routesFixture(t, "code-routes-orphan-paths")
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []registry.RoutePath{
		// A host this box serves: listed.
		{Host: "connect.go.tito.io", Prefix: "paulca", Target: "router-a.go.tito.io", Account: "bab", App: "titogo"},
		// A host homed on another box, derived here with its targets
		// elsewhere too: same account, same app, no route on this box.
		{Host: "hub.go.tito.io", Prefix: "paulca", Target: "tenant-b.go.tito.io", Account: "bab", App: "titogo"},
		{Host: "hub.go.tito.io", Prefix: "bob", Target: "router-a.go.tito.io", Account: "bab", App: "titogo"},
	} {
		if err := reg.UpsertPath(p); err != nil {
			t.Fatal(err)
		}
	}
	status, out := getJSON(t, routesURL(fx, "titogo"), token)
	if status != http.StatusOK {
		t.Fatalf("GET routes = %d %v", status, out)
	}
	if _, listed := hostsOf(t, out)["hub.go.tito.io"]; listed {
		t.Fatalf("routes = %v, hub.go.tito.io has no route on this box", out["routes"])
	}
	rows, ok := out["paths"].([]any)
	if !ok {
		t.Fatalf("response has no paths array: %v", out)
	}
	if len(rows) != 1 {
		t.Fatalf("paths = %v, want only connect.go.tito.io's row", out["paths"])
	}
	m, _ := rows[0].(map[string]any)
	if str(t, m, "host") != "connect.go.tito.io" || str(t, m, "prefix") != "paulca" {
		t.Fatalf("path row = %v, want connect.go.tito.io /paulca", m)
	}
}
