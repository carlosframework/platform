package team

import (
	"context"
	"strings"
	"testing"
)

func TestIntentKeyIsBoundToItsPayload(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	a, err := e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "k", Operation: OpProviderCall, Payload: []byte(`{"task":"implement", "prompt": "p"}`), Reserve: Usage{InputTokens: 1, OutputTokens: 1}})
	must(t, err)
	// Same payload, other spelling: same action, no second reservation.
	b, err := e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "k", Operation: OpProviderCall, Payload: []byte(`{ "prompt":"p","task":"implement" }`), Reserve: Usage{InputTokens: 5, OutputTokens: 5}})
	must(t, err)
	if a != b {
		t.Fatalf("retry made a new action %d != %d", a, b)
	}
	res, _ := e.store.Reservations(e.ctx, scope)
	if len(res) != 1 || res[0].Reserved.InputTokens != 1 {
		t.Fatalf("reservations %+v", res)
	}
	_, err = e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "k", Operation: OpProviderCall, Payload: []byte(`{"task":"implement","prompt":"q"}`), Reserve: Usage{InputTokens: 1, OutputTokens: 1}})
	wantCode(t, err, CodeConflict)
	_, err = e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "k2", Operation: OpProviderCall, Payload: []byte(`["not","an","object"]`)})
	wantCode(t, err, CodeInvalid)
	_, err = e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "k3", Operation: "shell.exec", Payload: []byte(`{}`)})
	wantCode(t, err, CodeUnknownKind)
	_, err = e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "k4", Operation: OpJobContinue, Payload: []byte(`{}`)})
	wantCode(t, err, CodeUnknownKind)
	_, err = e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "k5", Operation: OpProviderCall, Payload: []byte(`{"task":"` + strings.Repeat("x", MaxPayloadBytes) + `"}`)})
	wantCode(t, err, CodeSize)
	_, err = e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "", Operation: OpProviderCall, Payload: []byte(`{}`)})
	wantCode(t, err, CodeInvalid)
	// After success the key still answers the same action, and it cannot be re-admitted.
	rc, err := e.store.Dispatch(e.ctx, scope, a)
	must(t, err)
	c, err := e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "k", Operation: OpProviderCall, Payload: []byte(`{"task":"implement","prompt":"p"}`), Reserve: Usage{InputTokens: 1, OutputTokens: 1}})
	must(t, err)
	if c != a {
		t.Fatalf("after success key gave %d", c)
	}
	_, err = e.store.Admit(e.ctx, scope, a)
	wantCode(t, err, CodeState)
	if e.impl.Calls() != 1 || rc.ID == "" {
		t.Fatalf("provider ran %d times", e.impl.Calls())
	}
}

func TestPublicationIsBoundToTargetAndCandidate(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	w := e.workflow(scope)
	repro, _, err := w.Reproduce(e.ctx, []byte(FixtureBaseSource))
	must(t, err)
	cand, err := w.Implement(e.ctx, "implement", "ws-implement-1")
	must(t, err)
	_, err = w.ReviewCandidate(e.ctx, "ws-review-1", cand)
	must(t, err)
	_, err = w.Verify(e.ctx, repro, cand)
	must(t, err)
	h := e.claim(scope, "publish", "runner-a", "ws-publish-1")
	try := func(repo, ref, head string) error {
		_, err := e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "pub/" + repo + ref + short(head), Operation: OpForgePublish,
			Payload: mustJSON(publication{Repository: repo, Ref: ref, Head: head})})
		return err
	}
	wantCode(t, try("example/other", "team/fix-sum", cand.Hash), CodeScope)
	wantCode(t, try("example/shop", "main", cand.Hash), CodeScope)
	wantCode(t, try("example/shop", "team/fix-sum", hashBytes([]byte("something else"))), CodeEvidence)
	_, err = e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "pub/x", Operation: OpForgePublish, Payload: []byte(`{"repository":"example/shop","ref":"team/fix-sum","head":"` + cand.Hash + `","force":true}`)})
	wantCode(t, err, CodeInvalid)
	must(t, try("example/shop", "team/fix-sum", cand.Hash))
	acts, _ := e.store.Actions(e.ctx, scope)
	if len(acts) != 3 { // implement, review and the accepted publication
		t.Fatalf("%d actions", len(acts))
	}
}

