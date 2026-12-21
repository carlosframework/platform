package edge

// TestTLSKeyExchangeStaysHybrid is the source guard of pq-cert-keys spec
// §2a and §2c: TLS key exchange stays post-quantum hybrid
// (X25519MLKEM768 first, as Go's defaults have it) because no shipped code
// chooses the curves or caps the version below TLS 1.3, which has no hybrid
// groups. It covers every non-test file of every module the root binary
// builds from: the root module and each module its go.mod replaces with a
// local directory (tlsGuardModuleDirs, read from go.mod).
//
// For each shipped target (sourceguardtest.ShippedTargets) one go list
// -deps over those modules says which files that target compiles
// (tlsGuardList, shared with the GODEBUG guard). A walk of those trees, with
// the skip rules go itself uses, plus every directory a listing compiles
// from that the walk skipped (an imported "_" or testdata package), parses
// every non-test .go file and keeps as a candidate each one with an
// identifier named CurvePreferences or MaxVersion. A candidate is
// type-checked on exactly the targets whose listing compiles it, because a
// shared selector can resolve to tls.Config on one target and to a local
// type on another. On each load, by object identity:
//
//   - any use of the field crypto/tls.Config.CurvePreferences is refused: a
//     read, a write, a composite-literal key, its address, append or copy;
//   - any write of crypto/tls.Config.MaxVersion is refused unless its value
//     is the constant crypto/tls.VersionTLS13. A write is what
//     sourceguardtest.Writes finds, composite-literal keys included, so an
//     address taken or a compound assignment counts and has no allowed value.
//
// A candidate file that no shipped target compiles cannot be type-checked,
// so it is refused outright.
//
// Run-time overrides (the process environment, host.env, TLS config decoded
// from data) are operator territory and out of scope (spec §2, boundary).
// Negative fixtures (testdata/tlsguard) are laid over internal/version with
// go list's overlay, so each resolves exactly as real code would.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/packages"

	"github.com/carlosframework/platform/internal/sourceguardtest"
)

// tlsCurveAllowed and tlsMaxVersionAllowed admit a use of CurvePreferences,
// or a MaxVersion write other than TLS 1.3, inside the named function
// (types.Func FullName), with the ruling that allowed it. Both start empty;
// any entry is reviewed with Paul when it is added or changed.
var (
	tlsCurveAllowed      = map[string]string{}
	tlsMaxVersionAllowed = map[string]string{}
)

// tlsGuardFinding is one refused use, with every target it was found on.
type tlsGuardFinding struct {
	file    string // absolute
	line    int
	what    string
	in      string // the enclosing function's FullName, "" at package level
	targets []string
}

func (f tlsGuardFinding) render(root string) string {
	rel, err := filepath.Rel(root, f.file)
	if err != nil {
		rel = f.file
	}
	in := f.in
	if in == "" {
		in = "package level"
	}
	return fmt.Sprintf("%s:%d: %s in %s (on %s)", filepath.ToSlash(rel), f.line, f.what, in, strings.Join(f.targets, ", "))
}

// tlsGuardModule is one module the guard walks: its directory and module path.
type tlsGuardModule struct{ dir, path string }

// tlsGuardResult is what one scan found.
type tlsGuardResult struct {
	findings     []tlsGuardFinding // one per file:line:what, sorted
	uncompiled   []string          // candidate files no shipped target compiles, absolute, sorted
	unloaded     []string          // "target: file", a candidate that target compiles but its load did not type-check
	unread       []string          // "target: file", a compiled file in mods the guard never read
	candidates   int               // candidate files
	loaded       map[string][]string
	allowedUsed  map[string]bool // allowlist entries that admitted a use
	targetsCount int
	walked       map[string]bool // every directory the guard read files from
	added        []string        // of those, the ones only a listing named (a skipped directory a guarded package imports)
	listedDirs   map[string]bool // every package directory in mods some target's listing compiles
}

func tlsGuardRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// tlsGuardModuleDirs is root plus every local directory root's go.mod
// replaces a module with: the modules the root binary builds from.
func tlsGuardModuleDirs(t *testing.T, root string) []string {
	t.Helper()
	gomod := filepath.Join(root, "go.mod")
	src, err := os.ReadFile(gomod)
	if err != nil {
		t.Fatal(err)
	}
	f, err := modfile.Parse(gomod, src, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{root}
	for _, r := range f.Replace {
		if !modfile.IsDirectoryPath(r.New.Path) {
			continue
		}
		dir := r.New.Path
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(root, dir)
		}
		out = append(out, filepath.Clean(dir))
	}
	return out
}

// tlsGuardModules is each of tlsGuardModuleDirs with its module path.
func tlsGuardModules(t *testing.T, root string) []tlsGuardModule {
	t.Helper()
	var out []tlsGuardModule
	for _, dir := range tlsGuardModuleDirs(t, root) {
		src, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err != nil {
			t.Fatal(err)
		}
		path := modfile.ModulePath(src)
		if path == "" {
			t.Fatalf("%s/go.mod declares no module path", dir)
		}
		out = append(out, tlsGuardModule{dir: dir, path: path})
	}
	return out
}

// tlsGuardFields are the field names that make a file a candidate.
var tlsGuardFields = []string{"CurvePreferences", "MaxVersion"}

// tlsGuardSkipDir reports whether go skips the directory dir inside a
// module rooted at modDir: testdata, a "." or "_" directory, a nested
// module, or the module's own vendor directory. Only the one at the module
// root: in module mode a vendor directory deeper down is an ordinary
// package (internal/inference/vendor is one), and go builds it.
func tlsGuardSkipDir(modDir, dir string) bool {
	if dir == modDir {
		return false
	}
	name := filepath.Base(dir)
	if name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return true
	}
	if name == "vendor" && filepath.Dir(dir) == modDir {
		return true
	}
	_, err := os.Stat(filepath.Join(dir, "go.mod"))
	return err == nil
}

// tlsGuardFiles walks each module with tlsGuardSkipDir and returns every
// file in it, the overlay's as well as the disk's, and every directory the
// walk entered.
func tlsGuardFiles(t *testing.T, mods []tlsGuardModule, overlay map[string][]byte) (map[string]bool, map[string]bool) {
	t.Helper()
	files := map[string]bool{}
	walked := map[string]bool{}
	for _, mod := range mods {
		err := filepath.WalkDir(mod.dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if tlsGuardSkipDir(mod.dir, path) {
					return filepath.SkipDir
				}
				walked[path] = true
				return nil
			}
			files[path] = true
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		// An overlay file not on disk, in a directory the walk would enter.
	overlay:
		for path := range overlay {
			if !tlsGuardWithin(mod.dir, path) {
				continue
			}
			for dir := filepath.Dir(path); dir != mod.dir; dir = filepath.Dir(dir) {
				if tlsGuardSkipDir(mod.dir, dir) {
					continue overlay
				}
			}
			files[path] = true
			walked[filepath.Dir(path)] = true
		}
	}
	return files, walked
}

// tlsGuardWithin reports whether path is dir or below it.
func tlsGuardWithin(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// tlsGuardInMods reports whether path is in one of mods' trees.
func tlsGuardInMods(mods []tlsGuardModule, path string) bool {
	return slices.ContainsFunc(mods, func(m tlsGuardModule) bool { return tlsGuardWithin(m.dir, path) })
}

// tlsGuardSourceFiles is every file the guards read in mods: the walk's
// (tlsGuardFiles), and every file of each directory a shipped target's
// listing compiles a package from, in mods, that the walk skipped. go skips
// "_" and testdata directories in a walk and a pattern alike, but a package
// there that a guarded package imports is compiled all the same (Astra
// branch R1 P2 #3). added is those directories, sorted.
func tlsGuardSourceFiles(t *testing.T, mods []tlsGuardModule, overlay map[string][]byte, listings []tlsGuardTargetListing) (files, walked map[string]bool, added []string) {
	t.Helper()
	files, walked = tlsGuardFiles(t, mods, overlay)
	for _, l := range listings {
		for _, p := range l.pkgs {
			if p.Dir == "" || walked[p.Dir] || !tlsGuardInMods(mods, p.Dir) {
				continue
			}
			walked[p.Dir] = true
			added = append(added, p.Dir)
			entries, err := os.ReadDir(p.Dir)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.Type().IsRegular() {
					files[filepath.Join(p.Dir, e.Name())] = true
				}
			}
			for path := range overlay {
				if filepath.Dir(path) == p.Dir {
					files[path] = true
				}
			}
		}
	}
	sort.Strings(added)
	return files, walked, added
}

