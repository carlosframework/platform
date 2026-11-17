// Package codehealth is the code-health ratchet (Go code health plan,
// docs/superpowers/plans/2026-11-16-go-code-health.md, Part 2). It scans
// the tree with type information, counts a fixed set of offences, and
// compares them with the record in .amadan/code-health.tsv, which may only
// go down.
//
// The package is test-only, so nothing links it and it is outside the
// census. This file is the scanner; record_test.go reads and writes the
// record; codehealth_test.go holds the gate and the two commands
// (make code-health-record, and the CI step that compares the record with
// the merge base's).
package codehealth

import (
	"fmt"
	"go/ast"
	"go/scanner"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/packages"
)

// A metric is one thing the ratchet counts.
type metric struct {
	name string
	// total: one number for the whole tree, not one per site.
	total bool
	// lines: the count is a length, so the same site seen twice (one
	// function built under two tags) is its longer copy, not the sum.
	lines bool
	what  string
}

// metrics is every metric, in the order the record lists them.
var metrics = []metric{
	{name: "fatal", what: "log.Fatal*, (*log.Logger).Fatal* and os.Exit in the root package's production files"},
	{name: "sleep", what: "time.Sleep in test files"},
	{name: "db-no-context", what: "database calls with no context (dbOpWithoutContext) in production files"},
	{name: "host-context", what: "context.Background and context.TODO in internal/host production files"},
	{name: "func-lines", lines: true, what: "functions over 300 code lines (blank and comment-only lines not counted)"},
	{name: "file-lines", lines: true, what: "files over 3,000 code lines, counted the same way"},
	{name: "release-importers", total: true, what: "packages whose production files import internal/release"},
}

func metricNamed(name string) (metric, bool) {
	for _, m := range metrics {
		if m.name == name {
			return m, true
		}
	}
	return metric{}, false
}

// A siteKey is a site's identity: the package it is in (its directory
// from the repo root, "_test" appended for an external test package), the
// enclosing function (or, for file-lines, the file) and the callee. None
// of the three holds a space or a colon, which is what lets
// "package function callee" name a site in MOVE.
type siteKey struct {
	metric, pkg, fn, callee string
}

func (k siteKey) String() string { return k.pkg + " " + k.fn + " " + k.callee }

// The line limits. A site is a function or file longer than these, in
// code lines.
type limits struct{ fn, file int }

var treeLimits = limits{fn: 300, file: 3000}

// The configurations: GOOS=linux on both architectures the fleet runs,
// each with no tags (what production builds) and with the gate's tags, so a
// `!rootrunner` production file, the rootrunner tests and a file built for
// one architecture are all seen. A site seen in several is counted once.
// The second tag is spelled in two halves: TestCutoverWitnessControlsAreTagged
// allows its full name only in the files that build with it.
var (
	goarches = []string{"amd64", "arm64"}
	tagSets  = [][]string{nil, {"rootrunner", "carlos_cutover" + "_witness"}}
)

// loadsAtOnce bounds how many loads hold their packages in memory at once.
const loadsAtOnce = 4

// A tree is what one scan covers: modules (directories holding a go.mod,
// relative to root) and the limits for the line metrics.
type tree struct {
	root    string
	modules []string
	limits  limits
}

// A scanResult is the scan's answer.
type scanResult struct {
	counts map[siteKey]int
	// physical is the physical length of each line-metric site, printed as
	// a report and never compared.
	physical map[siteKey]int
	// skipped names each file the scan did not read and why: built only for
	// other systems or tags, or generated.
	skipped map[string]string
	// importers lists the packages counted by release-importers.
	importers []string
}

