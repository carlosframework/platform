package pageindex

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// pageKeyOwners are the only directories whose code may build page keys.
var pageKeyOwners = []string{"internal/pageindex", "internal/assetcache"}

// pageKeyMarks are what code that builds page keys has to mention: the
// prefix constant, or the prefix as a string literal.
var pageKeyMarks = []string{"PageGenPrefix", `"page:`, "`page:"}

// pageKeyMentions walks root's .go files and returns, sorted and relative
// to root with forward slashes, those outside pageKeyOwners that mention a
// pageKeyMark. It skips test files and the vendor, node_modules, testdata
// and dot directories.
func pageKeyMentions(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, owner := range pageKeyOwners {
			if strings.HasPrefix(rel, owner+"/") {
				return nil
			}
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, mark := range pageKeyMarks {
			if strings.Contains(string(src), mark) {
				out = append(out, rel)
				break
			}
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}

// moduleRoot is the nearest directory above this file holding a go.mod.
func moduleRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller found no file")
	}
	for dir := filepath.Dir(file); ; {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir {
			t.Fatalf("no go.mod above %s", file)
		}
		dir = up
	}
}

// TestOnlyPageindexBuildsPageKeys: no code outside internal/pageindex and
// internal/assetcache mentions the page key prefix, so nothing else can
// publish, find or delete a page behind the index's back.
func TestOnlyPageindexBuildsPageKeys(t *testing.T) {
	root := moduleRoot(t)
	got, err := pageKeyMentions(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range got {
		t.Errorf("%s mentions the page key prefix; only %v may build page keys", rel, pageKeyOwners)
	}
}

// TestPageKeyGuardFixtures: the guard's scan finds a mention outside the
// owners, by the constant or by a literal, and leaves alone the owners, test
// files, vendored code and a directory whose name only begins like an owner's.
func TestPageKeyGuardFixtures(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":                             "module example.com/m\n",
		"internal/edge/literal.go":           "package edge\n\nvar k = \"page:web-1:1:2\"\n",
		"internal/edge/raw.go":               "package edge\n\nvar k = `page:web-1`\n",
		"internal/edge/constant.go":          "package edge\n\nvar p = assetcache.PageGenPrefix\n",
		"internal/edge/clean.go":             "package edge\n\nvar s = \"pages\"\n",
		"internal/edge/literal_test.go":      "package edge\n\nvar k = \"page:web-1:1:2\"\n",
		"internal/pageindex/owner.go":        "package pageindex\n\nvar p = assetcache.PageGenPrefix\n",
		"internal/assetcache/owner.go":       "package assetcache\n\nconst PageGenPrefix = \"page:\"\n",
		"internal/pageindexer/lookalike.go":  "package pageindexer\n\nvar k = \"page:x\"\n",
		"vendor/example.com/v/vendored.go":   "package v\n\nvar k = \"page:x\"\n",
		"internal/edge/testdata/fixture.go":  "package fixture\n\nvar k = \"page:x\"\n",
		".claude/worktrees/other/x/other.go": "package x\n\nvar k = \"page:x\"\n",
	}
	for rel, src := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := pageKeyMentions(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"internal/edge/constant.go",
		"internal/edge/literal.go",
		"internal/edge/raw.go",
		"internal/pageindexer/lookalike.go",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("pageKeyMentions = %v, want %v", got, want)
	}
}