// tlsGuardSource is path's contents, from the overlay when it is there.
func tlsGuardSource(t *testing.T, path string, overlay map[string][]byte) []byte {
	t.Helper()
	if src, ok := overlay[path]; ok {
		return src
	}
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

// tlsGuardCandidates is every non-test Go file of files with an identifier
// named CurvePreferences or MaxVersion, sorted. The byte prefilter is safe:
// a Go identifier cannot be spelled with escapes.
func tlsGuardCandidates(t *testing.T, files map[string]bool, overlay map[string][]byte) []string {
	t.Helper()
	var out []string
	for path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		src := tlsGuardSource(t, path, overlay)
		named := false
		for _, name := range tlsGuardFields {
			named = named || bytes.Contains(src, []byte(name))
		}
		if !named {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		hit := false
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && slices.Contains(tlsGuardFields, id.Name) {
				hit = true
			}
			return !hit
		})
		if hit {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

// tlsGuardListed is one package of a target's go list -deps listing.
type tlsGuardListed struct {
	Dir, ImportPath, Name, DefaultGODEBUG string
	Module                                *struct{ Path string }
	DepOnly                               bool
	GoFiles, Deps                         []string
}

func (p tlsGuardListed) module() string {
	if p.Module == nil {
		return ""
	}
	return p.Module.Path
}

// tlsGuardTargetListing is one shipped target's listing: every package
// the patterns name, and every package they depend on, as that target
// compiles them (GOOS, GOARCH, CGO_ENABLED=0, GOWORK=off: EnvFor).
type tlsGuardTargetListing struct {
	goos, goarch string
	pkgs         []tlsGuardListed
}

func (l tlsGuardTargetListing) name() string { return l.goos + "/" + l.goarch }

// tlsGuardPatterns is the go list patterns for mods: "./..." for the root
// module, path/... for each other (a replaced module, resolved through the
// root module, or a fixture's subtree).
func tlsGuardPatterns(root string, mods []tlsGuardModule) []string {
	var out []string
	for _, m := range mods {
		if m.dir == root {
			out = append(out, "./...")
		} else {
			out = append(out, m.path+"/...")
		}
	}
	return out
}

// tlsGuardListingCache holds each listing set by root, patterns and
// overlay, so the TLS and GODEBUG guards share one go list per target.
var tlsGuardListingCache = struct {
	sync.Mutex
	m map[string]*tlsGuardListingEntry
}{m: map[string]*tlsGuardListingEntry{}}

type tlsGuardListingEntry struct {
	once sync.Once
	out  []tlsGuardTargetListing
	err  error
}

// tlsGuardList is one go list -deps per shipped target, run together, with
// overlay laid over the disk (go list -overlay, which takes go.mod too).
// The result is in ShippedTargets order and cached.
func tlsGuardList(t *testing.T, root string, patterns []string, overlay map[string][]byte) []tlsGuardTargetListing {
	t.Helper()
	targets := sourceguardtest.ShippedTargets(t, root)
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%q\x00%v\x00", root, patterns, targets)
	paths := slices.Sorted(maps.Keys(overlay))
	for _, p := range paths {
		fmt.Fprintf(h, "%s\x00%d\x00", p, len(overlay[p]))
		h.Write(overlay[p])
	}
	key := hex.EncodeToString(h.Sum(nil))
	tlsGuardListingCache.Lock()
	e := tlsGuardListingCache.m[key]
	if e == nil {
		e = &tlsGuardListingEntry{}
		tlsGuardListingCache.m[key] = e
	}
	tlsGuardListingCache.Unlock()
	e.once.Do(func() { e.out, e.err = tlsGuardRunListings(root, targets, patterns, overlay) })
	if e.err != nil {
		t.Fatal(e.err)
	}
	return e.out
}

// tlsGuardRunListings does tlsGuardList's work. It never touches t: its
// goroutines report through errs.
func tlsGuardRunListings(root string, targets [][2]string, patterns []string, overlay map[string][]byte) ([]tlsGuardTargetListing, error) {
	args := []string{"list", "-deps", "-json=Dir,ImportPath,Name,Module,DepOnly,GoFiles,Deps,DefaultGODEBUG"}
	if len(overlay) > 0 {
		dir, err := os.MkdirTemp("", "tlsguard-overlay-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		replace := map[string]string{}
		i := 0
		for _, path := range slices.Sorted(maps.Keys(overlay)) {
			file := filepath.Join(dir, fmt.Sprintf("%d_%s", i, filepath.Base(path)))
			i++
			if err := os.WriteFile(file, overlay[path], 0o600); err != nil {
				return nil, err
			}
			replace[path] = file
		}
		js, err := json.Marshal(map[string]any{"Replace": replace})
		if err != nil {
			return nil, err
		}
		file := filepath.Join(dir, "overlay.json")
		if err := os.WriteFile(file, js, 0o600); err != nil {
			return nil, err
		}
		args = append(args, "-overlay", file)
	}
	args = append(args, patterns...)
	out := make([]tlsGuardTargetListing, len(targets))
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Go(func() {
			out[i] = tlsGuardTargetListing{goos: target[0], goarch: target[1]}
			var stderr bytes.Buffer
			cmd := exec.Command("go", args...)
			cmd.Dir, cmd.Env, cmd.Stderr = root, sourceguardtest.EnvFor(target[0], target[1]), &stderr
			raw, err := cmd.Output()
			if err != nil {
				errs[i] = fmt.Errorf("go list for %s: %v\n%s", out[i].name(), err, stderr.String())
				return
			}
			dec := json.NewDecoder(bytes.NewReader(raw))
			for {
				var p tlsGuardListed
				if err := dec.Decode(&p); err == io.EOF {
					break
				} else if err != nil {
					errs[i] = fmt.Errorf("go list for %s: %v", out[i].name(), err)
					return
				}
				out[i].pkgs = append(out[i].pkgs, p)
			}
		})
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

// tlsGuardScan runs the guard over mods with overlay laid over the disk.
//
// A candidate file is type-checked on a target exactly when that target's
// listing compiles it: go list decides membership, with the target's own
// tool tags (an arch feature tag such as arm64.v8.0 included), not a filter
// copied from the host (Astra branch R1 P2 #2). Coverage is per target:
// every candidate a target's listing compiles must be in that target's
// load.
func tlsGuardScan(t *testing.T, root string, mods []tlsGuardModule, overlay map[string][]byte) tlsGuardResult {
	t.Helper()
	listings := tlsGuardList(t, root, tlsGuardPatterns(root, mods), overlay)
	files, walked, added := tlsGuardSourceFiles(t, mods, overlay, listings)
	cands := tlsGuardCandidates(t, files, overlay)
	res := tlsGuardResult{loaded: map[string][]string{}, allowedUsed: map[string]bool{}, walked: walked,
		added: added, listedDirs: map[string]bool{}, candidates: len(cands), targetsCount: len(listings)}
	byKey := map[string]*tlsGuardFinding{}
	inAny := map[string]bool{}
	for _, l := range listings {
		name := l.name()
		compiledBy := map[string]string{} // file -> import path, in mods
		for _, p := range l.pkgs {
			if p.Dir == "" || !tlsGuardInMods(mods, p.Dir) {
				continue
			}
			res.listedDirs[p.Dir] = true
			for _, f := range p.GoFiles {
				path := filepath.Join(p.Dir, f)
				compiledBy[path] = p.ImportPath
				if !files[path] {
					res.unread = append(res.unread, name+": "+path)
				}
			}
		}
		scheduled := map[string]bool{}
		var paths []string
		for _, f := range cands {
			ip, ok := compiledBy[f]
			if !ok {
				continue
			}
			scheduled[f], inAny[f] = true, true
			if !slices.Contains(paths, ip) {
				paths = append(paths, ip)
			}
		}
		if len(paths) == 0 {
			continue
		}
		sort.Strings(paths)
		res.loaded[name] = paths
		got := map[string]bool{}
		for _, pkg := range sourceguardtest.LoadFor(t, root, l.goos, l.goarch, overlay, paths) {
			for _, f := range pkg.CompiledGoFiles {
				got[f] = true
			}
			for _, f := range tlsGuardScanPackage(pkg, res.allowedUsed) {
				key := fmt.Sprintf("%s:%d:%s", f.file, f.line, f.what)
				if have, ok := byKey[key]; ok {
					// Two uses on one line, or the same use on another target.
					if !slices.Contains(have.targets, name) {
						have.targets = append(have.targets, name)
					}
					continue
				}
				f.targets = []string{name}
				byKey[key] = &f
			}
		}
		for f := range scheduled {
			if !got[f] {
				res.unloaded = append(res.unloaded, name+": "+f)
			}
		}
	}
	for _, f := range byKey {
		res.findings = append(res.findings, *f)
	}
	sort.Slice(res.findings, func(i, j int) bool {
		a, b := res.findings[i], res.findings[j]
		if a.file != b.file {
			return a.file < b.file
		}
		if a.line != b.line {
			return a.line < b.line
		}
		return a.what < b.what
	})
	for _, f := range cands {
		if !inAny[f] {
			res.uncompiled = append(res.uncompiled, f)
		}
	}
	sort.Strings(res.unloaded)
	sort.Strings(res.unread)
	return res
}

// tlsGuardConfigField reports whether obj is the field name of
// crypto/tls.Config, by identity with the struct's own field.
func tlsGuardConfigField(obj types.Object, name string) bool {
	v, ok := obj.(*types.Var)
	if !ok || !v.IsField() || v.Name() != name || v.Pkg() == nil || v.Pkg().Path() != "crypto/tls" {
		return false
	}
	cfg := v.Pkg().Scope().Lookup("Config")
	if cfg == nil {
		return false
	}
	st, ok := cfg.Type().Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := range st.NumFields() {
		if st.Field(i) == v {
			return true
		}
	}
	return false
}

// tlsGuardScanPackage is every refused use in one type-checked package.
func tlsGuardScanPackage(pkg *packages.Package, allowedUsed map[string]bool) []tlsGuardFinding {
	info := pkg.TypesInfo
	var out []tlsGuardFinding
	for _, file := range pkg.Syntax {
		for _, decl := range file.Decls {
			in := ""
			if fd, ok := decl.(*ast.FuncDecl); ok {
				if fn, ok := info.Defs[fd.Name].(*types.Func); ok {
					in = fn.FullName()
				}
			}
			// Each identifier's object: Uses, and the field a selector
			// selects (Selections), which covers promotion through embedding.
			objs := map[*ast.Ident]types.Object{}
			// The value each field write stores, where it stores one: a
			// plain assignment with one value per target, or a literal key.
			values := map[*ast.Ident]ast.Expr{}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.Ident:
					if obj := info.Uses[n]; obj != nil {
						objs[n] = obj
					}
				case *ast.SelectorExpr:
					if sel, ok := info.Selections[n]; ok {
						objs[n.Sel] = sel.Obj()
					}
				case *ast.AssignStmt:
					if n.Tok == token.ASSIGN && len(n.Lhs) == len(n.Rhs) {
						for i, lhs := range n.Lhs {
							if id := tlsGuardLastIdent(lhs); id != nil {
								values[id] = n.Rhs[i]
							}
						}
					}
				case *ast.KeyValueExpr:
					if id, ok := n.Key.(*ast.Ident); ok {
						values[id] = n.Value
					}
				}
				return true
			})
			writes := sourceguardtest.Writes(decl, true)
			for id, obj := range objs {
				what := ""
				switch {
				case tlsGuardConfigField(obj, "CurvePreferences"):
					if _, ok := tlsCurveAllowed[in]; ok && in != "" {
						allowedUsed["curve "+in] = true
						continue
					}
					what = "tls.Config.CurvePreferences"
				case tlsGuardConfigField(obj, "MaxVersion") && writes[id]:
					v, ok := values[id]
					if ok && tlsGuardIsTLS13(info, obj, v) {
						continue
					}
					if _, ok := tlsMaxVersionAllowed[in]; ok && in != "" {
						allowedUsed["maxversion "+in] = true
						continue
					}
					what = "tls.Config.MaxVersion written without a single value"
					if ok {
						what = "tls.Config.MaxVersion = " + types.ExprString(v)
					}
				default:
					continue
				}
				pos := pkg.Fset.Position(id.Pos())
				out = append(out, tlsGuardFinding{file: pos.Filename, line: pos.Line, what: what, in: in})
			}
		}
	}
	return out
}

// tlsGuardLastIdent is the identifier an assignment target names last:
// MaxVersion in cfg.MaxVersion or (cfg.MaxVersion).
func tlsGuardLastIdent(e ast.Expr) *ast.Ident {
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		return e
	case *ast.SelectorExpr:
		return e.Sel
	}
	return nil
}

