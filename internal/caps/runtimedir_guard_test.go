package caps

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

// runtimeDirectorySite is one file allowed to spell systemd's
// RuntimeDirectory, with how many times and why.
type runtimeDirectorySite struct {
	kind  string // "writer" hands out a /run directory; "reader" only reads the property back
	count int    // exact number of sites (runtimeDirectorySites) in the file
	why   string
}

// runtimeDirectorySites is every reviewed place RuntimeDirectory is spelled.
// ReservedRuntimeDir is the one gate on which /run directory an app may own,
// and it only holds if apps reach RuntimeDirectory= through RenderService
// alone (ValidCapabilities). Every other writer names a platform directory
// under the reserved carlos- prefix. A new file, or a new site in a listed
// file, is a possible new way to hand out a /run directory, so it fails
// TestRuntimeDirectoryRenderSites until it is reviewed and the count here
// changed (hub console spec §4a).
//
// The guard is a tripwire, not the authority: a spelling assembled from
// named constants or at run time escapes it. The authority is
// ValidCapabilities at ship, adopt, converge and render, and root's
// exclusivity check over the box's capability drop-ins
// (internal/host/consolefleet.go).
var runtimeDirectorySites = map[string]runtimeDirectorySite{
	"internal/caps/render.go":               {"writer", 1, "app runtime_dir, behind ValidCapabilities"},
	"internal/consolefleet/consolefleet.go": {"writer", 1, "root's console drop-in, carlos-console"},
	"internal/demobuild/gvisor.go":          {"reader", 1, "asserts the gVisor build unit has none (root makes its runsc state directory)"},
	"infra/devbox/carlos-devbox.service":    {"writer", 1, "carlos-devbox"},
	"internal/caps/converge.go":             {"reader", 3, "scanClaims, dropInHas and RuntimeDirClaimant read claims back"},
	"internal/host/consolefleet.go":         {"reader", 3, "root's console step reads console.service's property and names it in reasons"},
	"internal/instancectl/gvisorunit.go":    {"reader", 1, "checks the gVisor unit's properties"},
	// The inference gateway's own units (platform inference design §5.1):
	// platform directories under the carlos- prefix ReservedRuntimeDir
	// closes to every app's runtime_dir.
	"internal/host/units/carlos-inference.service":            {"writer", 1, "carlos-inference (0700), the gateway's root-only control socket directory"},
	"internal/host/units/carlos-inference-litestream.service": {"writer", 1, "carlos-inference-litestream (0700), the replicator's generated litestream config"},
	"internal/inferencebox/replicate.go":                      {"reader", 1, "names RuntimeDirectory= in the replicator's error for a missing $RUNTIME_DIRECTORY; hands out nothing"},
}

// runtimeDirSite is one spelling found in a file, and the directory it
// assigns when the site carries one ("" when built from a variable).
type runtimeDirSite struct{ value string }

// goRuntimeDirSites finds every site in Go source: a string literal
// containing RuntimeDirectory (outside a + chain), a + chain of string
// literals whose folded value contains it (a split spelling counts once),
// and a composite-literal key "RuntimeDirectory" with its value literal.
// The key of a property map is itself a string literal, so it is counted
// as the key site only. RuntimeDirectoryMode and RuntimeDirectoryPreserve
// are not sites: they hand out nothing.
func goRuntimeDirSites(src []byte) ([]runtimeDirSite, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "src.go", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var sites []runtimeDirSite
	inChain := map[*ast.BasicLit]bool{}
	isKey := map[*ast.BasicLit]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.KeyValueExpr:
			k, ok := n.Key.(*ast.BasicLit)
			if !ok || k.Kind != token.STRING {
				return true
			}
			if key, _ := strconv.Unquote(k.Value); key == "RuntimeDirectory" {
				isKey[k] = true
				value := ""
				if v, ok := n.Value.(*ast.BasicLit); ok && v.Kind == token.STRING {
					value, _ = strconv.Unquote(v.Value)
				}
				sites = append(sites, runtimeDirSite{value})
			}
		case *ast.BinaryExpr:
			if n.Op != token.ADD {
				return true
			}
			lits, folded, ok := foldStringChain(n)
			if !ok {
				// A chain with a variable in it: its literals still count
				// one by one below.
				return true
			}
			for _, l := range lits {
				inChain[l] = true
			}
			if hasRuntimeDirectory(folded) {
				sites = append(sites, runtimeDirectoryAssignments(folded)...)
			}
			return false
		case *ast.BasicLit:
			if n.Kind != token.STRING || inChain[n] || isKey[n] {
				return true
			}
			if v, err := strconv.Unquote(n.Value); err == nil && hasRuntimeDirectory(v) {
				sites = append(sites, runtimeDirectoryAssignments(v)...)
			}
		}
		return true
	})
	return sites, nil
}

// foldStringChain folds a + chain made only of string literals.
func foldStringChain(e ast.Expr) (lits []*ast.BasicLit, folded string, ok bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return nil, "", false
		}
		v, err := strconv.Unquote(e.Value)
		return []*ast.BasicLit{e}, v, err == nil
	case *ast.ParenExpr:
		return foldStringChain(e.X)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return nil, "", false
		}
		l, lv, lok := foldStringChain(e.X)
		r, rv, rok := foldStringChain(e.Y)
		return append(l, r...), lv + rv, lok && rok
	}
	return nil, "", false
}

