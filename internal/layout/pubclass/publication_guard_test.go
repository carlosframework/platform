package pubclass

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/cfg"
	"golang.org/x/tools/go/packages"
)

const publicationModule = "github.com/carlosframework/platform"
const publicationHostfiles = publicationModule + "/internal/hostfiles"
const publicationClassifier = publicationModule + "/internal/layout/pubclass"
const publicationFixturePrefix = "zz_publication_guard_fixture_"

type publicationUnit struct {
	pkg   *packages.Package
	name  string
	node  ast.Node
	body  *ast.BlockStmt
	graph *cfg.CFG
}

type publicationBinding struct {
	unit       *publicationUnit
	node       ast.Node
	expr       ast.Expr
	definition bool
}

type publicationTarget struct {
	identity string
	kind     string
	offset   int
}

type publicationProblem struct {
	file, function, rule string
	line                 int
}

func (p publicationProblem) String() string {
	return fmt.Sprintf("%s:%d: %s: %s", p.file, p.line, p.function, p.rule)
}

type publicationGuard struct {
	units       []*publicationUnit
	writes      map[types.Object][]publicationBinding
	parameters  map[types.Object]bool
	locals      map[types.Object]*publicationUnit
	aliases     map[types.Object]map[publicationTarget]bool
	publishers  []*types.Pointer
	bound       map[ast.Expr]bool
	fieldWrites map[types.Object]bool
	problems    []publicationProblem
}

func publicationObject(info *types.Info, e ast.Expr) types.Object {
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		return info.ObjectOf(e)
	case *ast.SelectorExpr:
		return info.ObjectOf(e.Sel)
	}
	return nil
}

func publicationNamed(t types.Type, pkg, name string) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkg && n.Obj().Name() == name
}

func publicationFunction(info *types.Info, e ast.Expr, pkg, name string) bool {
	fn, ok := publicationObject(info, e).(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == pkg && fn.Name() == name
}

func publicationFunctionType(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Signature)
	return ok
}

func (g *publicationGuard) direct(u *publicationUnit, e ast.Expr) (publicationTarget, bool) {
	info := u.pkg.TypesInfo
	fn, ok := publicationObject(info, e).(*types.Func)
	if !ok || fn.Pkg() == nil {
		return publicationTarget{}, false
	}
	sig := fn.Type().(*types.Signature)
	name := fn.Name()
	identity := ""
	if sig.Recv() == nil {
		if fn.Pkg().Path() != publicationHostfiles {
			return publicationTarget{}, false
		}
		switch name {
		case "SyncDir", "SyncDirAt", "Seed", "Publish", "Run", "NewFromCopy", "CopyManifest", "Open", "OpenAt", "OpenBaseline", "OpenForSeed", "OpenAtForSeed", "ManifestKey":
			identity = name
		default:
			return publicationTarget{}, false
		}
	} else {
		switch name {
		case "Stage", "StagePlatform", "StageSealed":
		default:
			return publicationTarget{}, false
		}
		recv := sig.Recv().Type()
		if publicationNamed(recv, publicationHostfiles, "Publisher") {
			identity = "Publisher." + name
		} else if publicationNamed(recv, publicationHostfiles, "Prepared") && name != "StageSealed" {
			identity = "Prepared." + name
		} else {
			iface, ok := recv.Underlying().(*types.Interface)
			if !ok {
				return publicationTarget{}, false
			}
			for _, p := range g.publishers {
				if types.Implements(p, iface) {
					n := p.Elem().(*types.Named)
					identity = n.Obj().Name() + "." + name
					break
				}
			}
			if identity == "" {
				return publicationTarget{}, false
			}
		}
	}
	offset := 0
	if sel, ok := ast.Unparen(e).(*ast.SelectorExpr); ok {
		if selection := info.Selections[sel]; selection != nil && selection.Kind() == types.MethodExpr {
			offset = 1
		}
	}
	return publicationTarget{identity: identity, kind: name, offset: offset}, true
}

func (g *publicationGuard) targets(u *publicationUnit, e ast.Expr) map[publicationTarget]bool {
	if p, ok := g.direct(u, e); ok {
		return map[publicationTarget]bool{p: true}
	}
	return g.aliases[publicationObject(u.pkg.TypesInfo, e)]
}

func (g *publicationGuard) write(u *publicationUnit, n ast.Node, lhs, rhs ast.Expr, definition bool) {
	obj := publicationObject(u.pkg.TypesInfo, lhs)
	if obj == nil || obj.Name() == "_" {
		return
	}
	if _, ok := obj.(*types.Var); !ok {
		return
	}
	g.writes[obj] = append(g.writes[obj], publicationBinding{u, n, rhs, definition})
	if publicationFunctionType(obj.Type()) {
		g.bound[lhs] = true
		if rhs != nil {
			g.bound[rhs] = true
		}
	}
	if definition && u.body != nil {
		g.locals[obj] = u
	}
}