// tlsGuardIsTLS13 reports whether v names the constant
// crypto/tls.VersionTLS13, by identity with the constant in field's package.
func tlsGuardIsTLS13(info *types.Info, field types.Object, v ast.Expr) bool {
	want := field.Pkg().Scope().Lookup("VersionTLS13")
	if want == nil {
		return false
	}
	id := tlsGuardLastIdent(v)
	return id != nil && info.Uses[id] == want
}

const tlsGuardAdvice = "TLS key exchange must stay post-quantum hybrid (pq-cert-keys spec section 2): " +
	"leave CurvePreferences to Go's defaults and do not cap MaxVersion below tls.VersionTLS13. " +
	"Talk to Paul before adding an entry to tlsCurveAllowed or tlsMaxVersionAllowed."

// tlsGuardReplaceUnused names each module go.mod replaces with a local
// directory that no shipped main package of the root module imports, with
// the reason. It starts empty: every local replacement is expected to reach
// the shipped binaries, and one that stops doing so is reported.
var tlsGuardReplaceUnused = map[string]string{}

func TestTLSKeyExchangeStaysHybrid(t *testing.T) {
	root := tlsGuardRoot(t)
	mods := tlsGuardModules(t, root)
	if len(mods) < 2 {
		t.Fatalf("go.mod replaces no module with a local directory (modules: %v); the guard expects at least one, so it may be misreading go.mod", mods)
	}
	start := time.Now()
	res := tlsGuardScan(t, root, mods, nil)
	var names []string
	for _, m := range mods {
		names = append(names, m.path)
	}
	t.Logf("scanned %d module(s): %s; %d director(ies), %d only from listings %v; %d candidate file(s) across %d shipped targets; loaded per target: %v; %v",
		len(mods), strings.Join(names, " "), len(res.walked), len(res.added), res.added, res.candidates, res.targetsCount, res.loaded, time.Since(start).Round(time.Millisecond))

	// The coverage witness: every package directory in mods that any
	// shipped target compiles was read, and so was every file it compiles
	// there. The walk alone would miss a skipped directory a guarded
	// package imports, and a skip rule that drifts from go's (a nested
	// vendor package once was skipped) would hide real code.
	var missed []string
	for dir := range res.listedDirs {
		if !res.walked[dir] {
			rel, _ := filepath.Rel(root, dir)
			missed = append(missed, filepath.ToSlash(rel))
		}
	}
	sort.Strings(missed)
	for _, dir := range missed {
		t.Errorf("a shipped target compiles a package in %s, but the guard never read it", dir)
	}
	for _, f := range res.unread {
		t.Errorf("%s: compiled, but the guard never read it", f)
	}
	for _, f := range res.unloaded {
		t.Errorf("%s: the target's listing compiles this candidate, but its load did not type-check it", f)
	}
	t.Logf("coverage: %d package director(ies) compiled across shipped targets, %d missed", len(res.listedDirs), len(missed))
	if inference := filepath.Join(root, "internal", "inference", "vendor"); !res.listedDirs[inference] || !res.walked[inference] {
		t.Errorf("internal/inference/vendor, a production package: listed %v, walked %v; want both", res.listedDirs[inference], res.walked[inference])
	}

	// Every local replacement reaches the shipped binaries: some shipped
	// main package of the root module depends on a package of it, on some
	// target. One that does not is either listed in tlsGuardReplaceUnused or
	// reported, so a replacement contributing nothing is never silent.
	listings := tlsGuardList(t, root, tlsGuardPatterns(root, mods), nil)
	used := map[string]int{}
	for _, l := range listings {
		moduleOf := map[string]string{}
		for _, p := range l.pkgs {
			moduleOf[p.ImportPath] = p.module()
		}
		seen := map[string]bool{}
		for _, p := range l.pkgs {
			if p.Name != "main" || p.DepOnly || p.module() != mods[0].path {
				continue
			}
			for _, dep := range p.Deps {
				if m := moduleOf[dep]; m != "" && !seen[dep] {
					seen[dep] = true
					used[m]++
				}
			}
		}
	}
	for _, m := range mods[1:] {
		_, allowed := tlsGuardReplaceUnused[m.path]
		switch {
		case used[m.path] == 0 && !allowed:
			t.Errorf("go.mod replaces %s with %s, but no shipped main package of %s imports any of it: remove the replace, or add it to tlsGuardReplaceUnused with the reason", m.path, m.dir, mods[0].path)
		case used[m.path] > 0 && allowed:
			t.Errorf("tlsGuardReplaceUnused names %s, which shipped main packages now import; remove the entry", m.path)
		}
		t.Logf("replaced module %s: %d package(s) in shipped main packages' dependencies, summed over targets", m.path, used[m.path])
	}

	for _, f := range res.findings {
		t.Errorf("%s: %s", f.render(root), tlsGuardAdvice)
	}
	for _, f := range res.uncompiled {
		rel, _ := filepath.Rel(root, f)
		t.Errorf("%s names CurvePreferences or MaxVersion and no shipped target compiles it, so the guard cannot type-check it. %s", filepath.ToSlash(rel), tlsGuardAdvice)
	}
	for in := range tlsCurveAllowed {
		if !res.allowedUsed["curve "+in] {
			t.Errorf("tlsCurveAllowed names %s, which no longer uses CurvePreferences; remove the entry", in)
		}
	}
	for in := range tlsMaxVersionAllowed {
		if !res.allowedUsed["maxversion "+in] {
			t.Errorf("tlsMaxVersionAllowed names %s, which no longer caps MaxVersion; remove the entry", in)
		}
	}
}

