package console

// TestOnlySealKeyForBuildsSealers is the guard of I1 (fleet secrets key spec
// §2.1): the only keys anything in this module seals an app's config to are
// the ones sealKeyFor chooses (the app's fleet's key or the deployment key),
// plus the few seals that predate it and are pinned here by name. It
// type-checks every non-test package that can reach a sealing function and
// collects, by object identity (types.Info.Uses resolving to the function,
// so an aliased import, a same-package call and a function value all
// count), every use of:
//
//   - appconfig.Seal, appconfig.SealBound, appconfig.SealUnbound and
//     appconfig.NewSealer, which seal to whatever key they are handed, and
//     sealWith, the unexported core the two envelope writers share;
//   - archive.Seal (internal/moves/archive), which does the same for a move;
//   - secretseal.Seal and secretseal.SealSuite (internal/secretseal), the
//     CSB3 envelope's sealers (PQ secrets spec decision 4), which seal to
//     whatever KEM key they are handed;
//   - console's chooseSealKey, sealKeyFor without the sealer: whoever reads
//     its key could build one.
//
// Each is allowed only inside the functions sealGuardAllowed names for it.
// (appconfig.Sealer).Seal is allowed anywhere: a Sealer comes only from
// NewSealer, so it seals only to a key an allowed caller chose. That rests on
// four more checks: a composite literal of appconfig.Sealer with any field
// set appears only in NewSealer, exactly once (an empty one is the zero
// Sealer, which refuses every binding and seals nothing); every read of one
// of Sealer's fields, found by identity, is inside NewSealer or one of
// Sealer's own methods named in sgSealerMethods, so no second constructor,
// and no new method, can fill a zero Sealer field by field; every write of
// one is inside NewSealer; and the struct has no exported field. Files no
// linux build compiles, a package wholly for another GOOS included, are
// found by a walk of the source tree.
//
// Negative fixtures (testdata/sealguard) are laid over the real packages with
// go list's overlay, so each resolves exactly as real code would, and each
// must be named. A sealer used for another app is refused at run time, not
// here (ErrSealerBinding); the last subtest pins that.

import (
	"bytes"
	"errors"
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

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/sourceguardtest"
)

const (
	sgModule     = "github.com/carlosframework/platform"
	sgAppconfig  = sgModule + "/internal/appconfig"
	sgArchive    = sgModule + "/internal/moves/archive"
	sgConsole    = sgModule + "/internal/console"
	sgHost       = sgModule + "/internal/host"
	sgSecretSeal = sgModule + "/internal/secretseal"

	sgSeal          = sgAppconfig + ".Seal"
	sgSealBound     = sgAppconfig + ".SealBound"
	sgSealUnbound   = sgAppconfig + ".SealUnbound"
	sgNewSealer     = sgAppconfig + ".NewSealer"
	sgSealWith      = sgAppconfig + ".sealWith"
	sgArchiveSeal   = sgArchive + ".Seal"
	sgChooseSealKey = "(*" + sgConsole + ".Server).chooseSealKey"

	sgSecretSealSeal  = sgSecretSeal + ".Seal"
	sgSecretSealSuite = sgSecretSeal + ".SealSuite"
)

// sgSealerMethods are Sealer's own methods, by types.Func.FullName: with
// NewSealer, the only functions that may read one of Sealer's fields. A new
// method is not on the list, so it cannot fill a zero Sealer from its
// arguments; adding it here is a ruling.
var sgSealerMethods = []string{
	"(" + sgAppconfig + ".Sealer).Fingerprint",
	"(" + sgAppconfig + ".Sealer).Binding",
	"(" + sgAppconfig + ".Sealer).Bound",
	"(" + sgAppconfig + ".Sealer).PublicKeyB64",
	"(" + sgAppconfig + ".Sealer).Seal",
	// Region secrets key spec §4: the fingerprints of the sealer's further
	// keys. It reads them and returns strings; it sets nothing.
	"(" + sgAppconfig + ".Sealer).Also",
}

