package signin

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	gateImport        = "github.com/carlosframework/platform/internal/gate"
	controlnameImport = "github.com/carlosframework/platform/internal/controlname"
)

// importsOf lists the imports of the non-test Go files in dir.
func importsOf(t *testing.T, dir string) map[string][]string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	fset := token.NewFileSet()
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, n), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range f.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			out[p] = append(out[p], n)
		}
	}
	return out
}

// TestSigninImports pins the package direction (pre-flight ruling F9):
// internal/signin may import the standard library, golang.org/x/crypto,
// internal/gate and the leaf internal/controlname (controller ruling, Task 5
// fix round 1), nothing else, so edge, console and the root binary can all
// import it without a cycle and it does no I/O of its own. internal/gate
// never imports internal/signin.
func TestSigninImports(t *testing.T) {
	got := importsOf(t, ".")
	if len(got) == 0 {
		t.Fatal("no imports found: wrong directory?")
	}
	for p, files := range got {
		first, _, _ := strings.Cut(p, "/")
		switch {
		case !strings.Contains(first, "."): // standard library
			if p == "os" || p == "net/http" || strings.HasPrefix(p, "os/") || p == "io/fs" {
				t.Errorf("%v import %q: signin does no I/O", files, p)
			}
		case p == gateImport, p == controlnameImport, strings.HasPrefix(p, "golang.org/x/crypto/"):
		default:
			t.Errorf("%v import %q: only stdlib, golang.org/x/crypto, internal/gate and internal/controlname are allowed", files, p)
		}
	}
	for p, files := range importsOf(t, filepath.Join("..", "gate")) {
		if strings.HasSuffix(p, "/internal/signin") {
			t.Errorf("internal/gate %v imports %q: gate never imports signin", files, p)
		}
	}
}
