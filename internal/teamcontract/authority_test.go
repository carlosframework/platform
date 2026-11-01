package teamcontract

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/team"
)

type unusedAdapter struct{}

func (unusedAdapter) Classify(team.Operation) (team.ReplayClass, error) {
	return team.ReplayIdempotent, nil
}
func (unusedAdapter) Execute(context.Context, team.Dispatch) (team.Receipt, error) {
	panic("contract test must not dispatch")
}
func (unusedAdapter) Reconcile(context.Context, team.Dispatch) (team.ReconcileResult, error) {
	panic("contract test must not reconcile")
}

func contractStore(t *testing.T) (*team.Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	clock := team.NewFakeClock(time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))
	auth := team.NewFakeAuthority(clock, 5*time.Second)
	auth.Issue("grant", team.Grant{Account: "account", Operations: map[team.Operation]bool{
		team.OpJobContinue: true, team.OpAttemptContinue: true, team.OpProviderCall: true,
	}})
	s, err := team.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"), team.Options{
		Clock: clock, Authority: auth,
		Adapters: map[team.Operation]team.Adapter{team.OpProviderCall: unusedAdapter{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

func businessJob(p team.Policy) team.JobSpec {
	return team.JobSpec{
		Account: "account", Requester: "requester", GrantRef: "grant",
		Target: team.TargetBinding{Kind: team.TargetBusiness, Subject: "October"},
		Evidence: team.EvidenceRequirement{Predicate: team.PredicateAttestedReconciliation,
			RequiredSources: 1},
		Policy: p, Steps: []team.StepSpec{{Key: "collect", Capability: team.CapCollect, Version: 1}},
	}
}

func TestChildCannotRaiseParentsDepthLimit(t *testing.T) {
	s, ctx := contractStore(t)
	p := finitePolicy()
	p.MaxDepth = 0
	parent, err := s.CreateJob(ctx, businessJob(p))
	if err != nil {
		t.Fatal(err)
	}
	child := businessJob(finitePolicy())
	child.Parent = parent.ID
	if _, err := s.CreateJob(ctx, child); err == nil {
		t.Fatal("child raised a parent's no-delegation policy")
	}
}

func TestNewJobsCannotUnderpriceAccountReservations(t *testing.T) {
	s, ctx := contractStore(t)
	p := finitePolicy()
	parent, err := s.CreateJob(ctx, businessJob(p))
	if err != nil {
		t.Fatal(err)
	}
	for _, parentID := range []team.JobID{0, parent.ID} {
		proposal := businessJob(p)
		proposal.Parent = parentID
		proposal.Policy.Rates = team.Rates{Version: 1}
		if _, err := s.CreateJob(ctx, proposal); err == nil {
			t.Fatalf("job with parent %d replaced the account price table", parentID)
		}
		proposal.Policy = p
		proposal.Policy.PerCall.OutputTokens--
		if _, err := s.CreateJob(ctx, proposal); err == nil {
			t.Fatalf("job with parent %d replaced the account call ceiling", parentID)
		}
	}
}

func TestNewJobCannotRaiseAccountCallLimit(t *testing.T) {
	s, ctx := contractStore(t)
	p := finitePolicy()
	p.Account.Calls = 1
	first, err := s.CreateJob(ctx, businessJob(p))
	if err != nil {
		t.Fatal(err)
	}
	firstScope := team.Scope{Account: first.Account, Job: first.ID}
	h, err := s.Claim(ctx, firstScope, "collect", "runner-1", "workspace-1")
	if err != nil {
		t.Fatal(err)
	}
	in := team.IntentSpec{Key: "read", Operation: team.OpProviderCall,
		Payload: []byte(`{"prompt":"read"}`), Reserve: team.Usage{Calls: 1, InputTokens: 1, OutputTokens: 1}}
	if _, err := s.Intend(ctx, firstScope, h, in); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateJob(ctx, businessJob(p)); err != nil {
		t.Fatalf("another job with the existing account policy: %v", err)
	}
	second, err := s.CreateJob(ctx, businessJob(finitePolicy()))
	if err != nil {
		return // Refusing a different account policy at creation also preserves the bound.
	}
	secondScope := team.Scope{Account: second.Account, Job: second.ID}
	h2, err := s.Claim(ctx, secondScope, "collect", "runner-2", "workspace-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Intend(ctx, secondScope, h2, in); err == nil {
		t.Fatal("new job raised the account's one-call limit and admitted a second call")
	}
}

func TestParentCancellationStopsChildWork(t *testing.T) {
	s, ctx := contractStore(t)
	parent, err := s.CreateJob(ctx, businessJob(finitePolicy()))
	if err != nil {
		t.Fatal(err)
	}
	spec := businessJob(finitePolicy())
	spec.Parent = parent.ID
	child, err := s.CreateJob(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	childScope := team.Scope{Account: child.Account, Job: child.ID}
	h, err := s.Claim(ctx, childScope, "collect", "child-runner", "child-workspace")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Cancel(ctx, team.Scope{Account: parent.Account, Job: parent.ID}, "operator", "stop"); err != nil {
		t.Fatal(err)
	}
	child, err = s.GetJob(ctx, childScope)
	if err != nil {
		t.Fatal(err)
	}
	if child.State != team.JobCancelled {
		t.Errorf("child remains %s after parent cancellation", child.State)
	}
	if _, err := s.Renew(ctx, childScope, h); err == nil {
		t.Error("child renewed after parent cancellation")
	}
	attempts, err := s.Attempts(ctx, childScope)
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 1 || attempts[0].StopRequested.IsZero() {
		t.Error("child supervisor was not asked to stop")
	}
}

func TestNewJobCannotRaiseAccountConcurrency(t *testing.T) {
	s, ctx := contractStore(t)
	p := finitePolicy()
	p.MaxConcurrentAttempts = 1
	first, err := s.CreateJob(ctx, businessJob(p))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx, team.Scope{Account: first.Account, Job: first.ID}, "collect", "runner-1", "workspace-1"); err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateJob(ctx, businessJob(finitePolicy()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx, team.Scope{Account: second.Account, Job: second.ID}, "collect", "runner-2", "workspace-2"); err == nil {
		t.Fatal("a new job raised the account concurrency limit")
	}
}

func TestReplacedStoreCannotResumeOrCloseNewOwner(t *testing.T) {
	ctx := context.Background()
	clock := team.NewFakeClock(time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))
	auth := team.NewFakeAuthority(clock, 5*time.Second)
	auth.Issue("grant", team.Grant{Account: "account", Operations: map[team.Operation]bool{team.OpJobContinue: true}})
	opts := team.Options{Clock: clock, Authority: auth}
	path := filepath.Join(t.TempDir(), "jobs.db")
	old, err := team.Open(ctx, path, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.Close() })
	if _, err := old.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	replacement, err := team.Open(ctx, path, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = replacement.Close() })
	if _, err := replacement.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := old.CreateJob(ctx, businessJob(finitePolicy())); err == nil {
		t.Error("replaced store still admitted a job")
	}
	if _, err := old.Resume(ctx); err == nil {
		t.Error("replaced store still controlled recovery")
	}
	_ = old.Close()
	if _, err := replacement.CreateJob(ctx, businessJob(finitePolicy())); err != nil {
		t.Errorf("old store's close affected the new owner: %v", err)
	}
}
