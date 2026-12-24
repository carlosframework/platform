package console

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The reviewed inventory is committed. The test never regenerates it: new
// constructors or typed control callers need a matching coverage change.
// managedCredentialsHeld opens only the sealed credential selected by fleet
// and account from managed_fleet_storage while the caller holds lockFleet.
// The plaintext is reused for that fleet's preparation/enrolment; it never
// reaches UserData or an app-scoped record. Covered by TestManagedFleetCredentials
// and TestManagedFleetCredentialsLostSealWrite.
// publishDemoClaimSeed opens only the console-created private seed scratch
// file handed over by acceptDemoClaimSnapshotLocked after size, digest and SQLite
// checks. It rechecks regular-file shape, size and digest on the descriptor
// and uploads to the durable operation's exact snapshot key. No request path
// selects this file. TestDemoClaimFreshSeed and the snapshot refusal tests
// cover this boundary; the open adds no root or bucket-constructor authority.
// openManagedSeed opens, read-only, the one deployment store object a
// managed box's frozen Boot names (bootstrap/router/<v>/carlos-linux-arm64,
// allowlisted by managedboot.Frozen.Validate), only for an unused enrolment
// token inside its launching window. It writes nothing, caps the stream at
// 96 MiB and adds no root or bucket-constructor authority. TestManagedSeedDoor
// and TestManagedCloudInitScriptRun cover it.
// callerAccount (cmd/console/media.go) builds an STS client for one
// GetCallerIdentity at boot and reads no app state. realMediaClients builds
// the S3 client behind Config.StoreBuckets, which reads and sets store bucket
// settings. Its only callers are the media and store uploads doors and the
// media pass, and all of them refuse on a host-claim console.
// authority.Open (internal/inference/authority) is not a store or database
// open: it verifies the release-key signature over authority-object bytes
// the caller already holds (inference spec §7.1) and returns the decoded
// object. inferencePublishAttempt and inferenceRecoverRead hand it the one
// object they read at control/inference/authority.json; it opens nothing
// and adds no root or bucket-constructor authority. Both callers are off on
// a host-claim console. TestInferencePublish* and TestInferenceRecover*
// cover them.

// claimVersionedReader (cmd/console/main.go) is serve's host-claim
// versioned reader split out unchanged (plan 4 Task 4): nil off a
// host-claim console, else lease.NewVersionedS3 over the data bucket and
// the control bucket.

// legalFoldLogo (oplegal.go) opens only the operator's uploaded letterhead
// logo from the request's own multipart form and reads at most 200 KB + 1;
// it is a multipart file, not a store, database or claim.