func (g *publicationGuard) parameter(u *publicationUnit, fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		for _, id := range field.Names {
			g.write(u, id, id, nil, true)
			g.parameters[u.pkg.TypesInfo.ObjectOf(id)] = true
		}
	}
}

func publicationStruct(t types.Type) *types.Struct {
	if t == nil {
		return nil
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	s, _ := t.Underlying().(*types.Struct)
	return s
}

func (g *publicationGuard) composite(u *publicationUnit, c *ast.CompositeLit) {
	s := publicationStruct(u.pkg.TypesInfo.TypeOf(c))
	if s == nil {
		return
	}
	fields := map[types.Object]ast.Expr{}
	for i, e := range c.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			fields[publicationObject(u.pkg.TypesInfo, kv.Key)] = kv.Value
		} else if i < s.NumFields() {
			fields[s.Field(i)] = e
		}
	}
	for i := 0; i < s.NumFields(); i++ {
		field := s.Field(i)
		if publicationFunctionType(field.Type()) {
			g.writes[field] = append(g.writes[field], publicationBinding{unit: u, node: c, expr: fields[field]})
			if fields[field] != nil {
				g.bound[fields[field]] = true
			}
		}
	}
	if publicationNamed(u.pkg.TypesInfo.TypeOf(c), publicationHostfiles, "PlatformRelay") {
		for i := 0; i < s.NumFields(); i++ {
			if s.Field(i).Name() == "Name" && !publicationPlatformName(u.pkg.TypesInfo, fields[s.Field(i)]) {
				g.problem(u, c, "StagePlatform: PlatformRelay.Name is not WakeItem or AdoptionItem")
			}
		}
	}
}

func (g *publicationGuard) zeroFields(u *publicationUnit, n ast.Node, t types.Type) {
	if _, ok := t.(*types.Pointer); ok {
		return
	}
	if publicationNamed(t, publicationHostfiles, "PlatformRelay") {
		g.problem(u, n, "StagePlatform: zero PlatformRelay has no approved Name")
	}
	s := publicationStruct(t)
	if s == nil {
		return
	}
	for i := 0; i < s.NumFields(); i++ {
		field := s.Field(i)
		if publicationFunctionType(field.Type()) {
			g.writes[field] = append(g.writes[field], publicationBinding{unit: u, node: n})
		}
	}
}

// Scan whole declarations, including anonymous structs in signatures.
func (g *publicationGuard) embeddings(u *publicationUnit, decl ast.Node) {
	ast.Inspect(decl, func(n ast.Node) bool {
		st, ok := n.(*ast.StructType)
		if !ok {
			return true
		}
		for _, field := range st.Fields.List {
			if len(field.Names) != 0 {
				continue
			}
			ptr, ok := types.Unalias(u.pkg.TypesInfo.TypeOf(field.Type)).(*types.Pointer)
			if ok && (publicationNamed(ptr.Elem(), publicationHostfiles, "Publisher") || publicationNamed(ptr.Elem(), publicationHostfiles, "Prepared")) {
				g.problem(u, field, "embedding: hostfiles Publisher or Prepared exposes staging methods")
			}
		}
		return true
	})
}

func (g *publicationGuard) collect(u *publicationUnit) {
	info := u.pkg.TypesInfo
	ast.Inspect(u.node, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if lit, ok := n.(*ast.FuncLit); ok {
			child := &publicationUnit{pkg: u.pkg, name: u.name, node: lit.Body, body: lit.Body}
			g.units = append(g.units, child)
			g.parameter(child, lit.Type.Params)
			g.parameter(child, lit.Type.Results)
			g.collect(child)
			return false
		}
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok {
					g.fieldWrites[publicationObject(info, sel.X)] = true
				}
				var rhs ast.Expr
				if len(n.Rhs) == len(n.Lhs) {
					rhs = n.Rhs[i]
				}
				id, _ := lhs.(*ast.Ident)
				g.write(u, n, lhs, rhs, id != nil && info.Defs[id] != nil)
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Name" && publicationNamed(info.TypeOf(sel.X), publicationHostfiles, "PlatformRelay") && !publicationPlatformName(info, rhs) {
					g.problem(u, n, "StagePlatform: PlatformRelay.Name is not WakeItem or AdoptionItem")
				}
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				var rhs ast.Expr
				if len(n.Values) == len(n.Names) {
					rhs = n.Values[i]
				}
				g.write(u, n, id, rhs, true)
				if rhs == nil {
					g.zeroFields(u, n, info.TypeOf(id))
				}
			}
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{n.Key, n.Value} {
				if e != nil {
					id, _ := e.(*ast.Ident)
					g.write(u, n, e, nil, id != nil && info.Defs[id] != nil)
				}
			}
		case *ast.IncDecStmt:
			g.write(u, n, n.X, nil, false)
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				g.write(u, n, n.X, nil, false)
				if sel, ok := n.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Name" && publicationNamed(info.TypeOf(sel.X), publicationHostfiles, "PlatformRelay") {
					g.problem(u, n, "StagePlatform: PlatformRelay.Name escapes by address")
				}
			}
		case *ast.CompositeLit:
			g.composite(u, n)
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok {
				if builtin, ok := info.Uses[id].(*types.Builtin); ok && builtin.Name() == "new" && len(n.Args) == 1 {
					g.zeroFields(u, n, info.TypeOf(n.Args[0]))
				}
			}
			sig, _ := info.TypeOf(n.Fun).Underlying().(*types.Signature)
			if sig == nil {
				break
			}
			for i, arg := range n.Args {
				if i >= sig.Params().Len() {
					break
				}
				param := sig.Params().At(i)
				if publicationFunctionType(param.Type()) {
					g.parameters[param] = true
					g.writes[param] = append(g.writes[param], publicationBinding{unit: u, node: n, expr: arg})
					g.bound[arg] = true
				}
			}
		}
		return true
	})
}

