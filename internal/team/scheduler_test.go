package team

import (
	"context"
	"sync"
	"testing"
	"time"
)

func reproSpec(h Handle) ArtifactSpec {
	return ArtifactSpec{Role: RoleReproduction, MediaType: "application/json", Payload: FixtureReproduction,
		Provenance: Provenance{Producer: h.Runner, Provider: "fake-a", Context: "ctx-" + h.Runner}}
}

func TestClaimFenceLeaseAndReclaim(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h1 := e.claim(scope, "reproduce", "runner-a", "ws-1")
	if h1.Fence != 1 {
		t.Fatalf("first fence %d", h1.Fence)
	}
	_, err := e.store.Claim(e.ctx, scope, "reproduce", "runner-b", "ws-2")
	wantCode(t, err, CodeState)
	_, err = e.store.Claim(e.ctx, scope, "implement", "runner-b", "ws-2")
	wantCode(t, err, CodeDependency)
	// A forged handle with the right attempt but another runner or fence.
	_, err = e.store.Register(e.ctx, scope, Handle{Attempt: h1.Attempt, Fence: h1.Fence, Runner: "runner-z"}, reproSpec(h1))
	wantCode(t, err, CodeFence)
	_, err = e.store.Register(e.ctx, scope, Handle{Attempt: h1.Attempt, Fence: 7, Runner: h1.Runner}, reproSpec(h1))
	wantCode(t, err, CodeFence)
	e.clock.Advance(30 * time.Second)
	dl, err := e.store.Renew(e.ctx, scope, h1)
	must(t, err)
	if dl != e.clock.Now().Add(60*time.Second) {
		t.Fatalf("deadline %s", dl)
	}
	e.clock.Advance(60 * time.Second)
	_, err = e.store.Renew(e.ctx, scope, h1)
	wantCode(t, err, CodeLeaseExpired)
	_, err = e.store.Register(e.ctx, scope, h1, reproSpec(h1))
	wantCode(t, err, CodeLeaseExpired)
	wantCode(t, e.store.Complete(e.ctx, scope, h1, AttemptResult{Outcome: OutcomeSuccess}), CodeLeaseExpired)
	// Expiry is not containment: a reclaim waits for the supervisor.
	_, err = e.store.Claim(e.ctx, scope, "reproduce", "runner-b", "ws-2")
	wantCode(t, err, CodeContainment)
	must(t, e.store.Contain(e.ctx, scope, h1.Attempt, "supervisor"))
	// The old workspace cannot come back.
	_, err = e.store.Claim(e.ctx, scope, "reproduce", "runner-b", "ws-1")
	wantCode(t, err, CodeWorkspace)
	h2 := e.claim(scope, "reproduce", "runner-b", "ws-2")
	if h2.Fence != 2 || h2.Attempt == h1.Attempt {
		t.Fatalf("second claim %+v", h2)
	}
	_, err = e.store.Register(e.ctx, scope, h1, reproSpec(h1))
	wantCode(t, err, CodeFence)
	_, err = e.store.Renew(e.ctx, scope, h1)
	wantCode(t, err, CodeFence)
	if _, err := e.store.Register(e.ctx, scope, h2, reproSpec(h2)); err != nil {
		t.Fatal(err)
	}
	// Second attempt fails: the cap of two is reached and the job fails.
	must(t, e.store.Complete(e.ctx, scope, h2, AttemptResult{Outcome: OutcomeFailure, Detail: "no"}))
	if j := e.job(scope); j.State != JobFailed {
		t.Fatalf("job %s", j.State)
	}
	must(t, e.store.Contain(e.ctx, scope, h2.Attempt, "supervisor"))
	_, err = e.store.Claim(e.ctx, scope, "reproduce", "runner-c", "ws-3")
	wantCode(t, err, CodeState)
}

