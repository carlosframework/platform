package instancectl

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Root never writes systemd's control directory. carlos-instance-control
// .service cannot write /run/systemd/system.control (ProtectSystem=strict;
// its ReadWritePaths are /run/carlos-control and /run/systemd/system), so
// the generation start's old tidying of <unit>.d there failed every start
// with EROFS once the directory existed (Astra's census review, P1). Only
// PID 1 writes there, for root's `set-property --runtime`; root only reads
// what it left, through TrustedDropinReader (read-only, no symlink
// followed). A behavioural test cannot see the read-only mount outside the
// real unit, so this guard is structural: in every non-test source of
// instance control and of internal/host (whose root half runs in the same
// unit), the directory is named, by RuntimeControlDir or by its literal
// path, only in the const itself and in the read paths listed here. The
// raw removal guard (rootfs_removal_guard_test.go) separately keeps any
// unlisted removal out of this package.
var controlDirReaders = map[string]bool{
	"instancectl.TrustedDropinReader.Read":     true,
	"instancectl.TrustedDropinReader.ReadPath": true,
	"host.claimNudgeDropinPath":                true, // the claim checks' read of root's nudge, through ReadPath
	"instancectl.Server.workerSliceResidue":    true, // one Lstat of a worker slice's directory there; `systemctl revert` does the removing (process sizes, spec §6.6; ruling C6)
}

const controlDirLiteral = "/run/systemd/system.control"

// controlDirUses names every place in files that names the control
// directory outside its const declaration and controlDirReaders.
func controlDirUses(fset *token.FileSet, pkg string, files map[string]*ast.File) []string {
	var bad []string
	for _, f := range files {
		for _, d := range f.Decls {
			owner := pkg + ".<package level>"
			if fn, ok := d.(*ast.FuncDecl); ok {
				owner = pkg + "." + fn.Name.Name
				if fn.Recv != nil && len(fn.Recv.List) == 1 {
					t := fn.Recv.List[0].Type
					if s, ok := t.(*ast.StarExpr); ok {
						t = s.X
					}
					if id, ok := t.(*ast.Ident); ok {
						owner = pkg + "." + id.Name + "." + fn.Name.Name
					}
				}
			}
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST && len(g.Specs) == 1 {
				if v, ok := g.Specs[0].(*ast.ValueSpec); ok && len(v.Names) == 1 && v.Names[0].Name == "RuntimeControlDir" {
					continue // the declaration itself
				}
			}
			if controlDirReaders[owner] {
				continue
			}
			ast.Inspect(d, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.Ident:
					if x.Name == "RuntimeControlDir" {
						bad = append(bad, fset.Position(x.Pos()).String()+" "+owner+" names RuntimeControlDir")
					}
				case *ast.SelectorExpr:
					if x.Sel.Name == "RuntimeControlDir" {
						bad = append(bad, fset.Position(x.Pos()).String()+" "+owner+" names RuntimeControlDir")
						return false
					}
				case *ast.BasicLit:
					if x.Kind == token.STRING {
						if s, err := strconv.Unquote(x.Value); err == nil && strings.Contains(s, controlDirLiteral) {
							bad = append(bad, fset.Position(x.Pos()).String()+" "+owner+" names "+controlDirLiteral)
						}
					}
				}
				return true
			})
		}
	}
	sort.Strings(bad)
	return bad
}

func parseNonTest(t *testing.T, fset *token.FileSet, dir string) map[string]*ast.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*ast.File{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files[path] = f
	}
	return files
}

func TestInstanceControlNeverWritesTheControlDir(t *testing.T) {
	fset := token.NewFileSet()
	var bad []string
	for pkg, dir := range map[string]string{"instancectl": ".", "host": "../host"} {
		bad = append(bad, controlDirUses(fset, pkg, parseNonTest(t, fset, dir))...)
	}
	if len(bad) > 0 {
		t.Fatalf("the control directory is named outside its readers:\n  %s", strings.Join(bad, "\n  "))
	}
}

// The guard sees the shape the P1 defect had: a production default naming
// the directory for a remover, and a remover joining a literal path.
func TestControlDirGuardCatchesTheOldTidying(t *testing.T) {
	for name, src := range map[string]string{
		"a default naming the const": `package instancectl
func runWithClaim() { _ = Server{ControlDropInDir: RuntimeControlDir} }`,
		"a remover on the literal path": `package instancectl
import ("os"; "path/filepath")
func (s *Server) removeGenControlDropIn(unit string) error { return os.RemoveAll(filepath.Join("/run/systemd/system.control", unit+".d")) }`,
		"a qualified name in host": `package instancectl
func clear() { _ = instancectl.RuntimeControlDir }`,
	} {
		t.Run(name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "x.go", src, 0)
			if err != nil {
				t.Fatal(err)
			}
			if bad := controlDirUses(fset, "instancectl", map[string]*ast.File{"x.go": f}); len(bad) == 0 {
				t.Fatal("the guard missed it")
			}
		})
	}
}
