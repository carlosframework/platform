package console

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"
)

func claimInventoryKeys(entries []claimEntry) []string {
	keys := make([]string, 0, len(entries))
	for _, e := range entries {
		keys = append(keys, e.Kind+" "+e.Pattern)
	}
	slices.Sort(keys)
	return keys
}
func compareClaimInventory(entries []claimEntry, want []string) bool {
	return slices.Equal(claimInventoryKeys(entries), want)
}
func TestClaimConsoleRouteCensus(t *testing.T) {
	// The enabled console: two routes (host-loss resolve and inspect) exist only
	// with HostClaim on, and the census is of what an enabled console serves.
	s := newClaimCase(t).srv
	b, err := os.ReadFile("testdata/claim-routes.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSpace(string(b)), "\n")
	slices.Sort(want)
	if !compareClaimInventory(s.claimEntries.snapshot(), want) {
		got := claimInventoryKeys(s.claimEntries.snapshot())
		for _, k := range got {
			if !slices.Contains(want, k) {
				t.Errorf("new: %s", k)
			}
		}
		for _, k := range want {
			if !slices.Contains(got, k) {
				t.Errorf("missing: %s", k)
			}
		}
		t.FailNow()
	}
	s.registerRoute(routeDecl{Pattern: "POST /claim-unreviewed-door"}, s.handleHome)
	if compareClaimInventory(s.claimEntries.snapshot(), want) {
		t.Fatal("new route escaped census")
	}
}

// TestClaimConsoleMuxHasOneRegistrar: in non-test code the only mux
// registration is registerRoute's, and the registration helpers are named
// only by registerDecls (the loop over routeDecls) and by the cli helpers
// forwarding to registerRoute. Anything else is a route registered outside
// the declaration list, and fails with its position.
//
// Its scope is registrarViolations': it catches a route added outside
// routeDecls by any ordinary means (Handle or HandleFunc anywhere, any
// reference to the mux outside the boundary, a mux at construction that is
// not fresh, a second assignment of the served handler). It does not
// defend against code inside the package written to evade it (shadowing,
// reflection, unsafe); code review covers that.
func TestClaimConsoleMuxHasOneRegistrar(t *testing.T) {
	fset, files := parseConsoleSource(t)
	violations, muxSites := registrarViolations(fset, files)
	for _, v := range violations {
		t.Error(v)
	}
	if muxSites == 0 {
		t.Fatal("found no mux registration in registerRoute; the walk is broken")
	}
	// The field the boundary guards: unexported, and the only one of its
	// type, so there is no second spelling of the console's mux.
	var muxFields []string
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok || ts.Name.Name != "Server" {
				return true
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				return true
			}
			for _, fld := range st.Fields.List {
				star, ok := fld.Type.(*ast.StarExpr)
				if !ok {
					continue
				}
				if sel, ok := star.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "ServeMux" {
					for _, name := range fld.Names {
						muxFields = append(muxFields, name.Name)
					}
				}
			}
			return false
		})
	}
	if !slices.Equal(muxFields, []string{"mux"}) {
		t.Errorf("Server's *http.ServeMux fields are %q, want exactly the unexported mux", muxFields)
	}
}

// TestRegistrarViolationsRefusesAliases: the registrar scan rejects a mux
// registration however its receiver is spelled, and a helper reached
// through a method value, while the one allowed site stays clean.
func TestRegistrarViolationsRefusesAliases(t *testing.T) {
	const clean = `package console

import (
	"net/http"

	"github.com/carlosframework/platform/internal/perf"
)

func (s *Server) registerRoute(d routeDecl, h http.HandlerFunc) { s.mux.HandleFunc(d.Pattern, h) }

func NewServer() *Server {
	s := &Server{mux: http.NewServeMux()}
	s.handler = perf.Middleware(s.perf, perf.Options{})(s.mux)
	return s
}
`
	scan := func(t *testing.T, src string) ([]string, int) {
		t.Helper()
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "planted.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		return registrarViolations(fset, []*ast.File{f})
	}
	if v, n := scan(t, clean); len(v) != 0 || n != 1 {
		t.Fatalf("clean source: violations %q, mux sites %d (want none and 1)", v, n)
	}
	renamed := strings.Replace(clean, `"github.com/carlosframework/platform/internal/perf"`, `perf "example.com/notperf"`, 1)
	if v, _ := scan(t, renamed); len(v) == 0 {
		t.Error("not reported: perf imported from another package")
	}
	for _, c := range []struct{ name, src string }{
		{"local alias of the mux", "func NewServer(s *Server) { mux := s.mux; mux.HandleFunc(\"GET /api/cli/unlisted\", s.handleHome) }"},
		{"method value of HandleFunc", "func NewServer(s *Server) { h := s.mux.HandleFunc; h(\"GET /x\", s.handleHome) }"},
		{"default mux", "func NewServer(s *Server) { http.HandleFunc(\"GET /x\", s.handleHome) }"},
		{"default mux Handle in a var", "var _ = func() bool { http.Handle(\"/x\", nil); return true }()"},
		{"helper method value", "func NewServer(s *Server) { f := s.registerRoute; f(routeDecl{Pattern: \"GET /x\"}, s.handleHome) }"},
		{"mux registration in another Server method", "func (s *Server) other() { s.mux.Handle(\"/x\", nil) }"},
		{"mux handed to another package", "func NewServer(s *Server) { instanceupdates.Mount(s.mux, nil) }"},
		{"mux aliased", "func NewServer(s *Server) { m := s.mux; _ = m }"},
		{"mux reassigned", "func NewServer(s *Server, x *http.ServeMux) { s.mux = x }"},
		{"mux passed to a function", "func NewServer(s *Server) { f(s.mux) }"},
		{"mux getter", "func (s *Server) Mux() *http.ServeMux { return s.mux }"},
		{"mux set outside NewServer", "func other() *Server { return &Server{mux: http.NewServeMux()} }"},
		{"mux built elsewhere and mounted first", "func NewServer() *Server { m := http.NewServeMux(); instanceupdates.Mount(m, \"probe\", nil, nil); return &Server{mux: m} }"},
		{"mux from another call", "func NewServer() *Server { return &Server{mux: newMux()} }"},
		{"second handler assignment", "func NewServer(s *Server, m *http.ServeMux) { next := s.handler; s.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(w, r) }) }"},
		{"handler assigned in another method", "func (s *Server) other() { s.handler = nil }"},
		{"handler set in a literal", "func other() *Server { return &Server{handler: nil} }"},
		{"perf shadowed in NewServer", "func NewServer(s *Server) { if true { perf := fake{}; _ = perf } }"},
		{"perf as a parameter", "func helper(perf fake) {}"},
		{"perf as a package var", "var perf = fake{}"},
		{"embedded mux in Server", "type Server struct { *http.ServeMux }"},
		{"embedded handler in Server", "type Server struct { http.Handler }"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if v, _ := scan(t, clean+"\n"+c.src+"\n"); len(v) == 0 {
				t.Errorf("not reported: %s", c.src)
			}
		})
	}
}