func TestFailedAttemptReturnsStepToPending(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h1 := e.claim(scope, "reproduce", "runner-a", "ws-1")
	must(t, e.store.Complete(e.ctx, scope, h1, AttemptResult{Outcome: OutcomeFailure, Detail: "flaky"}))
	_, err := e.store.Claim(e.ctx, scope, "reproduce", "runner-a", "ws-2")
	wantCode(t, err, CodeContainment)
	must(t, e.store.Contain(e.ctx, scope, h1.Attempt, "supervisor"))
	h2 := e.claim(scope, "reproduce", "runner-a", "ws-2")
	if h2.Fence != 2 {
		t.Fatalf("fence %d", h2.Fence)
	}
	steps, _ := e.store.Steps(e.ctx, scope)
	if steps[0].Attempts != 2 || steps[0].State != StepRunning {
		t.Fatalf("step %+v", steps[0])
	}
}

func TestFailedOrReleasedAttemptDropsUndispatchedIntents(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	id, err := e.store.Intend(e.ctx, scope, h, intent("a", Usage{InputTokens: 10, OutputTokens: 10}))
	must(t, err)
	must(t, e.store.Release(e.ctx, scope, h, WaitProviderLimit, "rate limited"))
	a, _ := e.store.GetAction(e.ctx, scope, id)
	led, _ := e.store.Ledger(e.ctx, scope)
	if a.State != ActionRevoked || led.Reserved != (Usage{}) {
		t.Fatalf("after release: action %s ledger %+v", a.State, led)
	}
	must(t, e.store.Contain(e.ctx, scope, h.Attempt, "s"))
	h2 := e.claim(scope, "reproduce", "runner-a", "ws-2")
	id2, err := e.store.Intend(e.ctx, scope, h2, intent("b", Usage{InputTokens: 10, OutputTokens: 10}))
	must(t, err)
	must(t, e.store.Complete(e.ctx, scope, h2, AttemptResult{Outcome: OutcomeFailure, Detail: "no"}))
	a, _ = e.store.GetAction(e.ctx, scope, id2)
	led, _ = e.store.Ledger(e.ctx, scope)
	if a.State != ActionRevoked || led.Reserved != (Usage{}) {
		t.Fatalf("after failure: action %s ledger %+v", a.State, led)
	}
}

func TestConcurrencyCaps(t *testing.T) {
	e := newEnv(t)
	spec := softwareSpec(SoftwareSteps(false))
	spec.Steps = []StepSpec{{Key: "a", Capability: CapReproduce, Version: 1}, {Key: "b", Capability: CapReproduce, Version: 1}, {Key: "c", Capability: CapReproduce, Version: 1}}
	_, scope := e.createJob(spec)
	e.claim(scope, "a", "r1", "ws-a")
	e.claim(scope, "b", "r2", "ws-b")
	_, err := e.store.Claim(e.ctx, scope, "c", "r3", "ws-c")
	wantCode(t, err, CodeQuota)
	// The account cap counts other jobs of the same account.
	_, scope2 := e.createJob(spec)
	_, err = e.store.Claim(e.ctx, scope2, "a", "r4", "ws-a")
	wantCode(t, err, CodeQuota)
}

func TestConcurrentClaimsOneWinner(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	const n = 12
	var wg sync.WaitGroup
	results := make([]error, n)
	handles := make([]Handle, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			handles[i], results[i] = e.store.Claim(context.Background(), scope, "reproduce", "runner", "ws-"+itoa(i))
		}(i)
	}
	wg.Wait()
	won := 0
	for i, err := range results {
		if err == nil {
			won++
			continue
		}
		if c := CodeOf(err); c != CodeState && c != CodeContainment {
			t.Fatalf("claim %d: %v", i, err)
		}
	}
	if won != 1 {
		t.Fatalf("%d winners", won)
	}
	steps, _ := e.store.Steps(e.ctx, scope)
	if steps[0].Fence != 1 || steps[0].Attempts != 1 {
		t.Fatalf("step %+v", steps[0])
	}
}

