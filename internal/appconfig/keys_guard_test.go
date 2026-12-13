package appconfig

// TestBoxOpenersUseLoadedKeys is the guard of the one-place rule (PQ secrets
// slice 1a): every secrets envelope in production code opens through
// OpenKeys, with Keys that only LoadKeys builds. It follows
// TestOnlySealKeyForBuildsSealers (internal/console/sealkey_guard_test.go):
// it type-checks every non-test package that can name a guarded object (one
// of appconfig, appconfigtest, keyenvtest, secretseal and sourceguardtest,
// or a package that imports one) and collects, by object identity
// (types.Info.Uses resolving to the object, so an aliased import, a
// same-package reference and a function value all count), each use with
// its enclosing function. The loaders and the walk of what a declaration
// writes are shared with that guard (internal/sourceguardtest).
//
// The rules, each allowlisted by enclosing function and nothing else:
//
//   - openP256, the P-256 opener, and secretseal.Open, the CSB3 opener, are
//     used only in OpenKeys; secretseal.OpenSuite only in secretseal.Open
//     and maintenance.Open (CME2, which opens maintenance envelopes, not
//     secrets);
//   - appconfig.Open, the P-256-only opener this rule replaced, is not
//     declared in appconfig's package scope in any form, a function or a
//     variable holding one ("targets resolve"), and is used nowhere;
//   - ParsePrivateKey is used only in LoadKeys and the five functions in
//     kgAllowed that take a P-256 fingerprint or validate a key, and open
//     nothing;
//   - Keys is built in one place: a composite literal of Keys with any
//     element, keyed or positional, including one elided in a []*Keys
//     (recorded as *Keys), appears only in LoadKeys (an empty Keys{} is the
//     zero value, which holds no key, and is allowed anywhere); a write of one of its
//     fields, found by identity (an assignment, an increment, an address
//     taken, a range target or a literal's key), appears only in LoadKeys;
//     a read of one appears only in LoadKeys, Keys' own methods
//     (kgKeysMethods) and OpenKeys; and Keys has no exported field;
//   - the test helpers stay in tests: no non-test package imports
//     appconfigtest, keyenvtest or sourceguardtest (the guards' shared
//     machinery) except those packages themselves (appconfigtest imports
//     keyenvtest), and no other non-test package uses their functions.
//
// Scope: production code. _test.go files are never loaded, and the
// test-support packages, which are loaded because they are or import a
// guarded package, use no guarded object: appconfigtest hands LoadKeys to
// keyenvtest.Load as a function value and opens through OpenKeys, neither
// of which is guarded. Files no linux build compiles are found by a walk of
// the source tree, which matches imports and, in appconfig and secretseal,
// the guarded names: the functions, Keys, LoadKeys and Keys' field names.
//
// Negative fixtures (testdata/keysguard) are laid over the real packages
// with go list's overlay, so each resolves exactly as real code would, and
// each must be named, with nothing else.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"

	"github.com/carlosframework/platform/internal/sourceguardtest"
)

const (
	kgModule          = "github.com/carlosframework/platform"
	kgAppconfig       = kgModule + "/internal/appconfig"
	kgAppconfigTest   = kgAppconfig + "/appconfigtest"
	kgKeyEnvTest      = kgAppconfig + "/keyenvtest"
	kgSourceGuardTest = kgModule + "/internal/sourceguardtest"
	kgSecretSeal      = kgModule + "/internal/secretseal"
	kgHost            = kgModule + "/internal/host"
	kgHostfiles       = kgModule + "/internal/hostfiles"

	kgOpenKeys        = kgAppconfig + ".OpenKeys"
	kgLoadKeys        = kgAppconfig + ".LoadKeys"
	kgOpenP256        = kgAppconfig + ".openP256"
	kgOldOpen         = kgAppconfig + ".Open"
	kgParsePrivateKey = kgAppconfig + ".ParsePrivateKey"
	kgSSOpen          = kgSecretSeal + ".Open"
	kgSSOpenSuite     = kgSecretSeal + ".OpenSuite"
	kgMaintenanceOpen = kgModule + "/internal/maintenance.Open"

	kgKeysLit = "appconfig.Keys{...}"
)

