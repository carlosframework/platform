// plan3_groups_test.go
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// Rootfs apps Plan 3 builds in three groups (plan, "Task order and
// review"): A (web and carlos run), R (the release command) and W
// (workers). R and W merge after A, each on its own, so until a group has
// started nothing of it may reach the code: neither its copy nor its
// machinery. This file is the inventory that holds that (Astra R3 6):
//
//   - TestPlan3CopyGroups: the copy sets are disjoint, their union
//     is exactly the deck's live RFS-3 rows, a landed group's rows are all
//     built, and no row of a group not started is;
//   - TestPlan3MachineryInventory: no name declared in internal/activator
//     matches the release or the worker inventory unless that group has
//     started, beyond the pinned baseline.
//
// Group A is the base group: Task 1 is its first task, so it counts as
// started from here on and is never listed in plan3GroupsStarted. The
// first task of Group R adds "R" to plan3GroupsStarted and the R gate adds
// it to plan3GroupsLanded; Group W does the same with "W". Gate A may add
// "A" to plan3GroupsLanded. Nothing else changes these lists.

// The copy sets, pinned. RFS-3-C13 is struck (pre-flight 3.1) and
// in no set; so is RFS-3-C25 (Paul's Task 15 round 3 ruling), whose place
// RFS-3-C30 to C34 take. RFS-3-C35 (approved 2026-10-30 after the Task 11
// end-to-end run) is a worker event, so it is Group W's.
//
// plan3CopyRuns is Task 12's carlos run rows (--version and rootfs runs),
// cut by Paul 2026-10-26, for a later rootfs-runs task (#431). It is a
// group like R and W that has not started, so its rows stay pinned and
// unbuilt until that task starts it. RFS-3-C27 (a rootfs run's argv on
// the image's PATH) moved to Group A when Plan 6 Task 7a built carlos run
// on rootfs rows without --version. RFS-3-C28 (no fleet runs yet) left
// the group when Plan 6 Task 16 struck it: runs reach fleet boxes.
var (
	plan3CopyA    = plan3IDs(11, 12, 14, 15, 16, 23, 24, 27, 30, 31, 32, 33, 34)
	plan3CopyR    = plan3IDs(1, 2, 3, 4, 5, 6, 7, 29)
	plan3CopyW    = plan3IDs(8, 9, 10, 35)
	plan3CopyRuns = plan3IDs(17, 18, 19, 20, 21, 22, 26)
)

// plan3GroupsStarted and plan3GroupsLanded: "R" and "W" (and "A" in
// landed), each added by the task the file comment names.
var (
	plan3GroupsStarted = []string{"R", "W"}
	plan3GroupsLanded  = []string{"A", "R", "W"}
)

// The release and the worker machinery, by declared name (plan Task 1).
// A word matches a name case-insensitively as whole camel-case words:
// it starts the name or at an upper-case letter (or after an underscore or
// a digit), and ends the name or before an upper-case letter, an
// underscore or a digit, with an optional plural "s". So releaseOp matches
// releaseOp, releaseOps and reapReleaseOpsLocked, and not releaseOptions;
// WorkerReport matches WorkerReport and not WorkerReportedVersion.
var (
	plan3ReleaseInventory = []string{"releaseOp", "releaseDue", "releaseTimeout", "releasePassed", "releaseBeforeSwap",
		"releaseEnv", "releaseBackend", "runRelease", "classifyRelease", "leaseWatch", "ReleaseError", "errRelease",
		"wakeCeiling", "StartRelease"}
	plan3WorkerInventory = []string{"rootfsWorker", "LaunchRootfsWorker", "workerGate", "workerWakeGate", "startRootfsWorkers",
		"stopRootfsWorkers", "handOverRootfsWorkers", "WorkerReport", "prepareWorker", "writeRootfsWorkerLaunch", "rootfsUnitFor"}
)

// plan3MachineryBaseline is every declaration in internal/activator's
// non-test files that matched either inventory on main at a912a342, read
// once at Task 1: Plan 2's worker verb on RootfsControl. Keyed by kind and
// owner, so the same name declared anywhere else is judged afresh.
var plan3MachineryBaseline = map[string]bool{
	"method RootfsControl.StartRootfsWorker": true, // control.go: Plan 2's worker verb
}

// plan3Match is the inventory word name matches, or "".
func plan3Match(words []string, name string) string {
	upper := func(c byte) bool { return c >= 'A' && c <= 'Z' }
	edge := func(i int) bool {
		return i == len(name) || upper(name[i]) || name[i] == '_' || name[i] >= '0' && name[i] <= '9'
	}
	for _, w := range words {
		for i := 0; i+len(w) <= len(name); i++ {
			if !strings.EqualFold(name[i:i+len(w)], w) {
				continue
			}
			if i > 0 && !upper(name[i]) && name[i-1] != '_' && !(name[i-1] >= '0' && name[i-1] <= '9') {
				continue
			}
			j := i + len(w)
			if j < len(name) && name[j] == 's' && edge(j+1) {
				j++
			}
			if edge(j) {
				return w
			}
		}
	}
	return ""
}