// takeDirLock (cmd/console/servelock_unix.go) opens the directory the
// console's database is in, read-only, and only to flock it: `console
// restore` takes it alone, and the commands that open the database through
// openConsoleDB share it. (A host-claim serve opens the database another
// way; takeServeLock keeps it and a restore apart.) It reads no file and
// adds no store, database or claim authority.
// TestRestoreAndTheOtherVerbsKeepApart covers it.
func claimAuthoritySites(t *testing.T) []string {
	t.Helper()
	selected := map[string]bool{
		"NewDirStore": true, "Open": true, "OpenDB": true,
		"NewConditionalRecordStore": true, "NewVersionedBoundary": true, "NewFromConfig": true, "S3ClientFor": true, "NewControlWriter": true, "NewRestoreControl": true, "NewMutationBoundary": true,
		"NewObservedMutationBoundary": true, "NewProductionMutationCheck": true,
		"NewS3Store": true, "NewS3StoreIn": true, "NewDeploymentS3Store": true, "NewDeploymentS3StoreIn": true, "NewVersionedS3": true, "NewAWSProvisioner": true, "NewAWSProvisionerWith": true, "NewAWSProvisionerTimed": true, "NewAWSProvisionerRegions": true,
		"NewClamAVScanner": true, "NewRoute53Writer": true, "BeginExclusive": true,
		"ResumeExclusive": true, "RegisterStart": true, "FinishWakeRetryReset": true, "ReservePurge": true,
		"ConsoleMove": true, "InspectMoveLoss": true, "DeclareMoveLoss": true,
		"RunRecovery": true, "runMoveRecovery": true, "captureMoveStartBase": true, "resolveUncertain": true, "ConvertMovingToRelocating": true, "ReleaseFencedTarget": true, "VerifyMoveTargetFence": true, "ReportAutomaticLosses": true,
		// The console's move pass (moves Plan 5 Task 7): every write of the
		// move-recovery grant, and the lost target's stamp.
		"ResolveStart": true, "Convert": true, "Claim": true, "Record": true, "StampLostMoveTargetParked": true,
		// The pass's fence action (moves after claim Plan 12, Task 5, Q8)
		// calls ReleaseFencedTarget, selected above, on the same grant: one
		// step of the target's fence per observation, with the grant-only
		// release token minted inside it.
		// The recovery pass's move log writer (Plan 6 Task 3, fix round 3
		// ruling 1): minted inside RunRecovery for the console's outbox
		// drainer; one create-only entry per call, under the entry's own
		// move's report prefix, for a host whose claim still names the app.
		"runMoveLogDrain": true, "WriteMoveLog": true,
		"BeginPurge": true, "SavePurgeJournal": true, "RemovePurgeJournal": true,
		"AcquireMailGate": true, "ReleaseMailGate": true, "EnrollNewApp": true,
		"EnrollBackfillApp": true, "OpenGated": true, "WithAppMutation": true,
		"withClaimSQL": true, "withPreparedClaimSQL": true, "RegisterIngest": true, "RecoverIngest": true, "RecoverSQLTransaction": true, "BindTransaction": true, "PrepareSQLPermit": true, "FenceSQL": true, "FenceSQLOutcome": true, "WithProjection": true,
		"BindMutationRunner": true, "claimEnrollmentContext": true,
	}
	fs := token.NewFileSet()
	var sites []string
	for _, dir := range []string{".", "../hostops", "../mail", "../../cmd/console"} {
		es, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range es {
			if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			name := filepath.Join(dir, e.Name())
			f, err := parser.ParseFile(fs, name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range f.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					var method string
					switch c := call.Fun.(type) {
					case *ast.SelectorExpr:
						method = c.Sel.Name
					case *ast.Ident:
						method = c.Name
					}
					// Loss paging reads signed control evidence and writes only its
					// NonApp delivery journal. Inventory those sites explicitly.
					lossPageSite := e.Name() == "claim_loss_pages.go" && (method == "List" || method == "ReadLossRecord" || method == "Exec" || method == "ExecContext" || method == "QueryRowContext" || method == "ClaimLossPageAttempt")
					lossPageSchema := e.Name() == "store_gate.go" && fn.Name.Name == "OpenGated" && method == "Exec"
					if !selected[method] && !lossPageSite && !lossPageSchema {
						return true
					}
					var b bytes.Buffer
					if err := format.Node(&b, fs, call); err != nil {
						t.Fatal(err)
					}
					sites = append(sites, filepath.ToSlash(name)+"|"+fn.Name.Name+"|"+strings.Join(strings.Fields(b.String()), " "))
					return true
				})
			}
		}
	}
	slices.Sort(sites)
	return sites
}
func TestClaimAuthoritySourceCensus(t *testing.T) {
	b, err := os.ReadFile("testdata/claim-authority-sites.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSpace(string(b)), "\n")
	slices.Sort(want)
	got := claimAuthoritySites(t)
	if !slices.Equal(got, want) {
		t.Errorf("authority census differs: got %d calls, want %d", len(got), len(want))
		for _, s := range got {
			if !slices.Contains(want, s) {
				t.Errorf("unreviewed authority use: %s", s)
			}
		}
		for _, s := range want {
			if !slices.Contains(got, s) {
				t.Errorf("stale authority fixture: %s", s)
			}
		}
	}
}

// Keep the exchange secret out of general operation loaders, JSON responses,
// status polls and exports. Only migration, creation and exchange may name it.
// It matches the literal column name kept_hash, so a query that reaches the
// column another way (a renamed alias, a SELECT * the wildcard rule misses)
// must be added here by hand.
func TestClaimKeptHashReadCensus(t *testing.T) {
	readsAll := regexp.MustCompile(`(?i)\bselect\s+(?:[a-z_][a-z0-9_]*\.)?\*`)
	allowed := map[string]bool{
		"demo_claim_store.go:migrateDemoClaims":    true,
		"demo_claim_store.go:reserveDemoClaimRows": true,
		"demo_claim_kept.go:exchangeDemoClaimKept": true,
	}
	seen := map[string]bool{}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fs := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fs, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			owner := name + ":declaration"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				owner = name + ":" + fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				text := strings.ToLower(lit.Value)
				if strings.Contains(text, "kept_hash") {
					seen[owner] = true
					if !allowed[owner] {
						t.Errorf("kept hash outside exchange inventory: %s", owner)
					}
				}
				// Wildcards, including aliased reads, expose the secret column too.
				if strings.Contains(text, "demo_claim_ops") && readsAll.MatchString(text) {
					t.Errorf("whole operation read: %s", owner)
				}
				return true
			})
		}
	}
	for owner := range allowed {
		if !seen[owner] {
			t.Errorf("stale kept hash inventory: %s", owner)
		}
	}
	if strings.Contains(demoClaimOpColumns, "kept") {
		t.Fatal("kept hash in ordinary operation projection")
	}
}
