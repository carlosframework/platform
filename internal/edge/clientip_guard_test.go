package edge

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// #1791's guard: no path in this package proxies without the claim strip.
//
//   - Every ReverseProxy Rewrite, whether a composite literal's field or an
//     assignment, calls setForwarded or tunnelRewrite, or an existing
//     Rewrite captured in the same function (the devbox front's pattern),
//     as the FIRST statement of its body: nothing can return or branch
//     ahead of the strip. A named Rewrite must be tunnelRewrite. No type
//     here embeds a ReverseProxy.
//   - No ReverseProxy here uses Director (it runs before the proxy's own
//     header handling and skips Rewrite) or NewSingleHostReverseProxy (a
//     Director proxy).
//   - The functions that carry the strip call it: ServeHTTP on arrival,
//     the door, the hairpin, a linked request and forwardHeaders on every
//     leg; setForwarded and tunnelRewrite reach forwardHeaders;
//     edgeRulesAdmit alone releases the CDN pair.
//
// A proxy built in another package and handed in is not followed; none is
// today, and arrival leaves no claim on the header for one to copy.
//
// A new proxy, or a refactor that drops a call, fails here by name.
func TestEveryProxyPathStripsClientClaims(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var parsed []*ast.File
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		af, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, af)
	}

	stripping := []string{"setForwarded", "tunnelRewrite"}
	funcs := map[string]*ast.FuncDecl{}
	rewrites := 0
	for _, af := range parsed {
		for _, d := range af.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				name := fd.Name.Name
				if fd.Recv != nil && len(fd.Recv.List) == 1 {
					name = recvName(fd.Recv.List[0].Type) + "." + name
				}
				funcs[name] = fd
			}
		}
		// Idents bound, in the enclosing function, to an existing Rewrite
		// (rewrite := p.Rewrite): a wrapper that calls one first keeps
		// whatever that Rewrite does.
		var captured map[string]bool
		check := func(pos token.Pos, v ast.Expr) {
			rewrites++
			where := fset.Position(pos)
			allowed := stripping
			switch fn := v.(type) {
			case *ast.Ident:
				if fn.Name != "tunnelRewrite" {
					t.Errorf("%s: Rewrite %s is not tunnelRewrite; add it to this guard only if it strips client claims", where, fn.Name)
				}
			case *ast.FuncLit:
				if !firstCall(fn.Body, allowed, captured) {
					t.Errorf("%s: a Rewrite whose first statement is not a call to one of %v: it could pass client address claims to the next leg (#1791)", where, allowed)
				}
			default:
				t.Errorf("%s: a Rewrite this guard cannot read (%T)", where, v)
			}
		}
		for _, d := range af.Decls {
			// A name counts only when this function binds it once, to a
			// Rewrite, and never declares or assigns it otherwise: a
			// reassigned or shadowed name could call anything.
			captured = map[string]bool{}
			bound := map[string]int{}
			ast.Inspect(d, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.AssignStmt:
					for i, lhs := range x.Lhs {
						id, ok := lhs.(*ast.Ident)
						if !ok {
							continue
						}
						bound[id.Name]++
						if i < len(x.Rhs) {
							if sel, ok := x.Rhs[i].(*ast.SelectorExpr); ok && sel.Sel.Name == "Rewrite" {
								captured[id.Name] = true
							}
						}
					}
				case *ast.ValueSpec:
					for _, id := range x.Names {
						bound[id.Name]++
					}
				case *ast.Field:
					for _, id := range x.Names {
						bound[id.Name]++
					}
				}
				return true
			})
			for name := range captured {
				if bound[name] != 1 {
					delete(captured, name)
				}
			}
			ast.Inspect(d, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.KeyValueExpr:
					if k, ok := x.Key.(*ast.Ident); ok {
						switch k.Name {
						case "Rewrite":
							check(x.Pos(), x.Value)
						case "Director":
							t.Errorf("%s: a ReverseProxy Director skips the claim strip; use Rewrite", fset.Position(x.Pos()))
						}
					}
				case *ast.AssignStmt:
					for i, lhs := range x.Lhs {
						if sel, ok := lhs.(*ast.SelectorExpr); ok && i < len(x.Rhs) {
							switch sel.Sel.Name {
							case "Rewrite":
								check(x.Pos(), x.Rhs[i])
							case "Director":
								t.Errorf("%s: a ReverseProxy Director skips the claim strip; use Rewrite", fset.Position(x.Pos()))
							}
						}
					}
				case *ast.SelectorExpr:
					if x.Sel.Name == "NewSingleHostReverseProxy" {
						t.Errorf("%s: NewSingleHostReverseProxy is a Director proxy and skips the claim strip", fset.Position(x.Pos()))
					}
				case *ast.CompositeLit:
					if sel, ok := x.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "ReverseProxy" {
						has := false
						for _, el := range x.Elts {
							if kv, ok := el.(*ast.KeyValueExpr); ok {
								if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Rewrite" {
									has = true
								}
							}
						}
						if !has {
							t.Errorf("%s: a ReverseProxy literal with no Rewrite", fset.Position(x.Pos()))
						}
					}
				case *ast.StructType:
					for _, f := range x.Fields.List {
						typ := f.Type
						if st, ok := typ.(*ast.StarExpr); ok {
							typ = st.X
						}
						if sel, ok := typ.(*ast.SelectorExpr); ok && sel.Sel.Name == "ReverseProxy" && len(f.Names) == 0 {
							t.Errorf("%s: a type embeds ReverseProxy; its Rewrite would escape this guard", fset.Position(f.Pos()))
						}
					}
				}
				return true
			})
		}
	}
	// The count pins the guard to what it reads: a parse that found no
	// Rewrite at all would pass vacuously.
	if rewrites < 10 {
		t.Fatalf("found %d Rewrites; the guard is not reading this package", rewrites)
	}

	for name, callee := range map[string]string{
		"Edge.ServeHTTP":      "stripArrivingClaims",
		"Edge.doorRequest":    "stripLocalClaims",
		"Edge.ServeLinked":    "stripLocalClaims",
		"Edge.edgeRulesAdmit": "releaseCDN",
		"stripArrivingClaims": "stripLocalClaims",
		"normalizeHairpin":    "stripLocalClaims",
		"setForwarded":        "forwardHeaders",
		"tunnelRewrite":       "setForwarded",
	} {
		fd, ok := funcs[name]
		if !ok {
			t.Errorf("%s is gone; the guard needs its replacement", name)
			continue
		}
		if !callsAny(fd.Body, []string{callee}) {
			t.Errorf("%s no longer calls %s (#1791)", name, callee)
		}
	}
	for name, fd := range funcs {
		if name != "Edge.edgeRulesAdmit" && callsAny(fd.Body, []string{"releaseCDN"}) {
			t.Errorf("%s releases the CDN pair; only edgeRulesAdmit may, on the final upstream's app (#1791)", name)
		}
	}
	for _, name := range []string{"forwardHeaders", "stripLocalClaims"} {
		fd, ok := funcs[name]
		if !ok || !callsSelector(fd.Body, "clientip", "Strip") {
			t.Errorf("%s no longer calls clientip.Strip (#1791)", name)
		}
	}
}

// firstCall reports whether body's first statement is a call to a
// function named in names or to a captured Rewrite.
func firstCall(body *ast.BlockStmt, names []string, captured map[string]bool) bool {
	if len(body.List) == 0 {
		return false
	}
	es, ok := body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	c, ok := es.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := c.Fun.(*ast.Ident)
	return ok && (slices.Contains(names, id.Name) || captured[id.Name])
}

func recvName(e ast.Expr) string {
	if st, ok := e.(*ast.StarExpr); ok {
		e = st.X
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// callsAny reports whether body calls a function named in names directly.
func callsAny(body ast.Node, names []string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok && slices.Contains(names, id.Name) {
				found = true
			}
		}
		return !found
	})
	return found
}

func callsSelector(body ast.Node, pkg, fn string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == fn {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == pkg {
					found = true
				}
			}
		}
		return !found
	})
	return found
}
