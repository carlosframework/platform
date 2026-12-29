package console

// The copy_since path inventory (member backups slice 2b, Task 3; spec §3,
// B-1, R1-6). provision.CopySince derives when an instance's current copy began from
// its record: LastMove.At, and an identity (Account, App, Host, Region,
// CreatedAt) that changes whenever a new copy starts elsewhere. That holds
// only while every way of changing those fields is one provision.CopySince already
// covers. TestCopySincePathInventory pins every place in the module's
// production code that can: a write of one of those fields, a Record
// literal, a whole-record assignment and a call of a record-writing entry
// point. A new one fails with its position until its author classifies it,
// and extends provision.CopySince if it starts a new copy.

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/sourceguardtest"
)

const (
	copyModule    = "github.com/carlosframework/platform"
	copyProvision = copyModule + "/internal/provision"
)

// copyFields are the Record fields provision.CopySince and the identity read: a
// write of any of them can start a new copy.
var copyFields = map[string]bool{
	"LastMove": true, "RegionChangedAt": true, "Region": true, "CreatedAt": true,
	"Account": true, "App": true, "Host": true,
}

// copyWriters are the record-writing entry points.
var copyWriters = map[string]bool{
	"WriteRecord": true, "UpdateRecord": true, "CreateRecord": true, "CreateRecordReplica": true,
}

// copySite is one place that can change a record's copy fields.
type copySite struct {
	Kind string // field, literal, whole or write
	Func string // the enclosing function, module prefix trimmed, or "package level"
	Pos  token.Position
}

// scanCopyPaths counts the sites: kind -> enclosing function -> count.
func scanCopyPaths(pkgs []*packages.Package) map[string]map[string]int {
	out := map[string]map[string]int{}
	for _, s := range scanCopySites(pkgs) {
		if out[s.Kind] == nil {
			out[s.Kind] = map[string]int{}
		}
		out[s.Kind][s.Func]++
	}
	return out
}

func scanCopySites(pkgs []*packages.Package) []copySite {
	var sites []copySite
	for _, pkg := range pkgs {
		info := pkg.TypesInfo
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				enclosing := "package level"
				if fn, ok := decl.(*ast.FuncDecl); ok {
					if obj, ok := info.Defs[fn.Name].(*types.Func); ok {
						enclosing = strings.ReplaceAll(obj.FullName(), copyModule+"/", "")
					}
				}
				add := func(kind string, at token.Pos) {
					sites = append(sites, copySite{Kind: kind, Func: enclosing, Pos: pkg.Fset.Position(at)})
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.AssignStmt:
						// = and := alike: rec := existing copies a whole
						// record as surely as rec = existing does.
						for _, lhs := range n.Lhs {
							if id, ok := lhs.(*ast.Ident); ok && id.Name == "_" {
								continue // assigns nothing
							}
							if isProvisionRecord(info.TypeOf(lhs)) {
								add("whole", lhs.Pos())
							} else if writesCopyField(info, lhs) {
								add("field", lhs.Pos())
							}
						}
					case *ast.ValueSpec:
						// var rec provision.Record = existing; a var with
						// no value assigns nothing.
						if len(n.Values) > 0 {
							for _, name := range n.Names {
								if isProvisionRecord(info.TypeOf(name)) {
									add("whole", name.Pos())
								}
							}
						}
					case *ast.CompositeLit:
						if isProvisionRecord(info.TypeOf(n)) {
							add("literal", n.Pos())
						}
					case *ast.Ident:
						if fn, ok := info.Uses[n].(*types.Func); ok && fn.Pkg() != nil &&
							fn.Pkg().Path() == copyProvision && copyWriters[fn.Name()] &&
							fn.Type().(*types.Signature).Recv() == nil {
							add("write", n.Pos())
						}
					}
					return true
				})
			}
		}
	}
	return sites
}

// isProvisionRecord reports whether t is provision.Record (not a pointer).
func isProvisionRecord(t types.Type) bool {
	if t == nil {
		return false
	}
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Name() == "Record" && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == copyProvision
}

