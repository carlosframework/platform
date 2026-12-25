package console

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// jobPassFuncs is, for each claim worker, the functions whose bodies run
// inside its s.jobs.Run and may log a failure they step over. Each listed
// function's logged errors must also fail the job
// (TestPassFailureLogsAlsoFailTheJob). Shared helpers are listed too
// (jobFailed is a no-op off a run, so their request-path callers are
// unchanged). Not listed: deliver, which returns every failure it logs
// (its fallback lines are not failures); audit and auditActivity, which take
// no ctx and are called from some 180 sites; domainHostPolicy's account
// lookup, which fails closed and takes no ctx; openAlertSeal, whose unusable
// key is a job note rather than a failure (ruling R-21).
var jobPassFuncs = map[string][]string{
	"StartHostReports": {"localHostReport", "putHostReport"},
	"StartAlertEngine": {"alertEnginePass", "alertEngineStep", "boxAlertSignals", "heartbeatSignals", "alertReadFailed",
		"alertSnoozed", "alertEmitRows", "noteUnreachableOperators", "writeAlertEngineBeat"},
	"StartGeoipJobs":         {"geoipPass"},
	"PublishMovesConsole":    {"PublishMovesConsole"},
	"StartClaimRecoveryPass": {"RunClaimRecoveryPass", "runClaimRecoveryPassBody"},
	"StartEconomicsPass": {"economicsPass", "censusPass", "storagePass", "statementsPass", "billPass",
		"sweepUsage", "foldStorageAndCensus", "fleetMeters"},
	"StartInfraPass": {"infraPass", "resolveInventory"},
	"StartScanPass":  {"scanPass"},
	"StartScanDrain": {"scanDrainStep", "rebuildScanQueue", "scanDrainTick", "drainScanApp", "collectScanResults"},
	"StartExpiryPass": {"expiryPass", "settleAndReport", "expireOne", "purgeOne", "trashSweep",
		"sweepTrashedApp", "evidence", "settleSweep", "bumpSerial"},
	"StartPlanLimitsPass": {"planLimitsPass", "operatorActionsPass"},
	"StartOperatorEmails": {"operatorMailPass"},
	"StartPlanGracePass": {"planGracePass", "planGraceAccountLocked", "notifyPlanOwners",
		"convergeStoreDeny", "dropStaleLapseItem", "resumeStaleCapPause"},
	"StartDomainPurchasePass": {"domainPurchasePass", "advancePurchase", "advancePurchaseStep", "advancePurchaseEffects", "reconcileRegisteringPurchase", "purchaseMutation", "purchaseCheckout", "purchaseCheckoutStep", "registerPurchase", "registeredPurchase", "failPurchase", "purchaseAlert", "purchaseOwnerNotice", "purchaseManagedSet", "capturedPurchase", "finishPurchaseUnpointed",
		"advanceTransferStep", "gatherTransfer", "gatherTransferRegistrar", "gatherTransferPayment", "gatherTransferRefund", "adoptTransferCheckout",
		"readTransferStatus", "actTransfer", "captureTransfer", "submitTransfer", "refundTransfer", "completeTransfer", "ownerNotice", "ownerNoticeErr",
		"recordPurchaseRegistration", "deliverTransferNotices", "sendTransferNotice", "transferNoticesPass",
		"domainExpiryPass"},
	"StartBillingSyncPass": {"billingSyncPass", "billingDiscoveryPass", "discoverCustomer", "transitionAccountPlan", "billingMoneyPass", "reconcilePayments", "recordCharge", "recordChargeMovements", "billingRatesPass", "billingSnapshotPass"},
	"PublishPlansMarker":   {"publishPlansMarkerOnce"},
	"StartRunSweep": {"runSweepPass", "sweepExpireQueued", "sweepLostRun", "sweepTerminalRun", "sweepOrphanRuns",
		"orphanCandidates", "orphanConfirmed", "orphanRunEnd", "auditRunEnd",
		"finishPendingInteractiveEnds", "interactiveSweep", "clearDeadMarker", "sweepEndRow", "scanOrphanGrants", "sweepOrphanGrants"},
	"StartSeedsPass": {"seedsPass", "abandonSeed"},
	"StartLifetimesCutoverWatch": {"lifetimesWatchOnce", "lifetimesFloorWatch", "materializeAppsOnce", "materializeAppsJudged",
		"MaterializeApps"},
	"StartLifetimeRecoveryPass": {"recoverLifetimes", "recoverOrphanLocked", "recoverAllocationLocked", "recoverRetirementLocked",
		"recoverMigrationLocked", "settleAllocation", "allocSlotLocked", "allocCleanLocked", "allocRecordLocked", "allocPrevOwnerCleanLocked",
		"orphanStepsLocked", "settleRetirement", "deleteUnderRetiredSlot", "terminateFenced", "retireRecordWithLifetimeLocked",
		"retirementStepsLocked", "retireSlotStep"},
	"StartIncarnationMigrationPass": {"migratePreLifetimeRecords", "migrationStepsLocked", "migrationFinishLocked", "settleMigration"},
	"StartRelay":                    {"relayReconcileTick", "relayReconcile", "relayReconcileFrom", "relayReconcilePass", "relayListRecords", "relayListRecordsChecked", "relayPublishAggregate", "relayPublishAggregateIf", "relayPublishAggregateChecked", "relayPublishOnceIf"},
	"StartMailEventPush":            {"mailPushPass", "deliverAppMailEvents", "deliverAppMailEventsHeld"},
	"StartDoorKeyResign":            {"resignDoorKeys", "resignAppPolicies"},
	"StartEgressReport":             {"egressReportPass"},
	"ReportApexSquats":              {"apexSquats"},
	"LogPlacementDiscrepancies":     {"logPlacementDiscrepancies"},
	"FleetRelabel":                  {"fleetRelabelPass", "relabelFleet", "writeRelabels"},
	"ManagedFleets":                 {"managedFleetsPass", "stepManagedBox", "cleanupManagedBox"},
	"ManagedOrphanSweep":            {"RunManagedOrphanSweep", "managedSweepInputs", "managedSweepStamp", "noteManagedLostFromSweep"},
	"LinkSync":                      {"linkSyncPass", "syncLinkChannel"},
	"StartMediaPass":                {"mediaPass"},
	"SigninAttemptSweep":            {"sweepSigninAttempts"},
	"SigninRevocationSweep":         {"sweepSigninRevocations"},
	"SigninDrain":                   {"signinDrainRun", "signinDrainAccount", "publishSigninList", "publishSigninListOnce"},
	"SigninRenew":                   {"signinRenewAttempt", "publishSigninList", "publishSigninListOnce"},
	"IconFinder":                    {"findIcon"},
	"SigninFinish":                  {"signinFinishSweep", "signinFinishRun", "signinFinish", "signinFinishSteps", "signinClearMarker"},
	"StartInferencePublisher":       {"inferencePublisherPass", "publishInference", "inferenceResume", "inferenceResumeRow", "inferenceDrift", "inferenceDriftTick"},
}