func TestTLSKeyExchangeGuardCatches(t *testing.T) {
	root := tlsGuardRoot(t)
	modPath := tlsGuardModules(t, root)[0].path
	versionDir := filepath.Join(root, "internal", "version")
	var all []string
	for _, target := range sourceguardtest.ShippedTargets(t, root) {
		all = append(all, target[0]+"/"+target[1])
	}
	windows := []string{"windows/amd64", "windows/arm64"}
	arm64 := []string{"darwin/arm64", "linux/arm64", "windows/arm64"}

	for _, tc := range []struct {
		name       string
		reported   string   // the overlay file the guard must name; "" for none
		targets    []string // the targets it is found on
		uncompiled bool     // named as a file no shipped target compiles
		into       string   // the package directory it is laid in; internal/version if ""
		walk       string   // the directory the walk starts from; into if ""
	}{
		{name: "curvelit", reported: "curvelit.go", targets: all},
		{name: "curveappend", reported: "curveappend.go", targets: all},
		{name: "curveaddr", reported: "curveaddr.go", targets: all},
		{name: "curveread", reported: "curveread.go", targets: all},
		{name: "curvecopy", reported: "curvecopy.go", targets: all},
		{name: "maxv12", reported: "maxv12.go", targets: all},
		{name: "maxv13ok"},
		{name: "windowsonly", reported: "shared.go", targets: windows},
		{name: "ignored", reported: "ignored.go", uncompiled: true},
		// A real package named vendor below the module root: go builds it,
		// so the walk, started two levels above it, must enter it. (Started
		// one level above, vendor would be the walk root's own vendor
		// directory, which go does skip.)
		{name: "nestedvendor", reported: "nestedvendor.go", targets: all,
			into: "internal/inference/vendor", walk: "internal"},
		// Astra branch R1 P2 #2: a file an arch feature tag (arm64.v8.0)
		// selects, whose selector is a TLS field only on arm64.
		{name: "archfeature", reported: "shared.go", targets: arm64},
		// Astra branch R1 P2 #3: packages go's patterns and walks skip,
		// compiled because a guarded package imports them. A fixture
		// subdirectory is laid as it is, without the file prefix.
		{name: "underscore", reported: "_tlsguardunder/under.go", targets: all},
		{name: "testdatadir", reported: "testdata/tlsguardtd/td.go", targets: all},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(root, "internal", "edge", "testdata", "tlsguard", tc.name)
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			into := versionDir
			if tc.into != "" {
				into = filepath.Join(root, filepath.FromSlash(tc.into))
			}
			walk, walkPath := into, modPath+"/"+tc.into
			if tc.into == "" {
				walkPath = modPath + "/internal/version"
			}
			if tc.walk != "" {
				walk, walkPath = filepath.Join(root, filepath.FromSlash(tc.walk)), modPath+"/"+tc.walk
			}
			mods := []tlsGuardModule{{dir: walk, path: walkPath}}
			overlay := map[string][]byte{}
			for _, e := range entries {
				if e.IsDir() {
					err := filepath.WalkDir(filepath.Join(dir, e.Name()), func(path string, d os.DirEntry, err error) error {
						if err != nil || d.IsDir() {
							return err
						}
						src, err := os.ReadFile(path)
						if err != nil {
							return err
						}
						rel, err := filepath.Rel(dir, path)
						if err != nil {
							return err
						}
						overlay[filepath.Join(into, rel)] = src
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					continue
				}
				src, err := os.ReadFile(filepath.Join(dir, e.Name()))
				if err != nil {
					t.Fatal(err)
				}
				overlay[filepath.Join(into, "zz_tlsguard_"+tc.name+"_"+e.Name())] = src
			}
			want := ""
			switch {
			case strings.Contains(tc.reported, "/"):
				want = filepath.Join(into, filepath.FromSlash(tc.reported))
			case tc.reported != "":
				want = filepath.Join(into, "zz_tlsguard_"+tc.name+"_"+tc.reported)
			}
			res := tlsGuardScan(t, root, mods, overlay)
			for _, f := range res.findings {
				t.Logf("finding: %s", f.render(root))
			}
			for _, f := range res.uncompiled {
				t.Logf("uncompiled: %s", f)
			}

			var gotFindings, gotUncompiled []string
			for _, f := range res.findings {
				if !slices.Contains(gotFindings, f.file) {
					gotFindings = append(gotFindings, f.file)
				}
				if f.file == want && !slices.Equal(f.targets, tc.targets) {
					t.Errorf("%s was found on %v, want %v", f.render(root), f.targets, tc.targets)
				}
			}
			gotUncompiled = res.uncompiled
			var wantFindings, wantUncompiled []string
			switch {
			case want == "":
			case tc.uncompiled:
				wantUncompiled = []string{want}
			default:
				wantFindings = []string{want}
			}
			if !slices.Equal(gotFindings, wantFindings) {
				t.Errorf("the guard refused uses in %v, want %v", gotFindings, wantFindings)
			}
			if !slices.Equal(gotUncompiled, wantUncompiled) {
				t.Errorf("the guard named as uncompiled %v, want %v", gotUncompiled, wantUncompiled)
			}
		})
	}
}

// The GODEBUG half of the guard, pq-cert-keys spec §2b. A Go binary's
// built-in GODEBUG (DefaultGODEBUG) can turn hybrid key exchange off, or
// weaken certificate auth, without a line of TLS code: a //go:debug line, a
// go.mod godebug block, or an old enough default=goX.Y does it. So for each
// main package of the root module, on each shipped target, the guard reads
// the value the go command computes and fails on any setting named in
// tlsGodebugNames. go list computes it from the files that target selects,
// so a file built only for one GOOS reaches only that GOOS.
//
// It also refuses the ways a release could compute a different value or
// carry a setting the go command never sees:
//
//  2. a go.work at the module root;
//  3. a build, build-console or media-image-binary recipe with no line
//     starting exactly "CGO_ENABLED=0 GOWORK=off go build", or GOWORK or
//     go build anywhere else in the Makefile, a second go build on such a
//     line included (tlsGodebugMakefileFindings; the Makefile is not parsed
//     as shell);
//  4. runtime.godebugDefault (the -X linker override) in the Makefile,
//     .amadan/, scripts/ or infra/;
//  5. any line naming GODEBUG in a file under internal/host/units, infra
//     or .amadan, whatever its value, bar an UnsetEnvironment= directive in
//     a systemd unit file (tlsGodebugConfigDirs,
//     tlsGodebugUnsetDirectives), or a name=... from tlsGodebugNames in the
//     decoded value of a string literal of a non-test Go file the TLS guard
//     reads (tlsGuardSourceFiles, with its skip rules and its coverage
//     witness). Tests are out of scope: they may set these for a client,
//     as the end-to-end test does.
//
// DefaultGODEBUG comes from the same per-target listings as the TLS guard
// (tlsGuardList, cached), so the two real-tree tests share one go list per
// target.
//
// The process environment and host.env at run time are operator territory
// (spec §2, boundary).

