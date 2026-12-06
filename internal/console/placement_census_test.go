package console

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestEffectivePlacementIsTheOnlyRouteFallback keeps "a born-HA app has no
// fleet placement" in one place (G6 branch review R1, stopping rule 2
// option 3): effectivePlacement. It is a caller census over the package's
// non-test files, and a new caller of any placement source fails here
// before it can ship.
//
//   - The route folds (legacyFleetFromRoutes, fleetFromRoutes and the loop
//     behind both, firstFleetPlacement) may run inside a func literal handed
//     to effectivePlacement, which never runs it for a born-HA row, or in a
//     listed function, with the reason its answer cannot place one.
//   - The raw row reads (appPlacementRow, LivePlacesNamed) return the
//     placement column beside ha_pool; every caller is listed, and each must
//     itself call effectivePlacement.
//   - Store.AppPlacement (the column with the rule applied) is listed
//     caller by caller: a column-only reader is safe, but one that then
//     substitutes a route fleet for the empty answer is the bypass this
//     census exists to stop.
//   - routeFleet, a route fold already made for a view, is read only as an
//     argument to regionFactsFor, which runs it through effectivePlacement.
//   - A SQL statement that SELECTs the apps placement column is one of the
//     listed reads.
//
// A listed exception that no longer happens is stale and fails too.
func TestEffectivePlacementIsTheOnlyRouteFallback(t *testing.T) {
	const columnOnly = "column only, no route fallback: Store.AppPlacement applies effectivePlacement"
	const fedToFacts = "the fold is a view's routeFleet, handed to regionFactsFor, which runs it through effectivePlacement"
	census := map[string]map[string]string{
		"legacyFleetFromRoutes": {
			"sealkey.go:backfillAppPlacements": "picks backfill candidates; the write is SetAppPlacementIfContext, which never places a born-HA row",
			"sealkey.go:backfillApp":           "the backfill's decision under its locks; the same guarded write",
		},
		"fleetFromRoutes": {
			"view.go:assembleViews":            fedToFacts,
			"apitemporary.go:handleAPIAppList": fedToFacts,
		},
		"firstFleetPlacement": {
			"regionfacts.go:legacyFleetFromRoutes": "the fold's own definition",
			"regionfacts.go:fleetFromRoutes":       "the fold's own definition",
		},
		"appPlacementRow": {
			"store.go:AppPlacement":                "hands both columns to effectivePlacement (no fold)",
			"fleets.go:appPlacementContext":        "hands both columns to effectivePlacement (appPlacement is its wrapper)",
			"fleetsecretskey.go:fleetPlacedAppsIn": "hands both columns to effectivePlacement",
			"regionfacts.go:regionFactsFor":        "hands both columns to effectivePlacement",
		},
		"LivePlacesNamed": {
			"regionfacts.go:fleetAppRegions": "hands each row's columns to effectivePlacement",
		},
		"AppPlacement": {},
	}
	// Raw row reads: the caller must apply the rule itself.
	mustApply := map[string]bool{"appPlacementRow": true, "LivePlacesNamed": true}
	// Folds: a call inside an effectivePlacement func literal is the rule.
	foldInRule := map[string]bool{"legacyFleetFromRoutes": true, "fleetFromRoutes": true}
	for where, why := range map[string]string{
		"apiedgerules.go:edgeRulesOnFleet":        "a console with no registry has no route fallback",
		"appcopies.go:copiesRefusal":              "a fleet test on the column",
		"claim_placement.go:Start":                "the claim operation's recorded source",
		"plancaps.go:onOwnBoxes":                  "an empty column falls back through appPlacement",
		"replicafloor.go:replicaPolicyBarrier":    "a fleet test on the column",
		"policysize.go:sizeAppPlacement":          "a console with no registry has no route fallback",
		"replicaplacement.go:reconcileReplicaApp": "matches the column against a fleet target",
		"sealkey.go:sealPlacement":                "a console with no registry has no route fallback",
		"sealkey.go:backfillAppPlacements":        "picks candidates with an empty column; the write is guarded",
		"sealkey.go:backfillApp":                  "re-reads the column under its locks; the write is guarded",
	} {
		census["AppPlacement"][where] = columnOnly + "; " + why
	}
	selectOK := map[string]string{
		"store.go:appPlacementRow":              "returns ha_pool beside placement for effectivePlacement",
		"store.go:LivePlacesNamed":              "returns ha_pool beside placement; fleetAppRegions applies effectivePlacement",
		"store.go:migrateAppsKey":               "the table rebuild copies the column",
		"store.go:AppsPlacedOn":                 "matches a fleet target; a born-HA row's column is never one (every writer refuses or skips it)",
		"replicaplacement.go:replicaFleetState": "matches a fleet target; a born-HA row's column is never one (every writer refuses or skips it)",
	}
	used := map[string]bool{}
	selectPlacement := regexp.MustCompile(`(?is)\bSELECT\b.*\bplacement\b`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var bad []string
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
			where := name + ":" + fn.Name.Name
			// The func literals handed to effectivePlacement, and whether
			// the function applies the rule at all.
			var inside []*ast.FuncLit
			var factsArgs []ast.Expr
			applies := false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && calleeName(call) == "regionFactsFor" {
					factsArgs = append(factsArgs, call.Args...)
				}
				if call, ok := n.(*ast.CallExpr); ok && calleeName(call) == "effectivePlacement" {
					applies = true
					for _, arg := range call.Args {
						if lit, ok := arg.(*ast.FuncLit); ok {
							inside = append(inside, lit)
						}
					}
				}
				return true
			})
			within := func(p token.Pos) bool {
				for _, lit := range inside {
					if p >= lit.Pos() && p < lit.End() {
						return true
					}
				}
				return false
			}
			use := func(helper string, pos token.Pos) {
				if foldInRule[helper] && within(pos) {
					return
				}
				if census[helper][where] == "" {
					bad = append(bad, fset.Position(pos).String()+": "+helper+" in "+where+", outside effectivePlacement and not in the census")
					return
				}
				if mustApply[helper] && !applies {
					bad = append(bad, fset.Position(pos).String()+": "+where+" reads "+helper+" but never calls effectivePlacement")
				}
				used[helper+" "+where] = true
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					if c := calleeName(x); census[c] != nil {
						use(c, x.Pos())
					}
				case *ast.SelectorExpr:
					if x.Sel.Name == "routeFleet" && !slices.Contains(factsArgs, ast.Expr(x)) {
						bad = append(bad, fset.Position(x.Pos()).String()+": routeFleet read in "+where+" other than as an argument to regionFactsFor")
					}
				case *ast.BasicLit:
					if x.Kind != token.STRING {
						return true
					}
					v, err := strconv.Unquote(x.Value)
					if err != nil {
						return true
					}
					if selectPlacement.MatchString(v) {
						if selectOK[where] == "" {
							bad = append(bad, fset.Position(x.Pos()).String()+": a SELECT of the placement column in "+where)
						}
						used["select "+where] = true
					}
				}
				return true
			})
		}
	}
	for helper, callers := range census {
		for where := range callers {
			if !used[helper+" "+where] {
				bad = append(bad, "stale census entry: "+helper+" in "+where)
			}
		}
	}
	for where := range selectOK {
		if !used["select "+where] {
			bad = append(bad, "stale SELECT exception "+where)
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Error(b)
	}
}

// calleeName is a call's function or method name.
func calleeName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}
