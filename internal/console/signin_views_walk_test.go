package console

import (
	"go/ast"
	"go/types"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// The type-checked walk behind TestSigninViewsHideEvidence (#852, spec §5.1;
// plan Task 15, fix rounds 1 and 2, ruling R19). One rule, in one place: no
// response may be able to marshal one of provision.Record's four evidence
// fields (Gate, SignIn, GateSince, GateIndexGen) at any depth.
//
// signinJSONFields applies encoding/json's own field rules to a go/types
// struct (exported fields, tag names, "-", embedded structs promoted only
// when untagged, the shallowest field winning and a tagged one breaking a
// tie at the same depth), and signinEvidenceIn follows every visible field
// into nested objects, arrays and maps. An evidence field is recognised by
// its *types.Var, the field object itself, so an alias of the record, a type
// defined from it, a renamed import or an anonymous wrapper are all the same
// record, and a record embedded under its own JSON name is a nested object
// whose fields are walked like any other.

const signinRecordPath = "github.com/carlosframework/platform/internal/provision"

// signinEvidenceFields are the record's four evidence fields as the type
// checker sees them, from the loaded package's provision import.
func signinEvidenceFields(t *testing.T, pkg *types.Package) map[*types.Var]bool {
	t.Helper()
	for _, imp := range pkg.Imports() {
		if imp.Path() != signinRecordPath {
			continue
		}
		obj := imp.Scope().Lookup("Record")
		if obj == nil {
			break
		}
		st := obj.Type().Underlying().(*types.Struct)
		out := map[*types.Var]bool{}
		for i := 0; i < st.NumFields(); i++ {
			switch st.Field(i).Name() {
			case "Gate", "SignIn", "GateSince", "GateIndexGen":
				out[st.Field(i)] = true
			}
		}
		if len(out) != 4 {
			t.Fatalf("provision.Record has %d of the four evidence fields", len(out))
		}
		return out
	}
	t.Fatal("the console package does not import provision.Record")
	return nil
}

// isSigninRecord reports whether t is provision.Record, or a pointer to it,
// through any alias: the named types the marshal check builds.
func isSigninRecord(t types.Type) bool {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	n, ok := t.(*types.Named)
	return ok && n.Obj().Name() == "Record" && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == signinRecordPath
}

// jsonName is a struct tag's JSON name, "" for none.
func jsonName(tag string) string {
	name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
	return name
}

// signinJSONField is one field encoding/json would marshal.
type signinJSONField struct {
	name   string
	field  *types.Var
	depth  int
	tagged bool
}

// signinJSONFields is encoding/json's typeFields over st: the fields a
// value marshals, by JSON name, after dominance.
func signinJSONFields(st *types.Struct) []signinJSONField {
	type level struct {
		st    *types.Struct
		depth int
	}
	var all []signinJSONField
	current := []level{{st, 0}}
	visited := map[*types.Struct]bool{}
	for len(current) > 0 {
		var next []level
		for _, l := range current {
			if visited[l.st] {
				continue
			}
			visited[l.st] = true
			for i := 0; i < l.st.NumFields(); i++ {
				f := l.st.Field(i)
				tag := reflect.StructTag(l.st.Tag(i)).Get("json")
				if tag == "-" {
					continue
				}
				ft := types.Unalias(f.Type())
				if p, ok := ft.(*types.Pointer); ok {
					ft = types.Unalias(p.Elem())
				}
				fst, isStruct := ft.Underlying().(*types.Struct)
				if f.Embedded() && !f.Exported() && !isStruct || !f.Embedded() && !f.Exported() {
					continue
				}
				name, _, _ := strings.Cut(tag, ",")
				if name != "" || !f.Embedded() || !isStruct {
					n := name
					if n == "" {
						n = f.Name()
					}
					all = append(all, signinJSONField{n, f, l.depth, name != ""})
					continue
				}
				next = append(next, level{fst, l.depth + 1})
			}
		}
		current = next
	}
	// Dominance: per name, the shallowest; at a tie, the one tagged field;
	// otherwise none.
	byName := map[string][]signinJSONField{}
	for _, f := range all {
		byName[f.name] = append(byName[f.name], f)
	}
	var out []signinJSONField
	for _, fs := range byName {
		min := fs[0].depth
		for _, f := range fs {
			if f.depth < min {
				min = f.depth
			}
		}
		var at, tagged []signinJSONField
		for _, f := range fs {
			if f.depth == min {
				at = append(at, f)
				if f.tagged {
					tagged = append(tagged, f)
				}
			}
		}
		switch {
		case len(at) == 1:
			out = append(out, at[0])
		case len(tagged) == 1:
			out = append(out, tagged[0])
		}
	}
	slices.SortFunc(out, func(a, b signinJSONField) int { return strings.Compare(a.name, b.name) })
	return out
}

// signinEvidenceIn returns the JSON paths at which a value of t can marshal
// an evidence field, following visible fields into nested objects and the
// elements of pointers, slices, arrays and maps. An interface is unknown
// here; the response literal check below covers the literal maps of them.
func signinEvidenceIn(t types.Type, evidence map[*types.Var]bool, path string, seen map[types.Type]bool) []string {
	t = types.Unalias(t)
	switch u := t.(type) {
	case *types.Pointer:
		return signinEvidenceIn(u.Elem(), evidence, path, seen)
	case *types.Slice:
		return signinEvidenceIn(u.Elem(), evidence, path+"[]", seen)
	case *types.Array:
		return signinEvidenceIn(u.Elem(), evidence, path+"[]", seen)
	case *types.Map:
		return signinEvidenceIn(u.Elem(), evidence, path+"{}", seen)
	case *types.Named:
		if seen[t] {
			return nil
		}
		seen[t] = true
		defer delete(seen, t)
		return signinEvidenceIn(u.Underlying(), evidence, path, seen)
	case *types.Struct:
		var out []string
		for _, f := range signinJSONFields(u) {
			if evidence[f.field] {
				out = append(out, path+"."+f.name)
				continue
			}
			out = append(out, signinEvidenceIn(f.field.Type(), evidence, path+"."+f.name, seen)...)
		}
		return out
	}
	return nil
}

// signinRecordWalk type-checks the console package, with overlay's files
// added (path relative to this directory, for the walk's own test). It
// returns the named struct types that embed provision.Record (through any
// alias) and every place that can marshal an evidence field:
//   - a struct, named or anonymous, that has a JSON tag or an embedded
//     field (a response shape), whatever it is called;
//   - writeJSON's body, or a json.Encoder's Encode argument;
//   - a value in a map or slice literal of interface values inside one.
func signinRecordWalk(t *testing.T, overlay map[string]string) (named, problems []string) {
	t.Helper()
	abs, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	over := map[string][]byte{}
	for name, src := range overlay {
		over[filepath.Join(abs, name)] = []byte(src)
	}
	pkgs, err := packages.Load(&packages.Config{Dir: abs, Overlay: over,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo}, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 1 || len(pkgs[0].Errors) > 0 {
		t.Fatalf("loading the console package: %d packages, errors %v", len(pkgs), pkgs[0].Errors)
	}
	pkg := pkgs[0]
	info := pkg.TypesInfo
	evidence := signinEvidenceFields(t, pkg.Types)
	where := func(n ast.Node) string {
		p := pkg.Fset.Position(n.Pos())
		return filepath.Base(p.Filename) + ":" + strconv.Itoa(p.Line)
	}
	report := func(at, what string, typ types.Type) {
		for _, path := range signinEvidenceIn(typ, evidence, "", map[types.Type]bool{}) {
			problems = append(problems, at+": "+what+" can marshal "+path)
		}
	}
	for _, f := range pkg.Syntax {
		names := map[*ast.StructType]string{}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.TypeSpec:
				if st, ok := n.Type.(*ast.StructType); ok {
					names[st] = n.Name.Name
				}
			case *ast.StructType:
				st, ok := info.TypeOf(n).(*types.Struct)
				if !ok {
					return true
				}
				shaped := false
				for i := 0; i < st.NumFields(); i++ {
					fld := st.Field(i)
					shaped = shaped || fld.Embedded() || jsonName(st.Tag(i)) != ""
					if fld.Embedded() && isSigninRecord(fld.Type()) && names[n] != "" {
						named = append(named, names[n])
					}
				}
				if !shaped {
					return true
				}
				label := names[n]
				if label == "" {
					label = "an anonymous struct"
				}
				report(where(n), label, st)
			case *ast.CallExpr:
				var body ast.Expr
				switch fun := n.Fun.(type) {
				case *ast.Ident:
					if fn, ok := info.Uses[fun].(*types.Func); ok && fn.Name() == "writeJSON" && fn.Pkg() == pkg.Types && len(n.Args) == 3 {
						body = n.Args[2]
					}
				case *ast.SelectorExpr:
					if sel := info.Selections[fun]; sel != nil && fun.Sel.Name == "Encode" && len(n.Args) == 1 {
						if p, ok := types.Unalias(sel.Recv()).(*types.Pointer); ok {
							if rn, ok := types.Unalias(p.Elem()).(*types.Named); ok && rn.Obj().Pkg() != nil && rn.Obj().Pkg().Path() == "encoding/json" && rn.Obj().Name() == "Encoder" {
								body = n.Args[0]
							}
						}
					}
				}
				if body == nil {
					return true
				}
				report(where(n), "a response body", info.TypeOf(body))
				ast.Inspect(body, func(m ast.Node) bool {
					lit, ok := m.(*ast.CompositeLit)
					if !ok {
						return true
					}
					var elem types.Type
					switch u := info.TypeOf(lit).Underlying().(type) {
					case *types.Map:
						elem = u.Elem()
					case *types.Slice:
						elem = u.Elem()
					}
					if elem == nil || !types.IsInterface(elem) {
						return true
					}
					for _, e := range lit.Elts {
						if kv, ok := e.(*ast.KeyValueExpr); ok {
							e = kv.Value
						}
						report(where(e), "a response literal", info.TypeOf(e))
					}
					return true
				})
			}
			return true
		})
	}
	slices.Sort(named)
	named = slices.Compact(named)
	slices.Sort(problems)
	return named, slices.Compact(problems)
}