func (g *publicationGuard) problem(u *publicationUnit, n ast.Node, rule string) {
	if u.pkg.PkgPath == publicationHostfiles {
		return
	}
	pos := u.pkg.Fset.Position(n.Pos())
	g.problems = append(g.problems, publicationProblem{pos.Filename, u.pkg.Name + "." + u.name, rule, pos.Line})
}

func (g *publicationGuard) resolveAliases() {
	for changed := true; changed; {
		changed = false
		for obj, writes := range g.writes {
			if !publicationFunctionType(obj.Type()) {
				continue
			}
			for _, w := range writes {
				if w.expr == nil {
					continue
				}
				for target := range g.targets(w.unit, w.expr) {
					if g.aliases[obj] == nil {
						g.aliases[obj] = map[publicationTarget]bool{}
					}
					if !g.aliases[obj][target] {
						g.aliases[obj][target] = true
						changed = true
					}
				}
			}
		}
	}
	for obj, targets := range g.aliases {
		writes := g.writes[obj]
		mixed := len(targets) != 1
		for _, w := range writes {
			if w.expr == nil || len(g.targets(w.unit, w.expr)) != 1 {
				mixed = true
			}
		}
		if mixed || g.parameters[obj] {
			for _, w := range writes {
				reason := "mixed callable alias "
				if g.parameters[obj] {
					reason = "unknown callable parameter "
				}
				g.problem(w.unit, w.node, reason+obj.Name())
			}
		}
	}
}

func publicationPlatformName(info *types.Info, e ast.Expr) bool {
	if e == nil {
		return false
	}
	obj, ok := publicationObject(info, e).(*types.Const)
	if !ok || obj.Pkg() == nil {
		return false
	}
	return (obj.Pkg().Path() == publicationHostfiles && obj.Name() == "WakeItem") ||
		(obj.Pkg().Path() == publicationModule+"/internal/instancekey" && obj.Name() == "AdoptionItem")
}

func (g *publicationGuard) skip(u *publicationUnit, e ast.Expr) bool {
	if e == nil {
		return false
	}
	if c, ok := ast.Unparen(e).(*ast.CallExpr); ok {
		return publicationFunction(u.pkg.TypesInfo, c.Fun, publicationClassifier, "FilesDirSkip")
	}
	obj := publicationObject(u.pkg.TypesInfo, e)
	if obj == nil || g.parameters[obj] || len(g.writes[obj]) == 0 {
		return false
	}
	for _, w := range g.writes[obj] {
		if w.expr == nil {
			return false
		}
		c, ok := ast.Unparen(w.expr).(*ast.CallExpr)
		if !ok || !publicationFunction(w.unit.pkg.TypesInfo, c.Fun, publicationClassifier, "FilesDirSkip") {
			return false
		}
	}
	return true
}

func publicationContains(n ast.Node, target ast.Node) bool {
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if n == target {
			found = true
		}
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		return !found
	})
	return found
}

func publicationBlock(graph *cfg.CFG, n ast.Node) *cfg.Block {
	for _, b := range graph.Blocks {
		for _, node := range b.Nodes {
			if publicationContains(node, n) {
				return b
			}
		}
	}
	return nil
}

func publicationReach(from, to, without *cfg.Block) bool {
	seen := map[*cfg.Block]bool{}
	var visit func(*cfg.Block) bool
	visit = func(b *cfg.Block) bool {
		if b == nil || b == without || seen[b] {
			return false
		}
		if b == to {
			return true
		}
		seen[b] = true
		for _, next := range b.Succs {
			if visit(next) {
				return true
			}
		}
		return false
	}
	return visit(from)
}