// kgKeysMethods are Keys' own methods, by types.Func.FullName: with LoadKeys
// and OpenKeys, the only functions that may read one of Keys' fields. A new
// method is not on the list; adding it here is a ruling.
var kgKeysMethods = []string{
	"(" + kgAppconfig + ".Keys).P256",
	"(" + kgAppconfig + ".Keys).KEM",
	"(" + kgAppconfig + ".Keys).KEMProblem",
	"(" + kgAppconfig + ".Keys).None",
}

// kgAllowed is the allowlist: each guarded function (FullName) and the
// enclosing functions that may use it. Nothing else may use any of them.
var kgAllowed = map[string][]string{
	kgOpenP256: {kgOpenKeys},
	kgSSOpen:   {kgOpenKeys},
	// The CSB3 opener, built on the suite opener, and the CME2 opener,
	// which opens maintenance envelopes (private operation input, output
	// and environment), never a secret.
	kgSSOpenSuite: {kgSSOpen, kgMaintenanceOpen},
	// Replaced by OpenKeys: allowed nowhere, and declared nowhere.
	kgOldOpen: nil,
	// LoadKeys, and the sites that take a P-256 fingerprint or validate a
	// key and open nothing.
	kgParsePrivateKey: {
		kgLoadKeys,
		kgHost + ".edgesFileSecretsFP",
		"(*" + kgHost + ".managedProber).installedKeyFP",
		"(*" + kgHost + ".groupMaintenanceCommand).localConfiguration",
		"(" + kgModule + "/internal/managedboot.FleetKey).Validate",
		kgModule + ".secretsKeyFingerprint",
	},
}

// kgFinding is one use the rules do not admit.
type kgFinding struct {
	pos  token.Position
	what string // the guarded function, Keys literal or field, or an import
	in   string // the enclosing function's FullName, "" at package level; the package for an import
}

func (f kgFinding) String() string {
	in := f.in
	if in == "" {
		in = "package level"
	}
	return fmt.Sprintf("%s:%d: %s in %s", f.pos.Filename, f.pos.Line, f.what, in)
}

func kgRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// kgGuardedPkgs are the packages whose objects the guard watches.
var kgGuardedPkgs = []string{kgAppconfig, kgAppconfigTest, kgKeyEnvTest, kgSecretSeal, kgSourceGuardTest}

// kgReaches reports whether a package can name a guarded object: it is one
// of their packages, or it imports one.
func kgReaches(path string, imports map[string]*packages.Package) bool {
	for _, p := range kgGuardedPkgs {
		if path == p || imports[p] != nil {
			return true
		}
	}
	return false
}

// kgIsKeys reports whether typ is appconfig.Keys or *appconfig.Keys: an
// element literal elided in a []*Keys is recorded with type *Keys.
func kgIsKeys(typ types.Type) bool { return sourceguardtest.IsNamed(typ, kgAppconfig, "Keys") }

// kgTestSupport reports whether path is one of the test-support packages:
// appconfigtest, keyenvtest and sourceguardtest. Only tests, and those
// packages themselves (appconfigtest over keyenvtest), may import them or
// use their functions.
func kgTestSupport(path string) bool {
	return path == kgAppconfigTest || path == kgKeyEnvTest || path == kgSourceGuardTest
}