// TestJobRegistryRecordsRuns pins the registry's bookkeeping (not
// acceptance: a unit test of jobRegistry).
func TestJobRegistryRecordsRuns(t *testing.T) {
	clock := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	j := newJobRegistry(func() time.Time { return clock })
	j.declare("A")
	j.declare("B")
	state := func(name string) (JobStatus, bool) {
		for _, st := range j.Snapshot() {
			if st.Name == name {
				return st, true
			}
		}
		return JobStatus{}, false
	}
	for _, n := range []string{"A", "B"} {
		if st, ok := state(n); !ok || st.State != JobNotRun || !st.LastRan.IsZero() {
			t.Fatalf("%s before any run = %+v (present %v), want Not run yet", n, st, ok)
		}
	}

	ctx := context.Background()
	if err := j.Run(ctx, "A", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if st, _ := state("A"); st.State != JobOK || !st.LastRan.Equal(clock) || st.Err != "" {
		t.Fatalf("A after an OK run = %+v", st)
	}

	clock = clock.Add(time.Minute)
	err := j.Run(ctx, "A", func(ctx context.Context) error {
		jobFailed(ctx, errors.New("a"))
		jobFailed(ctx, errors.New("b"))
		return nil
	})
	if err != nil {
		t.Fatalf("Run returned %v; a pass that returns nil is nil to its loop", err)
	}
	if st, _ := state("A"); st.State != JobFailed || st.Err != "a" || !st.LastRan.Equal(clock) {
		t.Fatalf("A after a swallowed failure = %+v, want Failed with the first error", st)
	}

	// The pass's own error wins over one jobFailed recorded, and is returned.
	want := errors.New("own")
	if err := j.Run(ctx, "A", func(ctx context.Context) error { jobFailed(ctx, errors.New("x")); return want }); err != want {
		t.Fatalf("Run returned %v, want the pass's own error", err)
	}
	if st, _ := state("A"); st.Err != "own" {
		t.Fatalf("A = %+v, want the pass's own error recorded", st)
	}

	if err := j.Run(ctx, "A", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if st, _ := state("A"); st.State != JobOK || st.Err != "" {
		t.Fatalf("A after a later OK run = %+v, want the failure cleared", st)
	}

	// jobFailed with no run on the context, or a nil error, does nothing.
	jobFailed(ctx, errors.New("nobody"))
	_ = j.Run(ctx, "A", func(ctx context.Context) error { jobFailed(ctx, nil); return nil })
	if st, _ := state("A"); st.State != JobOK {
		t.Fatalf("A = %+v after a nil jobFailed", st)
	}

	j.exited("B")
	if _, ok := state("B"); ok {
		t.Fatal("B exited without a run but is still listed")
	}
	j.exited("A")
	if st, ok := state("A"); !ok || st.State != JobOK {
		t.Fatalf("A exited after running: %+v (present %v), want its last outcome kept", st, ok)
	}

	// An undeclared name is recorded, never a panic.
	_ = j.Run(ctx, "Typo", func(context.Context) error { return nil })
	if _, ok := state("Typo"); !ok {
		t.Fatal("an undeclared job's run was not recorded")
	}

	// A pass that fans out may fail from several goroutines (run with -race).
	_ = j.Run(ctx, "A", func(ctx context.Context) error {
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Add(1)
			go func() { defer wg.Done(); jobFailed(ctx, errors.New(strconv.Itoa(i))); _ = j.Snapshot() }()
		}
		wg.Wait()
		return nil
	})
	if st, _ := state("A"); st.State != JobFailed {
		t.Fatalf("A = %+v after parallel failures", st)
	}
}

// TestPanickingPassIsRecordedAndTheJobRunsAgain: a pass that panics does not
// take the console down. The run is Failed with the panic and a finish time,
// Run returns the panic as an error, and the next run of the same job works.
// The pass runs on its own goroutine, as a worker's does, so an unrecovered
// panic would end the test binary.
func TestPanickingPassIsRecordedAndTheJobRunsAgain(t *testing.T) {
	fx := newConsoleFixture(t)
	errc := make(chan error, 1)
	go func() {
		errc <- fx.srv.jobs.Run(context.Background(), "StartAlertEngine", func(context.Context) error {
			var m map[string]int
			//lint:ignore SA5000 the nil map write is the runtime panic under test
			m["boom"]++
			return nil
		})
	}()
	if err := <-errc; err == nil || !strings.HasPrefix(err.Error(), "panic: ") {
		t.Fatalf("Run returned %v, want the panic as an error", err)
	}
	st, _ := jobStatusOf(fx.srv, "StartAlertEngine")
	if st.State != JobFailed || !strings.HasPrefix(st.Err, "panic: ") || st.LastRan.IsZero() {
		t.Fatalf("after a panicking run: %+v, want Failed with the panic and a finish time", st)
	}
	if err := fx.srv.jobs.Run(context.Background(), "StartAlertEngine", fx.srv.alertEnginePass); err != nil {
		t.Fatal(err)
	}
	if st, _ := jobStatusOf(fx.srv, "StartAlertEngine"); st.State != JobOK {
		t.Fatalf("the run after the panic = %+v, want OK", st)
	}
}

// TestAPanickingMailDeliveryFailsTheRunNotTheConsole: the mail push sends
// each app's rows on a goroutine of its own, beyond the recover in
// jobs.Run. A panic there (injected through the push's target seam) is
// recovered in the delivery child: the console survives, the run is Failed
// with the panic, the row stays due, and the next pass delivers it and is
// OK.
func TestAPanickingMailDeliveryFailsTheRunNotTheConsole(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	fx, _ := pushFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	ctx := context.Background()
	fx.srv.recordAndEnforceMail(ctx, sentBy("my-book", bounceTo("ann@example.com", "m-ann", time.Now())), "sns-1")
	target := fx.srv.mailPushTarget
	fx.srv.mailPushTarget = func(string, string, string) string { panic("boom in a delivery") }
	pass := func(ctx context.Context) error { return fx.srv.mailPushPass(ctx, time.Now) }

	if err := fx.srv.jobs.Run(ctx, "StartMailEventPush", pass); err != nil {
		t.Fatalf("Run returned %v; the panic is a delivery child's, recorded on the run, not the pass's error", err)
	}
	st, _ := jobStatusOf(fx.srv, "StartMailEventPush")
	if st.State != JobFailed || !strings.Contains(st.Err, "my-book: panic: boom in a delivery") || st.LastRan.IsZero() {
		t.Fatalf("after a panicking delivery: %+v, want Failed with the panic", st)
	}
	if ps, _ := fx.st.MailEventPushStatusFor(ctx, release.OpsAccount, "my-book", time.Time{}); ps.Pending != 1 || ps.Delivered != 0 {
		t.Fatalf("after the panic the push status = %+v, want the row still pending", ps)
	}

	fx.srv.mailPushTarget = target
	if err := fx.srv.jobs.Run(ctx, "StartMailEventPush", pass); err != nil {
		t.Fatal(err)
	}
	if st, _ := jobStatusOf(fx.srv, "StartMailEventPush"); st.State != JobOK {
		t.Fatalf("the pass after the panic = %+v, want OK", st)
	}
	mu.Lock()
	defer mu.Unlock()
	if ps, _ := fx.st.MailEventPushStatusFor(ctx, release.OpsAccount, "my-book", time.Time{}); hits != 1 || ps.Delivered != 1 {
		t.Fatalf("the next pass sent %d and the status is %+v, want the row delivered once", hits, ps)
	}
}

// TestFailedRetirementStepFailsTheRecoveryRun: a pending retirement whose
// recovery cannot write its tombstone, or cannot read its record to
// classify it, stays pending as before, and the Lifetime recovery run it
// happened in is Failed, not OK. Once the bucket answers, the next run
// settles it and is OK. Through the real recovery iteration (jobs.Run) over
// the real S3 client, with the failures injected at the fake.
func TestFailedRetirementStepFailsTheRecoveryRun(t *testing.T) {
	clock := useLifetimesClock(t)
	fx, lat := newPerfFixture(t)
	// The walk's seeds put plans on; their caps are not this test's subject.
	fx.srv.cfg.PlanCatalog = nil
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, ltApp, "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	enableInstances(t, fx, ltApp, provision.Manifest{Schema: 1, App: ltApp, Domain: "shop.example.com", Channel: "stable"})
	member := cliToken(t, fx, "alice@keymail.dev", "code-retire-job-member")
	turnLifetimesOn(t, fx.srv, clock)
	l := ltOn{lifetimesFx: lifetimesFx{fx: fx, clock: clock, member: member}}
	l.mustCreate(t, ltOne)

	var failing atomic.Value
	failing.Store("")
	recordS3(lat, func(q s3Req) bool { return q.Key == recKey(ltApp, ltOne) && q.Method == failing.Load().(string) })
	failing.Store(http.MethodPut)
	if err := retireOn(t, fx.srv, ltOne, retireAny); !errors.Is(err, errLifetimePending) {
		t.Fatalf("retire with the tombstone write refused = %v, want pending", err)
	}
	op := lastRetirement(t, fx.st, ltOne).OpID

	for _, c := range []struct{ method, want string }{
		{http.MethodPut, "write the tombstone"},
		{http.MethodGet, "observe bab/" + ltApp + "/" + ltOne},
	} {
		failing.Store(c.method)
		recoverOn(t, fx.srv)
		if r := lastRetirement(t, fx.st, ltOne); r.OpID != op || r.State != lifetimePending {
			t.Fatalf("%s refused: retirement = %+v, want %s still pending", c.method, r, op)
		}
		st, _ := jobStatusOf(fx.srv, "StartLifetimeRecoveryPass")
		if st.State != JobFailed || !strings.Contains(st.Err, "retirement "+op) || !strings.Contains(st.Err, c.want) {
			t.Fatalf("%s refused: the recovery run = %+v, want Failed naming %q", c.method, st, c.want)
		}
	}

	failing.Store("")
	recoverOn(t, fx.srv)
	if st, _ := jobStatusOf(fx.srv, "StartLifetimeRecoveryPass"); st.State != JobOK {
		t.Fatalf("the run with the bucket answering = %+v, want OK", st)
	}
	if r := lastRetirement(t, fx.st, ltOne); r.State != lifetimeCommitted {
		t.Fatalf("retirement = %+v, want committed", r)
	}
	requireRetired(t, fx.rel, ltApp, ltOne, 1)
}

// TestSwallowedFailureInASharedHelperFailsTheRun: a failure logged and
// stepped over deep in a helper that request handlers share
// (MaterializeApps, reached by the lifetimes watch) fails the run it happens
// in, and changes nothing when there is no run.
func TestSwallowedFailureInASharedHelperFailsTheRun(t *testing.T) {
	fx := newConsoleFixture(t)
	// A trash marker that does not validate: MaterializeApps logs "leaving
	// <sqid>/kass alone" and steps over it.
	if _, err := fx.rel.Put(context.Background(), release.AppTombstoneKey(fx.sqid, "kass"), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	if err := MaterializeApps(context.Background(), fx.rel, fx.st); err != nil {
		t.Fatalf("MaterializeApps off a run returned %v; its behaviour must not change", err)
	}
	err := fx.srv.jobs.Run(context.Background(), "StartLifetimesCutoverWatch", func(ctx context.Context) error {
		return MaterializeApps(ctx, fx.rel, fx.st)
	})
	if err != nil {
		t.Fatalf("Run returned %v, want the pass's own nil", err)
	}
	st, _ := jobStatusOf(fx.srv, "StartLifetimesCutoverWatch")
	if st.State != JobFailed || !strings.Contains(st.Err, "leaving "+fx.sqid+"/kass alone") {
		t.Fatalf("the run = %+v, want Failed naming the app left alone", st)
	}
}

// TestJobNoteIsTheFirstLineCappedAndEscaped is Review Focus 3: a job's
// error that is multi-line, very long, or carries markup shows as its first
// line, capped, escaped.
func TestJobNoteIsTheFirstLineCappedAndEscaped(t *testing.T) {
	ran := time.Date(2026, 10, 26, 9, 30, 0, 0, time.UTC)
	rows := opJobRows([]JobStatus{
		{Name: "StartAlertEngine", State: JobFailed, LastRan: ran, Err: "<b>disk</b> full\nsecond line"},
		{Name: "StartInfraPass", State: JobFailed, LastRan: ran, Err: "  " + strings.Repeat("é", 500) + "  "},
		{Name: "StartHostReports", State: JobOK, LastRan: ran},
		{Name: "StartScanPass", State: JobNotRun},
	})
	labels := make([]string, len(rows))
	for i, r := range rows {
		labels[i] = r.Label
	}
	if want := []string{"Alert checks", "Architecture", "Host reports", "Virus scan"}; !slices.Equal(labels, want) {
		t.Fatalf("labels = %q, want %q (sorted by label)", labels, want)
	}
	if rows[0].Note != "<b>disk</b> full" {
		t.Errorf("note = %q, want the first line", rows[0].Note)
	}
	if n := utf8.RuneCountInString(rows[1].Note); n != 160 || !strings.HasSuffix(rows[1].Note, "…") {
		t.Errorf("long note is %d runes ending %q, want 160 ending …", n, rows[1].Note[len(rows[1].Note)-3:])
	}
	if p := rows[0].Status; p.Label != "Failed" || p.Tone != "negative" {
		t.Errorf("failed pill = %+v", p)
	}
	if p := rows[2].Status; p.Label != "OK" || p.Tone != "positive" || rows[2].Note != "" {
		t.Errorf("ok row = %+v", rows[2])
	}
	if p := rows[3].Status; p.Label != "Not run yet" || p.Tone != "neutral" {
		t.Errorf("not-run pill = %+v", p)
	}

	var b strings.Builder
	if err := templates.ExecuteTemplate(&b, "op_jobs", rows); err != nil {
		t.Fatal(err)
	}
	body := b.String()
	for _, w := range []string{
		`<div rst-box-head id="jobs"><h2 id="jobs-h">Background jobs</h2></div>`,
		`<span class="rst-m-hide" role="columnheader">Last ran</span>`,
		`<span class="rst-m-hide" role="columnheader">Last checked</span>`,
		"&lt;b&gt;disk&lt;/b&gt; full",
		`title="2026-10-26 09:30 UTC"`,
		`<span rst-status rst-tone="negative">Failed</span>`,
		`<span rst-status rst-tone="neutral">Not run yet</span>`,
	} {
		if !strings.Contains(body, w) {
			t.Errorf("op_jobs lacks %s in:\n%s", w, body)
		}
	}
	if strings.Contains(body, "<b>disk") || strings.Contains(body, "second line") {
		t.Errorf("op_jobs carries the raw markup or the second line:\n%s", body)
	}
	if strings.Contains(body, "0001-01-01") {
		t.Errorf("a job that never ran shows a zero time:\n%s", body)
	}
}

// consoleSourceFiles parses the package's non-test files.
func consoleSourceFiles(t *testing.T) (*token.FileSet, []*ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, n := range names {
		if strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, n, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		wd, _ := os.Getwd()
		t.Fatalf("no source files in %s", wd)
	}
	return fset, files
}

// TestEveryWorkerReportsItsRuns: every claim worker wraps its pass in
// s.jobs.Run under its own name, every other .jobs.Run name is a request
// job (requestJobs), and every name has a label. A worker that does not
// report, or reports under a typo, fails here.
func TestEveryWorkerReportsItsRuns(t *testing.T) {
	_, files := consoleSourceFiles(t)
	reported := map[string]bool{}
	skipped := map[string]bool{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Run" && sel.Sel.Name != "Skipped") {
				return true
			}
			if x, ok := sel.X.(*ast.SelectorExpr); !ok || x.Sel.Name != "jobs" {
				return true
			}
			if sel.Sel.Name == "Skipped" {
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Errorf("a .jobs.Skipped call names its job with %T, want a string literal", call.Args[0])
					return true
				}
				name, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				skipped[name] = true
				return true
			}
			lit, ok := call.Args[1].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				t.Errorf("a .jobs.Run call names its job with %T, want a string literal", call.Args[1])
				return true
			}
			name, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			reported[name] = true
			return true
		})
	}
	fx := newConsoleFixture(t)
	var workers, got []string
	for name := range fx.srv.claimWorkers {
		workers = append(workers, name)
		if _, ok := jobLabels[name]; !ok {
			t.Errorf("worker %s has no jobLabels entry", name)
		}
	}
	// Every worker reports its runs.
	for _, name := range workers {
		if !reported[name] {
			t.Errorf("worker %s never reports through .jobs.Run", name)
		}
	}
	// The request-driven jobs (a door's read filed as a job) report too,
	// and are labelled.
	jobs := slices.Clone(workers)
	for _, name := range requestJobs {
		jobs = append(jobs, name)
		if _, ok := jobLabels[name]; !ok {
			t.Errorf("request job %s has no jobLabels entry", name)
		}
	}
	for name := range skipped {
		if !reported[name] {
			t.Errorf("%s is recorded through .jobs.Skipped but never through .jobs.Run", name)
		}
	}
	for name := range reported {
		got = append(got, name)
	}
	sort.Strings(jobs)
	sort.Strings(got)
	if !slices.Equal(got, jobs) {
		t.Errorf("jobs reported through .jobs.Run:\n  %q\nclaim workers and request jobs:\n  %q", got, jobs)
	}
	if len(jobLabels) != len(jobs) {
		t.Errorf("jobLabels has %d entries for %d workers and request jobs", len(jobLabels), len(jobs))
	}
}

