package release

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestEveryRepointPassesTheConsoleFloor is the guard for the console floor's
// one admission (store write credential design §12-§14, Paul's option A):
// a live link moves only through PointLive, which asks admitConsoleFloor
// first. It reads every non-test Go file in the module and fails on
//
//   - any use of pointLive, the bare swap, outside PointLive itself;
//   - any call that puts a live-link path where a link or file is made,
//     renamed or replaced: the destination of os.Symlink, os.Rename,
//     os.Link, their unix and syscall forms or instancefs.RenameBetween*,
//     or a parameter of any module function that carries its argument to
//     such a destination, directly or through further helpers.
//
// A live-link path is an expression that names one (LiveLink, liveDir,
// liveLink, a "live" path segment), or a local assigned from one, or
// anything derived from those (a temp name beside it, an open of its
// directory). Imports are resolved through their local names, so an
// aliased "os" is still os. Calls are resolved by name, without types: a
// function by its package, a method by its name within the caller's
// package. release.PointLive is the sanctioned path and never counts as a
// writer.
//
// The compiler holds the first half for other packages (pointLive is
// unexported); this holds it for this package, and the second half is the
// second door: a path that writes the link itself or hands it to a helper
// that does. A call the second rule flags that does not move a route's
// live link goes in linkWritersNotRepoints with the reason.
func TestEveryRepointPassesTheConsoleFloor(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	mod := modulePath(t, root)
	var files []guardFile
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "vendor" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			return err
		}
		pkg := mod
		if dir := path.Dir(rel); dir != "." {
			pkg = mod + "/" + dir
		}
		files = append(files, guardFile{rel: rel, pkg: pkg, file: f})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 1000 {
		t.Fatalf("scanned only %d Go files under %s; the walk is not seeing the module", len(files), root)
	}
	seen := map[string]bool{}
	var offences []string
	for _, o := range repointOffences(mod, files) {
		if reason, ok := linkWritersNotRepoints[o.key]; ok && reason != "" {
			seen[o.key] = true
			continue
		}
		offences = append(offences, o.String())
	}
	sort.Strings(offences)
	for _, o := range offences {
		t.Errorf("%s", o)
	}
	for key := range linkWritersNotRepoints {
		if !seen[key] {
			t.Errorf("linkWritersNotRepoints names %s, which no longer reaches a link writer beside a live-link name; remove it", key)
		}
	}
}

// linkWritersNotRepoints are functions the second rule flags that do not
// move a route's live link, each with why.
var linkWritersNotRepoints = map[string]string{
	"internal/instancectl/hardening.go:ensureExe": "an isolated instance's own live/<name> -> ../app, and app -> the host's " +
		"live link (target), never a build: inside the namespace it follows whatever PointLive set",
}

func modulePath(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatalf("module root not found at %s: %v", root, err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if m, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.TrimSpace(m)
		}
	}
	t.Fatal("go.mod names no module")
	return ""
}

type guardFile struct {
	rel, pkg string
	file     *ast.File
}

type repointOffence struct {
	key, why string
}

func (o repointOffence) String() string { return o.key + ": " + o.why }

// linkWriters are the primitive calls that make, rename or replace a link
// or file, by import path and name.
func linkWriters(mod string) map[string]bool {
	return map[string]bool{
		"os.Symlink": true, "os.Rename": true, "os.Link": true,
		"golang.org/x/sys/unix.Symlinkat": true, "golang.org/x/sys/unix.Renameat": true,
		"golang.org/x/sys/unix.Renameat2": true, "golang.org/x/sys/unix.Linkat": true,
		"syscall.Symlink": true, "syscall.Rename": true, "syscall.Link": true,
		mod + "/internal/instancefs.RenameBetween": true, mod + "/internal/instancefs.RenameBetweenNoReplace": true,
	}
}

// liveNames are the identifiers that name a route's live link or its
// directory.
var liveNames = map[string]bool{"LiveLink": true, "liveDir": true, "liveLink": true}

