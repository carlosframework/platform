package team

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAccountQuotesCannotBeChangedByJobs(t *testing.T) {
	e := newEnv(t)
	parent, _ := e.createJob(softwareSpec(SoftwareSteps(false)))
	for _, child := range []bool{false, true} {
		for _, change := range []func(*Policy){
			func(p *Policy) { p.Rates = Rates{Version: 1} },
			func(p *Policy) { p.PerCall.InputTokens++ },
		} {
			spec := softwareSpec(SoftwareSteps(false))
			if child {
				spec.Parent = parent.ID
			}
			change(&spec.Policy)
			_, err := e.store.CreateJob(e.ctx, spec)
			wantCode(t, err, CodeConflict)
		}
	}
}

type controlledAdapter struct {
	class      ReplayClass
	execute    func(context.Context, Dispatch) (Receipt, error)
	reconciles atomic.Int64
}

func (a *controlledAdapter) Classify(Operation) (ReplayClass, error) { return a.class, nil }
func (a *controlledAdapter) Execute(ctx context.Context, d Dispatch) (Receipt, error) {
	return a.execute(ctx, d)
}
func (a *controlledAdapter) Reconcile(context.Context, Dispatch) (ReconcileResult, error) {
	a.reconciles.Add(1)
	return ReconcileResult{Definitive: true}, nil
}

func TestEveryReplayClassRetainsUnknownUsage(t *testing.T) {
	for _, class := range []ReplayClass{ReplayReadOnly, ReplayIdempotent, ReplayReconcilable, ReplayUnsafe} {
		t.Run(string(class), func(t *testing.T) {
			e := newEnv(t)
			ad := &controlledAdapter{class: class, execute: func(context.Context, Dispatch) (Receipt, error) {
				return Receipt{}, errors.New("lost reply")
			}}
			e.store.adapters[OpProviderCall] = ad
			_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
			h := e.claim(scope, "reproduce", "r", "ws")
			id, err := e.store.Intend(e.ctx, scope, h, intent("call", Usage{InputTokens: 10, OutputTokens: 10}))
			must(t, err)
			_, err = e.store.Dispatch(e.ctx, scope, id)
			wantCode(t, err, CodeUncertain)
			_, err = e.store.Reconcile(e.ctx, scope, id)
			wantCode(t, err, CodeUncertain)
			_, err = e.store.Dispatch(e.ctx, scope, id)
			wantCode(t, err, CodeState)
			_, err = e.store.Cancel(e.ctx, scope, "operator", "stop")
			must(t, err)
			rows, err := e.store.Reservations(e.ctx, scope)
			must(t, err)
			if len(rows) != 1 || rows[0].State != ReservationOpen {
				t.Fatalf("unknown usage released: %+v", rows)
			}
		})
	}
}

func TestLiveDispatchCannotBeReconciledOrResumed(t *testing.T) {
	e := newEnv(t)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	var dispatchErr error
	ad := &controlledAdapter{class: ReplayReconcilable, execute: func(context.Context, Dispatch) (Receipt, error) {
		close(entered)
		<-release
		return Receipt{ID: "one-effect", Outcome: OutcomeSuccess, Usage: &Usage{Calls: 1, InputTokens: 1, CostMicros: 1003}}, nil
	}}
	e.store.adapters[OpProviderCall] = ad
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "r", "ws")
	id, err := e.store.Intend(e.ctx, scope, h, intent("call", Usage{InputTokens: 10, OutputTokens: 10}))
	must(t, err)
	go func() { _, dispatchErr = e.store.Dispatch(e.ctx, scope, id); close(done) }()
	t.Cleanup(func() { finish(); <-done })
	<-entered
	_, err = e.store.Reconcile(e.ctx, scope, id)
	wantCode(t, err, CodeState)
	_, err = e.store.Resume(e.ctx)
	wantCode(t, err, CodeState)
	if ad.reconciles.Load() != 0 {
		t.Fatal("queried a potentially live operation")
	}
	finish()
	<-done
	must(t, dispatchErr)
}

func TestCancelledCallerStillRecordsLostOutcome(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	e.store.adapters[OpProviderCall] = &controlledAdapter{class: ReplayUnsafe, execute: func(context.Context, Dispatch) (Receipt, error) {
		cancel()
		return Receipt{}, context.Canceled
	}}
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "r", "ws")
	id, err := e.store.Intend(e.ctx, scope, h, intent("call", Usage{InputTokens: 10, OutputTokens: 10}))
	must(t, err)
	_, err = e.store.Dispatch(ctx, scope, id)
	wantCode(t, err, CodeUncertain)
	a, err := e.store.GetAction(e.ctx, scope, id)
	must(t, err)
	if a.State != ActionUncertain {
		t.Fatalf("action remained %s", a.State)
	}
}