// kgScan returns every use the rules do not admit, and how often each
// allowed (enclosing, target) pair was seen. Positions are relative to root.
func kgScan(root string, pkgs []*packages.Package) ([]kgFinding, map[string]int) {
	var out []kgFinding
	seen := map[string]int{}
	// Keys' fields, by identity: reading one is taking a key out of Keys,
	// which only LoadKeys, OpenKeys and Keys' own methods may do; writing
	// one (a literal's key included) is building Keys, which only LoadKeys
	// may do.
	fields := map[*types.Var]bool{}
	for _, pkg := range pkgs {
		if pkg.PkgPath != kgAppconfig {
			continue
		}
		if obj := pkg.Types.Scope().Lookup("Keys"); obj != nil {
			if st, ok := obj.Type().Underlying().(*types.Struct); ok {
				for i := range st.NumFields() {
					fields[st.Field(i)] = true
				}
			}
		}
	}
	fieldAllowed := func(in string, write bool) bool {
		if in == kgLoadKeys {
			return true
		}
		return !write && (in == kgOpenKeys || slices.Contains(kgKeysMethods, in))
	}
	rel := func(p token.Position) token.Position {
		if r, err := filepath.Rel(root, p.Filename); err == nil {
			p.Filename = r
		}
		return p
	}
	for _, pkg := range pkgs {
		info := pkg.TypesInfo
		for _, file := range pkg.Syntax {
			// The test helpers' imports: by no production package, only
			// by one another (appconfigtest over keyenvtest).
			for _, imp := range file.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				if kgTestSupport(p) && !kgTestSupport(pkg.PkgPath) {
					out = append(out, kgFinding{rel(pkg.Fset.Position(imp.Pos())), "import of " + p, pkg.PkgPath})
				}
			}
			for _, decl := range file.Decls {
				in := ""
				if fd, ok := decl.(*ast.FuncDecl); ok {
					if fn, ok := info.Defs[fd.Name].(*types.Func); ok {
						in = fn.FullName()
					}
				}
				writes := sourceguardtest.Writes(decl, true)
				ast.Inspect(decl, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.Ident:
						if v, ok := info.Uses[n].(*types.Var); ok && fields[v] {
							what := "appconfig.Keys." + v.Name()
							if writes[n] {
								what += " write"
							}
							if fieldAllowed(in, writes[n]) {
								seen[in+" -> "+what]++
								return true
							}
							out = append(out, kgFinding{rel(pkg.Fset.Position(n.Pos())), what, in})
							return true
						}
						fn, ok := info.Uses[n].(*types.Func)
						if !ok {
							return true
						}
						name := fn.Origin().FullName()
						if fn.Pkg() != nil && kgTestSupport(fn.Pkg().Path()) {
							if kgTestSupport(pkg.PkgPath) {
								return true
							}
							out = append(out, kgFinding{rel(pkg.Fset.Position(n.Pos())), name, in})
							return true
						}
						allowed, guarded := kgAllowed[name]
						if !guarded {
							return true
						}
						if slices.Contains(allowed, in) {
							seen[in+" -> "+name]++
							return true
						}
						out = append(out, kgFinding{rel(pkg.Fset.Position(n.Pos())), name, in})
					case *ast.CompositeLit:
						tv, ok := info.Types[n]
						if !ok || !kgIsKeys(tv.Type) || len(n.Elts) == 0 {
							return true
						}
						if in == kgLoadKeys {
							seen[in+" -> "+kgKeysLit]++
							return true
						}
						out = append(out, kgFinding{rel(pkg.Fset.Position(n.Pos())), kgKeysLit, in})
					}
					return true
				})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out, seen
}

