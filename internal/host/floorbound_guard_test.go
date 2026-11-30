package host

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/packages"
)

// TestOneFloorBoundPerFloor (Paul, 2026-11-30; reviews round 3): every
// root predecessor selector and judge reads the moves and seeds floors
// through the one bound (floorbound.go), never a source on its own, and
// every rootFloorJudge carries the bound constructor for its floor.
//
// It type-checks the package (golang.org/x/tools/go/packages), so a raw
// reader is the function or the rootMovesFloors method itself, not a name:
// another type's record or bound method is left alone. A use of a raw
// reader is allowed only inside an argument to a bound call, or in a
// function of the floor's own bookkeeping, each listed with its reason.
//
// What it cannot see: dataflow. A bookkeeping function that reads the
// projection (rootFloorPrevVerdict, rootFloorJudge.judge,
// RunSystemGuardArm) could compare a binary against p.Floor directly
// instead of the bound it also computes; nothing here follows a value from
// its read to its use. Those three are read by hand in review.
//
// The negative fixtures in testdata/floorguard are laid over the package
// for the check only; the test fails unless each is refused.

const floorGuardFixturePrefix = "zz_floorguard_fixture_"

var loadFloorGuardPackage = sync.OnceValues(func() (*packages.Package, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	fixtures, err := filepath.Glob(filepath.Join("testdata", "floorguard", "*.go"))
	if err != nil {
		return nil, err
	}
	overlay := map[string][]byte{}
	for _, f := range fixtures {
		src, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		overlay[filepath.Join(dir, floorGuardFixturePrefix+filepath.Base(f))] = src
	}
	cfg := &packages.Config{Dir: dir, Overlay: overlay,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		return nil, err
	}
	if len(pkgs) != 1 {
		return nil, fmt.Errorf("loaded %d packages, want this one", len(pkgs))
	}
	if len(pkgs[0].Errors) > 0 {
		return nil, fmt.Errorf("type errors: %v", pkgs[0].Errors)
	}
	return pkgs[0], nil
})

// floorRawFuncs and floorRawMethods (of rootMovesFloors) read one floor
// source on its own: /data's mirrors, root's retained copies, the census
// root protocol state and its legacy import.
var floorRawFuncs = []string{
	"readLocalFloor", "readLocalSeedsFloor",
	"readRootFloorCopy", "readRootSeedsCopy", "readRootCopyAt",
	"readRootProtocolBound", "readRootSeedsBound",
	"readRootFloorProjection", "readRootProtocolProjection",
	"readRootLegacyProtocolJSON", "rootProtocolLegacy", "rootFloorLegacy",
	"rootSeedsCensusBound",
}
var floorRawMethods = []string{"localBound", "selector", "projection", "bound", "record"}

// floorBoundFuncs are the one bound and the two wrappers every activation
// check reads it through; floorJudgeBounds are the judge's constructors.
var floorBoundFuncs = []string{"movesFloorBound", "seedsFloorBound", "readEffectiveMovesFloor", "readEffectiveSeedsFloor"}
var floorJudgeBounds = []string{"movesJudgeBound", "seedsJudgeBound"}