func (g *publicationGuard) dominates(u *publicationUnit, ifs *ast.IfStmt, site ast.Node) bool {
	// Require a preceding guard in the same or an enclosing block, then
	// check the graph for goto, break and continue edges around that guard.
	if ifs.End() >= site.Pos() {
		return false
	}
	enclosing := false
	ast.Inspect(u.body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if b, ok := n.(*ast.BlockStmt); ok {
			for _, st := range b.List {
				if st == ifs && publicationContains(b, site) {
					enclosing = true
				}
			}
		}
		return true
	})
	if !enclosing {
		return false
	}
	if u.graph == nil {
		u.graph = cfg.New(u.body, func(*ast.CallExpr) bool { return true })
	}
	check, call := publicationBlock(u.graph, ifs.Cond), publicationBlock(u.graph, site)
	if check == nil || call == nil || len(check.Succs) != 2 {
		return false
	}
	if publicationReach(u.graph.Blocks[0], call, check) {
		return false
	}
	// Successor zero is the mismatch (then) branch. It must not get to
	// the operation without evaluating this guard again.
	return !publicationReach(check.Succs[0], call, check)
}

func publicationExits(b *ast.BlockStmt) bool {
	if b == nil || len(b.List) == 0 {
		return false
	}
	switch st := b.List[len(b.List)-1].(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		return st.Tok == token.CONTINUE || st.Tok == token.BREAK
	}
	return false
}

func (g *publicationGuard) singleLocal(u *publicationUnit, e ast.Expr, before token.Pos) types.Object {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	obj := u.pkg.TypesInfo.ObjectOf(id)
	writes := g.writes[obj]
	if g.locals[obj] != u || len(writes) != 1 || !writes[0].definition || writes[0].node.Pos() >= before {
		return nil
	}
	return obj
}

func (g *publicationGuard) checkedCall(u *publicationUnit, e ast.Expr, before token.Pos, pkg, name string) *ast.CallExpr {
	if e == nil {
		return nil
	}
	if c, ok := ast.Unparen(e).(*ast.CallExpr); ok && publicationFunction(u.pkg.TypesInfo, c.Fun, pkg, name) {
		return c
	}
	obj := g.singleLocal(u, e, before)
	if obj == nil {
		return nil
	}
	w := g.writes[obj][0]
	if w.expr == nil {
		return nil
	}
	c, ok := ast.Unparen(w.expr).(*ast.CallExpr)
	if !ok || !publicationFunction(w.unit.pkg.TypesInfo, c.Fun, pkg, name) {
		return nil
	}
	return c
}

func publicationMismatch(info *types.Info, ifs *ast.IfStmt, pkg, name string) ast.Expr {
	c, ok := ast.Unparen(ifs.Cond).(*ast.BinaryExpr)
	if !ok || c.Op != token.NEQ || !publicationExits(ifs.Body) {
		return nil
	}
	isExpected := func(e ast.Expr) bool {
		obj := publicationObject(info, e)
		if pkg == "" {
			_, ok := obj.(*types.Nil)
			return ok
		}
		v, ok := obj.(*types.Const)
		return ok && v.Pkg() != nil && v.Pkg().Path() == pkg && v.Name() == name
	}
	if isExpected(c.Y) {
		return c.X
	}
	if isExpected(c.X) {
		return c.Y
	}
	return nil
}

// Stage takes files-relative names; Of takes inventory-relative names.
// Only the exact, stable mapping host+"/"+x classifies what Stage reads.
func (g *publicationGuard) classifiedPath(u *publicationUnit, c *ast.CallExpr, obj types.Object) bool {
	info := u.pkg.TypesInfo
	suffix, ok := ast.Unparen(c.Args[2]).(*ast.BinaryExpr)
	if !ok || suffix.Op != token.ADD || publicationObject(info, suffix.Y) != obj {
		return false
	}
	prefix, ok := ast.Unparen(suffix.X).(*ast.BinaryExpr)
	if !ok || prefix.Op != token.ADD {
		return false
	}
	sep := info.Types[prefix.Y].Value
	if sep == nil || sep.Kind() != constant.String || constant.StringVal(sep) != "/" {
		return false
	}
	host := publicationObject(info, c.Args[1])
	writes := g.writes[host]
	return host != nil && publicationObject(info, prefix.X) == host && len(writes) == 1 && writes[0].definition && writes[0].node.Pos() < c.Pos()
}

func (g *publicationGuard) classified(u *publicationUnit, site ast.Node, path ast.Expr) bool {
	if u.body == nil {
		return false
	}
	obj := g.singleLocal(u, path, site.Pos())
	if obj == nil {
		return false
	}
	good := false
	ast.Inspect(u.body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		ifs, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}
		expr := publicationMismatch(u.pkg.TypesInfo, ifs, publicationClassifier, "App")
		c := g.checkedCall(u, expr, ifs.Cond.Pos(), publicationClassifier, "Of")
		if c != nil && len(c.Args) == 4 && g.classifiedPath(u, c, obj) &&
			g.writes[obj][0].node.Pos() < c.Pos() && g.dominates(u, ifs, site) {
			good = true
		}
		return true
	})
	return good
}