// scanTree loads every module under every configuration and counts.
func scanTree(tr tree) (*scanResult, error) {
	sqlSigs, err := loadSQLSignatures(tr.root)
	if err != nil {
		return nil, err
	}
	s := &scanState{
		tree:      tr,
		sqlSigs:   sqlSigs,
		result:    &scanResult{counts: map[siteKey]int{}, physical: map[siteKey]int{}, skipped: map[string]string{}},
		seen:      map[string]bool{},
		importers: map[string]bool{},
		scanned:   map[string]bool{},
		ignored:   map[string]bool{},
	}
	// Loads run side by side, loadsAtOnce at a time; each is counted as it
	// finishes, under mu, and then let go.
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
		sem  = make(chan struct{}, loadsAtOnce)
	)
	for _, mod := range tr.modules {
		for _, arch := range goarches {
			for _, tags := range tagSets {
				wg.Go(func() {
					sem <- struct{}{}
					defer func() { <-sem }()
					pkgs, err := load(filepath.Join(tr.root, mod), arch, tags)
					mu.Lock()
					defer mu.Unlock()
					if err != nil {
						errs = append(errs, fmt.Errorf("loading %s for linux/%s with tags %v: %w", mod, arch, tags, err))
						return
					}
					modPath := ""
					for _, p := range pkgs {
						if p.Module != nil && p.Module.Main {
							modPath = p.Module.Path
							break
						}
					}
					for _, p := range pkgs {
						s.pkg(p, modPath)
					}
				})
			}
		}
	}
	wg.Wait()
	if len(errs) > 0 {
		return nil, errs[0]
	}
	s.finish()
	return s.result, nil
}

// load is one go/packages load: tests included, with types, for linux/arch.
func load(dir, arch string, tags []string) ([]*packages.Package, error) {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes |
			packages.NeedTypesInfo | packages.NeedImports | packages.NeedModule,
		Dir:   dir,
		Tests: true,
		Env:   append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0", "GOWORK=off"),
	}
	if len(tags) > 0 {
		cfg.BuildFlags = []string{"-tags=" + strings.Join(tags, ",")}
	}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		return nil, err
	}
	var errs []string
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		for _, e := range p.Errors {
			errs = append(errs, e.Error())
		}
	})
	if len(errs) > 0 {
		return nil, fmt.Errorf("%d package errors, first: %s", len(errs), errs[0])
	}
	return pkgs, nil
}

// dbOps are the database calls the classifier knows, each with the
// context-taking call that replaces it.
var dbOps = map[string]string{
	"Query":    "QueryContext",
	"QueryRow": "QueryRowContext",
	"Exec":     "ExecContext",
	"Prepare":  "PrepareContext",
	"Begin":    "BeginTx",
}

// loadSQLSignatures reads database/sql's own DB, Tx, Conn and Stmt and
// returns, for each name in dbOps, the signatures those types give it.
func loadSQLSignatures(root string) (map[string][]string, error) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedTypes, Dir: root,
		Env: append(os.Environ(), "GOOS=linux", "CGO_ENABLED=0", "GOWORK=off")}
	pkgs, err := packages.Load(cfg, "database/sql")
	if err != nil {
		return nil, err
	}
	if len(pkgs) != 1 || pkgs[0].Types == nil || len(pkgs[0].Errors) > 0 {
		return nil, fmt.Errorf("could not load database/sql: %v", pkgs)
	}
	sigs := map[string][]string{}
	for _, typ := range []string{"DB", "Tx", "Conn", "Stmt"} {
		obj := pkgs[0].Types.Scope().Lookup(typ)
		if obj == nil {
			return nil, fmt.Errorf("database/sql has no %s", typ)
		}
		mset := types.NewMethodSet(types.NewPointer(obj.Type()))
		for i := range mset.Len() {
			fn := mset.At(i).Obj().(*types.Func)
			if _, ok := dbOps[fn.Name()]; ok {
				sig := signatureString(fn.Signature())
				if !slices.Contains(sigs[fn.Name()], sig) {
					sigs[fn.Name()] = append(sigs[fn.Name()], sig)
				}
			}
		}
	}
	if len(sigs) != len(dbOps) {
		return nil, fmt.Errorf("database/sql gave signatures for %d of the %d calls", len(sigs), len(dbOps))
	}
	return sigs, nil
}