// jobErrName is the source check's test for an error-named identifier.
func jobErrName(n string) bool { return n == "err" || n == "e" || strings.HasSuffix(n, "Err") }

// TestPassFailureLogsAlsoFailTheJob: in every function a worker's run
// reaches (jobPassFuncs), a log.Printf of an error sits in a block that also
// calls jobFailed, unless that block returns the error (the run records a
// returned error itself).
func TestPassFailureLogsAlsoFailTheJob(t *testing.T) {
	fx := newConsoleFixture(t)
	for name := range fx.srv.claimWorkers {
		if _, ok := jobPassFuncs[name]; !ok {
			t.Errorf("worker %s has no jobPassFuncs entry", name)
		}
	}
	fset, files := consoleSourceFiles(t)
	decls := map[string][]*ast.FuncDecl{}
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				decls[fd.Name.Name] = append(decls[fd.Name.Name], fd)
			}
		}
	}
	checked := map[string]bool{}
	for worker, names := range jobPassFuncs {
		for _, name := range names {
			fds, ok := decls[name]
			if !ok {
				t.Errorf("%s: jobPassFuncs names %s, which is no function in the package", worker, name)
				continue
			}
			if checked[name] {
				continue
			}
			checked[name] = true
			for _, fd := range fds {
				for _, p := range unmarkedFailureLogs(fd) {
					t.Errorf("%s (%s): %s logs an error without jobFailed in the same block", worker, name, fset.Position(p))
				}
			}
		}
	}
}