func (g *publicationGuard) refused(u *publicationUnit, site ast.Node, root ast.Expr) bool {
	if u.body == nil {
		return false
	}
	obj := g.singleLocal(u, root, site.Pos())
	if obj == nil {
		return false
	}
	good := false
	ast.Inspect(u.body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		ifs, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}
		expr := publicationMismatch(u.pkg.TypesInfo, ifs, "", "")
		c := g.checkedCall(u, expr, ifs.Cond.Pos(), publicationHostfiles, "RefuseSecretsAt")
		if c != nil && len(c.Args) == 4 && publicationObject(u.pkg.TypesInfo, c.Args[1]) == obj &&
			g.writes[obj][0].node.Pos() < c.Pos() && g.dominates(u, ifs, site) {
			good = true
		}
		return true
	})
	return good
}

func (g *publicationGuard) runSkip(u *publicationUnit, e ast.Expr) bool {
	c, ok := ast.Unparen(e).(*ast.CompositeLit)
	if !ok {
		obj := publicationObject(u.pkg.TypesInfo, e)
		if obj == nil || g.parameters[obj] || g.fieldWrites[obj] || len(g.writes[obj]) == 0 {
			return false
		}
		for _, w := range g.writes[obj] {
			if w.expr == nil {
				return false
			}
			c, ok := ast.Unparen(w.expr).(*ast.CompositeLit)
			if !ok || !g.runSkip(w.unit, c) {
				return false
			}
		}
		return true
	}
	for _, e := range c.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Skip" {
				return g.skip(u, kv.Value)
			}
		}
	}
	return false
}

// A manifest key may flow only to a known reader or to a write of a checked
// manifest. Follow local aliases so computing the key before the guard cannot
// hide the eventual write. Unknown consumers require an inventory update.
func (g *publicationGuard) manifestKey(u *publicationUnit, key *ast.CallExpr, prefix ast.Expr) bool {
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(u.node, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		if len(stack) > 0 {
			parents[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		return true
	})
	seen := map[types.Object]bool{}
	var use func(ast.Expr) bool
	use = func(e ast.Expr) bool {
		switch p := parents[e].(type) {
		case *ast.ParenExpr:
			return use(p)
		case *ast.BinaryExpr:
			if p.Op == token.EQL || p.Op == token.NEQ {
				return true
			}
			if p.Op == token.ADD {
				return use(p)
			}
		case *ast.AssignStmt:
			if len(p.Lhs) != 1 || len(p.Rhs) != 1 || p.Rhs[0] != e {
				return false
			}
			obj := publicationObject(u.pkg.TypesInfo, p.Lhs[0])
			if obj == nil || g.locals[obj] != u || len(g.writes[obj]) != 1 || seen[obj] {
				return false
			}
			seen[obj] = true
			good := true
			ast.Inspect(u.node, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if ok && u.pkg.TypesInfo.Uses[id] == obj && !use(id) {
					good = false
				}
				return true
			})
			return good
		case *ast.CallExpr:
			fn, ok := publicationObject(u.pkg.TypesInfo, p.Fun).(*types.Func)
			if !ok || fn.Pkg() == nil {
				return false
			}
			path, name := fn.Pkg().Path(), fn.Name()
			if path == "fmt" && name == "Errorf" {
				return true
			}
			if path == "fmt" && name == "Sprintf" {
				return use(p)
			}
			readers := map[string][]string{
				publicationModule + "/internal/release":   {"Get"},
				publicationModule + "/internal/lease":     {"GetVersion", "ListVersions"},
				publicationModule + "/internal/genselect": {"GetVersion"},
			}
			sig := fn.Type().(*types.Signature)
			if sig.Recv() != nil && slices.Contains(readers[path], name) {
				return true
			}
			if path == publicationModule+"/internal/host" {
				if sig.Recv() == nil && (name == "movesManifestVersion" || name == "preparedManifestJournalled") {
					return true
				}
				if sig.Recv() != nil && publicationNamed(sig.Recv().Type(), path, "movesFiles") && (name == "manifestVersion" || name == "preparedBinding") {
					return true
				}
			}
			var body ast.Expr
			if publicationFunction(u.pkg.TypesInfo, p.Fun, publicationModule+"/internal/release", "CreateExact") && len(p.Args) == 4 && p.Args[2] == e {
				body = p.Args[3]
			} else if path == publicationModule+"/internal/release" && name == "Put" && len(p.Args) == 4 && p.Args[1] == e {
				body = p.Args[2]
			}
			return body != nil && g.checkedManifestWrite(u, p, prefix, body)
		case *ast.KeyValueExpr:
			// These records carry read bindings, not new manifest bytes.
			lit, ok := parents[p].(*ast.CompositeLit)
			if !ok || p.Value != e {
				return false
			}
			field := publicationObject(u.pkg.TypesInfo, p.Key)
			if field == nil {
				return false
			}
			for _, binding := range []struct{ pkg, typ, field string }{
				{publicationModule + "/internal/hostclaim", "RecoveryPin", "FilesManifest"},
				{publicationModule + "/internal/host", "preparedManifest", "Key"},
				{publicationModule + "/internal/host", "versionStore", "key"},
				{publicationModule + "/internal/host", "exactBytesStore", "key"},
			} {
				if field.Name() == binding.field && publicationNamed(u.pkg.TypesInfo.TypeOf(lit), binding.pkg, binding.typ) {
					return true
				}
			}
		case *ast.IndexExpr:
			m, ok := u.pkg.TypesInfo.TypeOf(p.X).Underlying().(*types.Map)
			return ok && p.Index == e && types.Identical(m.Elem(), types.Typ[types.Bool])
		case *ast.ReturnStmt:
			// movesFilesSelect returns the key of the version it just read.
			return u.pkg.PkgPath == publicationModule+"/internal/host" && u.name == "movesFilesSelect"
		}
		return false
	}
	return use(key)
}