// tlsGodebugNames are the GODEBUG settings that weaken TLS key exchange or
// certificate auth.
var tlsGodebugNames = []string{"tlsmlkem", "tlssecpmlkem", "tlsdemote256ecc", "tlskex", "tlsauth"}

var tlsGodebugAdvice = "Shipped binaries must keep Go's default TLS GODEBUG (pq-cert-keys spec section 2b): " +
	"no //go:debug line, go.mod godebug block, old default=goX.Y, linker override or source setting may change " +
	strings.Join(tlsGodebugNames, ", ") + ". Talk to Paul first."

// tlsGodebugSetting is one weakening setting in a main package's
// DefaultGODEBUG, with every target it was found on.
type tlsGodebugSetting struct {
	pkg, setting string // import path; name=value
	targets      []string
}

// tlsGodebugNamed reports whether a GODEBUG item name=value names one of
// tlsGodebugNames.
func tlsGodebugNamed(item string) bool {
	name, _, ok := strings.Cut(strings.TrimSpace(item), "=")
	return ok && slices.Contains(tlsGodebugNames, name)
}

// tlsGodebugDefaults is every weakening setting in the DefaultGODEBUG of a
// main package of the root module (rootPath), from the per-target listings
// (tlsGuardList), and the main packages found per target.
func tlsGodebugDefaults(listings []tlsGuardTargetListing, rootPath string) ([]tlsGodebugSetting, map[string][]string) {
	byKey := map[string]*tlsGodebugSetting{}
	mains := map[string][]string{}
	for _, l := range listings {
		name := l.name()
		for _, p := range l.pkgs {
			if p.Name != "main" || p.DepOnly || p.module() != rootPath {
				continue
			}
			mains[name] = append(mains[name], p.ImportPath)
			for _, item := range strings.Split(p.DefaultGODEBUG, ",") {
				if !tlsGodebugNamed(item) {
					continue
				}
				key := p.ImportPath + " " + item
				if have, ok := byKey[key]; ok {
					have.targets = append(have.targets, name)
					continue
				}
				byKey[key] = &tlsGodebugSetting{pkg: p.ImportPath, setting: item, targets: []string{name}}
			}
		}
	}
	var res []tlsGodebugSetting
	for _, s := range byKey {
		res = append(res, *s)
	}
	sort.Slice(res, func(i, j int) bool {
		if res[i].pkg != res[j].pkg {
			return res[i].pkg < res[j].pkg
		}
		return res[i].setting < res[j].setting
	})
	return res, mains
}

// tlsGodebugLiteral is a Go string literal holding name=... for a name in
// tlsGodebugNames.
type tlsGodebugLiteral struct {
	file  string // absolute
	line  int
	value string
}

// tlsGodebugLiterals scans every non-test Go file the TLS guard reads in
// mods (tlsGuardSourceFiles: the walk, plus any skipped directory a listing
// compiles), overlay included, and returns each string literal whose
// decoded value holds name= for a name in tlsGodebugNames, and the number of
// files scanned. Every file is parsed: a byte prefilter on the raw source
// would miss a name spelled with escapes ("tls\x6dlkem=0"), which the
// decoded value still carries (Astra branch R1 P2 #4).
func tlsGodebugLiterals(t *testing.T, mods []tlsGuardModule, overlay map[string][]byte, listings []tlsGuardTargetListing) ([]tlsGodebugLiteral, int) {
	t.Helper()
	files, _, _ := tlsGuardSourceFiles(t, mods, overlay, listings)
	var out []tlsGodebugLiteral
	scanned := 0
	for path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		scanned++
		src := tlsGuardSource(t, path, overlay)
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("%s: %v", fset.Position(lit.Pos()), err)
			}
			for _, name := range tlsGodebugNames {
				if strings.Contains(s, name+"=") {
					out = append(out, tlsGodebugLiteral{file: path, line: fset.Position(lit.Pos()).Line, value: s})
					break
				}
			}
			return true
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].file != out[j].file {
			return out[i].file < out[j].file
		}
		return out[i].line < out[j].line
	})
	return out, scanned
}