// unmarkedFailureLogs is the positions of fd's log.Printf statements that
// log an error-named identifier in a block with no jobFailed call and no
// return of that identifier.
func unmarkedFailureLogs(fd *ast.FuncDecl) []token.Pos {
	var out []token.Pos
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		blk, ok := n.(*ast.BlockStmt)
		if !ok {
			return true
		}
		for _, stmt := range blk.List {
			es, ok := stmt.(*ast.ExprStmt)
			if !ok {
				continue
			}
			errs := loggedErrors(es)
			if len(errs) == 0 {
				continue
			}
			if blockCalls(blk, "jobFailed") {
				continue
			}
			returned := false
			for _, e := range errs {
				if blockReturns(blk, e) {
					returned = true
				}
			}
			if !returned {
				out = append(out, es.Pos())
			}
		}
		return true
	})
	return out
}

// loggedErrors is the error-named identifiers a log.Printf statement logs.
func loggedErrors(es *ast.ExprStmt) []string {
	call, ok := es.X.(*ast.CallExpr)
	if !ok {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Printf" {
		return nil
	}
	if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "log" {
		return nil
	}
	var errs []string
	for _, a := range call.Args[1:] {
		if id, ok := a.(*ast.Ident); ok && jobErrName(id.Name) {
			errs = append(errs, id.Name)
		}
	}
	return errs
}

