package fakevendor_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/carlosframework/platform"

// testingImporters are the packages of the carlos binary that import
// "testing" today: internal/cgroup, for its testing.Testing() guards on
// test-only seams. The list may shrink, never grow: nothing test-only, the
// fake vendor's tests included, may reach the binary through another.
var testingImporters = []string{module + "/internal/cgroup"}

// goList runs go list -deps -f format pkg from the module root for goos,
// one line per package.
func goList(t *testing.T, goos, format, pkg string) []string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not on PATH")
	}
	gomod, err := exec.Command(goBin, "env", "GOMOD").Output()
	if err != nil || len(bytes.TrimSpace(gomod)) == 0 {
		t.Fatalf("go env GOMOD: %v", err)
	}
	cmd := exec.Command(goBin, "list", "-deps", "-f", format, pkg)
	cmd.Dir = filepath.Dir(string(bytes.TrimSpace(gomod)))
	cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps %s (GOOS=%s): %v: %s", pkg, goos, err, stderr.String())
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")
}

// TestNoTestingInTheBinary: the fake vendor imports neither testing nor
// net/http/httptest, so the carlos binary can link it; the binary links it
// (carlos inference fake-vendor), never vendortest or httptest, and no
// package of it but testingImporters imports testing. go list -deps names
// non-test imports only, for each GOOS the release builds.
func TestNoTestingInTheBinary(t *testing.T) {
	for _, dep := range goList(t, "linux", "{{.ImportPath}}", "./internal/inference/fakevendor") {
		if dep == "testing" || dep == "net/http/httptest" {
			t.Errorf("internal/inference/fakevendor links %s", dep)
		}
	}
	for _, goos := range []string{"linux", "darwin", "windows"} {
		var importers []string
		deps := map[string]bool{}
		for _, line := range goList(t, goos, `{{.ImportPath}}{{range .Imports}} {{.}}{{end}}`, ".") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			deps[fields[0]] = true
			if fields[0] != "testing" && slices.Contains(fields[1:], "testing") {
				importers = append(importers, fields[0])
			}
		}
		if !deps[module] || !deps[module+"/internal/inference/fakevendor"] {
			t.Fatalf("GOOS=%s: go list -deps . lists neither the root package nor the fake vendor it runs", goos)
		}
		for _, banned := range []string{"net/http/httptest", module + "/internal/inference/vendortest"} {
			if deps[banned] {
				t.Errorf("GOOS=%s: the carlos binary links %s", goos, banned)
			}
		}
		slices.Sort(importers)
		for _, p := range importers {
			if !slices.Contains(testingImporters, p) {
				t.Errorf("GOOS=%s: %s imports testing, and the carlos binary links it", goos, p)
			}
		}
	}
}