// dbOpWithoutContext is the database classifier, and the only place its
// rule lives. A call is a database operation without a context when its
// callee is a method named in dbOps whose signature is identical to a
// database/sql DB, Tx, Conn or Stmt method of that name. That covers
// those types' own methods and any other type or interface with the same
// method (console's sqlQueryer.QueryRow and sqlHandle.Begin), wherever it
// lives, without a list of receivers. If a form turns up that this
// misses, change it here, with a fixture.
func dbOpWithoutContext(fn *types.Func, sqlSigs map[string][]string) bool {
	refs := sqlSigs[fn.Name()]
	if len(refs) == 0 || fn.Signature().Recv() == nil {
		return false
	}
	return slices.Contains(refs, signatureString(fn.Signature()))
}

// signatureString writes a signature's parameter and result types, with
// full package paths and without names or receiver, so two signatures
// compare equal as text. Type spelling does not matter (typeString).
func signatureString(sig *types.Signature) string {
	var b strings.Builder
	tuple := func(t *types.Tuple, variadic bool) {
		for i := range t.Len() {
			if i > 0 {
				b.WriteString(", ")
			}
			typ := t.At(i).Type()
			if variadic && i == t.Len()-1 {
				b.WriteString("...")
				typ = typ.(*types.Slice).Elem()
			}
			b.WriteString(typeString(typ))
		}
	}
	b.WriteString("(")
	tuple(sig.Params(), sig.Variadic())
	b.WriteString(") (")
	tuple(sig.Results(), false)
	b.WriteString(")")
	return b.String()
}

// typeString writes a type by identity, not spelling: aliases are resolved
// at every depth (*Row for `type Row = sql.Row` is *database/sql.Row), a
// named type is its package path and name, byte and rune are uint8 and
// int32, and the empty interface is any.
func typeString(t types.Type) string {
	switch t := t.(type) {
	case *types.Alias:
		return typeString(types.Unalias(t))
	case *types.Basic:
		return types.Typ[t.Kind()].Name()
	case *types.Pointer:
		return "*" + typeString(t.Elem())
	case *types.Slice:
		return "[]" + typeString(t.Elem())
	case *types.Array:
		return fmt.Sprintf("[%d]%s", t.Len(), typeString(t.Elem()))
	case *types.Map:
		return "map[" + typeString(t.Key()) + "]" + typeString(t.Elem())
	case *types.Chan:
		return [...]string{"chan ", "chan<- ", "<-chan "}[t.Dir()] + typeString(t.Elem())
	case *types.Signature:
		return "func" + signatureString(t)
	case *types.Named:
		s := t.Obj().Name()
		if pkg := t.Obj().Pkg(); pkg != nil {
			s = pkg.Path() + "." + s
		}
		if args := t.TypeArgs(); args.Len() > 0 {
			var parts []string
			for i := range args.Len() {
				parts = append(parts, typeString(args.At(i)))
			}
			s += "[" + strings.Join(parts, ", ") + "]"
		}
		return s
	case *types.Interface:
		if t.Empty() {
			return "any"
		}
	}
	// Structs, non-empty interfaces and type parameters: no database/sql
	// signature holds one.
	return types.TypeString(t, nil)
}

// scanState is one scan in progress.
type scanState struct {
	tree    tree
	sqlSigs map[string][]string
	result  *scanResult
	// seen holds each occurrence already counted (metric, file, offset), so
	// a file read in several configurations, or in a package and its test
	// variant, counts once.
	seen      map[string]bool
	importers map[string]bool
	scanned   map[string]bool // files read
	ignored   map[string]bool // files a load left out
}

// add counts one occurrence. For a line metric n is the length.
func (s *scanState) add(m string, file string, offset int, key siteKey, n, physical int) {
	id := fmt.Sprintf("%s\x00%s\x00%d", m, file, offset)
	if s.seen[id] {
		return
	}
	s.seen[id] = true
	mt, _ := metricNamed(m)
	if mt.lines {
		// The same function under two tags is two declarations with one
		// identity: keep the longer.
		if n > s.result.counts[key] {
			s.result.counts[key] = n
			s.result.physical[key] = physical
		}
		return
	}
	s.result.counts[key] += n
}