func TestPlan3InventoryMatchesWholeWords(t *testing.T) {
	for name, want := range map[string]string{
		"releaseOp": "releaseOp", "releaseOps": "releaseOp", "reapReleaseOpsLocked": "releaseOp", "releaseOpFor": "releaseOp",
		"releaseOptions": "", "releaseOpts": "", "errReleaseLeaseLost": "errRelease", "ReleaseError": "ReleaseError",
		"rerunRelease": "", "runRelease2": "runRelease", "rootfsWorkerVars": "rootfsWorker", "RootfsWorkerGone": "rootfsWorker",
		"startRootfsWorkers": "rootfsWorker", "WorkerReport": "WorkerReport", "WorkerReportedVersion": "", "rootfsUnitForRole": "rootfsUnitFor",
	} {
		got := plan3Match(plan3ReleaseInventory, name)
		if got == "" {
			got = plan3Match(plan3WorkerInventory, name)
		}
		if got != want {
			t.Errorf("%s matched %q, want %q", name, got, want)
		}
	}
}

func plan3IDs(ns ...int) []string {
	ids := make([]string, len(ns))
	for i, n := range ns {
		ids[i] = fmt.Sprintf("RFS-3-C%02d", n)
	}
	return ids
}

func plan3GroupStarted(g string) bool { return g == "A" || slices.Contains(plan3GroupsStarted, g) }

func TestPlan3CopyGroups(t *testing.T) {
	groups := map[string][]string{"A": plan3CopyA, "R": plan3CopyR, "W": plan3CopyW, "Runs": plan3CopyRuns}
	for _, g := range plan3GroupsStarted {
		if g != "R" && g != "W" {
			t.Errorf("plan3GroupsStarted names %q: only R and W are started by a task (A is the base group)", g)
		}
	}
	for _, g := range plan3GroupsLanded {
		if groups[g] == nil {
			t.Errorf("plan3GroupsLanded names %q, not a group", g)
		} else if !plan3GroupStarted(g) {
			t.Errorf("group %s landed but never started", g)
		}
	}
	owner := map[string]string{}
	for _, g := range []string{"A", "R", "W", "Runs"} {
		for _, id := range groups[g] {
			if o, dup := owner[id]; dup {
				t.Errorf("%s is in both group %s and group %s", id, o, g)
			}
			owner[id] = g
		}
	}
	live := map[string]bool{}
	for _, r := range mustParseRootfsRecord(t) {
		if strings.HasPrefix(r.ID, "RFS-3-") && r.Status != "struck" {
			live[r.ID] = true
		}
	}
	for id := range live {
		if owner[id] == "" {
			t.Errorf("the deck's live row %s is in no group", id)
		}
	}
	for id, g := range owner {
		if !live[id] {
			t.Errorf("group %s names %s, which is not a live row of the deck", g, id)
		}
	}
	built := map[string]bool{}
	for _, id := range rootfsCopyBuilt {
		built[id] = true
	}
	for _, g := range plan3GroupsLanded {
		for _, id := range groups[g] {
			if !built[id] {
				t.Errorf("group %s has landed but %s is not in rootfsCopyBuilt", g, id)
			}
		}
	}
	for g, ids := range groups {
		if plan3GroupStarted(g) {
			continue
		}
		for _, id := range ids {
			if built[id] {
				t.Errorf("%s is built but group %s has not started", id, g)
			}
		}
	}
}

func TestPlan3MachineryInventory(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("internal", "activator", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var sources []string
	for _, f := range files {
		if !strings.HasSuffix(f, "_test.go") {
			sources = append(sources, f)
		}
	}
	if len(sources) < 50 {
		t.Fatalf("found %d sources in internal/activator: the inventory reads the wrong directory", len(sources))
	}
	problems, seen := plan3InventoryProblems(t, sources, plan3GroupStarted)
	for _, p := range problems {
		t.Error(p)
	}
	// A baseline name that no longer exists is a stale allowance: drop it,
	// so a later declaration of the same name is judged afresh.
	for key := range plan3MachineryBaseline {
		if !seen[key] {
			t.Errorf("plan3MachineryBaseline lists %s, which internal/activator no longer declares: drop it", key)
		}
	}
}

// The fixture's comment lists what the inventory must refuse and what it
// must pass: exactly the five refusals below. It is judged as on main
// before R or W started (Group A alone), so a group starting never takes
// a refusal away from the check.
func TestPlan3MachineryInventoryFixture(t *testing.T) {
	onlyA := func(g string) bool { return g == "A" }
	problems, _ := plan3InventoryProblems(t, []string{filepath.Join("testdata", "plan3_inventory", "added.go")}, onlyA)
	want := []string{"func runRelease: release machinery before group R has started",
		"type rootfsWorkerState: worker machinery before group W has started",
		"method Service.StartRootfsWorker: worker machinery before group W has started",
		"local func Service.wake.runReleaseStep: release machinery before group R has started",
		"local type Service.wake.releaseOpRecord: release machinery before group R has started"}
	if len(problems) != len(want) {
		t.Fatalf("the inventory reported %d problems, want %d:\n%s", len(problems), len(want), strings.Join(problems, "\n"))
	}
	for _, w := range want {
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, w) }) {
			t.Errorf("the inventory did not report %q; it reported:\n%s", w, strings.Join(problems, "\n"))
		}
	}
}