// blockCalls reports whether blk's own statements call fn (not counting
// function literals, which run elsewhere).
func blockCalls(blk *ast.BlockStmt, fn string) bool {
	found := false
	for _, stmt := range blk.List {
		ast.Inspect(stmt, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			if c, ok := n.(*ast.CallExpr); ok {
				if id, ok := c.Fun.(*ast.Ident); ok && id.Name == fn {
					found = true
				}
			}
			return !found
		})
	}
	return found
}

// blockReturns reports whether blk has a return statement among its own
// statements whose results mention name.
func blockReturns(blk *ast.BlockStmt, name string) bool {
	for _, stmt := range blk.List {
		ret, ok := stmt.(*ast.ReturnStmt)
		if !ok {
			continue
		}
		for _, r := range ret.Results {
			mentions := false
			ast.Inspect(r, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == name {
					mentions = true
				}
				return !mentions
			})
			if mentions {
				return true
			}
		}
	}
	return false
}

// jobStatusOf is name's row in the server's registry.
func jobStatusOf(s *Server, name string) (JobStatus, bool) {
	for _, st := range s.jobs.Snapshot() {
		if st.Name == name {
			return st, true
		}
	}
	return JobStatus{}, false
}

// runWorkerUntilRan starts the worker through RunClaimWorker, waits (5 s
// cap) until its first run is recorded, cancels it and waits for it to
// return.
func runWorkerUntilRan(t *testing.T, fx *consoleFixture, name string) JobStatus {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); fx.srv.RunClaimWorker(ctx, name) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("%s did not return after its context was cancelled", name)
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st, ok := jobStatusOf(fx.srv, name); ok && st.State != JobNotRun {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s recorded no run within 5 s", name)
	return JobStatus{}
}

