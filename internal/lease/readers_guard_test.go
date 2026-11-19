package lease_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// G4 (spec 2026-11-12 region HA storage generations, §2 and §6.1): every
// reader finds a replica through head.json, by one function, and binds the
// generation it resolved. Once a host has head.json its replica is under
// <loc>/g-<N>/, so a Litestream client built at <loc> directly reads the
// root, a frozen predecessor. This guard parses the module's non-test Go
// source and refuses every way of building such a client outside the
// lease package's own builders.

const (
	lsS3Path    = "github.com/benbjohnson/litestream/s3"
	lsPath      = "github.com/benbjohnson/litestream"
	leasePath   = "github.com/carlosframework/platform/internal/lease"
	leaseDir    = "internal/lease"
	endpointGo  = "internal/lease/endpoint.go"
	builderFunc = "newReplicaClient"
)

// guardAllowedFiles may call newReplicaClient anywhere: the resolver, and
// the take that starts a generation.
var guardAllowedFiles = map[string]bool{
	"internal/lease/resolve.go": true,
	"internal/lease/gentake.go": true,
}

// guardAllowedFuncs are the writer's builders: the held lease's store and
// its two bindings.
var guardAllowedFuncs = map[string]bool{
	"Held.newStore":       true,
	"Held.BindGeneration": true,
	"Held.BindRoot":       true,
}

// readerGuardFindings reports every prohibited construction in f, whose
// module-relative path is rel.
func readerGuardFindings(fset *token.FileSet, f *ast.File, rel string) []string {
	var out []string
	report := func(n ast.Node, what string) {
		out = append(out, fset.Position(n.Pos()).String()+": "+what)
	}
	s3Names, lsNames, leaseNames := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		var name string
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch p {
		case lsS3Path:
			if name == "." {
				report(imp, "dot import of litestream/s3")
				continue
			}
			if name == "" {
				name = "s3"
			}
			s3Names[name] = true
		case lsPath:
			if name == "." {
				report(imp, "dot import of litestream")
				continue
			}
			if name == "" {
				name = "litestream"
			}
			lsNames[name] = true
		case leasePath:
			if name == "." {
				report(imp, "dot import of lease")
				continue
			}
			if name == "" {
				name = "lease"
			}
			leaseNames[name] = true
		}
	}
	inLease := filepath.ToSlash(filepath.Dir(rel)) == leaseDir && f.Name.Name == "lease"

	// sel reports whether n is pkg.name for one of names.
	sel := func(n ast.Node, names map[string]bool, name string) bool {
		s, ok := n.(*ast.SelectorExpr)
		if !ok || s.Sel.Name != name {
			return false
		}
		id, ok := s.X.(*ast.Ident)
		return ok && names[id.Name]
	}
	isReplicaClientType := func(n ast.Expr) bool {
		if st, ok := n.(*ast.StarExpr); ok {
			n = st.X
		}
		return sel(n, s3Names, "ReplicaClient")
	}

	check := func(scope string, root ast.Node) {
		ast.Inspect(root, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				switch {
				case sel(n, s3Names, "NewReplicaClient") && rel != endpointGo:
					report(n, "litestream/s3 NewReplicaClient outside "+endpointGo)
				case sel(n, s3Names, "NewReplicaClientFromURL"):
					report(n, "litestream/s3 NewReplicaClientFromURL")
				case sel(n, lsNames, "NewReplicaClientFromURL"):
					report(n, "litestream NewReplicaClientFromURL")
				case sel(n, leaseNames, "ReadReplicaClient"):
					report(n, "lease.ReadReplicaClient")
				}
			case *ast.CompositeLit:
				if n.Type != nil && isReplicaClientType(n.Type) {
					report(n, "a litestream/s3 ReplicaClient literal")
				}
			case *ast.CallExpr:
				if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "new" && len(n.Args) == 1 && isReplicaClientType(n.Args[0]) {
					report(n, "new(litestream/s3 ReplicaClient)")
				}
			case *ast.Ident:
				if !inLease || guardAllowedFiles[rel] {
					return true
				}
				switch n.Name {
				case builderFunc:
					if !guardAllowedFuncs[scope] {
						report(n, builderFunc+" in "+scope)
					}
				case builderFunc + "ForUID":
					if scope != "endpoint.newReplicaClient" {
						report(n, builderFunc+"ForUID in "+scope)
					}
				}
			}
			return true
		})
	}

	base := strings.TrimSuffix(filepath.Base(rel), ".go")
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			// A package-level declaration: its scope is the name it
			// declares (a var holding a func literal is a reader too).
			gd, _ := d.(*ast.GenDecl)
			if gd == nil {
				continue
			}
			for _, spec := range gd.Specs {
				scope := base + ".<package scope>"
				if vs, ok := spec.(*ast.ValueSpec); ok && len(vs.Names) > 0 {
					scope = vs.Names[0].Name
				}
				check(scope, spec)
			}
			continue
		}
		scope := fd.Name.Name
		if fd.Recv != nil && len(fd.Recv.List) == 1 {
			t := fd.Recv.List[0].Type
			if st, ok := t.(*ast.StarExpr); ok {
				t = st.X
			}
			if id, ok := t.(*ast.Ident); ok {
				scope = id.Name + "." + scope
			}
		} else if rel == endpointGo {
			scope = "endpoint." + scope
		}
		// The declaration's own name is not a use.
		if fd.Recv != nil {
			check(scope, fd.Recv)
		}
		check(scope, fd.Type)
		if fd.Body != nil {
			check(scope, fd.Body)
		}
	}
	return out
}