// pkg scans one loaded package.
func (s *scanState) pkg(p *packages.Package, modPath string) {
	for _, f := range p.IgnoredFiles {
		s.ignored[f] = true
	}
	if p.Name == "main" && strings.HasSuffix(p.ID, ".test") {
		return // the generated test main
	}
	dir, err := filepath.Rel(s.tree.root, p.Dir)
	if err != nil || strings.HasPrefix(dir, "..") {
		return
	}
	dir = filepath.ToSlash(dir)
	name := dir
	if strings.HasSuffix(p.Name, "_test") {
		name = dir + "_test"
	}
	for _, f := range p.Syntax {
		file := p.Fset.File(f.Pos()).Name()
		rel, err := filepath.Rel(s.tree.root, file)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue // generated by the go command, outside the tree
		}
		rel = filepath.ToSlash(rel)
		if slices.Contains(strings.Split(rel, "/"), "testdata") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		if ast.IsGenerated(f) {
			s.result.skipped[rel] = "generated"
			continue
		}
		s.scanned[file] = true
		s.file(p, f, file, rel, src, dir, name, modPath)
	}
}

// file scans one file of package p.
func (s *scanState) file(p *packages.Package, f *ast.File, file, rel string, src []byte, dir, pkgName, modPath string) {
	test := strings.HasSuffix(file, "_test.go")
	fset := p.Fset
	code := codeLines(src)
	count := func(from, to int) int {
		n := 0
		for l := from; l <= to; l++ {
			if code[l] {
				n++
			}
		}
		return n
	}
	tf := fset.File(f.Pos())

	if n := len(code); n > s.tree.limits.file {
		s.add("file-lines", file, 0, siteKey{"file-lines", dir, filepath.Base(file), "-"}, n, tf.LineCount())
	}

	if !test && modPath != "" {
		for _, imp := range f.Imports {
			if strings.Trim(imp.Path.Value, "\"`") == modPath+"/internal/release" {
				s.importers[pkgName] = true
			}
		}
	}

	// measure records a function, declared or literal, over the limit.
	measure := func(node ast.Node, name string) {
		from, to := fset.Position(node.Pos()).Line, fset.Position(node.End()).Line
		if n := count(from, to); n > s.tree.limits.fn {
			s.add("func-lines", file, tf.Offset(node.Pos()), siteKey{"func-lines", pkgName, name, "-"}, n, to-from+1)
		}
	}
	for _, decl := range f.Decls {
		fn := "package-level"
		switch d := decl.(type) {
		case *ast.FuncDecl:
			fn = funcName(d)
			measure(d, fn)
			for lit, name := range funcLitNames(d, fn) {
				measure(lit, name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok && len(vs.Names) > 0 {
					for lit, name := range funcLitNames(vs, vs.Names[0].Name) {
						measure(lit, name)
					}
				}
			}
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			obj, ok := p.TypesInfo.Uses[id].(*types.Func)
			if !ok || obj.Pkg() == nil {
				return true
			}
			obj = obj.Origin()
			for _, m := range s.offences(obj, test, dir) {
				s.add(m, file, tf.Offset(id.Pos()), siteKey{m, pkgName, fn, calleeName(obj)}, 1, 0)
			}
			return true
		})
	}
}

// offences names the metrics a use of fn counts towards, in a file of the
// package in dir.
func (s *scanState) offences(fn *types.Func, test bool, dir string) []string {
	path, name := fn.Pkg().Path(), fn.Name()
	recv := fn.Signature().Recv()
	var out []string
	if !test && dir == "." {
		switch {
		case path == "log" && strings.HasPrefix(name, "Fatal"),
			path == "os" && name == "Exit" && recv == nil:
			out = append(out, "fatal")
		}
	}
	if test && path == "time" && name == "Sleep" {
		out = append(out, "sleep")
	}
	if !test && (dir == "internal/host" || strings.HasPrefix(dir, "internal/host/")) &&
		path == "context" && (name == "Background" || name == "TODO") {
		out = append(out, "host-context")
	}
	if !test && dbOpWithoutContext(fn, s.sqlSigs) {
		out = append(out, "db-no-context")
	}
	return out
}