// TestSwallowedAlertFailureShowsAsFailed: the alert pass logs an unparsable
// alert object and steps over it, returning nil; the job still shows Failed,
// naming the key, and the dashboard says so (OPS-31).
func TestSwallowedAlertFailureShowsAsFailed(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), "alerts/boxes/box-1.json", []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	st := runWorkerUntilRan(t, fx, "StartAlertEngine")
	if st.State != JobFailed {
		t.Fatalf("alert engine = %+v, want Failed", st)
	}
	if !strings.Contains(st.Err, "alerts/boxes/box-1.json") {
		t.Errorf("alert engine error %q does not name the unparsable key", st.Err)
	}

	// The second half (Task 9): the dashboard lists the failed job, with
	// its link to Boxes' jobs table, and its jobs table shows it Failed.
	c := signInOperator(t, fx)
	label := jobLabels["StartAlertEngine"]
	body := dashGet(t, fx, c)
	item := `<code>` + label + `</code> failed on its last run. <a href="/fleet/boxes#jobs">Background jobs</a>`
	if !strings.Contains(strings.Join(dashItems(t, body), "\n"), item) {
		t.Errorf("the dashboard's callout has no %s:\n%s", item, dashCallout(t, body))
	}
	if strings.Contains(body, `id="jobs"`) {
		t.Error("the dashboard still carries the full jobs table")
	}
	line := dashCut(t, body, "<p co-jobsline>", "</p>")
	if !strings.Contains(line, `<span rst-status rst-tone="negative">1 `+jobWordFailed+`</span>`) || strings.Count(line, `rst-tone=`) != 1 {
		t.Errorf("the dashboard's jobs line does not show 1 %s:\n%s", jobWordFailed, line)
	}
	if !strings.Contains(body, `<a rst-btn="ghost" href="/fleet/boxes#jobs">`+dashJobsLink+`</a>`) {
		t.Errorf("the dashboard has no %s link to the jobs table", dashJobsLink)
	}
	_, _, boxes := get(t, c, fx.ts.URL+"/fleet/boxes")
	if !strings.Contains(boxes, `id="jobs"`) || !strings.Contains(dashCut(t, boxes, `<span class="rst-nm">`+label, "</div>"), `<span rst-status rst-tone="negative">Failed</span>`) {
		t.Errorf("/fleet/boxes does not show %s Failed in its jobs table", label)
	}
}