func TestAuditedUnknownUsageDoesNotQuarantineOtherJobs(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "r", "ws")
	id, err := e.store.Intend(e.ctx, scope, h, intent("call", Usage{InputTokens: 10, OutputTokens: 10}))
	must(t, err)
	_, err = e.store.Admit(e.ctx, scope, id)
	must(t, err)
	must(t, e.store.Lost(e.ctx, scope, id, "lost reply"))
	e.crash()
	e.openNoResume()
	rr, err := e.store.Resume(e.ctx)
	must(t, err)
	if !rr.Quarantine || rr.Resumed {
		t.Fatalf("unexpected recovery: %+v", rr)
	}
	rows, err := e.store.Reservations(e.ctx, scope)
	must(t, err)
	_, err = e.store.SettleAudited(e.ctx, scope, rows[0].ID, "operator", "charge the full reservation; outcome remains unknown")
	must(t, err)
	rr, err = e.store.Resume(e.ctx)
	must(t, err)
	if !rr.Resumed {
		t.Fatalf("audit did not release unrelated work: %+v", rr)
	}
	a, _ := e.store.GetAction(e.ctx, scope, id)
	if a.State != ActionUncertain {
		t.Fatal("audit fabricated a successful result")
	}
}

func TestUncontainedAttemptsKeepTheirConcurrencySlot(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(itoa(map[bool]int{false: 0, true: 1}[expired]), func(t *testing.T) {
			e := newEnv(t)
			spec := softwareSpec([]StepSpec{{Key: "one", Capability: CapReproduce, Version: 1}, {Key: "two", Capability: CapReproduce, Version: 1}})
			spec.Policy.MaxConcurrentAttempts = 1
			_, scope := e.createJob(spec)
			h := e.claim(scope, "one", "r1", "ws1")
			if expired {
				e.clock.Advance(spec.Policy.lease() + 1)
				e.crash()
				e.openNoResume()
				rr, err := e.store.Resume(e.ctx)
				must(t, err)
				if len(rr.Expired) != 1 || rr.Expired[0] != h.Attempt {
					t.Fatalf("expired attempt not recovered: %+v", rr)
				}
			} else {
				must(t, e.store.Complete(e.ctx, scope, h, AttemptResult{Outcome: OutcomeSuccess}))
			}
			_, err := e.store.Claim(e.ctx, scope, "two", "r2", "ws2")
			wantCode(t, err, CodeQuota)
			must(t, e.store.Contain(e.ctx, scope, h.Attempt, "supervisor"))
			_, err = e.store.Claim(e.ctx, scope, "two", "r2", "ws2")
			must(t, err)
		})
	}
}

func TestReviewerCannotPublish(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec([]StepSpec{{Key: "review", Capability: CapReview, Version: 1}}))
	h := e.claim(scope, "review", "reviewer", "review-workspace")
	for _, op := range []Operation{OpForgePublish, OpTrackerPublish} {
		_, err := e.store.Intend(e.ctx, scope, h, IntentSpec{Key: string(op), Operation: op, Payload: []byte(`{}`)})
		wantCode(t, err, CodeScope)
	}
	rows, err := e.store.Reservations(e.ctx, scope)
	must(t, err)
	if len(rows) != 0 {
		t.Fatal("refused publication consumed a reservation")
	}
}

func TestConcludeWaitsForChildren(t *testing.T) {
	e := newEnv(t)
	parent, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	spec := softwareSpec(SoftwareSteps(false))
	spec.Parent = parent.ID
	e.createJob(spec)
	_, err := e.store.Conclude(e.ctx, scope, "operator")
	wantCode(t, err, CodeState)
	if e.job(scope).State.Terminal() {
		t.Fatal("parent concluded with unfinished children")
	}
}

