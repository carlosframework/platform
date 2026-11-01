package team

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// env is one opened store with its fakes. Every test builds its own in a
// scratch directory; nothing reaches a network, an env var or a login.
type env struct {
	t        *testing.T
	ctx      context.Context
	dir      string
	path     string
	clock    *FakeClock
	auth     *FakeAuthority
	impl     *FakeProvider
	reviewer *FakeProvider
	forge    *FakeForge
	tracker  *FakeTracker
	store    *Store
}

const (
	acctA = AccountID("acct-a")
	acctB = AccountID("acct-b")
	grant = "grant-a"
)

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, ctx: context.Background(), dir: t.TempDir()}
	e.path = filepath.Join(e.dir, "team.db")
	e.clock = NewFakeClock(time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))
	e.auth = NewFakeAuthority(e.clock, 5*time.Second)
	e.auth.Issue(grant, Grant{Account: acctA, Operations: map[Operation]bool{
		OpProviderCall: true, OpForgePublish: true, OpTrackerPublish: true, OpJobContinue: true, OpAttemptContinue: true}})
	e.impl = NewFakeProvider("fake-a", "model-a", map[string]string{"implement": FixtureFixedSource, "reconcile": ""})
	e.reviewer = NewFakeProvider("fake-b", "model-b", map[string]string{"review": "approve: candidate fixes the symptom and nothing else"})
	e.forge = NewFakeForge()
	e.tracker = NewFakeTracker()
	e.open()
	t.Cleanup(func() {
		if e.store != nil {
			e.store.Close()
		}
	})
	return e
}

func (e *env) options() Options {
	return Options{Clock: e.clock, Authority: e.auth, Adapters: map[Operation]Adapter{
		OpProviderCall: providerMux{e.impl, e.reviewer}, OpForgePublish: e.forge, OpTrackerPublish: e.tracker}}
}

// open opens (or reopens) the store at e.path and resumes it.
func (e *env) open() {
	e.t.Helper()
	s, err := Open(e.ctx, e.path, e.options())
	if err != nil {
		e.t.Fatalf("open: %v", err)
	}
	e.store = s
	if _, err := s.Resume(e.ctx); err != nil {
		e.t.Fatalf("resume: %v", err)
	}
}

// providerMux routes provider calls by the payload's task so one adapter
// slot serves both the implementer and the independent reviewer.
type providerMux struct{ impl, review *FakeProvider }

func (m providerMux) pick(d Dispatch) *FakeProvider {
	var in providerPayload
	_ = strictJSON(d.Payload, &in)
	if in.Task == "review" {
		return m.review
	}
	return m.impl
}
func (m providerMux) Classify(op Operation) (ReplayClass, error) { return m.impl.Classify(op) }
func (m providerMux) Execute(ctx context.Context, d Dispatch) (Receipt, error) {
	return m.pick(d).Execute(ctx, d)
}
func (m providerMux) Reconcile(ctx context.Context, d Dispatch) (ReconcileResult, error) {
	return m.pick(d).Reconcile(ctx, d)
}

func testRates() Rates {
	return Rates{Version: 1, InputMicrosPer: 3, OutputMicrosPer: 15, CallMicrosPer: 1000, ForgeMicrosPer: 500, TrackerMicrosPer: 100}
}

func testPolicy() Policy { return DefaultPolicy(5_000_000, testRates()) }

func softwareSpec(steps []StepSpec) JobSpec {
	return JobSpec{
		Account: acctA, Requester: "paul", GrantRef: grant,
		Target:   TargetBinding{Kind: TargetRepository, Repository: "example/shop", Ref: "team/fix-sum", DefaultRef: "main", BaseRevision: hashBytes([]byte(FixtureBaseSource))},
		Evidence: EvidenceRequirement{Predicate: PredicateSoftwareFix, ExpectedSymptom: FixtureSymptom, CheckDefinitionHash: CheckDefinitionHash},
		Policy:   testPolicy(),
		Steps:    steps,
	}
}

func (e *env) createJob(spec JobSpec) (Job, Scope) {
	e.t.Helper()
	j, err := e.store.CreateJob(e.ctx, spec)
	if err != nil {
		e.t.Fatalf("create job: %v", err)
	}
	return j, Scope{Account: j.Account, Job: j.ID}
}

func (e *env) workflow(scope Scope) *Workflow {
	return &Workflow{Store: e.store, Scope: scope, Implementer: e.impl, Reviewer: e.reviewer, Forge: e.forge, Tracker: e.tracker, Supervisor: "supervisor", Log: e.t.Logf}
}

func wantCode(t *testing.T, err error, code Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("want %s, got nil", code)
	}
	if CodeOf(err) != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
}

func (e *env) job(scope Scope) Job {
	e.t.Helper()
	j, err := e.store.GetJob(e.ctx, scope)
	must(e.t, err)
	return j
}

func (e *env) claim(scope Scope, step, runner, ws string) Handle {
	e.t.Helper()
	h, err := e.store.Claim(e.ctx, scope, step, runner, ws)
	must(e.t, err)
	return h
}

func (e *env) hasEvent(scope Scope, typ string) bool {
	e.t.Helper()
	evs, err := e.store.Events(e.ctx, scope, 0)
	must(e.t, err)
	for _, ev := range evs {
		if ev.Type == typ {
			return true
		}
	}
	return false
}

var _ = errors.Is