// sgTargets is every guarded function, by types.Func.FullName.
var sgTargets = []string{sgSeal, sgSealBound, sgSealUnbound, sgNewSealer, sgSealWith, sgArchiveSeal, sgChooseSealKey,
	sgSecretSealSeal, sgSecretSealSuite}

// sealGuardAllowed is the allowlist: an enclosing function (FullName) and
// the guarded functions it may use. Nothing else may use any of them.
var sealGuardAllowed = map[string][]string{
	// The envelope's own two writers, and the core they share.
	"(" + sgAppconfig + ".Sealer).Seal": {sgSealBound, sgSealUnbound},
	sgSeal:                              {sgSealBound, sgSealUnbound},
	sgSealBound:                         {sgSealWith},
	sgSealUnbound:                       {sgSealWith},
	// The one choice of key (sealkey.go).
	"(*" + sgConsole + ".Server).sealKeyFor": {sgNewSealer, sgChooseSealKey},
	// The config PUT's check of what a client sealed: it reads the choice
	// for the fleet's name in its refusals and never seals (ledger ruling,
	// Task 5).
	"(*" + sgConsole + ".Server).configCheckSealedTo": {sgChooseSealKey},
	// The CLI, sealing to the key the console's config GET served.
	sgModule + ".sealSecretAPI": {sgSealBound, sgSealUnbound},
	// The CLI's direct-bucket mode: it builds one Sealer for the key in the
	// operator's terminal, after directSealRefusal has refused a fleet's key
	// and any account that owns a fleet.
	sgModule + ".runSecretsSet": {sgNewSealer},
	// A platform move's archive, sealed to the deployment key on the box
	// (fleet instances are not moved).
	sgArchiveSeal: {sgSealBound},
	"(*" + sgHost + ".movesWorker).buildArchive":   {sgArchiveSeal},
	"(*" + sgHost + ".movesWorker).offlineArchive": {sgArchiveSeal},
	// An instance's escrowed secrets, sealed on the box to the box's own
	// CARLOS_SECRETS_KEY: the deployment key on a platform box, the fleet's
	// on a fleet box (durability §5.4, plan 3a choice 2).
	"(*" + sgModule + "/internal/hostfiles.ItemSealer).seal": {sgSealBound},
	// The CSB3 envelope's own writer, built on the suite sealer. Nothing in
	// production seals CSB3 yet (PQ secrets slice 1a); sealKeyFor's and the
	// browser form's CSB3 seals get their rows with the code that makes
	// them.
	sgSecretSealSeal: {sgSecretSealSuite},
	// The CME2 maintenance envelope's writer, on the same suite with its
	// own info and AAD. It seals private operation input, output and
	// environment snapshots, never a secret, and nothing in production
	// calls it yet.
	sgModule + "/internal/maintenance.Seal": {sgSecretSealSuite},
}

// sgFinding is one use the allowlist does not admit.
type sgFinding struct {
	pos  token.Position
	what string // the guarded function, or "appconfig.Sealer{...}"
	in   string // the enclosing function's FullName, "" at package level
}

func (f sgFinding) String() string {
	in := f.in
	if in == "" {
		in = "package level"
	}
	return fmt.Sprintf("%s:%d: %s in %s", f.pos.Filename, f.pos.Line, f.what, in)
}

func sgRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// sgReaches reports whether a package can name a guarded function: it is
// one of their packages, or it imports one. A package that imports none
// cannot refer to their objects (chooseSealKey is unexported).
func sgReaches(path string, imports map[string]*packages.Package) bool {
	for _, p := range []string{sgAppconfig, sgArchive, sgConsole, sgSecretSeal} {
		if path == p {
			return true
		}
	}
	return imports[sgAppconfig] != nil || imports[sgArchive] != nil || imports[sgSecretSeal] != nil
}

// sgIsSealer reports whether typ is appconfig.Sealer or *appconfig.Sealer:
// an element literal elided in a []*Sealer is recorded with type *Sealer.
func sgIsSealer(typ types.Type) bool { return sourceguardtest.IsNamed(typ, sgAppconfig, "Sealer") }