// writeDests are the primitive writers and which of their arguments is a
// destination: the path a link or file appears at.
func writeDests(mod string) map[string][]int {
	return map[string][]int{
		"os.Symlink": {1}, "os.Rename": {1}, "os.Link": {1},
		"golang.org/x/sys/unix.Symlinkat": {1, 2}, "golang.org/x/sys/unix.Renameat": {2, 3},
		"golang.org/x/sys/unix.Renameat2": {2, 3}, "golang.org/x/sys/unix.Linkat": {2, 3},
		"syscall.Symlink": {1}, "syscall.Rename": {1}, "syscall.Link": {1},
		mod + "/internal/instancefs.RenameBetween": {2, 3}, mod + "/internal/instancefs.RenameBetweenNoReplace": {2, 3},
	}
}

type guardFunc struct {
	where   string // rel:Name, the offence key
	key     string // pkg.Name, or pkg.*.Name for a method
	pkg     string
	imports map[string]string
	params  []string
	results []string // named results, for a bare return
	// pathResult: a result is a string or an *os.File, the only kinds a
	// path takes. Only such functions get return summaries: a struct a
	// helper returns is data, whatever one of its fields holds.
	pathResult bool
	body       *ast.BlockStmt
	paths      map[string]bool
	sum        *guardSummaries
}

// guardSummaries are what the module's functions do with paths, found to a
// fixpoint: which parameters reach a write destination (writers), which
// carry through to a result (passes), and which functions return a live
// link's path (returnsLive).
type guardSummaries struct {
	writers     map[string]map[int]bool
	passes      map[string]map[int]bool
	returnsLive map[string]bool
	types       map[string]typeDecl // the module's type declarations, for conversions
}

// callee resolves a call's function to the keys it may name.
func (g *guardFunc) callee(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return g.pkg + "." + f.Name
	case *ast.SelectorExpr:
		if id, ok := f.X.(*ast.Ident); ok {
			if p, ok := g.imports[id.Name]; ok {
				return p + "." + f.Sel.Name
			}
		}
		return g.pkg + ".*." + f.Sel.Name
	}
	return ""
}

// pathCalls carry a path through: what they return is a path (or an open
// file or descriptor) at or beside their arguments'.
func pathCalls(mod string) map[string]bool {
	return map[string]bool{
		"path/filepath.Join": true, "path/filepath.Dir": true, "path/filepath.Clean": true, "path/filepath.Abs": true,
		"path/filepath.FromSlash": true, "path/filepath.ToSlash": true, "path.Join": true, "path.Dir": true, "path.Clean": true,
		"fmt.Sprintf": true, "strings.TrimSuffix": true, "strings.TrimPrefix": true, "strings.Join": true, "strings.ReplaceAll": true,
		"os.Open": true, "os.OpenFile": true, "golang.org/x/sys/unix.Open": true, "golang.org/x/sys/unix.Openat": true,
		mod + "/internal/safefile.OpenDir": true, mod + "/internal/safefile.OpenFile": true,
	}
}

var conversions = map[string]bool{"string": true, "int": true, "uintptr": true, "uint32": true}

// tainted reports whether e is a path tainted by taint, or, with live, a
// live link's own path: a tainted or live name, a "live" path segment, or
// one of those carried through concatenation, a path call, a conversion,
// a field or index of one, or an open file's Fd. Data does not carry taint:
// a composite literal, or any other call (a hash of the file, its resolved
// target), is not a path at the live link.
func (g *guardFunc) tainted(e ast.Expr, taint map[string]bool, live bool) bool {
	switch x := e.(type) {
	case *ast.Ident:
		return taint[x.Name] || live && liveNames[x.Name]
	case *ast.BasicLit:
		if live && x.Kind == token.STRING {
			if s, err := strconv.Unquote(x.Value); err == nil {
				return s == "live" || strings.Contains(s, "/live/") || strings.HasSuffix(s, "/live")
			}
		}
	case *ast.ParenExpr:
		return g.tainted(x.X, taint, live)
	case *ast.StarExpr:
		return g.tainted(x.X, taint, live)
	case *ast.UnaryExpr:
		return g.tainted(x.X, taint, live)
	case *ast.BinaryExpr:
		return g.tainted(x.X, taint, live) || g.tainted(x.Y, taint, live)
	case *ast.IndexExpr:
		return g.tainted(x.X, taint, live)
	case *ast.SelectorExpr:
		// A field of a tainted value carries a parameter's taint (a path
		// in a struct a helper writes), but not a live link's: a value
		// holding one in a field is data, and its other fields are not
		// that path.
		if live {
			return liveNames[x.Sel.Name]
		}
		return g.tainted(x.X, taint, live)
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Fd" && g.tainted(sel.X, taint, live) {
			return true
		}
		c := g.callee(x)
		name := c[strings.LastIndex(c, ".")+1:]
		if live && liveNames[name] {
			return true
		}
		if live && g.sum.returnsLive[c] {
			return true
		}
		id, conv := x.Fun.(*ast.Ident)
		_, declared := g.sum.types[c] // a conversion to a module type: T(x) or pkg.T(x)
		for i, a := range x.Args {
			if (g.paths[c] || conv && conversions[id.Name] || declared || g.sum.passes[c][i]) && g.tainted(a, taint, live) {
				return true
			}
		}
	}
	return false
}