func (g *publicationGuard) checkedManifestWrite(u *publicationUnit, site *ast.CallExpr, prefix, body ast.Expr) bool {
	obj := g.singleLocal(u, body, site.Pos())
	if obj == nil {
		return false
	}
	w := g.writes[obj][0]
	assign, ok := w.node.(*ast.AssignStmt)
	if !ok || len(assign.Rhs) != 1 || publicationObject(u.pkg.TypesInfo, assign.Lhs[0]) != obj {
		return false
	}
	marshal, ok := assign.Rhs[0].(*ast.CallExpr)
	if !ok || !publicationFunction(u.pkg.TypesInfo, marshal.Fun, "encoding/json", "Marshal") || len(marshal.Args) != 1 {
		return false
	}
	man := publicationObject(u.pkg.TypesInfo, marshal.Args[0])
	if man == nil || publicationObject(u.pkg.TypesInfo, prefix) == nil {
		return false
	}
	good := false
	ast.Inspect(u.body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		ifs, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}
		checked := g.checkedCall(u, publicationMismatch(u.pkg.TypesInfo, ifs, "", ""), ifs.Cond.Pos(), publicationHostfiles, "RefuseRawSecretBaseline")
		if checked != nil && len(checked.Args) == 2 &&
			publicationObject(u.pkg.TypesInfo, checked.Args[0]) == publicationObject(u.pkg.TypesInfo, prefix) &&
			publicationObject(u.pkg.TypesInfo, checked.Args[1]) == man &&
			g.dominates(u, ifs, marshal) && g.dominates(u, ifs, site) {
			// A use of the checked manifest between the check and marshal could
			// mutate it through a map, pointer or helper. Require an unchanged value.
			unchanged := true
			ast.Inspect(u.body, func(n ast.Node) bool {
				if n == nil || n.Pos() <= ifs.End() || n.Pos() >= marshal.Pos() {
					return true
				}
				if id, ok := n.(*ast.Ident); ok && u.pkg.TypesInfo.Uses[id] == man {
					unchanged = false
				}
				if n != assign {
					switch n.(type) {
					case *ast.AssignStmt, *ast.IncDecStmt, *ast.CallExpr, *ast.GoStmt, *ast.DeferStmt:
						unchanged = false
					}
				}
				return true
			})
			// The marshalled byte slice must also reach the write unchanged.
			ast.Inspect(u.body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Pos() > marshal.End() && id.Pos() < site.Pos() && u.pkg.TypesInfo.Uses[id] == obj {
					unchanged = false
				}
				return true
			})
			good = good || unchanged
		}
		return true
	})
	return good
}

func (g *publicationGuard) check(u *publicationUnit, c *ast.CallExpr, target publicationTarget) {
	args := c.Args
	if target.offset > len(args) {
		g.problem(u, c, "unknown staging arguments")
		return
	}
	args = args[target.offset:]
	switch target.kind {
	case "ManifestKey":
		if len(args) != 1 || !g.manifestKey(u, c, args[0]) {
			g.problem(u, c, "ManifestKey: use is not a read or a manifest write dominated by RefuseRawSecretBaseline")
		}
	case "NewFromCopy", "CopyManifest", "OpenForSeed", "OpenAtForSeed":
		// These entry points refuse inherited raw items inside hostfiles.
	case "Open", "OpenAt", "OpenBaseline":
		// Active escrow needs legacy baselines to seal them. Keep this
		// inventory exact; every other continuation must refuse up front.
		sealing := map[string][]string{
			"stageWakeFiles":   {"OpenBaseline"},
			"stageKeptFiles":   {"OpenBaseline"},
			"openHostFiles":    {"Open"},
			"haSecretsReady":   {"Open"},
			"bucketManifest":   {"Open"},
			"openEscrowLocked": {"Open", "OpenBaseline"},
			"escrowReread":     {"Open"},
		}
		if u.pkg.PkgPath != publicationModule+"/internal/activator" || !slices.Contains(sealing[u.name], target.kind) {
			g.problem(u, c, target.kind+": baseline must use a raw-secret-refusing entry point")
		}
	case "Stage":
		if len(args) < 2 || !g.classified(u, c, args[1]) {
			g.problem(u, c, "Stage: path has no dominating, single-assignment App classification")
		}
	case "StagePlatform":
		if len(args) < 2 || !publicationPlatformName(u.pkg.TypesInfo, args[1]) {
			g.problem(u, c, "StagePlatform: name is not WakeItem or AdoptionItem")
		}
	case "StageSealed", "StageSealedAbsent":
		// StageSealedAbsent (#511 drill 1, R21b) stages only a sealed
		// item's plaintext absence marker, named by the same SealedRel.
		if len(args) < 2 || !publicationNamed(u.pkg.TypesInfo.TypeOf(args[1]), publicationClassifier, "SealedRel") {
			g.problem(u, c, target.kind+": argument is not SealedRel")
		}
	default:
		skipIndex := 3
		if target.kind == "Seed" {
			skipIndex = 4
		}
		if target.kind == "Publish" {
			skipIndex = 4
		}
		valid := false
		if len(args) > skipIndex {
			if target.kind == "Run" {
				valid = g.runSkip(u, args[skipIndex])
			} else {
				valid = g.skip(u, args[skipIndex])
			}
		}
		if !valid {
			g.problem(u, c, target.kind+": skip is not FilesDirSkip")
		}
	}
}

