package activator

// Rootfs apps Plan 3 Task 8, round 3 (stopping rule 2, Paul's ruling): one
// invariant in one place. A process is installed on an entry only through
// installProcLocked, which puts a resident under its lease watch before any
// later transition (a fence, a shutdown, a queued restart) can stop it. The
// guard refuses every other write of an entry's process, generation or
// lease replica: an assignment to actEntry.proc, .gen or .rep (or into any
// of their fields), their address taken, or an actEntry literal that sets
// one. Resolution is by type (go/types), so a member's or a wake's fields
// of the same names are not an entry's.

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// installGuardFields are the entry fields only installProcLocked writes.
var installGuardFields = []string{"proc", "gen", "rep"}

// installGuardOwner is the one function that may write them.
const installGuardOwner = "installProcLocked"

// installGuardTierOwner may write exactly X.gen.Tier and nothing else of
// the three: a swap's captured tier for the current generation, which
// installs nothing (recordCurrentTierLocked).
const installGuardTierOwner = "recordCurrentTierLocked"

// isGenTier reports whether x is exactly <entry>.gen.Tier.
func isGenTier(info *types.Info, x ast.Expr) bool {
	se, ok := x.(*ast.SelectorExpr)
	if !ok || se.Sel.Name != "Tier" {
		return false
	}
	inner, ok := se.X.(*ast.SelectorExpr)
	return ok && entryField(info, inner) == "gen"
}

// entryField reports the guarded actEntry field a selector names, or "".
func entryField(info *types.Info, se *ast.SelectorExpr) string {
	sel := info.Selections[se]
	if sel == nil || sel.Kind() != types.FieldVal || !slices.Contains(installGuardFields, se.Sel.Name) {
		return ""
	}
	t := sel.Recv()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := t.(*types.Named); ok && n.Obj().Name() == "actEntry" {
		return se.Sel.Name
	}
	return ""
}

// guardedField is the guarded entry field x writes through: x itself, or
// any selector, index or star on the way down to it (e.gen.StagedPath).
func guardedField(info *types.Info, x ast.Expr) string {
	for {
		switch v := x.(type) {
		case *ast.SelectorExpr:
			if f := entryField(info, v); f != "" {
				return f
			}
			x = v.X
		case *ast.IndexExpr:
			x = v.X
		case *ast.StarExpr:
			x = v.X
		case *ast.ParenExpr:
			x = v.X
		default:
			return ""
		}
	}
}

// installGuardViolations is every guarded write in f outside
// installGuardOwner, as "<func>: <what>"; owned counts the writes inside it.
// Every declaration is read: a function's or method's body, and every
// package-level declaration whole (a var initialised with a function
// literal or an actEntry literal), with no owner exemption for the latter.
func installGuardViolations(pkg *packages.Package, f *ast.File) (violations []string, owned int) {
	info := pkg.TypesInfo
	for _, decl := range f.Decls {
		var name string
		var body ast.Node
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			name, body = d.Name.Name, d.Body
			if d.Recv != nil && len(d.Recv.List) == 1 {
				name = receiverTypeName(d.Recv.List[0].Type) + "." + name
			}
		case *ast.GenDecl:
			var names []string
			for _, spec := range d.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					for _, id := range vs.Names {
						names = append(names, id.Name)
					}
				}
			}
			// A package-level name never owns: "package-level" keeps it
			// apart from any function of the same name.
			name, body = "package-level "+strings.Join(names, ","), d
		default:
			continue
		}
		report := func(what string, x ast.Expr) {
			if name == "Service."+installGuardOwner {
				owned++
				return
			}
			if name == installGuardTierOwner && x != nil && isGenTier(info, x) {
				return
			}
			violations = append(violations, name+": "+what+" outside "+installGuardOwner)
		}
		ast.Inspect(body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.AssignStmt:
				if v.Tok == token.DEFINE {
					return true
				}
				for _, lhs := range v.Lhs {
					if field := guardedField(info, lhs); field != "" {
						report("sets actEntry."+field, lhs)
					}
				}
			case *ast.IncDecStmt:
				if field := guardedField(info, v.X); field != "" {
					report("sets actEntry."+field, nil)
				}
			case *ast.UnaryExpr:
				if v.Op == token.AND {
					if field := guardedField(info, v.X); field != "" {
						report("takes the address of actEntry."+field, nil)
					}
				}
			case *ast.CompositeLit:
				if n, ok := info.TypeOf(v).(*types.Named); ok && n.Obj().Name() == "actEntry" {
					for _, elt := range v.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							if id, ok := kv.Key.(*ast.Ident); ok && slices.Contains(installGuardFields, id.Name) {
								report("builds an actEntry with "+id.Name, nil)
							}
						}
					}
				}
			}
			return true
		})
	}
	return violations, owned
}

// installGuardFixtures: fixture -> the violations it must report (none for
// the clean one). Rows are only added.
var installGuardFixtures = map[string][]string{
	"install_clean.go":    nil,
	"install_direct.go":   {"Service.installGuardDirect: sets actEntry.proc outside installProcLocked"},
	"install_tuple.go":    {"Service.installGuardTuple: sets actEntry.rep outside", "Service.installGuardTuple: sets actEntry.proc outside"},
	"install_genfield.go": {"Service.installGuardGenField: sets actEntry.gen outside"},
	"install_literal.go":  {"Service.installGuardLiteral: builds an actEntry with proc", "Service.installGuardLiteral: builds an actEntry with gen"},
	"install_addr.go":     {"Service.installGuardAddr: takes the address of actEntry.proc"},
	"install_tier.go": {"Service.installGuardTier: sets actEntry.gen outside",
		"genMember.recordCurrentTierLocked: sets actEntry.gen outside", "genMember.recordCurrentTierLocked: sets actEntry.proc outside",
		"shedChild.installProcLocked: sets actEntry.proc outside"},
	"install_pkgfunc.go": {"package-level installResident: sets actEntry.proc outside",
		"package-level installResidentGen: sets actEntry.gen outside"},
	"install_pkglit.go": {"package-level residentEntry: builds an actEntry with proc",
		"package-level residentEntries: builds an actEntry with gen"},
}

func TestResidentProcessInstallsGoThroughOnePlace(t *testing.T) {
	pkg, err := loadVerbGuardPackage()
	if err != nil {
		t.Fatal(err)
	}
	files := packageFiles(pkg)
	owned := 0
	for base, f := range files {
		if strings.HasPrefix(base, verbGuardFixturePrefix) || strings.HasSuffix(base, "_test.go") {
			continue
		}
		v, n := installGuardViolations(pkg, f)
		owned += n
		for _, p := range v {
			t.Errorf("%s: %s", base, p)
		}
	}
	// A guard that resolved nothing proves nothing: installProcLocked's own
	// three writes (rep, proc, gen) must be seen.
	if owned < 3 {
		t.Fatalf("the guard saw %d writes inside %s, want its 3: it resolves nothing", owned, installGuardOwner)
	}
	for fixture, want := range installGuardFixtures {
		t.Run(fixture, func(t *testing.T) {
			f := files[verbGuardFixturePrefix+fixture]
			if f == nil {
				t.Fatalf("fixture %s was not loaded", fixture)
			}
			got, _ := installGuardViolations(pkg, f)
			for _, w := range want {
				if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, w) }) {
					t.Errorf("the guard did not report %q; it reported:\n%s", w, strings.Join(got, "\n"))
				}
			}
			if len(want) == 0 && len(got) > 0 {
				t.Errorf("the guard refused a clean source:\n%s", strings.Join(got, "\n"))
			}
		})
	}
}