// TestWorkerRunsReachTheRegistry: a worker started the way cmd/console
// starts it records its runs; a worker with nothing to do on this
// deployment drops out.
func TestWorkerRunsReachTheRegistry(t *testing.T) {
	fx := newConsoleFixture(t)
	if st, ok := jobStatusOf(fx.srv, "StartAlertEngine"); !ok || st.State != JobNotRun {
		t.Fatalf("before the worker starts: %+v (present %v), want Not run yet", st, ok)
	}
	st := runWorkerUntilRan(t, fx, "StartAlertEngine")
	if st.State != JobOK && st.State != JobFailed {
		t.Fatalf("alert engine = %+v after a run", st)
	}
	if st.LastRan.IsZero() {
		t.Error("a recorded run has no finish time")
	}

	done := make(chan struct{})
	go func() { defer close(done); fx.srv.RunClaimWorker(context.Background(), "StartRelay") }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("StartRelay with no relay regions did not return at once")
	}
	if st, ok := jobStatusOf(fx.srv, "StartRelay"); ok {
		t.Errorf("StartRelay with nothing to do is still listed: %+v", st)
	}
}

// A Server built as a bare &Server{...} has no registry, no alertsNow and no
// last-seen map. Its passes must run exactly as they did before those fields
// existed: a nil registry runs the pass, recovers its panic and records
// nothing, and the other nil fields do nothing.
func TestJobRegistryNilIsUsable(t *testing.T) {
	var j *jobRegistry
	j.declare("StartScanPass")
	ran := false
	if err := j.Run(context.Background(), "StartScanPass", func(context.Context) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("nil registry Run = %v, ran %v; want nil, true", err, ran)
	}
	want := errors.New("boom")
	if err := j.Run(context.Background(), "StartScanPass", func(context.Context) error { return want }); err != want {
		t.Fatalf("nil registry Run returned %v, want the pass's own error", err)
	}
	err := j.Run(context.Background(), "StartScanPass", func(context.Context) error { panic("nil map") })
	if err == nil || !strings.Contains(err.Error(), "panic: nil map") {
		t.Fatalf("nil registry Run of a panicking pass returned %v, want the recovered panic", err)
	}
	j.exited("StartScanPass")
	if snap := j.Snapshot(); snap != nil {
		t.Fatalf("nil registry Snapshot = %v, want nil", snap)
	}

	var a *alertNow
	a.set([]FiringAlert{{Box: "box", Rule: "disk", Since: time.Now()}})
	if alerts, known := a.Firing(); alerts != nil || known {
		t.Fatalf("nil alertNow Firing = %v, %v; want nothing known", alerts, known)
	}

	s := &Server{}
	if !s.reserveSeen("paul@example.com", time.Now()) {
		t.Fatal("a bare Server refused the first last-seen reservation")
	}
}

