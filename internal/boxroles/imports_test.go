package boxroles

import (
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

func TestAdmissionCoreImports(t *testing.T) {
	for _, dir := range []string{".", "../groupadmission"} {
		pkgs, err := parser.ParseDir(token.NewFileSet(), dir, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pkgs {
			for name, f := range p.Files {
				for _, imp := range f.Imports {
					path, _ := strconv.Unquote(imp.Path.Value)
					if strings.Contains(path, "aws") || strings.HasSuffix(path, "/release") {
						t.Errorf("%s imports %s", name, path)
					}
				}
			}
		}
	}
}