// signinWalkOverlay is a file of every shape the walk must refuse, one per
// declaration: a renamed import, an anonymous wrapper, a raw record, a
// record in a map literal, a record in a named field, a slice of them
// through an Encoder, a view shadowing only the hash, records two untagged
// structs deep, an alias of the record embedded and answered, the record
// embedded under its own JSON name beside all four shadows, and a type
// defined from the record.
const signinWalkOverlay = `package console

import (
	"encoding/json"
	"net/http"

	prov "github.com/carlosframework/platform/internal/provision"
)

type zzRenamed struct{ prov.Record }

func zzAnonymous(w http.ResponseWriter, rec prov.Record) {
	writeJSON(w, http.StatusOK, struct {
		prov.Record
		Token string ` + "`json:\"token\"`" + `
	}{rec, "t"})
}

func zzRaw(w http.ResponseWriter, rec *prov.Record) { writeJSON(w, http.StatusOK, rec) }

func zzMap(w http.ResponseWriter, rec prov.Record) {
	writeJSON(w, http.StatusOK, map[string]any{"record": rec})
}

type zzNested struct {
	Rec prov.Record ` + "`json:\"rec\"`" + `
}

func zzEncode(w http.ResponseWriter, recs []prov.Record) { _ = json.NewEncoder(w).Encode(recs) }

type zzHalf struct {
	prov.Record
	HiddenGate string ` + "`json:\"gate,omitempty\"`" + `
}

type zzUntagged struct{ Inner zzInner }

type zzInner struct{ Recs []*prov.Record }

func zzUntaggedOut(w http.ResponseWriter, v zzUntagged) { writeJSON(w, http.StatusOK, &v) }

type zzRecAlias = prov.Record

type zzAliasView struct{ zzRecAlias }

func zzAliasOut(w http.ResponseWriter, r zzRecAlias) { writeJSON(w, http.StatusOK, r) }

type zzNamedEmbed struct {
	prov.Record        ` + "`json:\"record\"`" + `
	HiddenGate         string    ` + "`json:\"gate,omitempty\"`" + `
	HiddenSignIn       *struct{} ` + "`json:\"signin,omitempty\"`" + `
	HiddenGateSince    int64     ` + "`json:\"gate_since,omitempty\"`" + `
	HiddenGateIndexGen uint64    ` + "`json:\"gate_index_gen,omitempty\"`" + `
}

type zzDefined prov.Record

func zzDefinedOut(w http.ResponseWriter, r zzDefined) { writeJSON(w, http.StatusOK, r) }
`