func TestConcurrentIntentsStayUnderBudget(t *testing.T) {
	e := newEnv(t)
	spec := softwareSpec(SoftwareSteps(false))
	spec.Policy.Job.Calls = 5
	_, scope := e.createJob(spec)
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	const n = 16
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = e.store.Intend(context.Background(), scope, h, IntentSpec{Key: "k" + itoa(i), Operation: OpProviderCall,
				Payload: []byte(`{"task":"x","prompt":"` + itoa(i) + `"}`), Reserve: Usage{InputTokens: 1, OutputTokens: 1}})
		}(i)
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		} else {
			wantCode(t, err, CodeBudget)
		}
	}
	led, _ := e.store.Ledger(e.ctx, scope)
	if ok != 5 || led.Reserved.Calls != 5 {
		t.Fatalf("%d admitted, ledger %+v", ok, led)
	}
}

func TestRenewRechecksAuthority(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	e.auth.Amend(grant)
	_, err := e.store.Renew(e.ctx, scope, h)
	wantCode(t, err, CodeGrantStale)
	if j := e.job(scope); j.State != JobRunning {
		t.Fatalf("stale grant changed job to %s", j.State)
	}
	// Only Resume moves the snapshot, after its own online check.
	must(t, e.store.Close())
	e.open()
	if _, err := e.store.Renew(e.ctx, scope, h); err != nil {
		t.Fatal(err)
	}
	e.auth.RotateEpoch()
	_, err = e.store.Renew(e.ctx, scope, h)
	wantCode(t, err, CodeGrantStale)
	e.auth.Revoke(grant)
	_, err = e.store.Renew(e.ctx, scope, h)
	wantCode(t, err, CodeGrantRevoked)
	j := e.job(scope)
	if j.State != JobCancelled {
		t.Fatalf("revocation left job %s", j.State)
	}
	if !e.hasEvent(scope, "job.cancelled") {
		t.Fatal("no cancel event")
	}
	atts, _ := e.store.Attempts(e.ctx, scope)
	if atts[0].State != AttemptStopping {
		t.Fatalf("attempt %+v", atts[0])
	}
}

// laggedAuthority answers like the fake but as if the answer had taken
// lag to arrive, so the admission is already stale when compared.
type laggedAuthority struct {
	inner Authority
	lag   time.Duration
}

func (l laggedAuthority) Introspect(ctx context.Context, req AdmissionRequest) (Admission, error) {
	a, err := l.inner.Introspect(ctx, req)
	a.IssuedAt, a.ExpiresAt = a.IssuedAt.Add(-l.lag), a.ExpiresAt.Add(-l.lag)
	return a, err
}

func TestAdmissionWindow(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	e.store.auth = laggedAuthority{e.auth, 6 * time.Second}
	_, err := e.store.Renew(e.ctx, scope, h)
	wantCode(t, err, CodeAdmissionExpired)
	e.store.auth = NewFakeAuthority(e.clock, 10*time.Second)
	e.store.auth.(*FakeAuthority).Issue(grant, Grant{Account: acctA, Operations: map[Operation]bool{OpAttemptContinue: true}})
	_, err = e.store.Renew(e.ctx, scope, h)
	wantCode(t, err, CodeAdmissionExpired)
	e.store.auth = e.auth
	if _, err := e.store.Renew(e.ctx, scope, h); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptTimeCap(t *testing.T) {
	e := newEnv(t)
	spec := softwareSpec(SoftwareSteps(false))
	spec.Policy.AttemptSeconds = 90
	_, scope := e.createJob(spec)
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	e.clock.Advance(50 * time.Second)
	if _, err := e.store.Renew(e.ctx, scope, h); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(50 * time.Second)
	_, err := e.store.Renew(e.ctx, scope, h)
	wantCode(t, err, CodeQuota)
}