// sgScan returns every use the allowlist does not admit, and how often each
// allowed (enclosing, target) pair was seen. Positions are relative to root.
func sgScan(root string, pkgs []*packages.Package) ([]sgFinding, map[string]int) {
	targets := map[string]bool{}
	for _, name := range sgTargets {
		targets[name] = true
	}
	var out []sgFinding
	seen := map[string]int{}
	// Sealer's fields, by identity: reading one is taking apart a sealer,
	// which only NewSealer and Sealer's own methods (sgSealerMethods, by
	// name) may do; writing one is building a sealer, which only NewSealer
	// may do. A keyed literal's keys are uses of the fields too.
	fields := map[*types.Var]bool{}
	for _, pkg := range pkgs {
		if pkg.PkgPath != sgAppconfig {
			continue
		}
		if obj := pkg.Types.Scope().Lookup("Sealer"); obj != nil {
			if st, ok := obj.Type().Underlying().(*types.Struct); ok {
				for i := range st.NumFields() {
					fields[st.Field(i)] = true
				}
			}
		}
	}
	fieldsAllowed := func(in string, write bool) bool {
		if in == sgNewSealer {
			return true
		}
		return !write && slices.Contains(sgSealerMethods, in)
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
			for _, decl := range file.Decls {
				in := ""
				if fd, ok := decl.(*ast.FuncDecl); ok {
					if fn, ok := info.Defs[fd.Name].(*types.Func); ok {
						in = fn.FullName()
					}
				}
				writes := sourceguardtest.Writes(decl, false)
				ast.Inspect(decl, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.Ident:
						if v, ok := info.Uses[n].(*types.Var); ok && fields[v] {
							what := "appconfig.Sealer." + v.Name()
							if writes[n] {
								what += " write"
							}
							if fieldsAllowed(in, writes[n]) {
								seen[in+" -> "+what]++
								return true
							}
							out = append(out, sgFinding{rel(pkg.Fset.Position(n.Pos())), what, in})
							return true
						}
						fn, ok := info.Uses[n].(*types.Func)
						if !ok {
							return true
						}
						name := fn.Origin().FullName()
						if !targets[name] {
							return true
						}
						if slices.Contains(sealGuardAllowed[in], name) {
							seen[in+" -> "+name]++
							return true
						}
						out = append(out, sgFinding{rel(pkg.Fset.Position(n.Pos())), name, in})
					case *ast.CompositeLit:
						tv, ok := info.Types[n]
						if !ok || !sgIsSealer(tv.Type) || len(n.Elts) == 0 {
							return true
						}
						if in == sgNewSealer {
							seen[in+" -> appconfig.Sealer{...}"]++
							return true
						}
						out = append(out, sgFinding{rel(pkg.Fset.Position(n.Pos())), "appconfig.Sealer{...}", in})
					}
					return true
				})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out, seen
}

