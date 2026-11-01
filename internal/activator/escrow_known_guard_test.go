package activator

// Durability 3a, Task 4, fix round 4: what this process knows the bucket
// holds for an escrowed host has one source, escrowState.known, and that
// source is fed by exactly one function, learnBucket, which is called only
// after a read of the host's manifest from the bucket in this process or
// after a commit of this process that actually wrote. The stale-ledger
// family recurred twice because other paths (a ledger opened as a
// baseline, a no-op commit on it) came to feed it. This guard is
// structural, in the style of the package's other invariant guards: over
// every non-test source of the package,
//
//   - the field named known is assigned, incremented or address-taken only
//     inside ExecBackend.learnBucket, and never set in a composite literal;
//   - learnBucket is only ever called, never taken as a method value, and
//     only from the functions in learnBucketCallers;
//   - each of those callers exists and does call it, so the table cannot
//     rot.
//
// An inline fixture proves the check reports each kind of violation.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// knownField is the field, and knownWriter the only function that writes
// it.
const (
	knownField  = "known"
	knownWriter = "ExecBackend.learnBucket"
)

// learnBucketCallers are the only functions that may call learnBucket:
// each does so after a bucket read of its own (the first three) or after a
// commit that wrote (publishEscrowLocked). Rows are only added, each with
// its read or its write before the call.
var learnBucketCallers = []string{
	"ExecBackend.bucketManifest",
	"ExecBackend.openEscrowLocked",
	"ExecBackend.escrowReread",
	"ExecBackend.publishEscrowLocked",
}

// knownGuardOwner names d: Type.Method for a method, the function's name
// otherwise.
func knownGuardOwner(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return fn.Name.Name
	}
	t := fn.Recv.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// knownViolations lists every departure from the invariant in files, each
// as "<owner>: <what>", sorted. callers is learnBucketCallers in
// production.
func knownViolations(files []*ast.File, callers []string) []string {
	allowed := map[string]bool{}
	for _, c := range callers {
		allowed[c] = true
	}
	var bad []string
	calledFrom := map[string]bool{}
	writerSeen := false
	isKnown := func(e ast.Expr) bool {
		s, ok := e.(*ast.SelectorExpr)
		return ok && s.Sel.Name == knownField
	}
	inspect := func(owner string, n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for i, l := range x.Lhs {
					// Dropping uncertain state may forget knowledge, never supply it.
					if owner == "escrowBook.drop" && len(x.Lhs) == len(x.Rhs) {
						if id, ok := x.Rhs[i].(*ast.Ident); ok && id.Name == "nil" {
							continue
						}
					}
					if isKnown(l) && owner != knownWriter {
						bad = append(bad, owner+": assigns "+knownField+" outside "+knownWriter)
					}
				}
			case *ast.IncDecStmt:
				if isKnown(x.X) && owner != knownWriter {
					bad = append(bad, owner+": changes "+knownField+" outside "+knownWriter)
				}
			case *ast.UnaryExpr:
				if x.Op == token.AND && isKnown(x.X) && owner != knownWriter {
					bad = append(bad, owner+": takes the address of "+knownField+" outside "+knownWriter)
				}
			case *ast.CompositeLit:
				for _, el := range x.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if id, ok := kv.Key.(*ast.Ident); ok && id.Name == knownField {
							bad = append(bad, owner+": sets "+knownField+" in a composite literal")
						}
					}
				}
			case *ast.CallExpr:
				if s, ok := x.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "learnBucket" {
					calledFrom[owner] = true
					if !allowed[owner] {
						bad = append(bad, owner+": calls learnBucket, which only "+strings.Join(callers, ", ")+" may")
					}
				}
			}
			return true
		})
	}
	// A method value (b.learnBucket not called) could hand the writer to
	// anyone: every selector naming it must be a call's function.
	methodValues := func(owner string, n ast.Node) {
		calls := map[*ast.SelectorExpr]bool{}
		ast.Inspect(n, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				if s, ok := c.Fun.(*ast.SelectorExpr); ok {
					calls[s] = true
				}
			}
			return true
		})
		ast.Inspect(n, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "learnBucket" && !calls[s] {
				bad = append(bad, owner+": takes learnBucket as a method value")
			}
			return true
		})
	}
	for _, f := range files {
		for _, d := range f.Decls {
			owner := "<package level>"
			if fn, ok := d.(*ast.FuncDecl); ok {
				owner = knownGuardOwner(fn)
				if owner == knownWriter {
					writerSeen = true
				}
			}
			inspect(owner, d)
			methodValues(owner, d)
		}
	}
	if !writerSeen {
		bad = append(bad, knownWriter+": not found")
	}
	for _, c := range callers {
		if !calledFrom[c] {
			bad = append(bad, c+": listed in learnBucketCallers but never calls learnBucket")
		}
	}
	sort.Strings(bad)
	return bad
}

