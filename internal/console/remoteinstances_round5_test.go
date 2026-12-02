package console

// Round 5 (Astra, 59c2cd61; by the coordinator's ruling, shrink): one
// accessor for remote facts, identity from the record plus a report naming
// the same tenant generated after the record, and nothing else.

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/status"
)

// TestRemoteFactsOneAccessor holds the package to the one-accessor rule:
// box reports are folded only by remoteFacts, their per-host map is read
// only by the accessor's own methods, and the cached read is taken only by
// remoteFacts and by the Overview's local-row database join (which reads
// sizes for the console box's own rows, never a remote host's). A page that
// joins reports for a remote host itself fails here.
func TestRemoteFactsOneAccessor(t *testing.T) {
	allowed := map[string]map[string]bool{
		// remoteFactsFold is remoteFacts for many apps from one fold, for
		// the pointer digests report's no-app evidence (#1634).
		"foldFleetReports": {"remoteFacts": true, "remoteFactsFold": true},
		"pageBoxReports":   {"remoteFacts": true, "handleApp": true, "remoteFactsFold": true},
		"byHost":           {"foldFleetReports": true, "host": true, "seen": true, "unrecorded": true},
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				var ident string
				switch x := n.(type) {
				case *ast.SelectorExpr:
					ident = x.Sel.Name
				case *ast.CallExpr:
					if id, ok := x.Fun.(*ast.Ident); ok {
						ident = id.Name
					}
				}
				if callers, watched := allowed[ident]; watched && !callers[fn.Name.Name] {
					t.Errorf("%s: %s uses %s; remote facts go through remoteFacts only", fset.Position(n.Pos()), fn.Name.Name, ident)
				}
				return true
			})
		}
	}
}

// P1 #2: the instance page of a remote host whose only report is a box
// that could not arm its rollout (Unavailable, no per-host entry) and that
// still carries another tenant's installation shows none of it: not its
// installed version, not a rollout section.
func TestRemoteInstancePageTakesNothingFromUnidentifiedReport(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	routes, err := tb.regB.List()
	if err != nil {
		t.Fatal(err)
	}
	for i := range routes {
		if routes[i].Host == remoteHost {
			routes[i].Version = "v9-other"
		}
	}
	b := status.CollectBox(routes, status.Probes{MachineID: "box-b", Region: "uk",
		Rollout: &status.RolloutReport{Unavailable: "no-swap"}}, time.Now())
	if err := status.WriteBox(context.Background(), tb.fx.rel, b); err != nil {
		t.Fatal(err)
	}
	inst := tb.page(t, "/apps/shop/instances/"+remoteHost)
	if strings.Contains(inst, "v9-other") {
		t.Fatalf("the instance page shows another installation's version from an unidentified report:\n%s", inst)
	}
	if !strings.Contains(inst, "Can&#39;t tell right now") {
		t.Fatalf("the instance page does not say its state is unknown:\n%s", inst)
	}
}

// The accessor's facts are for one account and app: a record of any other,
// handed to it, joins nothing, even a report naming the facts' own tenant.
func TestRemoteFactsAreScopedToTheirApp(t *testing.T) {
	now := time.Now()
	boxes := []status.Box{{GeneratedAt: now, Label: "b", Metrics: &status.BoxMetrics{
		RouteVersions: map[string]string{"h.example.com": "v2"},
		Rollout:       &status.RolloutReport{Hosts: map[string]status.HostRollout{"h.example.com": {Account: "a", App: "shop"}}},
	}}}
	facts := factsOf(foldFleetReports(boxes, true, now), "a", "shop")
	if rep := facts.host(provision.Record{Host: "h.example.com", Account: "b", App: "shop"}); rep != nil {
		t.Fatalf("facts for a/shop joined a record of b/shop: %+v", rep)
	}
}