// writesCopyField reports whether an assignment's left side writes one of
// copyFields of a provision.Record, directly (rec.Region, p.Region through
// a pointer or an embedding) or below it (rec.LastMove.At).
func writesCopyField(info *types.Info, lhs ast.Expr) bool {
	for e := lhs; e != nil; {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.SelectorExpr:
			if sel := info.Selections[x]; sel != nil && sel.Kind() == types.FieldVal &&
				copyFields[sel.Obj().Name()] && isProvisionRecord(fieldOwner(sel)) {
				return true
			}
			e = x.X
		default:
			return false
		}
	}
	return false
}

// fieldOwner is the struct type that declares a selected field, following
// embedded fields from the receiver.
func fieldOwner(sel *types.Selection) types.Type {
	t := sel.Recv()
	idx := sel.Index()
	for _, i := range idx[:len(idx)-1] {
		st, ok := derefType(t).Underlying().(*types.Struct)
		if !ok {
			return nil
		}
		t = st.Field(i).Type()
	}
	return derefType(t)
}

func derefType(t types.Type) types.Type {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

func copyLoadConfig(root string, overlay map[string][]byte) *packages.Config {
	return &packages.Config{Dir: root, Env: sourceguardtest.Env(), Overlay: overlay,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
}

// TestScanCopyPathsFindsEveryForm (R1-6): a package that exists only in an
// overlay holds one site of each form; each is reported exactly once.
func TestScanCopyPathsFindsEveryForm(t *testing.T) {
	root := sgRoot(t)
	dir := filepath.Join(root, "internal", "console", "zzcopypathsfixture")
	fixture := filepath.Join(dir, "fixture.go")
	unkeyed, imports := unkeyedRecordLiteral(t)
	src := `package zzcopypathsfixture

import (
	"context"
	"time"

	p "github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
` + imports + `)

func FieldWrite(rec *p.Record) { rec.Region = "ie" }

func TupleWrite(rec p.Record) (p.Record, int) {
	var n int
	rec.CreatedAt, n = time.Now(), 1
	return rec, n
}

func NestedWrite(rec *p.Record) { rec.LastMove.At = time.Now() }

func KeyedLiteral() p.Record { return p.Record{Host: "a.example.com"} }

func UnkeyedLiteral() p.Record { return ` + unkeyed + ` }

func PointerLiteral() *p.Record { return &p.Record{} }

func ElidedLiteral() []p.Record { return []p.Record{{}} }

func WholeThroughPointer(dst *p.Record, src p.Record) { *dst = src }

func Write(ctx context.Context, s release.Store) error {
	_, _, err := p.WriteRecord(ctx, s, "k", nil, nil, "")
	return err
}

func PromotedWrite(rep *p.ReplicaRecord) { rep.Host = "b.example.com" }

type notRecord struct{ Host string }

func ShortDefine(src p.Record) string {
	rec := src
	return rec.Host
}

func VarDefine(src *p.Record) string {
	var rec p.Record = *src
	return rec.Host
}

func DefineLiteral() p.Record {
	fresh := p.Record{}
	return fresh
}

func NotASite(rec *p.Record, other notRecord, recs []p.Record, byHost map[string]p.Record) string {
	rec.Slug = "x"
	var empty p.Record
	_ = empty
	if _, ok := byHost["h"]; ok {
		_ = *rec
	}
	other.Host = "y"
	for _, r := range recs {
		_ = r
	}
	return rec.Host + other.Host
}
`
	pkgs, err := packages.Load(copyLoadConfig(root, map[string][]byte{fixture: []byte(src)}), dir)
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		t.Fatal("loading the overlay fixture failed")
	}
	const pkg = "internal/console/zzcopypathsfixture."
	want := map[string]map[string]int{
		"field": {pkg + "FieldWrite": 1, pkg + "TupleWrite": 1, pkg + "NestedWrite": 1, pkg + "PromotedWrite": 1},
		"literal": {pkg + "KeyedLiteral": 1, pkg + "UnkeyedLiteral": 1, pkg + "PointerLiteral": 1,
			pkg + "ElidedLiteral": 1, pkg + "DefineLiteral": 1},
		"whole": {pkg + "WholeThroughPointer": 1, pkg + "ShortDefine": 1, pkg + "VarDefine": 1, pkg + "DefineLiteral": 1},
		"write": {pkg + "Write": 1},
	}
	if got := scanCopyPaths(pkgs); !reflect.DeepEqual(got, want) {
		t.Fatalf("scanCopyPaths =\n%v\nwant\n%v", got, want)
	}
	for _, s := range scanCopySites(pkgs) {
		if s.Pos.Filename != fixture {
			t.Errorf("site outside the fixture: %+v", s)
		}
	}
}

// unkeyedRecordLiteral is a provision.Record literal with every field's
// zero value in order, and the imports it needs: an unkeyed literal must
// name every field, so it is built from the type as it stands.
func unkeyedRecordLiteral(t *testing.T) (string, string) {
	t.Helper()
	aliases := map[string]string{}
	var typeExpr func(rt reflect.Type) string
	typeExpr = func(rt reflect.Type) string {
		if rt.Name() != "" {
			if rt.PkgPath() == "" {
				return rt.Name()
			}
			a, ok := aliases[rt.PkgPath()]
			if !ok {
				a = fmt.Sprintf("i%d", len(aliases))
				aliases[rt.PkgPath()] = a
			}
			return a + "." + rt.Name()
		}
		switch rt.Kind() {
		case reflect.Pointer:
			return "*" + typeExpr(rt.Elem())
		case reflect.Slice:
			return "[]" + typeExpr(rt.Elem())
		case reflect.Map:
			return "map[" + typeExpr(rt.Key()) + "]" + typeExpr(rt.Elem())
		}
		t.Fatalf("unkeyedRecordLiteral: no expression for %s", rt)
		return ""
	}
	rt := reflect.TypeFor[provision.Record]()
	vals := make([]string, rt.NumField())
	for i := range vals {
		vals[i] = "*new(" + typeExpr(rt.Field(i).Type) + ")"
	}
	paths := make([]string, 0, len(aliases))
	for path := range aliases {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	var imports strings.Builder
	for _, path := range paths {
		fmt.Fprintf(&imports, "\t%s %q\n", aliases[path], path)
	}
	return "p.Record{" + strings.Join(vals, ", ") + "}", imports.String()
}

// TestCopySincePathInventory pins every production site that can change a
// record's copy fields, each with why provision.CopySince needs no new source for it.
func TestCopySincePathInventory(t *testing.T) {
	root := sgRoot(t)
	pkgs, err := packages.Load(copyLoadConfig(root, nil), "./...")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		t.Fatal("loading the module failed")
	}
	sites := scanCopySites(pkgs)
	got := scanCopyPaths(pkgs)
	for kind, funcs := range got {
		for fn, n := range funcs {
			if want := copyInventory[kind][fn]; n != want {
				var at []string
				for _, s := range sites {
					if s.Kind == kind && s.Func == fn {
						at = append(at, s.Pos.String())
					}
				}
				t.Errorf("%s site(s) in %s: %d, pinned %d, at\n\t%s\n"+
					"Classify each: a move close writing LastMove, a move flip of Region, a create giving a new CreatedAt, "+
					"or not a copy change. If it starts a new copy that none of those covers, extend provision.CopySince "+
					"(copysince.go) first, then pin it here with why.",
					kind, fn, n, want, strings.Join(at, "\n\t"))
			}
		}
	}
	for kind, funcs := range copyInventory {
		for fn, want := range funcs {
			if got[kind][fn] == 0 && want != 0 {
				t.Errorf("pinned %s site(s) in %s (%d) no longer found; remove the entry", kind, fn, want)
			}
		}
	}
}

// copyInventory is every production site, by kind and enclosing function,
// each with why provision.CopySince needs no new source for it. The five reasons:
//
//   - close: a move close, which writes LastMove.At (provision.CopySince).
//   - re-home: a Region change outside a guarded move, which writes
//     RegionChangedAt (provision.CopySince) in the same write.
//   - flip: a Region change while Move is set; the record shows no
//     verdict until the close, which writes LastMove.At.
//   - create: a new record with a new CreatedAt, so a new incarnation.
//   - none: not a copy change (a read, an in-memory copy of a record as
//     read or written, a probe, a zero value on an error return, or a
//     write whose body keeps the copy fields as read).
//
// Not counted: range variables and blank identifiers, which bind a record
// as read and write nothing back; a field written on one is a field site.
var copyInventory = map[string]map[string]int{
	"field": {
		"internal/provision.MoveClose":                1, // close: done
		"internal/provision.MoveRolledBackClose":      1, // close: rolled_back
		"internal/provision.MoveRevertClose":          1, // close: rolled_back
		"internal/provision.MoveGuardedAbortComplete": 1, // close: aborted
		"internal/provision.OfflineFinish":            1, // close: the offline move's outcome
		"internal/provision.MoveFlip":                 1, // flip: Region to the target, Move stays (landing)
		"internal/provision.MoveRollBack":             1, // flip: Region back to the source, Move stays (rolling back)
		"internal/provision.OfflineFlip":              1, // flip: Region to the target, Move stays (offline landing)
		"internal/provision.OfflineAbort":             1, // flip: Region back to the source, Move stays (reverting)
		// re-home: the legacy move's cut (a move with no id, legacyMoveRound)
		// flips Region, clears Move and stamps RegionChangedAt in one write
		// (Region and RegionChangedAt: 2).
		"internal/provision.MoveComplete": 2,
		// re-home: carlos apps place (console fleets.go) changes Region and
		// stamps RegionChangedAt, only when the region differs (2).
		"internal/provision.SetRecordRegion": 2,
		"internal/hostops.PrepareInstance":   1, // create: the claim path stamps CreatedAt on a new record
		// none: a reply's own copy of the record, whose LastMove loses what is
		// an operator's to read. At stays, and nothing is written.
		"internal/console.recordForAccount": 1,
		// create: buildClaim clears CreatedAt for PrepareInstance and copies
		// back the CreatedAt it stamped.
		"(*internal/console.Server).handleAPIInstanceCreate": 2,
		// none: judgediff (the test-only differential harness, S3 polling
		// part 4; no production file imports it,
		// TestJudgediffNotImportedByProduction) sets Host on a fixture
		// record to write a wrong-path body into a fresh test store.
		"internal/provision/judgediff.Materialize": 1,
	},
	"literal": {
		// create: the new record (2241); none: probes and reservations (7),
		// one of them D1's kind and addresses probe for fleetCreateApplies
		// before C39 (2200).
		"(*internal/console.Server).handleAPIInstanceCreate": 8,
		"(*internal/console.Server).attachDomainAs":          2, // create: a static record (270); none: a reservation probe (143)
		"(*internal/console.Server).attachFirstRouteLocked":  1, // create: a static record
		"(*internal/console.Server).attachClaimFirstRoute":   1, // create: a static record, CreatedAt from PrepareInstance
		"(*internal/console.Server).createDemoClaimSeed":     1, // create: CreatedAt now
		"(*internal/console.Server).placeDemoLocked":         1, // create: a fleet-placed demo record, never shown (replicaIntrinsic)
		"internal/provision.Replica":                         1, // create: a replica record, CreatedAt now
		"(*internal/console.Server).instanceBackups":         1, // none: a probe for the backups view
		"internal/console.retiredBody":                       7, // none: zero values on refusals
		"internal/provision.DecodeRecord":                    1, // none: the zero value on a decode error
		"internal/dbreads.CaptureIdentity":                   2, // none: zero values on error returns
		"internal/hostops.consoleMoveRecord":                 6, // none: zero values on error returns
		"(*internal/hostops.MoveRecoveryGrant).current":      6, // none: zero values on error returns
		"internal/provision.replicaRecordSnapshot":           1, // none: an in-memory snapshot of a record as read
		"internal/provision.RunAdmit":                        1, // none: a probe for RunKeyFor
		"internal/provision.TombstoneBody":                   1, // none: a probe of a kind, for DataKind
		"internal/moves.DeclaredLost":                        2, // none: probes for TransitionOf
		"(*internal/host.movesWorker).observeMove":           1, // none: the empty before of a logged transition
		"(*internal/host.movesWorker).flushLogFile":          1, // none: names the record a log line is about
		"(*internal/host.proofBindingSource).record":         1, // none: a named unit's in-memory proof record
		// none: a placeholder record (runtime only) to size a copies
		// request when the app has no live instance; never written.
		"(*internal/console.Server).copiesSizeRefusal": 1,
		// none: the default record (no host) the overlap rule (#892,
		// fleetsizeoverlap.go) sizes an app with no live instance at, for a
		// read-only check; never written.
		"internal/console.overlapLive": 1,
		// none: judgediff's fixture record (test-only harness, see field),
		// written only into a fresh test store.
		"(internal/provision/judgediff.RecordSpec).Record": 1,
		// none: the sign-in set's empty answers on a refusal, and its probe
		// record (only SignIn set) to check the column parses; never
		// written (#852).
		"(*internal/console.Server).signinSetCheck":  2,
		"(*internal/console.Server).signinOneRecord": 1,
	},
	"whole": {
		// none: markImport copies the proposed record for the retry fingerprint
		// and admission checks. It never writes the instance record.
		"(*internal/console.Server).markImport": 1,
		// none: judgediff's fixture records (test-only harness, see field):
		// the record a fixture spec builds, and its copy for a wrong-path
		// body, written only into a fresh test store.
		"(internal/provision/judgediff.RecordSpec).Record": 1,
		"internal/provision/judgediff.Materialize":         1,
		// create: the record a create writes, built here. In
		// handleAPIInstanceCreate also two probes of its shape (1967, 2026)
		// and the record as created, read back (2594, 2601).
		"(*internal/console.Server).handleAPIInstanceCreate": 5,
		"(*internal/console.Server).attachClaimFirstRoute":   1,
		"(*internal/console.Server).attachDomainAs":          1,
		"(*internal/console.Server).attachFirstRouteLocked":  1,
		"(*internal/console.Server).createDemoClaimSeed":     1,
		"(*internal/console.Server).placeDemoLocked":         1,
		"internal/provision.CreateRecordReplica":             1,
		"internal/provision.Replica":                         1,
		// none: the record as read or decoded from a body read (the zero
		// value on an error included), or as just written.
		// none: the stateless-replica deploy worker's in-memory queue, the
		// record as noted (Note) and as taken off the queue (Pass); it
		// writes no record.
		"(*internal/host.replicaDeployWorker).Note":            1,
		"(*internal/host.replicaDeployWorker).Pass":            1,
		"(*internal/console.ClaimPlacementCoordinator).Resume": 2,
		// none: the mailer_unarmed alert decodes a switched app's instance
		// records for their hosts (platform mail submission Task 6); it
		// writes nothing.
		"(*internal/console.engineReads).switchedRecordHosts": 1,
		// none: the serving judgement (ruled 2026-11-14) reads the two
		// records of an update-settings change it judges; it writes nothing.
		"(*internal/console.Server).judgeServing":          2,
		"(*internal/console.Server).migrationFinishLocked": 1,
		"(*internal/console.Server).movesRecovery":         1,
		"(*internal/console.Server).restoreProof":          1,
		// none: recovery decodes a retired record for its gate; no copy
		// identity is read or written.
		"(*internal/console.Server).restoredGate":                         1,
		"(*internal/dbreads.Agent).attempt":                               1,
		"(*internal/hostops.ControlWriter).ConsoleMove":                   2,
		"(*internal/hostops.MoveLogWriter).WriteMoveLog":                  1,
		"(*internal/hostops.MoveRecoveryGrant).Claim":                     1,
		"(*internal/hostops.MoveRecoveryGrant).Convert":                   1,
		"(*internal/hostops.MoveRecoveryGrant).Record":                    2,
		"(*internal/hostops.MoveRecoveryGrant).ResolveStart":              1,
		"(*internal/hostops.MoveRecoveryGrant).StampLostMoveTargetParked": 1,
		"(*internal/hostops.MoveRecoveryGrant).current":                   1,
		"(*internal/hostops.MoveRecoveryGrant).releaseFencedTarget":       2,
		"(*internal/hostops.lossScopedStore).record":                      1,
		"(*internal/hostops.moveLossOwner).FinishLoss":                    1,
		"(*internal/hostops.moveLossOwner).InspectLoss":                   1,
		"(*internal/hostops.moveLossOwner).PrepareLoss":                   1,
		"internal/console.retiredBody":                                    1,
		"internal/dbreads.ConfirmIdentity":                                1,
		"internal/hostops.consoleMoveRecord":                              1,
		"internal/hostops.decideMoveStart":                                1,
		"internal/hostops.lossIntentAt":                                   1,
		"internal/provision.DecodeRecord":                                 1,
		"internal/provision.ListRecordsStrict":                            1,
		"internal/provision.claimRawUpdateRecord":                         2,
		"internal/provision.decodeRecordAt":                               1,
		"internal/provision.journalRecordByKey":                           1,
		"internal/provision.readAllRecords":                               1,
		"internal/provision.updateRecordSeeding":                          3,
		// none: an in-memory copy or map lookup of a record as read: a probe
		// a transition runs on before the real write, a snapshot, an index
		// entry or a view row. A field written on the copy is a field site
		// pinned above; whole records reach the bucket only through the
		// write entry points pinned below.
		"(*internal/console.Server).admitDBRead":                    1,
		"(*internal/console.Server).applyUpdates":                   2,
		"(*internal/console.Server).beginFileSeed":                  1,
		"(*internal/console.Server).beginFrom":                      1,
		"(*internal/console.Server).beginImport":                    1,
		"(*internal/console.Server).createRecordWithLifetimeLocked": 1,
		"(*internal/console.Server).handleAPIInstanceMoveRequest":   1,
		"(*internal/console.Server).handleAPIInstanceUpdate":        1,
		"(*internal/console.Server).migratePreLifetimeRecords":      2,
		"(*internal/console.Server).offlineBegin":                   1,
		"(*internal/console.Server).offlineStartAtRest":             1, // none: runs the start on a copy for its refusal; never written
		"(*internal/console.Server).placementsBindings":             3,
		"(*internal/console.Server).reconcileReplicaApp":            2,
		"(*internal/console.Server).maintenanceBackPlan":            2, // none: maintenance (#1900) looks its moves up by key (byKey); never written
		"(*internal/console.Server).settleMaintenanceOwed":          2, // none: the same, for its owed copies
		"(*internal/console.Server).requestInstall":                 1,
		"(*internal/console.Server).restoreHint":                    1,
		"(*internal/host.interactiveWorker).note":                   1,
		"(*internal/host.movesWorker).landingPass":                  1,
		"(*internal/host.movesWorker).offlineStageStep":             1,
		"(*internal/host.movesWorker).recoverSource":                1,
		"(*internal/host.movesWorker).revertSource":                 1,
		"(*internal/host.movesWorker).rollbackTarget":               1,
		"(*internal/host.movesWorker).runCut":                       1,
		"(*internal/host.replicaPlacementWorker).observe":           1,
		"(*internal/host.replicaPlacementWorker).run":               1,
		"(*internal/host.revertRun).probing":                        1,
		"(*internal/host.runsWorker).note":                          1,
		"(*internal/provision.LifetimeIndex).Merge":                 1,
		"(*internal/provision.LifetimeIndex).Replace":               1,
		"(*internal/provision.LifetimeIndex).ReplicaRecord":         1,
		"(*internal/provision.forwardPhase).run":                    1,
		"(internal/provision.forwardView).retirements":              1,
		"internal/console.abortTransition":                          1,
		"internal/console.decideMoveRecovery":                       1,
		"internal/console.targetFenceStep":                          1,
		"internal/host.observedMove":                                1,
		"internal/host.replicaRecordObservation":                    1,
		"internal/provision.Reconcile":                              2,
		"internal/provision.SeedPublishDemoClaim":                   1,
		"internal/provision.importRow":                              1,
		"internal/provision.journalRecord":                          1,
		"internal/provision.replicaRecordSnapshot":                  1,
		"internal/provision.scanInstanceRecords":                    6,
		// none: the label writer's copy of the record as read, returned
		// with ErrFleetBoxNotFirst to name the competing label (C34); it
		// writes FleetBox, FleetBoxAt and FleetBoxMoved, no copy field.
		"internal/provision.SetRecordFirstFleetBox": 1,
		// none: the sign-in set's reads of the app's one record (#852),
		// held in memory to judge it; the record is written only by the
		// touch and the converge, pinned under write.
		"(*internal/console.Server).signinSetCheck":  3,
		"(*internal/console.Server).signinSetReads":  1,
		"(*internal/console.Server).signinSetHold":   1,
		"(*internal/console.Server).signinOneRecord": 1,
		"(*internal/console.Server).signinSetOnce":   1,
	},

	"write": {
		// The entry points themselves.
		"internal/provision.CreateRecord":         1, // create
		"internal/provision.CreateRecordReplica":  1, // create
		"internal/provision.CreateSidecarRecord":  1, // create: a sidecar's record, never an instance's
		"internal/provision.claimRawUpdateRecord": 1, // none: UpdateRecord's body; Account, App, Host and CreatedAt are protected
		"internal/provision.updateRecordSeeding":  1, // none: writes a transition's result; the transitions' field writes are pinned above
		"internal/provision.SetDemoClaimHold":     1, // none: DemoClaim only
		// Creates.
		"(*internal/console.Server).createRecordMarkedLocked":  1, // create
		"(*internal/console.Server).attachDomainAs":            1, // create: a static record
		"(*internal/console.Server).allocRecordLocked":         1, // create: the allocation's body
		"(internal/hostops.Controller).Attempt":                2, // create: the claim path's prepared record
		"(internal/hostops.ProductionAuthority).RecordEffects": 1, // create: the claim path's prepared record
		// none: the claim runtime's store wrappers (lifecycle_record.go,
		// record_writes.go, move_loss_grant.go) admit only bodies the
		// creates and transitions here produce; Region changes only by the
		// move flip or the rollback, both with Move set.
		"internal/hostops.putSequencedRecord": 1,
		// Move transitions applied to the record as read; their field writes
		// are pinned above.
		"(*internal/hostops.ControlWriter).ConsoleMove":                   1,
		"(*internal/hostops.MoveRecoveryGrant).Record":                    1,
		"(*internal/hostops.MoveRecoveryGrant).Convert":                   1,
		"(*internal/hostops.MoveRecoveryGrant).releaseFencedTarget":       1,
		"(*internal/hostops.MoveRecoveryGrant).StampLostMoveTargetParked": 1,
		"(*internal/hostops.moveLossOwner).PrepareLoss":                   1,
		"(*internal/hostops.moveLossOwner).FinishLoss":                    1,
		"internal/hostops.decideMoveStart":                                1, // none: rewrites the body as read
		// Ordinary updates: one non-copy field changed on the record as read.
		"(*internal/console.Server).requestInstall":             1, // InstallRequest
		"(*internal/console.Server).applyUpdates":               1, // update policy
		"(*internal/console.Server).handleAPIInstanceChannel":   1, // Channel
		"(*internal/console.Server).executePendingRouteChannel": 1, // Channel
		"(*internal/console.Server).handleAPIInstanceUpdate":    1, // the update door's fields
		"(*internal/console.Server).handleAppRateLimit":         1, // RateLimit
		"(*internal/console.Server).handleAppGate":              1, // Gate
		// Lifetimes: raw-body rewrites that keep the copy fields.
		"(*internal/console.Server).fenceRecord":           1, // none: the exact bytes read
		"(*internal/console.Server).migrationMarkLocked":   1, // none: adds the migration marker
		"(*internal/console.Server).migrationFinishLocked": 1, // none: incarnation counter 1, marker dropped
		"(*internal/console.Server).retirementStepsLocked": 1, // none: the tombstone; a later restore is a create
		"(*internal/console.Server).signinTouchOnce":       2, // none: the sign-in touch's reset and stamp, the exact bytes read (#852)
		"(*internal/console.Server).convergeSigninOnce":    1, // none: gate and signin only, over the exact bytes read (#852)
		// none: an account migration copies a record verbatim into another
		// deployment's bucket, whose boxes hold no verdicts from this one.
		"github.com/carlosframework/platform.putMigrationObject": 1,
	},
}
