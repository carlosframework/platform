package registrar_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCoreImportsNoProviders(t *testing.T) {
	for _, name := range []string{"registrar", "zonehost", "domainreg"} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join("..", name)
			if _, err := os.Stat(dir); os.IsNotExist(err) && name != "registrar" {
				t.Skip("package has not been implemented yet")
			} else if err != nil {
				t.Fatal(err)
			}
			for _, violation := range providerImports(t, dir) {
				t.Error(violation)
			}
		})
	}
}

func providerImports(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var violations []string
	parsed := 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		parsed++
		for _, imp := range file.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			for _, prefix := range []string{
				"github.com/aws",
				"github.com/carlosframework/platform/internal/registrar/openprovider",
				"github.com/carlosframework/platform/internal/zonehost/route53zones",
			} {
				if p == prefix || strings.HasPrefix(p, prefix+"/") {
					violations = append(violations, path+" imports "+p)
				}
			}
		}
	}
	if parsed == 0 {
		t.Fatalf("no production Go files checked in %s", dir)
	}
	return violations
}

func TestProviderBoundaryDetectsImports(t *testing.T) {
	for _, path := range []string{
		"github.com/aws/aws-sdk-go-v2/service/route53",
		"github.com/carlosframework/platform/internal/registrar/openprovider",
		"github.com/carlosframework/platform/internal/zonehost/route53zones",
	} {
		t.Run(path, func(t *testing.T) {
			dir := t.TempDir()
			src := "//go:build windows\n\npackage core\nimport alias " + strconv.Quote(path) + "\n"
			if err := os.WriteFile(filepath.Join(dir, "core_windows.go"), []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := providerImports(t, dir); len(got) != 1 {
				t.Fatalf("violations = %v, want one for %s", got, path)
			}
		})
	}
}