// floorBookkeeping may read a source on its own, each for the reason given.
// None of them decides on its own whether an executable runs.
var floorBookkeeping = map[string]string{
	"movesFloorBound":                         "the one bound",
	"seedsFloorBound":                         "the one bound",
	"rootFloorJudge.effective":                "the judge's one bound",
	"readRootFloorCopy":                       "a raw reader",
	"readRootSeedsCopy":                       "a raw reader",
	"readRootProtocolBound":                   "a raw reader",
	"readRootSeedsBound":                      "a raw reader",
	"readRootFloorProjection":                 "a raw reader",
	"readRootProtocolProjection":              "a raw reader",
	"rootProtocolLegacy":                      "a raw reader",
	"rootFloorLegacy":                         "the census's legacy import (capped by capLegacy)",
	"rootMovesFloors.localBound":              "a raw reader",
	"rootMovesFloors.projection":              "a raw reader",
	"rootMovesFloors.bound":                   "a raw reader",
	"rootMovesFloors.advertisement":           "the census's own advertisement record",
	"rootMovesFloors.refresh":                 "the census's own persisted state",
	"rootMovesFloors.reconstruct":             "the census's own persisted state",
	"rootMovesFloors.acceptHealthy":           "the census's own persisted state",
	"rootMovesFloors.persist":                 "the census's own persisted state",
	"rootMovesFloors.quarantine":              "the census's own persisted state",
	"rootMovesFloors.authorizeReconstruction": "the census's own persisted state",
	"refreshRootMovesFloor":                   "the census's own persisted state",
	"rootRefreshAndJudgeMovesPrev":            "the census refresh's legacy input; its judge carries the bound",
	"refreshRootSeedsFloor":                   "the census's own persisted seeds state",
	"acceptRootSeedsPublication":              "the census's own persisted seeds state",
	"systemApplier.acceptRootFloorHealthy":    "the census's own healthy observation",
	"syncLocalFloor":                          "/data's mirror, written from the published floor",
	"syncLocalFloorFrom":                      "/data's mirror, written from the published floor",
	"syncLocalSeedsFloor":                     "/data's seeds mirror, written from the published floor",
	"syncLocalSeedsFloorFrom":                 "/data's seeds mirror, written from the published floor",
	"armMovesFloorFromStore":                  "names /data's floor in a write error",
	"armSeedsFloorFromStore":                  "names /data's seeds floor in a write error",
	"seedsFloorArmed":                         "the adopt pass's cheap 'anything to judge?' test",
	"withMovesFields":                         "the edges file report (reports the bound)",
	"withSeedsFields":                         "the edges file report (reports the bound)",
	"withRootMovesFields":                     "the census edges report (validates the projection, reports the bound)",
	"withRootSeedsFields":                     "the census edges report (validates the projection, reports the bound)",
	"rootFloorPrevVerdict":                    "reads the projection for the verdict's identity; permits against the bound (dataflow: by hand)",
	"rootFloorJudge.judge":                    "reads the projection for the verdict's generation; judges against the bound (dataflow: by hand)",
	"RunSystemGuardArm":                       "validates the projection's identity; checks the image against the bound (dataflow: by hand)",
}

// floorSelectors decide whether an executable runs or carlos.prev may; each
// must use the one bound.
var floorSelectors = []string{
	"withRootFloorGuardCandidate", "rootFloorBootCandidate", "rootFloorPrevVerdict", "rootFloorJudge.judge",
	"rootSeedsAllowsBinary", "systemApplier.rootProtocolAllowsBinary", "judgeRootSeedsPrev",
	"judgePrevWith", "judgeSeedsPrev", "seedsActivationRefusal", "verifyRootMigrationFloors",
	"systemApplier.floorArmed", "systemApplier.seedsActivationRefusal",
	"systemApplier.guardRun", "systemApplier.activationRule", "systemApplier.activationGuard",
	"systemApplier.floorAllowsForward", "RunSystemGuardArm",
}

func floorGuardFuncName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	t := fd.Recv.List[0].Type
	if st, ok := t.(*ast.StarExpr); ok {
		t = st.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}