// spread grows taint through g's assignments until it stops growing: a
// local assigned from a tainted expression is tainted.
func (g *guardFunc) spread(taint map[string]bool, live bool) {
	mark := func(lhs []ast.Expr) bool {
		grew := false
		for _, l := range lhs {
			if id, ok := l.(*ast.Ident); ok && id.Name != "_" && !taint[id.Name] {
				taint[id.Name], grew = true, true
			}
		}
		return grew
	}
	for grew := true; grew; {
		grew = false
		ast.Inspect(g.body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for _, r := range x.Rhs {
					if g.tainted(r, taint, live) && mark(x.Lhs) {
						grew = true
					}
				}
			case *ast.ValueSpec:
				for _, v := range x.Values {
					if g.tainted(v, taint, live) {
						var lhs []ast.Expr
						for _, n := range x.Names {
							lhs = append(lhs, n)
						}
						if mark(lhs) {
							grew = true
						}
					}
				}
			case *ast.RangeStmt:
				if g.tainted(x.X, taint, live) && mark([]ast.Expr{x.Key, x.Value}) {
					grew = true
				}
			}
			return true
		})
	}
}

// returns reports whether a result of g is tainted by taint (and live):
// a return statement's value, or a named result at a bare return.
func (g *guardFunc) returns(taint map[string]bool, live bool) bool {
	hit := false
	ast.Inspect(g.body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			for _, r := range x.Results {
				hit = hit || g.tainted(r, taint, live)
			}
			if len(x.Results) == 0 {
				for _, r := range g.results {
					hit = hit || taint[r]
				}
			}
		}
		return !hit
	})
	return hit
}

// sinks calls hit for every argument of a call in g, tainted by taint (and
// live), that lands at a write destination: a primitive's, or a writer
// parameter of a module function in writers.
func (g *guardFunc) sinks(taint map[string]bool, live bool, prims map[string][]int, writers map[string]map[int]bool, sanctioned string, hit func(call string)) {
	ast.Inspect(g.body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		c := g.callee(call)
		if c == sanctioned {
			return true
		}
		var dests []int
		if d, ok := prims[c]; ok {
			dests = d
		}
		for i := range writers[c] {
			dests = append(dests, i)
		}
		for _, i := range dests {
			if i < len(call.Args) && g.tainted(call.Args[i], taint, live) {
				hit(c + " (argument " + strconv.Itoa(i+1) + ")")
				return true
			}
		}
		return true
	})
}