func TestConcludeRevokesUnusedIntents(t *testing.T) {
	e := newEnv(t)
	steps := append(SoftwareSteps(false), StepSpec{Key: "optional", Capability: CapReproduce, Version: 1})
	spec := softwareSpec(steps)
	_, scope := e.createJob(spec)
	w := e.workflow(scope)
	repro, _, err := w.Reproduce(e.ctx, []byte(FixtureBaseSource))
	must(t, err)
	cand, err := w.Implement(e.ctx, "implement", "ws-implement-1")
	must(t, err)
	_, err = w.ReviewCandidate(e.ctx, "ws-review-1", cand)
	must(t, err)
	_, err = w.Verify(e.ctx, repro, cand)
	must(t, err)
	_, _, err = w.Publish(e.ctx, cand)
	must(t, err)
	h := e.claim(scope, "optional", "runner", "ws-optional")
	id, err := e.store.Intend(e.ctx, scope, h, intent("unused", Usage{InputTokens: 10, OutputTokens: 10}))
	must(t, err)
	e.clock.Advance(spec.Policy.lease() + 1)
	must(t, e.store.Contain(e.ctx, scope, h.Attempt, "supervisor"))
	rep, err := w.Conclude(e.ctx)
	must(t, err)
	if !rep.Satisfied {
		t.Fatalf("unexpected evidence: %+v", rep)
	}
	a, err := e.store.GetAction(e.ctx, scope, id)
	must(t, err)
	if a.State != ActionRevoked {
		t.Fatalf("success left an unused intent: %+v", a)
	}
	ledger, err := e.store.Ledger(e.ctx, scope)
	must(t, err)
	if ledger.Reserved != (Usage{}) {
		t.Fatalf("success kept an unused reservation: %+v", ledger)
	}
}

func TestSameIncarnationSnapshotCannotRepeatAnIntent(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "r", "ws")
	id, err := e.store.Intend(e.ctx, scope, h, intent("call", Usage{InputTokens: 100, OutputTokens: 100}))
	must(t, err)
	backup := e.snapshot()
	_, err = e.store.Dispatch(e.ctx, scope, id)
	must(t, err)
	calls := e.impl.Calls()
	must(t, e.store.Close())
	e.store = nil
	raw, err := os.ReadFile(backup)
	must(t, err)
	must(t, os.WriteFile(e.path, raw, 0o600)) // preserve the newer external marker
	e.openNoResume()
	st, err := e.store.Status(e.ctx)
	must(t, err)
	if !st.Quarantine {
		t.Fatal("older snapshot from same incarnation was accepted")
	}
	a, err := e.store.GetAction(e.ctx, scope, id)
	must(t, err)
	if a.State != ActionUncertain {
		t.Fatalf("restored intent was trusted as %s", a.State)
	}
	rr, err := e.store.Resume(e.ctx)
	must(t, err)
	if rr.Resumed || !rr.Quarantine {
		t.Fatalf("restored history resumed: %+v", rr)
	}
	_, err = e.store.Dispatch(e.ctx, scope, id)
	if err == nil || e.impl.Calls() != calls {
		t.Fatal("restored intent executed again")
	}
}

func TestRestoreWithoutRecordedActionsStillNeedsOperator(t *testing.T) {
	e := newEnv(t)
	backup := e.snapshot()
	e.createJob(softwareSpec(SoftwareSteps(false)))
	must(t, e.store.Close())
	e.store = nil
	raw, err := os.ReadFile(backup)
	must(t, err)
	must(t, os.WriteFile(e.path, raw, 0o600))
	e.openNoResume()
	rr, err := e.store.Resume(e.ctx)
	must(t, err)
	if rr.Resumed || !rr.Quarantine {
		t.Fatal("missing post-snapshot work was assumed absent")
	}
	_, err = e.store.CreateJob(e.ctx, softwareSpec(SoftwareSteps(false)))
	wantCode(t, err, CodeAdmissionPaused)
}

func TestVersionOneMigrationPreservesJobsAndQuarantinesHistory(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	must(t, e.store.Close())
	e.store = nil
	db, err := sql.Open("sqlite", e.path)
	must(t, err)
	for _, q := range []string{
		`ALTER TABLE service DROP COLUMN revision`,
		`ALTER TABLE service DROP COLUMN restore_uncertain`,
		`ALTER TABLE actions DROP COLUMN admitted_incarnation`,
		`UPDATE service SET schema_version=1 WHERE id=1`,
	} {
		_, err := db.Exec(q)
		must(t, err)
	}
	must(t, db.Close())
	must(t, os.WriteFile(e.path+".incarnation", []byte("incarnation=1\nclean=true\n"), 0o600))
	e.openNoResume()
	_, err = e.store.GetJob(e.ctx, scope)
	must(t, err)
	st, err := e.store.Status(e.ctx)
	must(t, err)
	if st.SchemaVersion != SchemaVersion || !st.Quarantine {
		t.Fatalf("migration status: %+v", st)
	}
}
