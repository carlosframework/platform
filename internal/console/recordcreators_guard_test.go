package console

import (
	"go/ast"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"

	"github.com/carlosframework/platform/internal/sourceguardtest"
)

// Pin every production entry to the record creators, including function
// values and aliased imports. The race witnesses exercise the account
// lock at the create door and recovery loop. Attach writes only static
// records, purge cancels trashed allocations, and replicas have no caller.
func TestEveryInstanceRecordCreatorIsUnderTheAccountLock(t *testing.T) {
	const module = "github.com/carlosframework/platform"
	const pv = module + "/internal/provision."
	const server = "(*" + module + "/internal/console.Server)."
	allowed := map[string]map[string]int{
		pv + "CreateRecord": {
			server + "createRecordMarkedLocked": 1,
			server + "attachDomainAs":           1, // Kind static, no escrow
			pv + "CreateRecordReplica":          1, // no production caller
		},
		pv + "CreateRecordReplica":    {},
		server + "createRecordLocked": {}, // none today
		server + "createRecordMarked": {
			server + "handleAPIInstanceCreate": 1,
			server + "createSeedRecord":        1,
		},
		server + "createRecordMarkedLocked": {
			server + "createDemoClaimSeed": 1, // account -> app -> hostname held inside the creator
			server + "createRecordMarked":  1,
			server + "placeDemoLocked":     1, // publishDemo holds account, withDemoLocked app, placeDemoLocked hostname
		},
		server + "placeDemoLocked": {
			server + "publishDemo": 2, // account lock before either withDemoLocked step
		},
		server + "createSeedRecord": {
			server + "beginFrom":     1,
			server + "beginImport":   1,
			server + "beginFileSeed": 1,
		},
		server + "beginFrom":     {server + "createFrom": 1},
		server + "beginImport":   {server + "createImport": 1},
		server + "beginFileSeed": {server + "createFileSeed": 1},
		// A file seed's begin rides the import door: createImport hands a
		// kind "file" body to createFileSeed, under the same account lock
		// the create door holds for an import.
		server + "createFileSeed": {server + "createImport": 1},
		server + "createFrom":     {server + "handleAPIInstanceCreate": 1},
		server + "createImport":   {server + "handleAPIInstanceCreate": 1},
		server + "createRecordWithLifetime": {
			server + "handleAPIInstanceCreate": 1,
			server + "createSeedRecord":        1,
		},
		server + "createRecordWithLifetimeLocked": {
			server + "createDemoClaimSeed":      1, // same account -> app -> hostname hold
			server + "placeDemoLocked":          1, // same account -> app -> hostname hold as the marked create
			server + "createRecordWithLifetime": 1,
			server + "attachFirstRouteLocked":   1, // Kind static, no escrow
		},
		server + "allocRecordLocked": {
			server + "createRecordWithLifetimeLocked": 1,
			server + "recoverAllocationLocked":        2, // recovery loop or trashed purge
		},
		server + "finishClaimCreate": {
			server + "handleAPIInstanceCreate": 1,
			server + "handleAPISidecarCreate":  1, // sidecar record, no instance escrow
			server + "finishCopiesClaimCreate": 1, // private-storage completion, account lock still held
		},
		server + "finishCopiesClaimCreate": {
			server + "handleAPIInstanceCreate": 1,
		},
		server + "recoverAllocationLocked": {
			server + "recoverLifetimes": 1,
			server + "purgeHostLocked":  1, // trashed app, pinned by TestPurgeRecoveryWritesNoRecord
		},
	}
	root := sgRoot(t)
	fixture := filepath.Join(root, "internal", "console", "zz_record_creators_fixture.go")
	cfg := &packages.Config{Dir: root, Env: sourceguardtest.Env(),
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports,
		Overlay: map[string][]byte{fixture: []byte(`package console
import (
 "context"
 p "github.com/carlosframework/platform/internal/provision"
 "github.com/carlosframework/platform/internal/release"
)
func unguardedCreator(ctx context.Context, st release.Store, rec p.Record) error {
 return p.CreateRecord(ctx, st, rec)
}
var unguardedCreatorValue = p.CreateRecord
var unguardedReplicaValue = p.CreateRecordReplica
var unguardedSeedValue = (*Server).createSeedRecord
var unguardedFromValue = (*Server).beginFrom
var unguardedImportValue = (*Server).beginImport
var unguardedFileSeedValue = (*Server).beginFileSeed
var unguardedCopiesFinishValue = (*Server).finishCopiesClaimCreate
`)}}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		t.Fatal("loading record creators failed")
	}
	seen := map[string]map[string]int{}
	var negative []string
	for _, pkg := range pkgs {
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				enclosing := "package level"
				if fn, ok := decl.(*ast.FuncDecl); ok {
					obj, ok := pkg.TypesInfo.Defs[fn.Name].(*types.Func)
					if !ok {
						t.Fatalf("could not resolve %s", fn.Name)
					}
					enclosing = obj.FullName()
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					id, ok := n.(*ast.Ident)
					if !ok {
						return true
					}
					fn, ok := pkg.TypesInfo.Uses[id].(*types.Func)
					if !ok {
						return true
					}
					target := fn.FullName()
					callers, guarded := allowed[target]
					if !guarded {
						return true
					}
					pos := pkg.Fset.Position(id.Pos())
					if pos.Filename == fixture {
						if callers[enclosing] != 0 {
							t.Errorf("negative fixture was allowed: %s -> %s", enclosing, target)
						}
						negative = append(negative, enclosing+" -> "+target)
						return true
					}
					if seen[target] == nil {
						seen[target] = map[string]int{}
					}
					seen[target][enclosing]++
					if callers[enclosing] == 0 {
						t.Errorf("%s: record creator outside the lock table: %s -> %s", pos, enclosing, target)
					}
					return true
				})
			}
		}
	}
	for target, callers := range allowed {
		for caller, want := range callers {
			if got := seen[target][caller]; got != want {
				t.Errorf("%s -> %s: %d references, want %d; update the lock table only after checking the account lock", caller, target, got, want)
			}
		}
	}
	wantNegative := []string{
		module + "/internal/console.unguardedCreator -> " + pv + "CreateRecord",
		"package level -> " + pv + "CreateRecord",
		"package level -> " + pv + "CreateRecordReplica",
		"package level -> " + server + "createSeedRecord",
		"package level -> " + server + "beginFrom",
		"package level -> " + server + "beginImport",
		"package level -> " + server + "beginFileSeed",
		"package level -> " + server + "finishCopiesClaimCreate",
	}
	slices.Sort(negative)
	slices.Sort(wantNegative)
	if !slices.Equal(negative, wantNegative) {
		t.Fatalf("negative fixtures = %s, want %s", strings.Join(negative, "\n"), strings.Join(wantNegative, "\n"))
	}
}
