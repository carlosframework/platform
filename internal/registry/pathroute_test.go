package registry

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// TestPathEligibility runs the shared case table through both predicates.
func TestPathEligibility(t *testing.T) {
	for _, c := range PathEligibilityCases {
		t.Run(c.Name, func(t *testing.T) {
			if got := PathFront(c.Route); got != c.Front {
				t.Errorf("PathFront = %v, want %v", got, c.Front)
			}
			if got := PathTarget(c.Route); got != c.Target {
				t.Errorf("PathTarget = %v, want %v", got, c.Target)
			}
		})
	}
}

// TestPathPredicatesNameEveryKind fails when a route kind has no row in
// PathEligibilityCases, so a new kind is classified before it can be a
// path front or target by accident. The kinds are parsed from the line
// comment on Route.Kind in registry.go ("instance | service | ..."), plus
// KindForward (forward.go), so adding a kind to that comment fails here
// until the table gains a row for it.
func TestPathPredicatesNameEveryKind(t *testing.T) {
	kinds := append(routeKindsFromComment(t), KindForward)
	seen := map[string]bool{}
	for _, c := range PathEligibilityCases {
		seen[c.Route.Kind] = true
	}
	for _, k := range kinds {
		if !seen[k] {
			t.Errorf("kind %q has no row in PathEligibilityCases", k)
		}
	}
}

// routeKindsFromComment reads the kinds listed in the line comment on the
// Kind field of type Route in registry.go.
func routeKindsFromComment(t *testing.T) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "registry.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse registry.go: %v", err)
	}
	var kinds []string
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != "Route" {
			return true
		}
		for _, fld := range ts.Type.(*ast.StructType).Fields.List {
			if len(fld.Names) == 1 && fld.Names[0].Name == "Kind" && fld.Comment != nil {
				for _, k := range strings.Split(fld.Comment.Text(), "|") {
					kinds = append(kinds, strings.TrimSpace(k))
				}
			}
		}
		return false
	})
	if len(kinds) < 2 {
		t.Fatalf("no kinds parsed from the Route.Kind comment in registry.go (got %q)", kinds)
	}
	return kinds
}