// TestEscrowKnownHasOneWriter holds the package to the invariant.
func TestEscrowKnownHasOneWriter(t *testing.T) {
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, name := range names {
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
		files = append(files, f)
	}
	if len(files) == 0 {
		t.Fatal("no sources")
	}
	if bad := knownViolations(files, learnBucketCallers); len(bad) != 0 {
		t.Fatalf("escrowState.known has more than one source:\n  %s", strings.Join(bad, "\n  "))
	}
}

// TestEscrowKnownGuardReportsEachViolation proves the check on a fixture:
// every way of feeding known or of reaching learnBucket from elsewhere is
// reported, and a clean source is not.
func TestEscrowKnownGuardReportsEachViolation(t *testing.T) {
	const fixture = `package activator

type manifest struct{}

type escrowState struct{ known *manifest }

type ExecBackend struct{}

type escrowBook struct{}

func (k *escrowBook) drop(st *escrowState) { st.known = nil }

func (b *ExecBackend) learnBucket(st *escrowState, m manifest) { st.known = &m }

func (b *ExecBackend) bucketManifest(st *escrowState) { b.learnBucket(st, manifest{}) }

func (b *ExecBackend) openEscrowLocked(st *escrowState) { b.learnBucket(st, manifest{}) }

func (b *ExecBackend) escrowReread(st *escrowState) { b.learnBucket(st, manifest{}) }

func (b *ExecBackend) publishEscrowLocked(st *escrowState) { b.learnBucket(st, manifest{}) }

func (b *ExecBackend) sweepPublish(st *escrowState) { b.learnBucket(st, manifest{}) }

func (b *ExecBackend) fromLedger(st *escrowState, m manifest) { st.known = &m }

func (b *ExecBackend) viaClosure(st *escrowState, m manifest) { f := func() { st.known = &m }; f() }

func (b *ExecBackend) viaPointer(st *escrowState) **manifest { return &st.known }

func fresh() *escrowState { return &escrowState{known: nil} }

func (b *ExecBackend) handOut() func(*escrowState, manifest) { return b.learnBucket }

var zz = func(st *escrowState, m manifest) { st.known = &m }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "fixture.go", fixture, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"<package level>: assigns known outside ExecBackend.learnBucket",
		"ExecBackend.fromLedger: assigns known outside ExecBackend.learnBucket",
		"ExecBackend.handOut: takes learnBucket as a method value",
		"ExecBackend.sweepPublish: calls learnBucket, which only " + strings.Join(learnBucketCallers, ", ") + " may",
		"ExecBackend.viaClosure: assigns known outside ExecBackend.learnBucket",
		"ExecBackend.viaPointer: takes the address of known outside ExecBackend.learnBucket",
		"fresh: sets known in a composite literal",
	}
	sort.Strings(want)
	got := knownViolations([]*ast.File{f}, learnBucketCallers)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("fixture reports:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	// A caller listed but silent is reported too.
	got = knownViolations([]*ast.File{f}, append(append([]string(nil), learnBucketCallers...), "ExecBackend.silent"))
	if !slices.Contains(got, "ExecBackend.silent: listed in learnBucketCallers but never calls learnBucket") {
		t.Fatalf("a silent caller was not reported:\n  %s", strings.Join(got, "\n  "))
	}
}
