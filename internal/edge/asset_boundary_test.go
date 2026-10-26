package edge

import (
	"bytes"
	"go/parser"
	"go/token"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestAssetCodeImportsNoAWSSDK is the asset cache's provider boundary (spec
// §9): the store and the edge's asset code import no AWS SDK package. It
// checks two things:
//
//   - every package internal/assetcache reaches (go list -deps, by its full
//     import path, since the test runs in this package's directory) is
//     outside github.com/aws/;
//   - the imports of this directory's asset*.go files (not _test.go), parsed
//     with go/parser, are outside github.com/aws/ too.
//
// It does not check internal/edge as a whole, which imports the AWS SDK for
// its Route 53 adapter (route53dns.go). The no-AWS-configuration run is
// Task 9's e2e (asset_e2e_test.go).
func TestAssetCodeImportsNoAWSSDK(t *testing.T) {
	const awsPrefix = "github.com/aws/"
	const store = "github.com/carlosframework/platform/internal/assetcache"

	cmd := exec.Command("go", "list", "-deps", store)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v: %s", store, err, stderr.String())
	}
	deps := strings.Fields(string(out))
	sawStore := false
	for _, p := range deps {
		if p == store {
			sawStore = true
		}
		if strings.HasPrefix(p, awsPrefix) {
			t.Errorf("%s depends on %s", store, p)
		}
	}
	if !sawStore {
		t.Fatalf("go list -deps %s did not list the package itself; got %q", store, deps)
	}

	files, err := filepath.Glob("asset*.go")
	if err != nil {
		t.Fatal(err)
	}
	var parsed []string
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		parsed = append(parsed, f)
		for _, imp := range af.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s: import %s: %v", f, imp.Path.Value, err)
			}
			if strings.HasPrefix(path, awsPrefix) {
				t.Errorf("%s imports %s", f, path)
			}
		}
	}
	// Not vacuous: the five files the plan names are among those checked.
	sort.Strings(parsed)
	for _, want := range []string{"assetadmit.go", "assetarm.go", "assetcatch.go", "assetfill.go", "assetserve.go"} {
		if i := sort.SearchStrings(parsed, want); i == len(parsed) || parsed[i] != want {
			t.Errorf("%s was not checked; checked %q", want, parsed)
		}
	}
}
