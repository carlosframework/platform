package host

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/pageindex"
	"github.com/carlosframework/platform/internal/registry"
)

// Arming the edge page cache (edge page cache slice 1, Task 10). Not
// acceptance: a real asset store on a temporary directory and a recorder in
// place of EnablePageCache.

func TestArmPageCacheNeedsFlagAndStore(t *testing.T) {
	store, err := assetcache.Open(assetcache.Config{Dir: t.TempDir(), Budget: 1 << 20, FS: roomyFS})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		env   string
		store *assetcache.Store
		want  bool
	}{
		{"unset", "", store, false},
		{"zero", "0", store, false},
		{"true", "true", store, false},
		{"padded", " 1", store, false},
		{"flag, no store", "1", nil, false},
		{"flag and store", "1", store, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := t.TempDir()
			calls := 0
			var got *pageindex.Index
			x, _ := armEdgePageCache(func(string) string { return tc.env }, data, tc.store, func(i *pageindex.Index) { calls++; got = i }, nil)
			if tc.want {
				if x == nil || calls != 1 || got != x {
					t.Fatalf("index %v, %d call(s); want one call with the index", x, calls)
				}
				fi, err := os.Stat(filepath.Join(data, pageCacheDirName))
				if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
					t.Fatalf("mark dir = %v, %v; want a 0700 directory", fi, err)
				}
				return
			}
			if x != nil || calls != 0 {
				t.Fatalf("index %v, %d call(s); want none", x, calls)
			}
			if _, err := os.Stat(filepath.Join(data, pageCacheDirName)); !os.IsNotExist(err) {
				t.Fatalf("mark dir exists (%v)", err)
			}
		})
	}
}

func TestArmPageCacheOpenFailureLeavesItOff(t *testing.T) {
	store, err := assetcache.Open(assetcache.Config{Dir: t.TempDir(), Budget: 1 << 20, FS: roomyFS})
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	// A file where the mark directory should be.
	if err := os.WriteFile(filepath.Join(data, pageCacheDirName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	x, noStore := armEdgePageCache(func(string) string { return "1" }, data, store, func(*pageindex.Index) { calls++ }, nil)
	if x != nil || calls != 0 || noStore {
		t.Fatalf("index %v, %d call(s), no store %v; want none, and an open failure is not a missing store", x, calls, noStore)
	}
}

type fakeInputs struct{ kept map[string]bool }

func (fakeInputs) CurrentInputs(rt registry.Route) (string, bool) { return "fp:" + rt.Host, true }

func (f fakeInputs) RetainInputs(keep func(string) bool) {
	for _, h := range []string{"shop.example.com", "gone.example.com"} {
		f.kept[h] = keep(h)
	}
}

// The agent hands the cache the ExecBackend's own method; this keeps the
// type honest.
var _ currentInputsSource = (*activator.ExecBackend)(nil)

func TestAgentWiresCurrentInputs(t *testing.T) {
	c := edge.NewCache(edge.DefaultCacheMaxEntries, edge.DefaultCacheMaxBodyBytes)
	rt := registry.Route{Host: "shop.example.com", Version: "v1"}
	if _, ok := c.CurrentInputs(rt); ok {
		t.Fatal("answers before the wiring")
	}
	src := fakeInputs{kept: map[string]bool{}}
	wireCurrentInputs(c, src)
	if got, ok := c.CurrentInputs(rt); !ok || got != "fp:shop.example.com" {
		t.Fatalf("CurrentInputs = %q, %v after the wiring", got, ok)
	}
	// The edge's word on which hosts stay reaches the backend.
	c.RetainInputs(func(h string) bool { return h == "shop.example.com" })
	if !src.kept["shop.example.com"] || src.kept["gone.example.com"] || len(src.kept) != 2 {
		t.Fatalf("RetainInputs reached the backend as %v", src.kept)
	}
}

// TestRunAgentWiresCurrentInputs is the production-wired witness for the
// hook above (final review finding 5). Booting runAgent needs a box, so,
// as this package's other runAgent wiring witnesses do, it reads the
// source: runAgent must call wireCurrentInputs exactly once, with the very
// variable it built from edge.NewCache and hands edge.RunWithActivatorReady
// (the cache the edge serves from), and the very variable it built as the
// &activator.ExecBackend the activator runs, before the edge starts. The
// identifiers are resolved to their declarations, so a shadowing variable
// or another cache does not pass. Removing the call fails it.
func TestRunAgentWiresCurrentInputs(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "agent.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var run *ast.BlockStmt
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == "runAgent" {
			run = fd.Body
		}
	}
	if run == nil {
		t.Fatal("agent.go: no func runAgent")
	}
	// declaredBy reports whether id was declared by an assignment whose one
	// right-hand side satisfies rhs.
	//lint:ignore SA1019 this witness parses agent.go alone; go/types would have to load internal/host's whole import graph
	declaredBy := func(e ast.Expr, rhs func(ast.Expr) bool) (*ast.Object, bool) {
		id, ok := e.(*ast.Ident)
		if !ok || id.Obj == nil {
			return nil, false
		}
		as, ok := id.Obj.Decl.(*ast.AssignStmt)
		if !ok || len(as.Rhs) != 1 {
			return nil, false
		}
		return id.Obj, rhs(as.Rhs[0])
	}
	selector := func(e ast.Expr, pkg, name string) bool {
		s, ok := e.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		x, ok := s.X.(*ast.Ident)
		return ok && x.Name == pkg && s.Sel.Name == name
	}
	isNewCache := func(e ast.Expr) bool {
		c, ok := e.(*ast.CallExpr)
		return ok && selector(c.Fun, "edge", "NewCache")
	}
	isExecBackend := func(e ast.Expr) bool {
		u, ok := e.(*ast.UnaryExpr)
		if !ok || u.Op != token.AND {
			return false
		}
		cl, ok := u.X.(*ast.CompositeLit)
		return ok && selector(cl.Type, "activator", "ExecBackend")
	}
	var wires []*ast.CallExpr
	//lint:ignore SA1019 this witness parses agent.go alone; go/types would have to load internal/host's whole import graph
	var served *ast.Object
	var wiredAt, servedAt token.Pos
	ast.Inspect(run, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "wireCurrentInputs" {
			wires = append(wires, c)
			wiredAt = c.Pos()
		}
		if selector(c.Fun, "edge", "RunWithActivatorReady") && len(c.Args) >= 3 {
			if obj, ok := declaredBy(c.Args[2], isNewCache); ok {
				served, servedAt = obj, c.Pos()
			}
		}
		return true
	})
	if served == nil {
		t.Fatal("runAgent no longer hands edge.RunWithActivatorReady a cache from edge.NewCache; update this witness")
	}
	if len(wires) != 1 {
		t.Fatalf("runAgent calls wireCurrentInputs %d times, want once", len(wires))
	}
	c := wires[0]
	if len(c.Args) != 2 {
		t.Fatalf("wireCurrentInputs takes %d arguments here", len(c.Args))
	}
	if obj, ok := declaredBy(c.Args[0], isNewCache); !ok || obj != served {
		t.Errorf("wireCurrentInputs at %s is not given the cache the edge serves from", fset.Position(c.Pos()))
	}
	if _, ok := declaredBy(c.Args[1], isExecBackend); !ok {
		t.Errorf("wireCurrentInputs at %s is not given the &activator.ExecBackend runAgent builds", fset.Position(c.Pos()))
	}
	if wiredAt > servedAt {
		t.Errorf("the inputs hook is wired after the edge starts (%s)", fset.Position(wiredAt))
	}
}