// A job that looked and did not run is Waiting or Idle with its note and a
// Last checked time; a later run clears it (O1.4).
func TestJobRegistrySkipped(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	j := newJobRegistry(func() time.Time { return now })
	j.Skipped("StartLifetimeRecoveryPass", JobSkipWaiting, "n")
	st := j.Snapshot()[0]
	if st.Skip != JobSkipWaiting || st.SkipNote != "n" || !st.LastChecked.Equal(now) || !st.LastRan.IsZero() || st.State != JobNotRun {
		t.Fatalf("after Skipped: %+v", st)
	}
	row := opJobRows(j.Snapshot())[0]
	if row.Status.Label != jobWordWaiting || row.Status.Tone != "neutral" || row.Note != "n" {
		t.Fatalf("row = %+v", row)
	}
	now = now.Add(time.Minute)
	if err := j.Run(context.Background(), "StartLifetimeRecoveryPass", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	st = j.Snapshot()[0]
	if st.Skip != JobSkipNone || st.SkipNote != "" || !st.LastChecked.Equal(now) || !st.LastRan.Equal(now) {
		t.Fatalf("after Run: %+v", st)
	}
	if row := opJobRows(j.Snapshot())[0]; row.Status.Label != jobWordOK {
		t.Fatalf("row after Run = %+v", row)
	}
	later := now.Add(time.Hour)
	now = later
	j.Skipped("StartLifetimeRecoveryPass", JobSkipIdle, "m")
	row = opJobRows(j.Snapshot())[0]
	if row.Status.Label != jobWordIdle || row.Note != "m" || row.LastRan.IsZero() || !row.LastChecked.Equal(later) {
		t.Fatalf("idle row = %+v", row)
	}
	var nilReg *jobRegistry
	nilReg.Skipped("x", JobSkipIdle, "")
}

func TestJobFailedThenWaitingStaysFailed(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	j := newJobRegistry(func() time.Time { return now })
	_ = j.Run(context.Background(), "StartEconomicsPass", func(context.Context) error { return errors.New("boom") })
	now = now.Add(time.Minute)
	j.Skipped("StartEconomicsPass", JobSkipWaiting, "n")
	row := opJobRows(j.Snapshot())[0]
	if row.Status.Label != jobWordFailed || row.Note != "boom" || !row.LastChecked.Equal(now) {
		t.Fatalf("row = %+v", row)
	}
}
