package inference

import (
	"bytes"
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The gateway's provider boundary (spec §11, R1): nothing under
// internal/inference reaches a cloud SDK, nor the platform packages that
// wrap one. internal/release is on the list because it imports the AWS SDK
// (R1); plan 3's inferencebox wires a release.Store in from outside.
const inferenceModule = "github.com/carlosframework/platform/internal/inference"

var forbiddenInferenceImports = []string{
	"github.com/aws/",
	"github.com/carlosframework/platform/internal/rootaws",
	"github.com/carlosframework/platform/internal/s3compat",
	"github.com/carlosframework/platform/internal/lease",
	"github.com/carlosframework/platform/internal/release",
}

// forbiddenInferenceImport reports the rule path matches, if any. A trailing
// "/" rule is a prefix; any other rule matches the package and its
// subpackages, so internal/releasefoo would not match internal/release.
func forbiddenInferenceImport(path string) (string, bool) {
	for _, rule := range forbiddenInferenceImports {
		if strings.HasSuffix(rule, "/") {
			if strings.HasPrefix(path, rule) {
				return rule, true
			}
			continue
		}
		if path == rule || strings.HasPrefix(path, rule+"/") {
			return rule, true
		}
	}
	return "", false
}

// TestInferenceImportsNoCloudSDK is the boundary, after
// internal/edge/asset_boundary_test.go. It checks two things:
//
//   - go list -deps over internal/inference/... (no -test: plan 2's tests
//     may import internal/release for DirStore) lists no forbidden package,
//     and does list internal/inference and modernc.org/sqlite, so an empty
//     listing cannot pass;
//   - every non-test .go file under this directory, parsed with go/parser
//     whatever its build tags, imports no forbidden package directly, so a
//     failure names the file. Each package go list reports must have had a
//     file parsed.
func TestInferenceImportsNoCloudSDK(t *testing.T) {
	pattern := inferenceModule + "/..."

	cmd := exec.Command("go", "list", "-deps", pattern)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v: %s", pattern, err, stderr.String())
	}
	deps := strings.Fields(string(out))
	sawSelf, sawSQLite := false, false
	for _, p := range deps {
		switch p {
		case inferenceModule:
			sawSelf = true
		case "modernc.org/sqlite":
			sawSQLite = true
		}
		if rule, bad := forbiddenInferenceImport(p); bad {
			t.Errorf("%s depends on %s (forbidden: %s)", pattern, p, rule)
		}
	}
	if !sawSelf || !sawSQLite {
		t.Fatalf("go list -deps %s did not list %s and modernc.org/sqlite; got %q", pattern, inferenceModule, deps)
	}

	// The packages whose files the second loop must reach.
	cmd = exec.Command("go", "list", "-f", "{{.ImportPath}}", pattern)
	stderr.Reset()
	cmd.Stderr = &stderr
	out, err = cmd.Output()
	if err != nil {
		t.Fatalf("go list %s: %v: %s", pattern, err, stderr.String())
	}
	pkgs := strings.Fields(string(out))
	if len(pkgs) == 0 {
		t.Fatalf("go list %s listed no packages", pattern)
	}

	parsedDirs := map[string]bool{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != "." && (name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		af, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		parsedDirs[filepath.ToSlash(filepath.Dir(path))] = true
		for _, imp := range af.Imports {
			ip, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s: import %s: %v", path, imp.Path.Value, err)
			}
			if rule, bad := forbiddenInferenceImport(ip); bad {
				t.Errorf("%s imports %s (forbidden: %s)", path, ip, rule)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/inference: %v", err)
	}

	// Not vacuous: every package go list reports had its files parsed.
	var missed []string
	for _, p := range pkgs {
		rel := strings.TrimPrefix(strings.TrimPrefix(p, inferenceModule), "/")
		if rel == "" {
			rel = "."
		}
		if !parsedDirs[rel] {
			missed = append(missed, p)
		}
	}
	sort.Strings(missed)
	if len(missed) > 0 {
		t.Errorf("no non-test file parsed for %q", missed)
	}
}