// hasRuntimeDirectory: the property itself, not Mode or Preserve.
func hasRuntimeDirectory(s string) bool {
	for rest := s; ; {
		i := strings.Index(rest, "RuntimeDirectory")
		if i < 0 {
			return false
		}
		rest = rest[i+len("RuntimeDirectory"):]
		if !strings.HasPrefix(rest, "Mode") && !strings.HasPrefix(rest, "Preserve") {
			return true
		}
	}
}

// runtimeDirectoryAssignments is one site per RuntimeDirectory= line in s
// with its value, or one valueless site when s spells the name without
// assigning on a line (a prefix a variable completes, or a key name).
func runtimeDirectoryAssignments(s string) []runtimeDirSite {
	var out []runtimeDirSite
	for _, line := range strings.Split(s, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "RuntimeDirectory="); ok {
			out = append(out, runtimeDirSite{strings.TrimSpace(v)})
		}
	}
	if len(out) == 0 {
		out = append(out, runtimeDirSite{})
	}
	return out
}

// unitRuntimeDirSites is one site per RuntimeDirectory= line of a unit file.
func unitRuntimeDirSites(raw []byte) []runtimeDirSite {
	var out []runtimeDirSite
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "RuntimeDirectory="); ok {
			out = append(out, runtimeDirSite{strings.TrimSpace(v)})
		}
	}
	return out
}

func TestRuntimeDirectoryRenderSites(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string][]runtimeDirSite{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "vendor" || name == "node_modules" || rel == "docs") {
				return filepath.SkipDir
			}
			return nil
		}
		var sites []runtimeDirSite
		switch {
		case strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go"):
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if sites, err = goRuntimeDirSites(raw); err != nil {
				return err
			}
		case strings.HasPrefix(rel, "internal/host/units/") || strings.HasPrefix(rel, "infra/"):
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sites = unitRuntimeDirSites(raw)
		}
		if len(sites) > 0 {
			found[rel] = sites
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	files := make([]string, 0, len(found))
	for file := range found {
		files = append(files, file)
	}
	sort.Strings(files)
	for _, file := range files {
		sites := found[file]
		want, ok := runtimeDirectorySites[file]
		if !ok {
			t.Errorf("%s spells RuntimeDirectory (%d sites) and is not a reviewed site; an app's /run directory must come through caps.RenderService (ValidCapabilities), so review it and add it to runtimeDirectorySites", file, len(sites))
			continue
		}
		if len(sites) != want.count {
			t.Errorf("%s spells RuntimeDirectory %d times, reviewed for %d; review the new site and change the count", file, len(sites), want.count)
		}
		if want.kind != "writer" || strings.HasPrefix(file, "internal/caps/") {
			continue
		}
		for _, s := range sites {
			// RuntimeDirectory is a list: every name in it must be the
			// platform's (task 1 review R1 P2).
			for _, dir := range strings.Fields(s.value) {
				if !strings.HasPrefix(dir, "carlos-") {
					t.Errorf("%s assigns RuntimeDirectory %q, and %q is outside the platform's carlos- prefix", file, s.value, dir)
				}
			}
		}
	}
	for file := range runtimeDirectorySites {
		if _, ok := found[file]; !ok {
			t.Errorf("%s is listed in runtimeDirectorySites but no longer spells RuntimeDirectory; remove it", file)
		}
	}
}

// TestRuntimeDirSitesScanner: the scanner finds what the guard depends on.
func TestRuntimeDirSitesScanner(t *testing.T) {
	for name, tc := range map[string]struct {
		src    string
		values []string
	}{
		"split spelling":         {`package p; const s = "Runtime" + "Directory=evil\n"`, []string{"evil"}},
		"second writer":          {"package p\nconst a = \"RuntimeDirectory=carlos-a\\n\"\nconst b = \"RuntimeDirectory=evil\\n\"\n", []string{"carlos-a", "evil"}},
		"property map":           {`package p; var m = map[string]string{"RuntimeDirectory": "evil", "RuntimeDirectoryMode": "0700"}`, []string{"evil"}},
		"prefix and a variable":  {`package p; func f(x string) string { return "RuntimeDirectory=" + x }`, []string{""}},
		"constant concatenation": {`package p; const n = "carlos-console"; const b = "[Service]\nRuntimeDirectory=" + n + "\n"`, []string{""}},
		"mode only":              {`package p; const s = "RuntimeDirectoryMode=0700"`, nil},
		"a list":                 {"package p\nconst s = \"RuntimeDirectory=carlos-runsc evil\\n\"\n", []string{"carlos-runsc evil"}},
	} {
		sites, err := goRuntimeDirSites([]byte(tc.src))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var values []string
		for _, s := range sites {
			values = append(values, s.value)
		}
		if strings.Join(values, "|") != strings.Join(tc.values, "|") || len(values) != len(tc.values) {
			t.Errorf("%s: sites %q, want %q", name, values, tc.values)
		}
	}
}

// TestRuntimeDirSitesListValues: a list assignment is checked name by name,
// so an allowlisted writer cannot add an app's directory beside its own.
func TestRuntimeDirSitesListValues(t *testing.T) {
	sites := unitRuntimeDirSites([]byte("[Service]\nRuntimeDirectory=carlos-runsc evil\n"))
	if len(sites) != 1 || strings.Join(strings.Fields(sites[0].value), ",") != "carlos-runsc,evil" {
		t.Fatalf("%+v", sites)
	}
}
