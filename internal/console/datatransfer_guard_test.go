package console

// The guard for the shared data-transfer rule (H3-M6, datatransfer.go): no
// console door may bind a data-kind record to storage without asking
// dataTransferVerdict (directly, or through dataTransferRefusal or
// moveTransferRefusal). It reads the package's own source. A function that
// rewrites a record's region (SetRecordRegion) or builds a move's start
// (MoveRequest, MoveStartTransition, OfflineStart, OfflineStage) must reach
// the rule through this package's calls, and so must every door named in
// transferDoors (the create doors write through helpers the sinks do not
// name). A new door that skips the rule fails here.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// transferSinks are the provision calls that put an existing record on
// other storage, or begin to.
var transferSinks = map[string]bool{
	"SetRecordRegion": true, "MoveRequest": true, "MoveStartTransition": true,
	"OfflineStart": true, "OfflineStage": true,
}

// transferDoors must reach the rule whatever they call.
var transferDoors = []string{
	"handleAPIInstanceCreate", "handleAPISidecarCreate",
	"legacyHandleAPIInstanceMoveRequest", "handleAPIInstanceMoveRequest",
	"handleAPIInstanceOfflineStart", "handleAPIInstanceOfflineStage",
	"placeAppTarget",
}

const transferRule = "dataTransferVerdict"

// transferGraph is each declared function's (or method's, by name) set of
// referenced names, and the sinks it calls.
type transferGraph struct {
	refs  map[string]map[string]bool
	sinks map[string][]string
}

func buildTransferGraph(fset *token.FileSet, files []*ast.File) transferGraph {
	g := transferGraph{refs: map[string]map[string]bool{}, sinks: map[string][]string{}}
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := fd.Name.Name
			if g.refs[name] == nil {
				g.refs[name] = map[string]bool{}
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.SelectorExpr:
					g.refs[name][x.Sel.Name] = true
					if id, ok := x.X.(*ast.Ident); ok && id.Name == "provision" && transferSinks[x.Sel.Name] {
						g.sinks[name] = append(g.sinks[name], x.Sel.Name+"@"+fset.Position(x.Pos()).String())
					}
				case *ast.Ident:
					g.refs[name][x.Name] = true
				}
				return true
			})
		}
	}
	return g
}

// reaches reports whether from refers, directly or through the package's
// own functions, to the rule.
func (g transferGraph) reaches(from string) bool {
	seen := map[string]bool{}
	stack := []string{from}
	for len(stack) > 0 {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[f] {
			continue
		}
		seen[f] = true
		for r := range g.refs[f] {
			if r == transferRule {
				return true
			}
			if _, declared := g.refs[r]; declared && !seen[r] {
				stack = append(stack, r)
			}
		}
	}
	return false
}

// transferProblems is every sink function and named door that does not
// reach the rule.
func transferProblems(g transferGraph, doors []string) []string {
	var out []string
	for f, sites := range g.sinks {
		if f != transferRule && !g.reaches(f) {
			out = append(out, f+" writes a record's storage ("+strings.Join(sites, ", ")+") without asking "+transferRule)
		}
	}
	for _, d := range doors {
		if _, ok := g.refs[d]; !ok {
			out = append(out, "door "+d+" is gone: update transferDoors")
		} else if !g.reaches(d) {
			out = append(out, "door "+d+" does not ask "+transferRule)
		}
	}
	sort.Strings(out)
	return out
}

func TestEveryDataTransferDoorAsksTheSharedRule(t *testing.T) {
	fset := token.NewFileSet()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	g := buildTransferGraph(fset, files)
	if len(g.sinks) < 4 {
		t.Fatalf("found sinks only in %v: the walk is broken", g.sinks)
	}
	if p := transferProblems(g, transferDoors); len(p) > 0 {
		t.Fatalf("data-transfer guard:\n  %s", strings.Join(p, "\n  "))
	}
}

// The guard fails a door that skips the rule, directly or through a
// helper, and passes one that asks it through a helper.
func TestDataTransferGuardRejectsASkippingDoor(t *testing.T) {
	src := `package console
func (s *Server) openDoor() { provision.SetRecordRegion(nil, nil, "", "", "", "") }
func (s *Server) helperDoor() { s.rewrite() }
func (s *Server) rewrite() { provision.OfflineStart("", "", "", "", 0) }
func (s *Server) goodDoor() { if s.check() == nil { provision.MoveRequest("", 0) } }
func (s *Server) check() *doorRefusal { s.dataTransferVerdict(nil, dataTransfer{}); return nil }
func (s *Server) dataTransferVerdict(any, any) transferOutcome { return transferOutcome{} }
`
	dir := t.TempDir()
	p := filepath.Join(dir, "x.go")
	if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, p, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := transferProblems(buildTransferGraph(fset, []*ast.File{f}), []string{"helperDoor", "goodDoor", "missingDoor"})
	want := []string{"door helperDoor does not ask", "door missingDoor is gone", "openDoor writes", "rewrite writes"}
	if len(got) != len(want) {
		t.Fatalf("problems = %q, want %d", got, len(want))
	}
	for i, w := range want {
		if !strings.HasPrefix(got[i], w) {
			t.Errorf("problem %d = %q, want prefix %q", i, got[i], w)
		}
	}
}