// plan3InventoryProblems judges every declaration in sources, with started
// answering which groups have started, and reports which baseline keys it
// saw.
func plan3InventoryProblems(t *testing.T, sources []string, started func(string) bool) (problems []string, seen map[string]bool) {
	t.Helper()
	seen = map[string]bool{}
	fset := token.NewFileSet()
	for _, src := range sources {
		f, err := parser.ParseFile(fset, src, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range plan3Declarations(f) {
			key := d.kind + " " + d.qualified
			if plan3MachineryBaseline[key] {
				seen[key] = true
				continue
			}
			at := fset.Position(d.pos).String() + ": " + key + ": "
			if plan3Match(plan3ReleaseInventory, d.name) != "" && !started("R") {
				problems = append(problems, at+"release machinery before group R has started")
			}
			if plan3Match(plan3WorkerInventory, d.name) != "" && !started("W") {
				problems = append(problems, at+"worker machinery before group W has started")
			}
		}
	}
	sort.Strings(problems)
	return problems, seen
}

type plan3Decl struct {
	kind, name, qualified string
	pos                   token.Pos
}

// plan3Declarations is every package-level name f declares: functions,
// methods, types, vars and consts, and the struct fields and interface
// methods of its types, each field or method with its owner; and inside
// each function body, every local type and every local name bound to a
// func literal (runRelease := func...), owned by the function.
func plan3Declarations(f *ast.File) []plan3Decl {
	var out []plan3Decl
	add := func(kind, owner string, id *ast.Ident) {
		if id == nil || id.Name == "_" {
			return
		}
		q := id.Name
		if owner != "" {
			q = owner + "." + id.Name
		}
		out = append(out, plan3Decl{kind: kind, name: id.Name, qualified: q, pos: id.Pos()})
	}
	members := func(owner string, typ ast.Expr) {
		ast.Inspect(typ, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.StructType:
				for _, fl := range x.Fields.List {
					for _, id := range fl.Names {
						add("field", owner, id)
					}
				}
			case *ast.InterfaceType:
				for _, m := range x.Methods.List {
					for _, id := range m.Names {
						add("method", owner, id)
					}
				}
			}
			return true
		})
	}
	isFuncLit := func(e ast.Expr) bool { _, ok := e.(*ast.FuncLit); return ok }
	locals := func(owner string, body *ast.BlockStmt) {
		ast.Inspect(body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				if len(x.Lhs) == len(x.Rhs) {
					for i, l := range x.Lhs {
						if id, ok := l.(*ast.Ident); ok && isFuncLit(x.Rhs[i]) {
							add("local func", owner, id)
						}
					}
				}
			case *ast.TypeSpec:
				add("local type", owner, x.Name)
				members(owner+"."+x.Name.Name, x.Type)
			case *ast.ValueSpec:
				for i, id := range x.Names {
					if i < len(x.Values) && isFuncLit(x.Values[i]) {
						add("local func", owner, id)
					}
				}
			}
			return true
		})
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			owner := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				owner = receiverName(d.Recv.List[0].Type) + "." + d.Name.Name
				add("method", receiverName(d.Recv.List[0].Type), d.Name)
			} else {
				add("func", "", d.Name)
			}
			if d.Body != nil {
				locals(owner, d.Body)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch sp := spec.(type) {
				case *ast.TypeSpec:
					add("type", "", sp.Name)
					members(sp.Name.Name, sp.Type)
				case *ast.ValueSpec:
					for _, id := range sp.Names {
						add(d.Tok.String(), "", id)
					}
				}
			}
		}
	}
	return out
}

func receiverName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return receiverName(x.X)
	case *ast.IndexExpr:
		return receiverName(x.X)
	case *ast.IndexListExpr:
		return receiverName(x.X)
	case *ast.Ident:
		return x.Name
	}
	return "?"
}