// sgIgnoredFiles names every non-test .go file under root, the module path
// modPath, that the linux listing does not compile and that could name a
// guarded function: it imports appconfig, archive or secretseal, or it
// belongs to one of those or to console and names a guarded function (or
// Sealer) as an identifier anywhere in its syntax: a call, a function value
// or a declaration, by its own package's unqualified name too. It walks the
// source tree as go does (no testdata, vendor, "." or "_" directories, no
// nested module), so it sees what the listing never returns: a file left out
// by build constraints, and a package whose every file is for another GOOS
// or tag, which a linux ./... drops whole. A real hit means the guard needs a
// load under that file's GOOS or tags.
func sgIgnoredFiles(t *testing.T, root, modPath string, pkgs []*packages.Package) []string {
	t.Helper()
	// Each guarded function's bare name, from sgTargets, so a new target is
	// covered here too; and Sealer, whose literal only NewSealer may build.
	names := map[string]bool{"Sealer": true}
	for _, target := range sgTargets {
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
			if p, _ := strconv.Unquote(imp.Path.Value); p == sgAppconfig || p == sgArchive || p == sgSecretSeal {
				hit = "imports " + p
			}
		}
		r, _ := filepath.Rel(root, path)
		pkgPath := modPath
		if dir := filepath.ToSlash(filepath.Dir(r)); dir != "." {
			pkgPath += "/" + dir
		}
		if hit == "" && sgReaches(pkgPath, nil) {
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

func TestOnlySealKeyForBuildsSealers(t *testing.T) {
	root := sgRoot(t)
	listed := sourceguardtest.List(t, root)
	var paths []string
	for _, p := range listed {
		if sgReaches(p.PkgPath, p.Imports) {
			paths = append(paths, p.PkgPath)
		}
	}
	pkgs := sourceguardtest.Load(t, root, nil, paths)
	t.Logf("type-checked %d package(s) that can reach a sealing function: %s", len(pkgs), strings.Join(paths, " "))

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
		for _, name := range sgTargets {
			if !found[name] {
				t.Errorf("the guard names %s, which the module no longer declares", name)
			}
		}
		for in := range sealGuardAllowed {
			if !found[in] {
				t.Errorf("the allowlist names %s, which the module no longer declares", in)
			}
		}
		for _, m := range sgSealerMethods {
			if !found[m] {
				t.Errorf("sgSealerMethods names %s, which the module no longer declares", m)
			}
		}
	})

	t.Run("Sealer has no exported field", func(t *testing.T) {
		for _, pkg := range pkgs {
			if pkg.PkgPath != sgAppconfig {
				continue
			}
			st, ok := pkg.Types.Scope().Lookup("Sealer").Type().Underlying().(*types.Struct)
			if !ok {
				t.Fatal("appconfig.Sealer is not a struct")
			}
			for i := range st.NumFields() {
				if f := st.Field(i); f.Exported() {
					t.Errorf("appconfig.Sealer has an exported field %s: a literal outside appconfig could then build a sealer for any key", f.Name())
				}
			}
			return
		}
		t.Fatal("appconfig was not loaded")
	})

	t.Run("every use is allowed", func(t *testing.T) {
		findings, seen := sgScan(root, pkgs)
		for _, f := range findings {
			t.Errorf("%s: only sealKeyFor chooses a seal key (fleet secrets key spec §2.1); seal through its Sealer, or add the function to sealGuardAllowed with a ruling", f)
		}
		// The scan resolves identities at all: sealKeyFor's own sealer is
		// found where it is allowed.
		if n := seen[sgNewSealer+" -> appconfig.Sealer{...}"]; n != 1 {
			t.Errorf("NewSealer builds %d Sealer literal(s); the guard allows exactly one, there", n)
		}
		if seen["(*"+sgConsole+".Server).sealKeyFor -> "+sgNewSealer] == 0 {
			t.Errorf("the scan did not see sealKeyFor's NewSealer; it is not resolving uses (seen: %v)", seen)
		}
		var used []string
		for k, n := range seen {
			used = append(used, fmt.Sprintf("%s: %d", k, n))
		}
		sort.Strings(used)
		t.Logf("allowed uses:\n%s", strings.Join(used, "\n"))
	})

	t.Run("build-constrained files", func(t *testing.T) {
		for _, f := range sgIgnoredFiles(t, root, sgModule, listed) {
			t.Errorf("%s, and a linux build leaves it out, so the guard never type-checks it: load it under its own GOOS or tags here", f)
		}
	})

	t.Run("a package wholly for another GOOS", func(t *testing.T) {
		dir := filepath.Join(root, "internal", "console", "testdata", "sealguard", "darwinonly")
		got := sgIgnoredFiles(t, dir, sgModule+"/internal/console/testdata/sealguard/darwinonly", sourceguardtest.List(t, dir))
		want := []string{"sealy/sealy.go: imports " + sgAppconfig}
		if !slices.Equal(got, want) {
			t.Errorf("a package whose every file is for darwin: the guard named %v, want %v", got, want)
		}
	})

	t.Run("a same-package file another build compiles", func(t *testing.T) {
		// The fixture's tree stands in for the module root, so its
		// internal/secretseal is the guarded package: the excluded file
		// names Seal without importing anything.
		dir := filepath.Join(root, "internal", "console", "testdata", "sealguard", "excluded")
		got := sgIgnoredFiles(t, dir, sgModule, sourceguardtest.List(t, dir))
		want := []string{"internal/secretseal/excluded.go: names Seal"}
		if !slices.Equal(got, want) {
			t.Errorf("a darwin-only file of secretseal using its own Seal as a value: the guard named %v, want %v", got, want)
		}
	})

	t.Run("fixtures are named", func(t *testing.T) {
		overlay, want := sgFixtures(t, root)
		fpkgs := sourceguardtest.Load(t, root, overlay, []string{sgConsole, sgAppconfig})
		findings, _ := sgScan(root, fpkgs)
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

	t.Run("a sealer for one app refuses another", func(t *testing.T) {
		_, pubB64, err := appconfig.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		pub, err := appconfig.ParsePublicKey(pubB64, "test")
		if err != nil {
			t.Fatal(err)
		}
		shop := appconfig.NewSealer(pub, appconfig.Binding{Account: "bab", App: "shop"}, true)
		if _, err := shop.Seal(appconfig.Binding{Account: "bab", App: "other"}, []byte("x")); !errors.Is(err, appconfig.ErrSealerBinding) {
			t.Fatalf("bab/shop's sealer sealing for bab/other = %v, want ErrSealerBinding", err)
		}
		var zero appconfig.Sealer
		for _, b := range []appconfig.Binding{{}, {Account: "bab", App: "shop"}} {
			if _, err := zero.Seal(b, []byte("x")); err == nil {
				t.Fatalf("the zero Sealer sealed for %+v; the guard allows it anywhere because it seals nothing", b)
			}
		}
	})
}

// sgFixtures lays each negative fixture over the package it targets and
// returns the overlay and the findings it must produce ("what in enclosing").
//
//   - arbitrary: a console function sealing to a key of its own choosing;
//   - aliased: the same through `ac "…/internal/appconfig"`, a call and a
//     package-level function value;
//   - sealkey: a second NewSealer in sealkey.go, outside sealKeyFor, built
//     from chooseSealKey (the fixture is appended to the real file);
//   - ctor: a second constructor inside appconfig, returning Sealer{...}
//     (named as a literal and by each keyed field);
//   - fieldassign: a second constructor that fills a zero Sealer field by
//     field, with no literal;
//   - sealwith: an exported appconfig helper sealing to any key through
//     the unexported core, sealWith;
//   - choose: chooseSealKey called from a console function that is neither
//     sealKeyFor nor the config PUT's check;
//   - method: a new method on Sealer that fills a zero sealer's fields from
//     its arguments;
//   - methodwrite: one of Sealer's named methods (Bound) writing a field;
//   - secretseal: a console function sealing CSB3 with secretseal.Seal, and
//     a package-level function value of secretseal.SealSuite, both
//     bypassing sealKeyFor.
//
// The darwinonly fixture, a package whose every file is for darwin, is
// walked by its own subtest: it is not laid over anything.
func sgFixtures(t *testing.T, root string) (map[string][]byte, []string) {
	t.Helper()
	dir := filepath.Join(root, "internal", "console", "testdata", "sealguard")
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	consoleDir := filepath.Join(root, "internal", "console")
	appconfigDir := filepath.Join(root, "internal", "appconfig")
	overlay := map[string][]byte{
		filepath.Join(consoleDir, "zz_sealguard_arbitrary.go"):  read("arbitrary/arbitrary.go"),
		filepath.Join(consoleDir, "zz_sealguard_aliased.go"):    read("aliased/aliased.go"),
		filepath.Join(consoleDir, "zz_sealguard_choose.go"):     read("choose/choose.go"),
		filepath.Join(appconfigDir, "zz_sealguard_ctor.go"):     read("ctor/ctor.go"),
		filepath.Join(appconfigDir, "zz_sealguard_fields.go"):   read("ctor/fieldassign.go"),
		filepath.Join(appconfigDir, "zz_sealguard_sealwith.go"): read("ctor/sealwith.go"),
		filepath.Join(appconfigDir, "zz_sealguard_method.go"):   read("ctor/method.go"),
		filepath.Join(consoleDir, "zz_sealguard_secretseal.go"): read("secretseal/secretseal.go"),
	}
	// methodwrite: one of Sealer's own methods writes a field. Only NewSealer
	// may; the fixture rewrites Bound in an overlay of the real sealer.go.
	sealerPath := filepath.Join(appconfigDir, "sealer.go")
	sealerSrc, err := os.ReadFile(sealerPath)
	if err != nil {
		t.Fatal(err)
	}
	const boundReal = "func (s Sealer) Bound() bool { return s.bound }"
	if !bytes.Contains(sealerSrc, []byte(boundReal)) {
		t.Fatalf("sealer.go no longer declares %q; update the methodwrite fixture", boundReal)
	}
	overlay[sealerPath] = bytes.Replace(sealerSrc, []byte(boundReal), []byte("func (s Sealer) Bound() bool { s.bound = true; return s.bound }"), 1)
	// The sealkey fixture's declarations go at the end of the real
	// sealkey.go, whose imports they share.
	sealkeyPath := filepath.Join(consoleDir, "sealkey.go")
	real, err := os.ReadFile(sealkeyPath)
	if err != nil {
		t.Fatal(err)
	}
	fixture := read("sealkey/sealkey.go")
	f, err := parser.ParseFile(token.NewFileSet(), "sealkey.go", fixture, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	end := f.Name.End()
	if len(f.Decls) > 0 {
		end = f.Decls[len(f.Decls)-1].End()
	}
	overlay[sealkeyPath] = append(append(append([]byte{}, real...), '\n'), fixture[end-1:]...)

	server := "(*" + sgConsole + ".Server)"
	return overlay, []string{
		sgNewSealer + " in " + sgConsole + ".sealGuardArbitrary",
		sgSealBound + " in " + sgConsole + ".sealGuardAliased",
		sgSeal + " in ",
		sgNewSealer + " in " + server + ".sealKeyForOtherApp",
		sgChooseSealKey + " in " + server + ".sealKeyForOtherApp",
		"appconfig.Sealer{...} in " + sgAppconfig + ".sealGuardSealer",
		"appconfig.Sealer.pub in " + sgAppconfig + ".sealGuardSealer",
		"appconfig.Sealer.binding in " + sgAppconfig + ".sealGuardSealer",
		"appconfig.Sealer.bound in " + sgAppconfig + ".sealGuardSealer",
		"appconfig.Sealer.pub write in " + sgAppconfig + ".SealGuardFieldSealer",
		"appconfig.Sealer.fp write in " + sgAppconfig + ".SealGuardFieldSealer",
		"appconfig.Sealer.binding write in " + sgAppconfig + ".SealGuardFieldSealer",
		"appconfig.Sealer.bound write in " + sgAppconfig + ".SealGuardFieldSealer",
		sgAppconfig + ".sealWith in " + sgAppconfig + ".SealGuardAny",
		sgChooseSealKey + " in " + server + ".sealGuardChoose",
		"appconfig.Sealer.pub in (*" + sgAppconfig + ".Sealer).SealGuardFill",
		"appconfig.Sealer.pub write in (*" + sgAppconfig + ".Sealer).SealGuardFill",
		"appconfig.Sealer.fp write in (*" + sgAppconfig + ".Sealer).SealGuardFill",
		"appconfig.Sealer.binding write in (*" + sgAppconfig + ".Sealer).SealGuardFill",
		"appconfig.Sealer.bound write in (*" + sgAppconfig + ".Sealer).SealGuardFill",
		"appconfig.Sealer.bound write in (" + sgAppconfig + ".Sealer).Bound",
		sgSecretSealSeal + " in " + sgConsole + ".sealGuardPQ",
		sgSecretSealSuite + " in ",
	}
}