func repointOffences(mod string, files []guardFile) []repointOffence {
	prims := writeDests(mod)
	paths := pathCalls(mod)
	sanctioned := mod + "/internal/release.PointLive"
	sum := &guardSummaries{writers: map[string]map[int]bool{}, passes: map[string]map[int]bool{}, returnsLive: map[string]bool{}}
	writers := sum.writers
	var funcs []*guardFunc
	var out []repointOffence
	fileImports := func(f *ast.File) map[string]string {
		imports := map[string]string{}
		for _, im := range f.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			name := path.Base(p)
			if im.Name != nil {
				name = im.Name.Name
			}
			imports[name] = p
		}
		return imports
	}
	decls := map[string]typeDecl{}
	for _, gf := range files {
		imports := fileImports(gf.file)
		for _, d := range gf.file.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, sp := range gd.Specs {
					ts := sp.(*ast.TypeSpec)
					decls[gf.pkg+"."+ts.Name.Name] = typeDecl{expr: ts.Type, pkg: gf.pkg, imports: imports}
				}
			}
		}
	}
	sum.types = decls
	for _, gf := range files {
		out = append(out, bareSwapUses(mod, gf)...)
		imports := fileImports(gf.file)
		for _, decl := range gf.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			g := &guardFunc{pkg: gf.pkg, imports: imports, body: fn.Body, paths: paths, sum: sum}
			name := fn.Name.Name
			g.key = gf.pkg + "." + name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				name = recvName(fn.Recv.List[0].Type) + "." + fn.Name.Name
				g.key = gf.pkg + ".*." + fn.Name.Name
			}
			g.where = gf.rel + ":" + name
			for _, f := range fn.Type.Params.List {
				if len(f.Names) == 0 {
					g.params = append(g.params, "_")
				}
				for _, n := range f.Names {
					g.params = append(g.params, n.Name)
				}
			}
			if fn.Type.Results != nil {
				for _, f := range fn.Type.Results.List {
					g.pathResult = g.pathResult || pathType(f.Type, gf.pkg, imports, decls)
					for _, n := range f.Names {
						g.results = append(g.results, n.Name)
					}
				}
			}
			funcs = append(funcs, g)
		}
	}
	// The summaries, to a fixpoint across the module: a parameter that
	// reaches a write destination, a parameter that reaches a result, and a
	// result that is a live link's path, each through the others.
	set := func(m map[string]map[int]bool, k string, i int) bool {
		if m[k][i] {
			return false
		}
		if m[k] == nil {
			m[k] = map[int]bool{}
		}
		m[k][i] = true
		return true
	}
	for grew := true; grew; {
		grew = false
		for _, g := range funcs {
			if g.key == sanctioned {
				continue
			}
			for i, p := range g.params {
				if p == "_" {
					continue
				}
				taint := map[string]bool{p: true}
				g.spread(taint, false)
				reached := false
				g.sinks(taint, false, prims, writers, sanctioned, func(string) { reached = true })
				if reached && set(writers, g.key, i) {
					grew = true
				}
				if g.pathResult && g.returns(taint, false) && set(sum.passes, g.key, i) {
					grew = true
				}
			}
			if g.pathResult && !sum.returnsLive[g.key] {
				taint := map[string]bool{}
				g.spread(taint, true)
				if g.returns(taint, true) {
					sum.returnsLive[g.key], grew = true, true
				}
			}
		}
	}
	for _, g := range funcs {
		if strings.HasSuffix(g.where, "internal/release/versions.go:pointLive") {
			continue
		}
		taint := map[string]bool{}
		g.spread(taint, true)
		var via []string
		g.sinks(taint, true, prims, writers, sanctioned, func(c string) { via = append(via, c) })
		if len(via) > 0 {
			out = append(out, repointOffence{g.where, "puts a live-link path where " + strings.Join(via, ", ") + " writes; a live link moves only through release.PointLive"})
		}
	}
	return out
}

// typeDecl is a type declaration in the module: its type expression, and
// the package and imports it is read in.
type typeDecl struct {
	expr    ast.Expr
	pkg     string
	imports map[string]string
}

// typeKind is what a type expression is, as far as a path cares:
// "string" (string, or any alias or defined type over it), "file"
// (os.File), "pointer to file", or "" for anything else. Type names
// resolve through the module's declarations, aliases and defined types
// alike, and qualified names through the file's imports, so a spelling
// (type linkPath = string, fs "os" for *fs.File) changes nothing.
func typeKind(t ast.Expr, pkg string, imports map[string]string, decls map[string]typeDecl, depth int) string {
	if depth > 16 {
		return ""
	}
	switch x := t.(type) {
	case *ast.ParenExpr:
		return typeKind(x.X, pkg, imports, decls, depth+1)
	case *ast.Ident:
		if x.Name == "string" {
			return "string"
		}
		if d, ok := decls[pkg+"."+x.Name]; ok {
			return typeKind(d.expr, d.pkg, d.imports, decls, depth+1)
		}
	case *ast.SelectorExpr:
		id, ok := x.X.(*ast.Ident)
		if !ok {
			return ""
		}
		p := imports[id.Name]
		if p == "os" && x.Sel.Name == "File" {
			return "file"
		}
		if d, ok := decls[p+"."+x.Sel.Name]; ok {
			return typeKind(d.expr, d.pkg, d.imports, decls, depth+1)
		}
	case *ast.StarExpr:
		if typeKind(x.X, pkg, imports, decls, depth+1) == "file" {
			return "pointer to file"
		}
	}
	return ""
}