// moduleRoot is the directory holding go.mod, two levels above this
// package.
func moduleRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root %s: %v", root, err)
	}
	return root
}

func TestNoReaderBuildsAClientAtTheLocation(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	var findings []string
	parsed := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if p == root {
				return nil
			}
			if name == "testdata" || name == "vendor" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
				return filepath.SkipDir // another module
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		parsed++
		findings = append(findings, readerGuardFindings(fset, f, filepath.ToSlash(rel))...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if parsed < 500 {
		t.Fatalf("parsed only %d files; the walk is not reaching the module", parsed)
	}
	if len(findings) > 0 {
		sort.Strings(findings)
		t.Fatalf("replica clients built outside the resolver (G4):\n%s", strings.Join(findings, "\n"))
	}
}

// The guard must catch each prohibited form: one fixture per form, never
// compiled (testdata, .go.txt), each parsed as if it sat at the path the
// table names. The allowed fixture must pass.
func TestReaderGuardCatchesEachForm(t *testing.T) {
	cases := []struct {
		fixture, as string
		want        []string // substrings, one per expected finding
	}{
		{"alias_new_client.go.txt", "internal/console/x.go", []string{"NewReplicaClient outside"}},
		{"default_name_literal.go.txt", "internal/host/x.go", []string{"ReplicaClient literal", "ReplicaClient literal"}},
		{"new_builtin.go.txt", "internal/ops/x.go", []string{"new(litestream/s3 ReplicaClient)"}},
		{"from_url.go.txt", "internal/dbreads/x.go", []string{"s3 NewReplicaClientFromURL", "litestream NewReplicaClientFromURL"}},
		{"read_replica_client.go.txt", "internal/ops/x.go", []string{"lease.ReadReplicaClient", "lease.ReadReplicaClient"}},
		{"dot_import.go.txt", "internal/host/x.go", []string{"dot import of litestream/s3"}},
		{"lease_builder_call.go.txt", "internal/lease/check.go", []string{"newReplicaClient in HasReplica", "newReplicaClient in verifyReplicaClient", "newReplicaClientForUID in Restore"}},
		{"lease_new_client.go.txt", "internal/lease/lease.go", []string{"NewReplicaClient outside"}},
		{"allowed.go.txt", "internal/lease/claimgeneration.go", nil},
	}
	for _, c := range cases {
		t.Run(c.fixture, func(t *testing.T) {
			src, err := os.ReadFile(filepath.Join("testdata", "readerguard", c.fixture))
			if err != nil {
				t.Fatal(err)
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, c.fixture, src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			got := readerGuardFindings(fset, f, c.as)
			if len(got) != len(c.want) {
				t.Fatalf("findings %q, want %d matching %q", got, len(c.want), c.want)
			}
			sort.Strings(got)
			used := make([]bool, len(got))
		next:
			for _, w := range c.want {
				for i, g := range got {
					if !used[i] && strings.Contains(g, w) {
						used[i] = true
						continue next
					}
				}
				t.Fatalf("no finding matches %q in %q", w, got)
			}
		})
	}
}