// signinWalkWant is what the walk must report for the overlay: the four
// evidence keys at each place, with the JSON path that reaches them.
func signinWalkWant() []string {
	var want []string
	add := func(at, what, prefix string, keys ...string) {
		if len(keys) == 0 {
			keys = []string{"gate", "gate_index_gen", "gate_since", "signin"}
		}
		for _, k := range keys {
			want = append(want, "zz_signin_walk_overlay.go:"+at+": "+what+" can marshal "+prefix+"."+k)
		}
	}
	add("10", "zzRenamed", "")
	add("13", "an anonymous struct", "")
	add("13", "a response body", "")
	add("19", "a response body", "")
	add("22", "a response literal", "")
	add("25", "zzNested", ".rec")
	add("29", "a response body", "[]")
	add("31", "zzHalf", "", "gate_index_gen", "gate_since", "signin")
	add("40", "a response body", ".Inner.Recs[]")
	add("44", "zzAliasView", "")
	add("46", "a response body", "")
	add("48", "zzNamedEmbed", ".record")
	add("58", "a response body", "")
	slices.Sort(want)
	return want
}

// TestSigninViewsWalkCatches: the walk finds each shape in the overlay, by
// type and by the JSON path that reaches the evidence, and nothing in the
// console's own files (whose untagged structs with records, such as
// fleetView, reach no response).
func TestSigninViewsWalkCatches(t *testing.T) {
	named, problems := signinRecordWalk(t, map[string]string{"zz_signin_walk_overlay.go": signinWalkOverlay})
	if want := signinWalkWant(); !slices.Equal(problems, want) {
		t.Fatalf("the walk found:\n  %s\nwant:\n  %s", strings.Join(problems, "\n  "), strings.Join(want, "\n  "))
	}
	for _, n := range []string{"zzRenamed", "zzHalf", "zzAliasView", "zzNamedEmbed"} {
		if !slices.Contains(named, n) {
			t.Errorf("named types %q miss %s", named, n)
		}
	}
}