func TestLostReplyNeverReplaysBlind(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	// Paid inference (unsafe class): a lost reply stays uncertain with no
	// definitive answer, keeps its reservation and parks the job.
	e.impl.SetLoseReply(true)
	id, err := e.store.Intend(e.ctx, scope, h, intent("call", Usage{InputTokens: 100, OutputTokens: 50}))
	must(t, err)
	_, err = e.store.Dispatch(e.ctx, scope, id)
	wantCode(t, err, CodeUncertain)
	if e.impl.Calls() != 1 {
		t.Fatalf("provider ran %d times", e.impl.Calls())
	}
	_, err = e.store.Reconcile(e.ctx, scope, id)
	wantCode(t, err, CodeUncertain)
	_, err = e.store.Dispatch(e.ctx, scope, id)
	wantCode(t, err, CodeState)
	_, err = e.store.Intend(e.ctx, scope, h, intent("call", Usage{InputTokens: 100, OutputTokens: 50}))
	wantCode(t, err, CodeUncertain)
	if j := e.job(scope); j.State != JobWaiting || j.Wait != WaitUncertainOutcome {
		t.Fatalf("job %s/%s", j.State, j.Wait)
	}
	led, _ := e.store.Ledger(e.ctx, scope)
	if led.Reserved.Calls != 1 {
		t.Fatalf("ledger %+v", led)
	}
	if e.impl.Calls() != 1 {
		t.Fatalf("provider ran %d times after reconcile attempts", e.impl.Calls())
	}
	// A job waiting on an uncertain outcome is not claimable either.
	_, err = e.store.Claim(e.ctx, scope, "reproduce", "runner-b", "ws-2")
	wantCode(t, err, CodeState)
	// The runner cannot finish around it.
	wantCode(t, e.store.Complete(e.ctx, scope, h, AttemptResult{Outcome: OutcomeSuccess}), CodeState)
	wantCode(t, e.store.Release(e.ctx, scope, h, WaitProviderLimit, "x"), CodeState)
	// Cancel reports it in flight; the late receipt still settles.
	rep, err := e.store.Cancel(e.ctx, scope, "paul", "give up")
	must(t, err)
	if len(rep.InFlight) != 1 {
		t.Fatalf("cancel %+v", rep)
	}
	must(t, e.store.Record(e.ctx, scope, id, Receipt{ID: "late", Outcome: OutcomeSuccess, Provider: "fake-a", Usage: &Usage{Calls: 1, InputTokens: 10, OutputTokens: 5, CostMicros: 7}}))
	led, _ = e.store.Ledger(e.ctx, scope)
	if led.Reserved.Calls != 0 || led.Spent.CostMicros != 7 {
		t.Fatalf("ledger %+v", led)
	}
}

func TestReconcileWithoutReceiptNeverRedispatches(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	id, err := e.store.Intend(e.ctx, scope, h, intent("lost", Usage{InputTokens: 10, OutputTokens: 10}))
	must(t, err)
	_, err = e.store.Admit(e.ctx, scope, id)
	must(t, err)
	must(t, e.store.Lost(e.ctx, scope, id, "reply lost"))
	_, err = e.store.Reconcile(e.ctx, scope, id)
	wantCode(t, err, CodeUncertain)
	_, err = e.store.Dispatch(e.ctx, scope, id)
	wantCode(t, err, CodeState)
	_, err = e.store.Cancel(e.ctx, scope, "operator", "stop")
	must(t, err)
	rows, err := e.store.Reservations(e.ctx, scope)
	must(t, err)
	if len(rows) != 1 || rows[0].State != ReservationOpen {
		t.Fatalf("lost usage was released: %+v", rows)
	}
}

func TestCancelSerialisesWithAdmission(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	id, err := e.store.Intend(e.ctx, scope, h, intent("a", Usage{InputTokens: 1, OutputTokens: 1}))
	must(t, err)
	// Cancel between the authority answer and the admission transaction:
	// the stored revision moved, so the admission is refused.
	e.store.auth = authorityHook{inner: e.auth, before: func() {
		if _, err := e.store.Cancel(e.ctx, scope, "paul", "race"); err != nil {
			t.Error(err)
		}
	}}
	_, err = e.store.Admit(e.ctx, scope, id)
	if c := CodeOf(err); c != CodeRevision && c != CodeState {
		t.Fatalf("admit after racing cancel: %v", err)
	}
	a, _ := e.store.GetAction(e.ctx, scope, id)
	if a.State != ActionRevoked {
		t.Fatalf("action %s", a.State)
	}
	if e.impl.Calls() != 0 {
		t.Fatal("provider ran")
	}
}

// authorityHook runs before between introspection and the caller's
// transaction, to open the race window on purpose.
type authorityHook struct {
	inner  Authority
	before func()
}

func (a authorityHook) Introspect(ctx context.Context, req AdmissionRequest) (Admission, error) {
	adm, err := a.inner.Introspect(ctx, req)
	a.before()
	return adm, err
}

func TestRevokedGrantAtAdmission(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	id, err := e.store.Intend(e.ctx, scope, h, intent("a", Usage{InputTokens: 1, OutputTokens: 1}))
	must(t, err)
	e.auth.Revoke(grant)
	_, err = e.store.Admit(e.ctx, scope, id)
	wantCode(t, err, CodeGrantRevoked)
	if j := e.job(scope); j.State != JobCancelled {
		t.Fatalf("job %s", j.State)
	}
	a, _ := e.store.GetAction(e.ctx, scope, id)
	if a.State != ActionRevoked {
		t.Fatalf("action %s", a.State)
	}
	led, _ := e.store.Ledger(e.ctx, scope)
	if led.Reserved != (Usage{}) {
		t.Fatalf("ledger %+v", led)
	}
}