// kgIgnoredFiles names every non-test .go file under root, the module path
// modPath, that the linux listing does not compile and that could name a
// guarded object: it imports one of kgGuardedPkgs, or it belongs to
// appconfig or secretseal and names, as an identifier anywhere in its
// syntax, a guarded function, Keys, LoadKeys (whose result is Keys by
// inference, the type never spelled) or one of fields, Keys' field names
// as resolved by the type-checker. It
// walks the source tree as go does (no testdata, vendor, "." or "_"
// directories, no nested module), so it sees a file left out by build
// constraints and a package whose every file is for another GOOS or tag. A
// hit means the guard needs a load under that file's GOOS or tags.
func kgIgnoredFiles(t *testing.T, root, modPath string, pkgs []*packages.Package, fields []string) []string {
	t.Helper()
	names := map[string]bool{"Keys": true, "LoadKeys": true}
	for _, f := range fields {
		names[f] = true
	}
	for target := range kgAllowed {
		names[target[strings.LastIndex(target, ".")+1:]] = true
	}
	compiled := map[string]bool{}
	for _, pkg := range pkgs {
		for _, path := range pkg.GoFiles {
			compiled[path] = true
		}
	}
	var out []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			name := d.Name()
			if name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || compiled[path] {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		hit := ""
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); slices.Contains(kgGuardedPkgs, p) {
				hit = "imports " + p
			}
		}
		r, _ := filepath.Rel(root, path)
		pkgPath := modPath
		if dir := filepath.ToSlash(filepath.Dir(r)); dir != "." {
			pkgPath += "/" + dir
		}
		if hit == "" && (pkgPath == kgAppconfig || pkgPath == kgSecretSeal) {
			ast.Inspect(f, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && hit == "" && names[id.Name] {
					hit = "names " + id.Name
				}
				return hit == ""
			})
		}
		if hit != "" {
			out = append(out, filepath.ToSlash(r)+": "+hit)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// kgRetired names any package-level declaration of the retired opener's
// name, Open, in appconfig: a function, and equally a variable holding a
// function value, a type or a constant, any of which would bring a callable
// or confusable appconfig.Open back.
func kgRetired(root string, pkgs []*packages.Package) []kgFinding {
	var out []kgFinding
	for _, pkg := range pkgs {
		if pkg.PkgPath != kgAppconfig {
			continue
		}
		if obj := pkg.Types.Scope().Lookup("Open"); obj != nil {
			p := pkg.Fset.Position(obj.Pos())
			if r, err := filepath.Rel(root, p.Filename); err == nil {
				p.Filename = r
			}
			out = append(out, kgFinding{p, "declaration of " + kgOldOpen, kgAppconfig})
		}
	}
	return out
}

// kgKeysFields is Keys' field names, as the type-checker resolved them.
func kgKeysFields(t *testing.T, pkgs []*packages.Package) []string {
	t.Helper()
	for _, pkg := range pkgs {
		if pkg.PkgPath != kgAppconfig {
			continue
		}
		st, ok := pkg.Types.Scope().Lookup("Keys").Type().Underlying().(*types.Struct)
		if !ok {
			t.Fatal("appconfig.Keys is not a struct")
		}
		var out []string
		for i := range st.NumFields() {
			out = append(out, st.Field(i).Name())
		}
		return out
	}
	t.Fatal("appconfig was not loaded")
	return nil
}

func TestBoxOpenersUseLoadedKeys(t *testing.T) {
	root := kgRoot(t)
	listed := sourceguardtest.List(t, root)
	var paths []string
	for _, p := range listed {
		if kgReaches(p.PkgPath, p.Imports) {
			paths = append(paths, p.PkgPath)
		}
	}
	pkgs := sourceguardtest.Load(t, root, nil, paths)
	t.Logf("type-checked %d package(s) that can name a guarded object", len(pkgs))

	t.Run("targets resolve", func(t *testing.T) {
		// A renamed or moved function would otherwise leave the guard
		// watching a name nothing has.
		found := map[string]bool{}
		for _, pkg := range pkgs {
			for _, obj := range pkg.TypesInfo.Defs {
				if fn, ok := obj.(*types.Func); ok {
					found[fn.FullName()] = true
				}
			}
		}
		want := append([]string{kgOpenKeys, kgLoadKeys}, kgKeysMethods...)
		for target, ins := range kgAllowed {
			if target != kgOldOpen {
				want = append(want, target)
			}
			want = append(want, ins...)
		}
		for _, name := range want {
			if !found[name] {
				t.Errorf("the guard names %s, which the module no longer declares", name)
			}
		}
		for _, f := range kgRetired(root, pkgs) {
			t.Errorf("%s: OpenKeys is the one production opener; the retired name stays absent", f)
		}
	})

	t.Run("Keys has no exported field", func(t *testing.T) {
		for _, pkg := range pkgs {
			if pkg.PkgPath != kgAppconfig {
				continue
			}
			st, ok := pkg.Types.Scope().Lookup("Keys").Type().Underlying().(*types.Struct)
			if !ok {
				t.Fatal("appconfig.Keys is not a struct")
			}
			for i := range st.NumFields() {
				if f := st.Field(i); f.Exported() {
					t.Errorf("appconfig.Keys has an exported field %s: a literal outside appconfig could then build Keys from any key", f.Name())
				}
			}
			return
		}
		t.Fatal("appconfig was not loaded")
	})

	t.Run("every use is allowed", func(t *testing.T) {
		findings, seen := kgScan(root, pkgs)
		for _, f := range findings {
			t.Errorf("%s: envelopes open only through OpenKeys, with Keys from LoadKeys; use those, or add the function to kgAllowed with a ruling", f)
		}
		// The scan resolves identities at all: LoadKeys' own literal and
		// OpenKeys' two openers are found where they are allowed.
		if n := seen[kgLoadKeys+" -> "+kgKeysLit]; n != 1 {
			t.Errorf("LoadKeys builds %d populated Keys literal(s); the guard allows exactly one, there", n)
		}
		for _, pair := range []string{kgOpenKeys + " -> " + kgOpenP256, kgOpenKeys + " -> " + kgSSOpen, kgLoadKeys + " -> " + kgParsePrivateKey} {
			if seen[pair] == 0 {
				t.Errorf("the scan did not see %s; it is not resolving uses (seen: %v)", pair, seen)
			}
		}
		var used []string
		for k, n := range seen {
			used = append(used, fmt.Sprintf("%s: %d", k, n))
		}
		sort.Strings(used)
		t.Logf("allowed uses:\n%s", strings.Join(used, "\n"))
	})

	t.Run("build-constrained files", func(t *testing.T) {
		for _, f := range kgIgnoredFiles(t, root, kgModule, listed, kgKeysFields(t, pkgs)) {
			t.Errorf("%s, and a linux build leaves it out, so the guard never type-checks it: load it under its own GOOS or tags here", f)
		}
	})

	t.Run("a build-constrained file of appconfig", func(t *testing.T) {
		// The fixture's tree stands in for the module root, so its
		// internal/appconfig is the guarded package: each darwin-only file
		// writes a Keys field, one with Keys from LoadKeys by inference and
		// one spelling only the field's name.
		dir := filepath.Join(root, "internal", "appconfig", "testdata", "keysguard", "excluded")
		got := kgIgnoredFiles(t, dir, kgModule, sourceguardtest.List(t, dir), kgKeysFields(t, pkgs))
		want := []string{"internal/appconfig/fieldonly.go: names kem", "internal/appconfig/loadkeys.go: names LoadKeys"}
		if !slices.Equal(got, want) {
			t.Errorf("darwin-only files of appconfig writing a Keys field: the guard named %v, want %v", got, want)
		}
	})

	t.Run("fixtures are named", func(t *testing.T) {
		overlay, want := kgFixtures(t, root)
		fpkgs := sourceguardtest.Load(t, root, overlay, []string{kgAppconfig, kgHost, kgHostfiles})
		findings, _ := kgScan(root, fpkgs)
		findings = append(findings, kgRetired(root, fpkgs)...)
		var got []string
		for _, f := range findings {
			got = append(got, f.what+" in "+f.in)
		}
		for _, w := range want {
			if !slices.Contains(got, w) {
				t.Errorf("the guard did not name the fixture's %s (it named %v)", w, got)
			}
		}
		for _, g := range got {
			if !slices.Contains(want, g) {
				t.Errorf("the guard named %s, which no fixture plants", g)
			}
		}
	})
}

// kgFixtures lays each negative fixture over the package it targets and
// returns the overlay and the findings it must produce ("what in
// enclosing"):
//
//   - inpkg: inside appconfig, a function opening a CSB2 body with openP256
//     directly, beside OpenKeys;
//   - keyslit: inside appconfig, Keys rebuilt outside LoadKeys with only its
//     P-256 key (a populated literal, and a write of p256 by its key);
//   - keyswrite: inside appconfig, a loaded Keys' kem field cleared;
//   - opensuite: in host, secretseal.OpenSuite as a package-level function
//     value and called inside a function;
//   - funcvalue: in host, secretseal.Open as a package-level function value
//     and ParsePrivateKey taken as one inside a function;
//   - aliased: in hostfiles, secretseal.Open called through an aliased
//     import;
//   - testsupport: in host, a non-test import of appconfigtest, and a use
//     of appconfigtest.Keys;
//   - keyenvtest: in host, a non-test import of keyenvtest, and a use of
//     keyenvtest.Getenv;
//   - keyspos: inside appconfig, Keys rebuilt with a positional literal,
//     which names no field;
//   - keyselided: inside appconfig, the same as an elided element of a
//     []*Keys, whose recorded type is *Keys;
//   - openvar: inside appconfig, the retired name Open declared again as a
//     package-level function value;
//   - sgtimport: in host, a non-test import of sourceguardtest, and a use of
//     sourceguardtest.Env.
//
// The excluded fixture, a tree whose appconfig has darwin-only files, is
// walked by its own subtest: it is not laid over anything.
func kgFixtures(t *testing.T, root string) (map[string][]byte, []string) {
	t.Helper()
	dir := filepath.Join(root, "internal", "appconfig", "testdata", "keysguard")
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	appconfigDir := filepath.Join(root, "internal", "appconfig")
	hostDir := filepath.Join(root, "internal", "host")
	hostfilesDir := filepath.Join(root, "internal", "hostfiles")
	overlay := map[string][]byte{
		filepath.Join(appconfigDir, "zz_keysguard_inpkg.go"):      read("inpkg/inpkg.go"),
		filepath.Join(appconfigDir, "zz_keysguard_keyslit.go"):    read("keyslit/keyslit.go"),
		filepath.Join(appconfigDir, "zz_keysguard_keyswrite.go"):  read("keyswrite/keyswrite.go"),
		filepath.Join(hostDir, "zz_keysguard_opensuite.go"):       read("opensuite/opensuite.go"),
		filepath.Join(hostDir, "zz_keysguard_funcvalue.go"):       read("funcvalue/funcvalue.go"),
		filepath.Join(hostfilesDir, "zz_keysguard_aliased.go"):    read("aliased/aliased.go"),
		filepath.Join(hostDir, "zz_keysguard_testsupport.go"):     read("testsupport/testsupport.go"),
		filepath.Join(hostDir, "zz_keysguard_keyenvtest.go"):      read("keyenvtest/keyenvtest.go"),
		filepath.Join(appconfigDir, "zz_keysguard_keyspos.go"):    read("keyspos/keyspos.go"),
		filepath.Join(appconfigDir, "zz_keysguard_keyselided.go"): read("keyselided/keyselided.go"),
		filepath.Join(appconfigDir, "zz_keysguard_openvar.go"):    read("openvar/openvar.go"),
		filepath.Join(hostDir, "zz_keysguard_sgtimport.go"):       read("sgtimport/sgtimport.go"),
	}
	return overlay, []string{
		kgOpenP256 + " in " + kgAppconfig + ".renderP256Only",
		kgKeysLit + " in " + kgAppconfig + ".dropKEM",
		"appconfig.Keys.p256 write in " + kgAppconfig + ".dropKEM",
		"appconfig.Keys.kem write in " + kgAppconfig + ".stripKEM",
		kgSSOpenSuite + " in ",
		kgSSOpenSuite + " in " + kgHost + ".kgOpenSuite",
		kgSSOpen + " in ",
		kgParsePrivateKey + " in " + kgHost + ".kgParseByValue",
		kgSSOpen + " in " + kgHostfiles + ".kgAliasedOpen",
		"import of " + kgAppconfigTest + " in " + kgHost,
		kgAppconfigTest + ".Keys in " + kgHost + ".kgTestKeys",
		"import of " + kgKeyEnvTest + " in " + kgHost,
		kgKeyEnvTest + ".Getenv in ",
		kgKeysLit + " in " + kgAppconfig + ".posKeys",
		kgKeysLit + " in " + kgAppconfig + ".elidedKeys",
		"declaration of " + kgOldOpen + " in " + kgAppconfig,
		"import of " + kgSourceGuardTest + " in " + kgHost,
		kgSourceGuardTest + ".Env in ",
	}
}