// pathType reports whether t is a type a path takes: a string or an
// *os.File, however spelt.
func pathType(t ast.Expr, pkg string, imports map[string]string, decls map[string]typeDecl) bool {
	k := typeKind(t, pkg, imports, decls, 0)
	return k == "string" || k == "pointer to file"
}

// bareSwapUses is the first rule, over the whole file: in package release,
// every occurrence of the identifier pointLive outside PointLive's body and
// pointLive's own name (a call, a function value, a package-level alias, a
// method value), and anywhere, a go:linkname directive naming it. An
// unexported function is reachable from its own package only by its
// identifier and from another only by go:linkname, so this is all of them.
func bareSwapUses(mod string, gf guardFile) []repointOffence {
	var out []repointOffence
	for _, cg := range gf.file.Comments {
		for _, c := range cg.List {
			if strings.HasPrefix(c.Text, "//go:linkname") && strings.Contains(c.Text, "pointLive") {
				out = append(out, repointOffence{gf.rel + ":go:linkname", "links to pointLive, the swap without the console floor"})
			}
		}
	}
	if gf.pkg != mod+"/internal/release" {
		return out
	}
	for _, decl := range gf.file.Decls {
		var skip ast.Node
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
			switch fn.Name.Name {
			case "PointLive":
				skip = fn.Body
			case "pointLive":
				skip = fn.Name
			}
		}
		found := false
		ast.Inspect(decl, func(n ast.Node) bool {
			if n == nil || n == skip {
				return false
			}
			if id, ok := n.(*ast.Ident); ok && id.Name == "pointLive" {
				found = true
			}
			return !found
		})
		if found {
			out = append(out, repointOffence{gf.rel + ":" + declName(decl), "uses pointLive, the swap without the console floor; call PointLive"})
		}
	}
	return out
}

func declName(d ast.Decl) string {
	switch x := d.(type) {
	case *ast.FuncDecl:
		if x.Recv != nil && len(x.Recv.List) == 1 {
			return recvName(x.Recv.List[0].Type) + "." + x.Name.Name
		}
		return x.Name.Name
	case *ast.GenDecl:
		for _, sp := range x.Specs {
			switch v := sp.(type) {
			case *ast.ValueSpec:
				return v.Names[0].Name
			case *ast.TypeSpec:
				return v.Name.Name
			}
		}
	}
	return "?"
}

func recvName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return recvName(x.X)
	case *ast.Ident:
		return x.Name
	case *ast.IndexExpr:
		return recvName(x.X)
	case *ast.IndexListExpr:
		return recvName(x.X)
	}
	return "?"
}