// tlsGodebugWalk calls fn for every regular file under each of paths
// (relative to root; a path may name a file), each of which must exist.
func tlsGodebugWalk(t *testing.T, root string, paths []string, fn func(rel string, src []byte)) {
	t.Helper()
	for _, p := range paths {
		err := filepath.WalkDir(filepath.Join(root, p), func(path string, d os.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			fn(filepath.ToSlash(rel), src)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// tlsGodebugTarget is a Makefile rule line, target: prerequisites.
var tlsGodebugTarget = regexp.MustCompile(`^([A-Za-z0-9_.%/-]+)\s*:([^=]|$)`)

// tlsGodebugBuildPrefix is how each release recipe's build line starts,
// exactly, after its tab and an optional @. Paul's ruling after Astra
// branch R2: the Makefile is not parsed as shell. A release recipe must
// hold this line, and GOWORK may appear nowhere else in the Makefile.
// Paul's ruling after Astra branch R3: nor may go build, so no other build
// in the Makefile can run without GOWORK=off.
const tlsGodebugBuildPrefix = "CGO_ENABLED=0 GOWORK=off go build"

// tlsGodebugGoBuild is one occurrence of go build on a Makefile line: the
// word go, any run of spaces or tabs, the word build. It is a text match,
// not shell parsing, so it also counts comments and quoted text.
var tlsGodebugGoBuild = regexp.MustCompile(`\bgo[ \t]+build\b`)

// tlsGodebugReleaseRecipes are the Makefile recipes that build release
// binaries; each must hold a tlsGodebugBuildPrefix line.
var tlsGodebugReleaseRecipes = []string{"build", "build-console", "media-image-binary"}

// tlsGodebugConfigDirs are the repository's unit, infrastructure and CI
// directories. Paul's ruling after Astra branch R2: no line in a file under
// them may name GODEBUG at all, so no value is read and no continuation,
// heredoc or quoting can hide one. A systemd UnsetEnvironment= directive,
// which clears GODEBUG, is the one exception (tlsGodebugUnsetDirectives).
var tlsGodebugConfigDirs = []string{filepath.Join("internal", "host", "units"), "infra", ".amadan"}

// tlsGodebugUnitDir is where the repository keeps its systemd units.
const tlsGodebugUnitDir = "internal/host/units/"

// tlsGodebugUnitExts are the systemd unit file extensions the
// UnsetEnvironment= exception applies to.
var tlsGodebugUnitExts = []string{".service", ".socket", ".timer", ".target", ".path", ".mount"}

// tlsGodebugUnitFile reports whether rel is a systemd unit file the
// UnsetEnvironment= exception applies to: a file directly in
// internal/host/units with one of tlsGodebugUnitExts, or a drop-in .conf
// directly in internal/host/units/<unit>.d, where <unit> itself ends in one
// of tlsGodebugUnitExts (Paul's ruling after Astra branch R3; the drop-in
// rule narrowed after Astra branch R4 P2 #3, so scripts.d is not one).
func tlsGodebugUnitFile(rel string) bool {
	unit, ok := strings.CutPrefix(rel, tlsGodebugUnitDir)
	if !ok {
		return false
	}
	dir, file := path.Split(unit)
	if dir == "" {
		return slices.Contains(tlsGodebugUnitExts, path.Ext(file))
	}
	dropIn, ok := strings.CutSuffix(dir, ".d/")
	return ok && !strings.Contains(dropIn, "/") && path.Ext(file) == ".conf" &&
		slices.Contains(tlsGodebugUnitExts, path.Ext(dropIn))
}

// tlsGodebugUnsetDirectives returns the lines of the file rel that are
// systemd UnsetEnvironment= directives, the one GODEBUG line check 5
// allows. Only a unit file (tlsGodebugUnitFile) has any: anywhere else, in
// a shell script for one, "UnsetEnvironment= GODEBUG=..." is an ordinary
// assignment followed by a GODEBUG assignment.
//
// A line counts only when it starts a logical line and, after its
// indentation, starts with UnsetEnvironment=. systemd.syntax(7): a line
// ending in a backslash is joined to the next, and "when a comment line or
// lines follow a line ending with a backslash, the comment block is
// ignored, so the continued line is concatenated with whatever follows the
// comment block". So while a continuation is open, comment lines (# or ;)
// are skipped and the next other line is still part of the directive
// (Astra branch R4 P2 #2). A blank line there is treated the same way,
// which can only refuse more.
func tlsGodebugUnsetDirectives(rel string, lines []string) map[int]bool {
	if !tlsGodebugUnitFile(rel) {
		return nil
	}
	ok := map[int]bool{}
	open := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if open && (trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";")) {
			continue
		}
		if !open && strings.HasPrefix(trimmed, "UnsetEnvironment=") {
			ok[i] = true
		}
		comment := strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";")
		open = !comment && strings.HasSuffix(strings.TrimRight(line, " \t"), `\`)
	}
	return ok
}

// tlsGodebugMakefileFindings is check 3 on a Makefile's source.
//
// A line counts as a release recipe's build line when it is a recipe line
// (it starts with a tab) under one of tlsGodebugReleaseRecipes, it starts
// with exactly tlsGodebugBuildPrefix after its leading whitespace and an
// optional @, GOWORK appears on it once, and the line before does not end
// in a backslash (a continued line would make it the arguments of another
// command). Every other line that holds GOWORK is refused, and so is a
// release recipe with no such line.
//
// go build (tlsGodebugGoBuild) is allowed only as the prefix's own: on a
// counting line its first occurrence is the prefix's and every further one
// is refused, so "prefix ... && go build ..." fails; on any other line every
// occurrence is refused, comments included (Astra branch R3 P2 #2).
// Occurrences are counted over each logical line: a line ending in a
// backslash is joined, as text, to the lines it continues, so "go \" then
// "build" counts (Astra branch R4 P2 #1). The count and its refusal belong
// to the logical line's first physical line; the prefix requirement stays
// on that physical line.
func tlsGodebugMakefileFindings(src string) []string {
	var out []string
	lines := strings.Split(src, "\n")
	continues := func(i int) bool { return strings.HasSuffix(strings.TrimRight(lines[i], " \t"), `\`) }
	// logical returns line i joined with every line it continues, each
	// trailing backslash, the newline and the next line's indentation
	// replaced by one space.
	logical := func(i int) string {
		var b strings.Builder
		for first := true; ; i, first = i+1, false {
			l := lines[i]
			if !first {
				l = strings.TrimLeft(l, " \t")
			}
			if i+1 >= len(lines) || !continues(i) {
				b.WriteString(l)
				return b.String()
			}
			b.WriteString(strings.TrimSuffix(strings.TrimRight(l, " \t"), `\`))
			b.WriteString(" ")
		}
	}
	target := ""
	built := map[string]bool{}
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "\t"):
			// A recipe line of target.
		case strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#"):
			// Blank and comment lines do not end a rule's recipe.
		default:
			// A rule starts a recipe; any other line (a variable, a
			// target-specific variable, a directive) ends one.
			target = ""
			if m := tlsGodebugTarget.FindStringSubmatch(line); m != nil {
				if _, rest, _ := strings.Cut(line, ":"); !strings.Contains(rest, "=") {
					target = m[1]
				}
			}
		}
		n := strings.Count(line, "GOWORK")
		continued := i > 0 && continues(i-1)
		builds := 0
		if !continued {
			builds = len(tlsGodebugGoBuild.FindAllStringIndex(logical(i), -1))
		}
		if strings.HasPrefix(line, "\t") && slices.Contains(tlsGodebugReleaseRecipes, target) && n == 1 {
			cmd := strings.TrimPrefix(strings.TrimLeft(line, " \t"), "@")
			if !continued && (cmd == tlsGodebugBuildPrefix || strings.HasPrefix(cmd, tlsGodebugBuildPrefix+" ")) {
				// The line starts with the prefix, so the first go build
				// on it is the prefix's own.
				built[target] = true
				n, builds = 0, builds-1
			}
		}
		where := target
		if where == "" {
			where = "not a recipe"
		}
		if n > 0 {
			out = append(out, fmt.Sprintf("Makefile:%d (%s): names GOWORK outside a release recipe's %q line", i+1, where, tlsGodebugBuildPrefix))
		}
		if builds > 0 {
			out = append(out, fmt.Sprintf("Makefile:%d (%s): runs go build %d time(s) outside the exact %q prefix", i+1, where, builds, tlsGodebugBuildPrefix))
		}
	}
	for _, r := range tlsGodebugReleaseRecipes {
		if !built[r] {
			out = append(out, fmt.Sprintf("Makefile: recipe %s has no line starting %q", r, tlsGodebugBuildPrefix))
		}
	}
	return out
}

// tlsGodebugRepoFindings is checks 2 to 4 and the file half of check 5 on
// the tree at root, each a rendered refusal.
func tlsGodebugRepoFindings(t *testing.T, root string) []string {
	t.Helper()
	var out []string

	// 2. go.work at the module root.
	if _, err := os.Stat(filepath.Join(root, "go.work")); err == nil {
		out = append(out, "go.work: a workspace at the module root changes the module graph and so DefaultGODEBUG; remove it")
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}

	// 3. Each release recipe builds with exactly tlsGodebugBuildPrefix, and
	// GOWORK appears nowhere else in the Makefile.
	src, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, tlsGodebugMakefileFindings(string(src))...)

	// 4. The linker override of the built-in GODEBUG.
	tlsGodebugWalk(t, root, []string{"Makefile", ".amadan", "scripts", "infra"}, func(rel string, src []byte) {
		for i, line := range strings.Split(string(src), "\n") {
			if strings.Contains(line, "runtime.godebugDefault") {
				out = append(out, fmt.Sprintf("%s:%d: names runtime.godebugDefault, which overrides a binary's built-in GODEBUG", rel, i+1))
			}
		}
	})

	// 5, files: any line naming GODEBUG under tlsGodebugConfigDirs, bar a
	// systemd unit's UnsetEnvironment= directive.
	tlsGodebugWalk(t, root, tlsGodebugConfigDirs, func(rel string, src []byte) {
		lines := strings.Split(string(src), "\n")
		unset := tlsGodebugUnsetDirectives(rel, lines)
		for i, line := range lines {
			if strings.Contains(line, "GODEBUG") && !unset[i] {
				out = append(out, fmt.Sprintf("%s:%d: names GODEBUG; no unit, infra or CI file may set it (a unit's UnsetEnvironment= excepted)", rel, i+1))
			}
		}
	})
	return out
}

func TestTLSGodebugDefaultsKept(t *testing.T) {
	root := tlsGuardRoot(t)
	mods := tlsGuardModules(t, root)

	start := time.Now()
	// The same listings TestTLSKeyExchangeStaysHybrid reads (cached).
	listings := tlsGuardList(t, root, tlsGuardPatterns(root, mods), nil)
	settings, mains := tlsGodebugDefaults(listings, mods[0].path)
	t.Logf("go list DefaultGODEBUG: %d shipped targets in %v", len(mains), time.Since(start).Round(time.Millisecond))
	targets := sourceguardtest.ShippedTargets(t, root)
	if len(mains) != len(targets) {
		t.Errorf("go list named main packages on %d targets, want all %d: %v", len(mains), len(targets), mains)
	}
	for _, target := range targets {
		name := target[0] + "/" + target[1]
		if !slices.Contains(mains[name], mods[0].path) {
			t.Errorf("go list on %s did not list the root main package %s (got %v)", name, mods[0].path, mains[name])
		}
		t.Logf("%s: %d main package(s)", name, len(mains[name]))
	}
	for _, s := range settings {
		t.Errorf("%s: DefaultGODEBUG sets %s (on %s). %s", s.pkg, s.setting, strings.Join(s.targets, ", "), tlsGodebugAdvice)
	}

	start = time.Now()
	lits, scanned := tlsGodebugLiterals(t, mods, nil, listings)
	t.Logf("string literals: %d non-test Go file(s) scanned in %v", scanned, time.Since(start).Round(time.Millisecond))
	if scanned == 0 {
		t.Error("the literal scan read no Go files")
	}
	for _, l := range lits {
		rel, _ := filepath.Rel(root, l.file)
		t.Errorf("%s:%d: string literal %q sets a TLS GODEBUG. %s", filepath.ToSlash(rel), l.line, l.value, tlsGodebugAdvice)
	}

	for _, f := range tlsGodebugRepoFindings(t, root) {
		t.Errorf("%s. %s", f, tlsGodebugAdvice)
	}
}

func TestTLSGodebugGuardCatches(t *testing.T) {
	root := tlsGuardRoot(t)
	mods := tlsGuardModules(t, root)
	rootPkg := mods[0].path
	var all []string
	for _, target := range sourceguardtest.ShippedTargets(t, root) {
		all = append(all, target[0]+"/"+target[1])
	}
	darwin := []string{"darwin/amd64", "darwin/arm64"}

	for _, tc := range []struct {
		name     string
		settings []string // the root package's weakening settings, name=value
		targets  []string // the targets they are found on
		literals []string // the overlay files check 5 must name; such a fixture proves check 5 only, so DefaultGODEBUG is not checked
		gomod    bool     // the fixture is lines appended to go.mod
	}{
		{name: "default123", settings: []string{"tlsmlkem=0", "tlssecpmlkem=0"}, targets: all},
		{name: "default125", settings: []string{"tlssecpmlkem=0"}, targets: all},
		{name: "tlsmlkem0", settings: []string{"tlsmlkem=0"}, targets: all},
		{name: "darwinonly", settings: []string{"tlsmlkem=0", "tlssecpmlkem=0"}, targets: darwin},
		{name: "literalkex", literals: []string{"literalkex.go"}},
		{name: "literalauth", literals: []string{"literalauth.go"}},
		// Astra branch R1 P2 #4: names spelled with escapes, which only the
		// decoded value shows.
		{name: "literalescaped", literals: []string{"hex.go", "octal.go", "unicode.go"}},
		// go list -overlay takes a go.mod (checked on go1.26.12), so the
		// godebug line is laid over the real go.mod rather than copied into
		// a module of its own. It reaches every main package.
		{name: "gomod", settings: []string{"tlsmlkem=0"}, targets: all, gomod: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(root, "internal", "edge", "testdata", "tlsguard", "godebug", tc.name)
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			overlay := map[string][]byte{}
			for _, e := range entries {
				src, err := os.ReadFile(filepath.Join(dir, e.Name()))
				if err != nil {
					t.Fatal(err)
				}
				if tc.gomod {
					gomod, err := os.ReadFile(filepath.Join(root, "go.mod"))
					if err != nil {
						t.Fatal(err)
					}
					overlay[filepath.Join(root, "go.mod")] = append(append(gomod, '\n'), src...)
					continue
				}
				overlay[filepath.Join(root, "zz_tlsgodebug_"+tc.name+"_"+e.Name())] = src
			}

			// A literal fixture lies in the root package's directory, which
			// the walk reads anyway, so it reuses the real tree's listings
			// (cached); only DefaultGODEBUG needs the overlay's own.
			listings := tlsGuardList(t, root, tlsGuardPatterns(root, mods), nil)
			if len(tc.literals) == 0 {
				listings = tlsGuardList(t, root, tlsGuardPatterns(root, mods), overlay)
			}
			lits, _ := tlsGodebugLiterals(t, mods, overlay, listings)
			var gotFiles []string
			for _, l := range lits {
				t.Logf("literal: %s:%d %q", l.file, l.line, l.value)
				gotFiles = append(gotFiles, l.file)
			}
			var wantFiles []string
			for _, l := range tc.literals {
				wantFiles = append(wantFiles, filepath.Join(root, "zz_tlsgodebug_"+tc.name+"_"+l))
			}
			if !slices.Equal(gotFiles, wantFiles) {
				t.Errorf("the literal scan named %v, want %v", gotFiles, wantFiles)
			}
			if len(tc.literals) > 0 {
				return
			}

			settings, mains := tlsGodebugDefaults(listings, rootPkg)
			// Which main packages, on which targets, must carry tc.settings:
			// the root package for a file laid in it; every main package, on
			// each target that lists it, for go.mod, which reaches them all.
			want := map[string][]string{}
			if tc.settings != nil {
				want[rootPkg] = tc.targets
			}
			if tc.gomod {
				want = map[string][]string{}
				for _, target := range all {
					for _, pkg := range mains[target] {
						want[pkg] = append(want[pkg], target)
					}
				}
				if len(want) < 2 {
					t.Fatalf("go list named %d main package(s) (%v); want the root package and more", len(want), mains)
				}
			}
			got := map[string][]string{}
			for _, s := range settings {
				got[s.pkg] = append(got[s.pkg], s.setting)
				if _, ok := want[s.pkg]; !ok {
					t.Errorf("%s: DefaultGODEBUG sets %s on %v; want it untouched", s.pkg, s.setting, s.targets)
					continue
				}
				if !slices.Equal(s.targets, want[s.pkg]) {
					t.Errorf("%s: %s was found on %v, want %v", s.pkg, s.setting, s.targets, want[s.pkg])
				}
			}
			t.Logf("%d main package(s) carry a weakening setting: %v", len(got), got[rootPkg])
			for pkg := range want {
				if !slices.Equal(got[pkg], tc.settings) {
					t.Errorf("DefaultGODEBUG of %s set %v, want %v", pkg, got[pkg], tc.settings)
				}
			}

		})
	}

	// Checks 2 to 4 and the file half of 5 read the tree, not go list, so
	// they run on a small tree of their own.
	t.Run("repofiles", func(t *testing.T) {
		dir := t.TempDir()
		write := func(rel, src string) {
			path := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		clean := map[string]string{
			"Makefile": "build build-console: export GOOS := $(GOOS)\n\n" +
				"build:\n\tCGO_ENABLED=0 GOWORK=off go build -o carlos .\n\n" +
				"build-console: build\n\t@test -n x\n\t@CGO_ENABLED=0 GOWORK=off go build -o console ./cmd/console\n\n" +
				"# A comment between the rule and its recipe.\n" +
				"media-image-binary: override export GOOS := linux\n" +
				"media-image-binary:\n\n\tCGO_ENABLED=0 GOWORK=off go build -o m ./cmd/carlos-media\n\n" +
				"test:\n\tgo test ./...\n",
			"internal/host/units/demo.service": "[Service]\nUnsetEnvironment=LD_PRELOAD GOEXPERIMENT GODEBUG GOTOOLDIR\nEnvironment=GOTOOLCHAIN=local\n",
			// A drop-in is a unit file too.
			"internal/host/units/demo.service.d/env.conf": "[Service]\n  UnsetEnvironment=GODEBUG\n",
			"infra/main.tf":        "# nothing here\n",
			".amadan/checks/cross": "GOOS=darwin GOARCH=arm64 go build ./...\n",
			"scripts/x.sh":         "echo ok\n",
			// A key that merely mentions a setting is not GODEBUG.
			"infra/clean.yaml": "env:\n  NOTE: tlsauth=no256ecc is not set here\n",
		}
		for rel, src := range clean {
			write(rel, src)
		}
		if got := tlsGodebugRepoFindings(t, dir); len(got) != 0 {
			t.Fatalf("a clean tree was refused: %v", got)
		}

		write("go.work", "go 1.26.0\n")
		write("Makefile", "export GOWORK := auto\n\n"+ // 1
			// build: the prefix line continues the line before, so it is
			// that command's arguments.
			"build:\n\techo \\\n\tCGO_ENABLED=0 GOWORK=off go build -o carlos .\n\n"+ // 3-5
			// build-console: a second GOWORK after GOWORK=off wins in the
			// shell (Astra branch R2 P2 #2).
			"build-console:\n\tCGO_ENABLED=0 GOWORK=off GOWORK=auto go build -o console ./cmd/console\n\n"+ // 7-8
			// media-image-binary: no line starts with the exact prefix,
			// and one that does names GOWORK twice.
			"media-image-binary:\n\tGOWORK=off CGO_ENABLED=0 go build -o m ./cmd/carlos-media\n"+ // 10-11
			"\tCGO_ENABLED=0 GOWORK=off go build -o m . && GOWORK=auto go build -o n .\n\n"+ // 12
			"release:\n\tgo build -ldflags \"-X=runtime.godebugDefault=tlsmlkem=0\" .\n"+ // 14-15
			// Astra branch R1 P2 #4: GOWORK=off on another command, in a
			// comment, and the exact prefix outside a release recipe.
			"split:\n\tGOWORK=off true; go build -o s .\n"+ // 16-17
			"commented:\n\tgo build -o c . # GOWORK=off\n"+ // 18-19
			"other:\n\tCGO_ENABLED=0 GOWORK=off go build -o o .\n") // 20-21
		write("scripts/r.sh", "go build -ldflags '-X runtime.godebugDefault=x' .\n")
		write("internal/host/units/edge.service", "[Service]\nEnvironment=\"GODEBUG=x509sha1=1,tlsauth=no256ecc\"\n")
		write("infra/env.yaml", "env:\n  GODEBUG: tlsmlkem=0\n")
		write(".amadan/env", "export GODEBUG=tlskex=classic\n")
		// Astra branch R2 P2 #2: a setting name split by a backslash
		// continuation, which the shell joins into tlsmlkem=0.
		write("internal/host/units/split.service", "[Service]\nEnvironment=GODEBUG=tlsml\\\nkem=0\n")
		// Assignments whose values name no TLS setting at all.
		write("internal/host/units/plain.service", "[Service]\nEnvironment=GODEBUG=http2debug=1\n")
		write("infra/plain.tf", "env = {\n  \"GODEBUG\" = \"http2debug=1\"\n}\n")
		write(".amadan/task.json", "[{\"name\": \"GODEBUG\", \"value\": \"x509sha1=1\"}]\n")
		write("infra/fold.yaml", "env:\n  GODEBUG: >-\n    x509sha1=1,\n    tlsmlkem=0\n")
		// Astra branch R3 P2 #3: UnsetEnvironment= is a systemd directive
		// only in a unit file. In a shell script it is an assignment, and
		// this line prints http2debug=1. Nor does a unit extension count
		// outside internal/host/units, or a non-unit file inside it.
		write(".amadan/build.sh", "#!/bin/sh\nUnsetEnvironment= GODEBUG=http2debug=1 printenv GODEBUG\n")
		write("infra/box.service", "[Service]\nUnsetEnvironment= GODEBUG=http2debug=1\n")
		write("internal/host/units/run.sh", "UnsetEnvironment= GODEBUG=http2debug=1 true\n")
		write("internal/host/units/notdropin/env.conf", "UnsetEnvironment= GODEBUG=http2debug=1\n")
		// In a unit, a line continuing the one before is part of that
		// directive: here Environment= sets GODEBUG.
		write("internal/host/units/cont.service", "[Service]\nEnvironment=A=1 \\\nUnsetEnvironment= GODEBUG=tlsmlkem=0\n")
		// Astra branch R4 P2 #2: systemd skips comment lines inside a
		// continuation (systemd.syntax(7)), so these are still part of
		// the Environment= directive.
		write("internal/host/units/hash.service", "[Service]\nEnvironment=A=1 \\\n# Additional environment settings\nUnsetEnvironment= GODEBUG=tlsmlkem=0\n")
		write("internal/host/units/semi.service", "[Service]\nEnvironment=A=1 \\\n; one\n  ; two\nUnsetEnvironment= GODEBUG=tlsmlkem=0\n")
		// Astra branch R4 P2 #3: a *.d directory that is not <unit>.d.
		write("internal/host/units/scripts.d/build.conf", "UnsetEnvironment= GODEBUG=http2debug=1 printenv GODEBUG\n")
		got := tlsGodebugRepoFindings(t, dir)
		for _, f := range got {
			t.Logf("refused: %s", f)
		}
		want := []string{
			"go.work: ",
			"Makefile:1 (not a recipe): names GOWORK",
			"Makefile:5 (build): names GOWORK",
			"Makefile:8 (build-console): names GOWORK",
			"Makefile:11 (media-image-binary): names GOWORK",
			"Makefile:12 (media-image-binary): names GOWORK",
			"Makefile:17 (split): names GOWORK",
			"Makefile:19 (commented): names GOWORK",
			"Makefile:21 (other): names GOWORK",
			// Astra branch R3 P2 #2: go build outside the exact prefix.
			// Counted on the logical line, which starts at line 4's echo.
			"Makefile:4 (build): runs go build 1 time(s)",
			"Makefile:8 (build-console): runs go build 1 time(s)",
			"Makefile:11 (media-image-binary): runs go build 1 time(s)",
			"Makefile:12 (media-image-binary): runs go build 2 time(s)",
			"Makefile:15 (release): runs go build 1 time(s)",
			"Makefile:17 (split): runs go build 1 time(s)",
			"Makefile:19 (commented): runs go build 1 time(s)",
			"Makefile:21 (other): runs go build 1 time(s)",
			"Makefile: recipe build has no line starting",
			"Makefile: recipe build-console has no line starting",
			"Makefile: recipe media-image-binary has no line starting",
			"Makefile:15: names runtime.godebugDefault",
			"scripts/r.sh:1: names runtime.godebugDefault",
			"internal/host/units/edge.service:2: names GODEBUG",
			"infra/env.yaml:2: names GODEBUG",
			".amadan/env:1: names GODEBUG",
			"internal/host/units/split.service:2: names GODEBUG",
			"internal/host/units/plain.service:2: names GODEBUG",
			"infra/plain.tf:2: names GODEBUG",
			".amadan/task.json:1: names GODEBUG",
			"infra/fold.yaml:2: names GODEBUG",
			".amadan/build.sh:2: names GODEBUG",
			"infra/box.service:2: names GODEBUG",
			"internal/host/units/run.sh:1: names GODEBUG",
			"internal/host/units/notdropin/env.conf:1: names GODEBUG",
			"internal/host/units/cont.service:3: names GODEBUG",
			"internal/host/units/hash.service:4: names GODEBUG",
			"internal/host/units/semi.service:5: names GODEBUG",
			"internal/host/units/scripts.d/build.conf:1: names GODEBUG",
		}
		if len(got) != len(want) {
			t.Errorf("refused %d, want %d", len(got), len(want))
		}
		for _, w := range want {
			if !slices.ContainsFunc(got, func(g string) bool { return strings.HasPrefix(g, w) }) {
				t.Errorf("no refusal starts with %q", w)
			}
		}
	})
	// Astra branch R3 P2 #2: with every release recipe holding its prefix
	// line, any further go build in the Makefile is refused, a second one on
	// a prefix line included. Nothing else is refused.
	t.Run("makefile-go-build", func(t *testing.T) {
		base := func(build string) string {
			return "build:\n" + build +
				"build-console:\n\tCGO_ENABLED=0 GOWORK=off go build -o console ./cmd/console\n\n" +
				"media-image-binary:\n\tCGO_ENABLED=0 GOWORK=off go build -o m ./cmd/carlos-media\n\n" +
				"test:\n\tgo test ./...\n"
		}
		if got := tlsGodebugMakefileFindings(base("\tCGO_ENABLED=0 GOWORK=off go build -o carlos .\n\n")); len(got) != 0 {
			t.Fatalf("a clean Makefile was refused: %v", got)
		}
		for _, tc := range []struct {
			name, build, want string
		}{
			{"second line", "\tCGO_ENABLED=0 GOWORK=off go build -o a .\n\tgo build -o b .\n\n", "Makefile:3 (build): runs go build 1 time(s)"},
			{"second on the prefix line", "\tCGO_ENABLED=0 GOWORK=off go build -o a . && go build -o b .\n\n", "Makefile:2 (build): runs go build 1 time(s)"},
			{"spaced", "\tCGO_ENABLED=0 GOWORK=off go build -o a .\n\t@go \t build -o b .\n\n", "Makefile:3 (build): runs go build 1 time(s)"},
			{"comment", "\tCGO_ENABLED=0 GOWORK=off go build -o a .\n\n# then go build -o b .\n", "Makefile:4 (build): runs go build 1 time(s)"},
			// Astra branch R4 P2 #1: the shell joins the continuation into
			// go build -o carlos .
			{"continued", "\tCGO_ENABLED=0 GOWORK=off go build -o helper .\n\tgo \\\n\t\tbuild -o carlos .\n\n", "Makefile:3 (build): runs go build 1 time(s)"},
		} {
			got := tlsGodebugMakefileFindings(base(tc.build))
			if len(got) != 1 || !strings.HasPrefix(got[0], tc.want) {
				t.Errorf("%s: refused %q, want exactly one refusal starting %q", tc.name, got, tc.want)
			}
		}
	})
}