// floorGuardCheck returns, for each function of the files it is handed,
// the floor reads it makes outside the one bound, and the names of the
// functions that use the bound.
func floorGuardCheck(pkg *packages.Package, files []*ast.File) (problems map[string][]string, usesBound map[string]bool) {
	scope := pkg.Types.Scope()
	obj := func(name string) types.Object { return scope.Lookup(name) }
	raw := map[types.Object]string{}
	for _, n := range floorRawFuncs {
		raw[obj(n)] = n
	}
	floors := obj("rootMovesFloors").Type()
	for _, n := range floorRawMethods {
		m, _, _ := types.LookupFieldOrMethod(floors, true, pkg.Types, n)
		raw[m] = "rootMovesFloors." + n
	}
	bound := map[types.Object]bool{}
	for _, n := range floorBoundFuncs {
		bound[obj(n)] = true
	}
	eff, _, _ := types.LookupFieldOrMethod(obj("rootFloorJudge").Type(), true, pkg.Types, "effective")
	bound[eff] = true
	judgeBound := map[types.Object]bool{}
	for _, n := range floorJudgeBounds {
		judgeBound[obj(n)] = true
	}
	judgeType := obj("rootFloorJudge").Type()
	info := pkg.TypesInfo
	problems, usesBound = map[string][]string{}, map[string]bool{}
	for _, file := range files {
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fn := floorGuardFuncName(fd)
			type span struct{ from, to token.Pos }
			var inside []span
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var id *ast.Ident
				switch f := call.Fun.(type) {
				case *ast.Ident:
					id = f
				case *ast.SelectorExpr:
					id = f.Sel
				}
				if id != nil && bound[info.Uses[id]] {
					usesBound[fn] = true
					for _, a := range call.Args {
						inside = append(inside, span{a.Pos(), a.End()})
					}
				}
				return true
			})
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.Ident:
					name, isRaw := raw[info.Uses[x]]
					if !isRaw {
						return true
					}
					for _, s := range inside {
						if x.Pos() >= s.from && x.Pos() < s.to {
							return true
						}
					}
					if _, ok := floorBookkeeping[fn]; !ok {
						problems[fn] = append(problems[fn], pkg.Fset.Position(x.Pos()).String()+": reads "+name+" outside the one floor bound (floorbound.go)")
					}
				case *ast.CompositeLit:
					if tv, ok := info.Types[x]; !ok || !types.Identical(tv.Type, judgeType) {
						return true
					}
					ok := false
					for _, e := range x.Elts {
						kv, isKV := e.(*ast.KeyValueExpr)
						if !isKV {
							continue
						}
						if k, isID := kv.Key.(*ast.Ident); !isID || k.Name != "bound" {
							continue
						}
						if call, isCall := kv.Value.(*ast.CallExpr); isCall {
							if id, isID := call.Fun.(*ast.Ident); isID && judgeBound[info.Uses[id]] {
								ok = true
							}
						}
					}
					if !ok {
						problems[fn] = append(problems[fn], pkg.Fset.Position(x.Pos()).String()+": builds a rootFloorJudge without movesJudgeBound or seedsJudgeBound")
					}
				}
				return true
			})
		}
	}
	return problems, usesBound
}

func TestOneFloorBoundPerFloor(t *testing.T) {
	pkg, err := loadFloorGuardPackage()
	if err != nil {
		t.Fatal(err)
	}
	var real, fixtures []*ast.File
	for _, f := range pkg.Syntax {
		base := filepath.Base(pkg.Fset.Position(f.Package).Filename)
		switch {
		case strings.HasPrefix(base, floorGuardFixturePrefix):
			fixtures = append(fixtures, f)
		case !strings.HasSuffix(base, "_test.go"):
			real = append(real, f)
		}
	}
	problems, usesBound := floorGuardCheck(pkg, real)
	var out []string
	for fn, ps := range problems {
		for _, p := range ps {
			out = append(out, fn+": "+p)
		}
	}
	for _, s := range floorSelectors {
		if !usesBound[s] {
			out = append(out, s+" decides on a floor but never uses the one bound")
		}
	}
	sort.Strings(out)
	if len(out) > 0 {
		t.Errorf("%d floor reads outside the one bound:\n%s", len(out), strings.Join(out, "\n"))
	}

	// Every negative fixture is refused, by name.
	if len(fixtures) == 0 {
		t.Fatal("no negative fixtures loaded: the guard proves nothing")
	}
	fp, fuses := floorGuardCheck(pkg, fixtures)
	for _, fn := range []string{"floorFixtureBoundMethod", "floorFixtureRecord", "floorFixtureLegacyJSON", "floorFixtureNilBound", "floorFixtureNoBound", "floorFixtureSelectorWithoutBound"} {
		if len(fp[fn]) == 0 {
			t.Errorf("fixture %s was not refused", fn)
		}
	}
	if fuses["floorFixtureSelectorWithoutBound"] {
		t.Error("a fixture selector with no bound call was counted as using the bound")
	}
}