// The guard sees what it is meant to, in files it has never seen: a second
// writer of the live link written inline, through a local, through an
// aliased "os", through its directory's descriptor, through a helper in the
// same package, through a method, and through a helper in another package;
// through a helper that returns the path, a named result or a helper the
// path passes through (Astra phase 2 round 2, finding 2); and a use of the
// bare swap, including a package-level alias and a go:linkname; and a
// helper whose result type is an alias of string, a type defined over it,
// or an *os.File spelt through an aliased import (Astra round 3). It leaves
// alone PointLive's own callers, writers that name no live link, and data
// derived from one (round 1, finding 2).
func TestRepointGuardCatchesASecondDoor(t *testing.T) {
	const mod = "example.com/m"
	parse := func(rel, src string) guardFile {
		t.Helper()
		f, err := parser.ParseFile(token.NewFileSet(), rel, src, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		return guardFile{rel: rel, pkg: mod + "/" + path.Dir(rel), file: f}
	}
	files := []guardFile{
		parse("internal/host/x.go", `package host

import (
	fs "os"
	"os"
	"path/filepath"

	"example.com/m/internal/linkutil"
	"example.com/m/internal/release"
	"golang.org/x/sys/unix"
)

func viaVariable(opt, host, target string) error {
	link := release.LiveLink(opt, host)
	tmp := link + ".tmp"
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, link)
}

func viaDirFD(opt, host, target string) error {
	parent, err := os.Open(filepath.Dir(release.LiveLink(opt, host)))
	if err != nil {
		return err
	}
	return unix.Symlinkat(target, int(parent.Fd()), host)
}

func dataOnly(opt, host string) error {
	row := map[string]any{"live": true}
	_ = row
	sum := hash(release.LiveLink(opt, host))
	return os.Rename("/tmp/a", "/tmp/"+sum)
}

func hash(string) string { return "" }

func destination(opt, host string) string {
	return release.LiveLink(opt, host)
}

func viaReturnedPath(opt, host, target string) error {
	return os.Symlink(target, destination(opt, host))
}

func named(opt, host string) (p string) {
	p = release.LiveLink(opt, host)
	return
}

func viaNamedResult(opt, host, target string) error {
	return os.Rename(target, named(opt, host))
}

func beside(dir, name string) string { return dir + "/" + name }

type linkPath = string

type definedPath string

func aliasDestination(opt, host string) linkPath { return release.LiveLink(opt, host) }

func viaAliasReturn(opt, host, target string) error {
	return os.Rename(target, aliasDestination(opt, host))
}

func definedDestination(opt, host string) definedPath { return definedPath(release.LiveLink(opt, host)) }

func viaDefinedReturn(opt, host, target string) error {
	return os.Rename(target, string(definedDestination(opt, host)))
}

func openLiveDir(opt, host string) *fs.File {
	f, _ := fs.Open(filepath.Dir(release.LiveLink(opt, host)))
	return f
}

func viaAliasedFileReturn(opt, host, target string) error {
	d := openLiveDir(opt, host)
	return unix.Symlinkat(target, int(d.Fd()), host)
}

func viaPassThrough(opt, host, target string) error {
	return os.Rename(target, beside(filepath.Dir(release.LiveLink(opt, host)), host))
}

//go:linkname sneakySwap example.com/m/internal/release.pointLive
func sneakySwap(opt, host string) error

func inline(opt, host, target string) error {
	return os.Symlink(target, release.LiveLink(opt, host))
}

func literal(opt, host, target string) error {
	return os.Rename(target, opt+"/live/"+host)
}

func aliased(opt, host, target string) error {
	return fs.Symlink(target, release.LiveLink(opt, host))
}

func viaHelper(opt, host, target string) error {
	return swap(target, release.LiveLink(opt, host))
}

func swap(target, link string) error {
	tmp := link + ".tmp"
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, link)
}

type swapper struct{}

func (swapper) put(target, link string) error { return swap(target, link) }

func viaMethod(opt, host, target string) error {
	return swapper{}.put(target, release.LiveLink(opt, host))
}

func viaOtherPackage(opt, host, target string) error {
	return linkutil.Replace(target, release.LiveLink(opt, host))
}

func sanctioned(opt, host string) error {
	link := release.LiveLink(opt, host)
	_ = link
	return release.PointLive(nil, nil, opt, host, "a", "v", "app")
}

func harmless(a, b string) error { return os.Rename(a, b) }
`),
		parse("internal/linkutil/l.go", `package linkutil

import "golang.org/x/sys/unix"

func Replace(target, link string) error { return unix.Renameat(0, target, 0, link) }
`),
		parse("internal/release/versions.go", `package release

import "os"

func LiveLink(opt, host string) string { return opt + "/live/" + host }
func PointLive(_, _ any, opt, host, acct, ver, app string) error { return pointLive(opt, host) }
func pointLive(opt, host string) error { return os.Symlink("x", LiveLink(opt, host)) }
func other(opt, host string) error { return pointLive(opt, host) }

var repoint = pointLive

func viaAlias(opt, host string) error { return repoint(opt, host) }
`),
	}
	var got []string
	for _, o := range repointOffences(mod, files) {
		got = append(got, o.key)
	}
	sort.Strings(got)
	want := []string{
		"internal/host/x.go:aliased", "internal/host/x.go:go:linkname", "internal/host/x.go:inline", "internal/host/x.go:literal",
		"internal/host/x.go:viaAliasReturn", "internal/host/x.go:viaAliasedFileReturn", "internal/host/x.go:viaDefinedReturn",
		"internal/host/x.go:viaDirFD", "internal/host/x.go:viaHelper", "internal/host/x.go:viaMethod",
		"internal/host/x.go:viaNamedResult", "internal/host/x.go:viaOtherPackage", "internal/host/x.go:viaPassThrough",
		"internal/host/x.go:viaReturnedPath", "internal/host/x.go:viaVariable",
		"internal/release/versions.go:other", "internal/release/versions.go:repoint",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("offences =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}
