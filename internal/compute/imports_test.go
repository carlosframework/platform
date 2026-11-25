package compute

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestManagedCoreImports(t *testing.T) {
	for _, dir := range []string{".", "../fleetstore", "../console", "../managedboot", "../managedboot/boottest"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || (dir == "../console" && !strings.HasPrefix(name, "managed")) {
				continue
			}
			path := filepath.Join(dir, name)
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range f.Imports {
				value, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(value, "github.com/aws/") {
					t.Errorf("%s imports %s", path, value)
				}
			}
		}
	}
}