func publicationProblems(pkgs []*packages.Package) []publicationProblem {
	g := &publicationGuard{writes: map[types.Object][]publicationBinding{}, parameters: map[types.Object]bool{}, locals: map[types.Object]*publicationUnit{}, aliases: map[types.Object]map[publicationTarget]bool{}, bound: map[ast.Expr]bool{}, fieldWrites: map[types.Object]bool{}}
	for _, pkg := range pkgs {
		if pkg.PkgPath == publicationHostfiles {
			for _, name := range []string{"Publisher", "Prepared"} {
				if obj := pkg.Types.Scope().Lookup(name); obj != nil {
					g.publishers = append(g.publishers, types.NewPointer(obj.Type()))
				}
			}
		}
	}
	for _, pkg := range pkgs {
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					u := &publicationUnit{pkg: pkg, name: d.Name.Name, node: d.Body, body: d.Body}
					g.embeddings(u, d)
					if d.Body == nil {
						continue
					}
					g.units = append(g.units, u)
					g.parameter(u, d.Recv)
					g.parameter(u, d.Type.Params)
					g.parameter(u, d.Type.Results)
					g.collect(u)
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						var u *publicationUnit
						switch v := spec.(type) {
						case *ast.ValueSpec:
							u = &publicationUnit{pkg: pkg, name: "var " + v.Names[0].Name, node: v}
						case *ast.TypeSpec:
							u = &publicationUnit{pkg: pkg, name: "type " + v.Name.Name, node: v}
						default:
							continue
						}
						g.embeddings(u, spec)
						g.units = append(g.units, u)
						g.collect(u)
					}
				}
			}
		}
	}
	g.resolveAliases()
	for _, u := range g.units {
		if u.pkg.PkgPath == publicationHostfiles {
			continue
		}
		var stack []ast.Node
		ast.Inspect(u.node, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return false
			}
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			var parent ast.Node
			if len(stack) > 0 {
				parent = stack[len(stack)-1]
			}
			stack = append(stack, n)
			if c, ok := n.(*ast.CallExpr); ok {
				for target := range g.targets(u, c.Fun) {
					g.check(u, c, target)
				}
			}
			e, ok := n.(ast.Expr)
			if !ok || len(g.targets(u, e)) == 0 {
				return true
			}
			if sel, ok := parent.(*ast.SelectorExpr); ok && sel.Sel == e {
				return true
			}
			if _, ok := parent.(*ast.ParenExpr); ok {
				return true
			}
			if call, ok := parent.(*ast.CallExpr); ok && call.Fun == e {
				return true
			}
			// A method or field name in a declaration is not a callable
			// value escaping to another consumer.
			if id, ok := e.(*ast.Ident); ok && u.pkg.TypesInfo.Defs[id] != nil {
				return true
			}
			if kv, ok := parent.(*ast.KeyValueExpr); ok && kv.Key == e {
				if field, ok := publicationObject(u.pkg.TypesInfo, e).(*types.Var); ok && field.IsField() {
					return true
				}
			}
			if !g.bound[e] {
				g.problem(u, e, "unknown callable escape")
			}
			return true
		})
	}
	slices.SortFunc(g.problems, func(a, b publicationProblem) int { return strings.Compare(a.String(), b.String()) })
	return slices.Compact(g.problems)
}