// finish adds the totals and the list of files no configuration read.
func (s *scanState) finish() {
	if n := len(s.importers); n > 0 {
		s.result.counts[siteKey{"release-importers", "internal/release", "-", "-"}] = n
	}
	for imp := range s.importers {
		s.result.importers = append(s.result.importers, imp)
	}
	slices.Sort(s.result.importers)
	for file := range s.ignored {
		if s.scanned[file] {
			continue
		}
		rel, err := filepath.Rel(s.tree.root, file)
		if err != nil {
			continue
		}
		s.result.skipped[filepath.ToSlash(rel)] = "built only for other systems or tags"
	}
}

// funcName is a declaration's name as the record writes it: F, T.M or
// (*T).M, type parameters left out.
func funcName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	typ := fd.Recv.List[0].Type
	ptr := false
	if star, ok := typ.(*ast.StarExpr); ok {
		typ, ptr = star.X, true
	}
	switch t := typ.(type) {
	case *ast.IndexExpr:
		typ = t.X
	case *ast.IndexListExpr:
		typ = t.X
	}
	recv := "?"
	if id, ok := typ.(*ast.Ident); ok {
		recv = id.Name
	}
	if ptr {
		return "(*" + recv + ")." + fd.Name.Name
	}
	return recv + "." + fd.Name.Name
}

// calleeName is a function's name as the record writes it: pkg.F,
// pkg.T.M or (*pkg.T).M, with the package's name rather than its path.
func calleeName(fn *types.Func) string {
	recv := fn.Signature().Recv()
	if recv == nil {
		return fn.Pkg().Name() + "." + fn.Name()
	}
	typ, ptr := recv.Type(), false
	if pt, ok := typ.(*types.Pointer); ok {
		typ, ptr = pt.Elem(), true
	}
	name := "interface"
	if n, ok := types.Unalias(typ).(*types.Named); ok && n.Obj().Pkg() != nil {
		name = n.Obj().Pkg().Name() + "." + n.Obj().Name()
	}
	if ptr {
		return "(*" + name + ")." + fn.Name()
	}
	return name + "." + fn.Name()
}

// codeLines returns the set of lines (1-based) in src that hold code: at
// least one token that is not a comment. A token spanning lines (a raw
// string) marks each of them.
func codeLines(src []byte) map[int]bool {
	fset := token.NewFileSet()
	tf := fset.AddFile("", -1, len(src))
	var sc scanner.Scanner
	sc.Init(tf, src, nil, 0) // comments are skipped
	lines := map[int]bool{}
	for {
		pos, tok, lit := sc.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.SEMICOLON && lit == "\n" {
			continue // inserted at a line end: that line has code already
		}
		line := tf.Line(pos)
		for i := 0; i <= strings.Count(lit, "\n"); i++ {
			lines[line+i] = true
		}
	}
	return lines
}

// funcLitNames names the function literals in root (a function declaration
// or a package-level var spec, whose name is base) for func-lines. A
// literal assigned to a variable is named by it: "run" for a package-level
// `var run = func() {...}`, "F.helper" for `helper := func() {...}` in F.
// Any other literal is base and its place among them: "F.func1", or
// "table.func1" for a callback in a var's initializer.
func funcLitNames(root ast.Node, base string) map[*ast.FuncLit]string {
	assigned := map[*ast.FuncLit]string{}
	ast.Inspect(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) == len(n.Rhs) {
				for i, r := range n.Rhs {
					lit, ok := r.(*ast.FuncLit)
					if id, isID := n.Lhs[i].(*ast.Ident); ok && isID && id.Name != "_" {
						assigned[lit] = base + "." + id.Name
					}
				}
			}
		case *ast.ValueSpec:
			for i, v := range n.Values {
				if lit, ok := v.(*ast.FuncLit); ok && i < len(n.Names) && n.Names[i].Name != "_" {
					if n == root {
						assigned[lit] = n.Names[i].Name
					} else {
						assigned[lit] = base + "." + n.Names[i].Name
					}
				}
			}
		}
		return true
	})
	names := map[*ast.FuncLit]string{}
	ordinal := 0
	ast.Inspect(root, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			if name, ok := assigned[lit]; ok {
				names[lit] = name
			} else {
				ordinal++
				names[lit] = fmt.Sprintf("%s.func%d", base, ordinal)
			}
		}
		return true
	})
	return names
}