func TestEveryStagingOperationIsClassified(t *testing.T) {
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Clean(filepath.Join(dir, "../../.."))
	fixtures, err := filepath.Glob(filepath.Join(dir, "testdata/publication_guard/*.go"))
	if err != nil {
		t.Fatal(err)
	}
	overlay := map[string][]byte{}
	for _, file := range fixtures {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		overlay[filepath.Join(root, "internal/host", publicationFixturePrefix+filepath.Base(file))] = body
	}
	env := slices.DeleteFunc(os.Environ(), func(s string) bool {
		return strings.HasPrefix(s, "GOOS=") || strings.HasPrefix(s, "GOARCH=") || strings.HasPrefix(s, "CGO_ENABLED=")
	})
	env = append(env, "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	pkgs, err := packages.Load(&packages.Config{Dir: root, Env: env, Overlay: overlay, Tests: false,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}, publicationModule+"/...")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		t.Fatal("publication guard could not type-check the module and fixtures")
	}
	problems := publicationProblems(pkgs)
	byFixture := map[string][]publicationProblem{}
	for _, p := range problems {
		base := filepath.Base(p.file)
		if strings.HasPrefix(base, publicationFixturePrefix) {
			byFixture[strings.TrimPrefix(base, publicationFixturePrefix)] = append(byFixture[strings.TrimPrefix(base, publicationFixturePrefix)], p)
		} else {
			t.Error(p.String())
		}
	}
	want := map[string][]string{
		"clean.go":         nil,
		"manifestwrite.go": {"zzHandWrittenManifest:ManifestKey:", "zzAliasedManifestKey:ManifestKey:", "zzUncheckedManifest:ManifestKey:", "zzWrongManifest:ManifestKey:", "zzMutatedManifest:ManifestKey:", "zzBranchManifest:ManifestKey:", "zzManifestFunctionAlias:ManifestKey:", "zzAliasedManifestMutation:ManifestKey:", "zzFormattedManifestKey:ManifestKey:"},
		"baseline.go":      {"zzRawContinue:Open:", "zzRawPrepared:OpenAt:", "zzRawBaseline:OpenBaseline:", "zzCopyEscape:unknown callable escape"},
		"preflight.go":     {"zzPreflightOnly:Seed:", "zzPreflightOnly:SyncDirAt:"},
		"unmapped.go":      {"zzUnmapped:Stage:", "zzUnmapped:Stage:"},
		"refusalwrites.go": {"zzRefusalLoop:SyncDirAt:", "zzRefusalClosure:SyncDirAt:", "zzRefusalPointer:SyncDirAt:"},
		"embedding.go":     {"type zzEmbeddedPublisher:embedding:", "type zzEmbeddedPrepared:embedding:", "zzEmbeddedLocal:embedding:", "zzEmbeddedSignature:embedding:", "zzEmbeddedSignature:embedding:"},
		"unclassified.go":  {"zzUnclassified:Stage:", "zzNondominating:Stage:", "zzBypass:Stage:", "zzWrongBreak:Stage:", "zzWrongInventoryPath:Stage:"},
		"ignored.go":       {"zzIgnored:Stage:", "zzSwallowed:Stage:"},
		"nilvar.go":        {"zzNilVar:SyncDirAt:", "zzMixedSkip:SyncDirAt:", "zzUncheckedRefusal:SyncDirAt:", "zzWrongRoot:SyncDirAt:", "zzNilRun:Run:"},
		"prepared.go":      {"zzPrepared:Stage:", "zzPrepared:StagePlatform:", "zzRelay:StagePlatform:", "zzRelayAssign:StagePlatform:", "zzRelayZero:StagePlatform:"},
		"reassign.go":      {"zzReassign:Stage:", "zzReassignClass:Stage:", "zzReassignRoot:SyncDirAt:", "zzReassignHost:Stage:", "zzReassignOptions:Run:"},
		"mixedalias.go":    {"zzMixedAlias:mixed callable alias", "zzMixedAliasCall:SyncDirAt:", "zzMethodAlias:StagePlatform:", "zzFieldAlias:StagePlatform:", "zzPassAlias:unknown callable parameter", "zzReturnAlias:unknown callable escape", "zzSliceAlias:unknown callable escape", "zzUnknownAlias:unknown callable parameter", "var zzStage:mixed callable alias"},
		"wrapper.go":       {"zzWrapper:SyncDirAt:"},
		"iface.go":         {"zzIface:StagePlatform:", "zzIface:StagePlatform:", "zzIfacePrepared:Stage:"},
	}
	if len(fixtures) != len(want) {
		t.Fatalf("loaded %d fixtures, want %d", len(fixtures), len(want))
	}
	for fixture, names := range want {
		t.Run(fixture, func(t *testing.T) {
			got := byFixture[fixture]
			if len(names) == 0 && len(got) != 0 {
				t.Fatalf("clean fixture reported: %v", got)
			}
			remaining := slices.Clone(got)
			for _, want := range names {
				function, rule, _ := strings.Cut(want, ":")
				i := slices.IndexFunc(remaining, func(p publicationProblem) bool {
					return p.function == "host."+function && strings.HasPrefix(p.rule, rule)
				})
				if i < 0 {
					t.Errorf("guard did not report %s; got %v", want, got)
				} else {
					remaining = slices.Delete(remaining, i, i+1)
				}
			}
			if len(remaining) != 0 {
				t.Errorf("unexpected fixture diagnostics: %v", remaining)
			}
		})
	}
}
