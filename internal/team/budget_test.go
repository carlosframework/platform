package team

import (
	"math"
	"testing"
)

func intent(key string, reserve Usage) IntentSpec {
	return IntentSpec{Key: key, Operation: OpProviderCall, Payload: []byte(`{"task":"implement","prompt":"` + key + `"}`), Reserve: reserve}
}

func TestReservationLimitsAndOverflow(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	_, err := e.store.Intend(e.ctx, scope, h, intent("big-in", Usage{InputTokens: 32_001, OutputTokens: 10}))
	wantCode(t, err, CodeBudget)
	_, err = e.store.Intend(e.ctx, scope, h, intent("big-out", Usage{InputTokens: 10, OutputTokens: 4_001}))
	wantCode(t, err, CodeBudget)
	_, err = e.store.Intend(e.ctx, scope, h, intent("neg", Usage{InputTokens: -1}))
	wantCode(t, err, CodeInvalid)
	_, err = e.store.Intend(e.ctx, scope, h, intent("overflow", Usage{InputTokens: 10, OutputTokens: 10, CostMicros: math.MaxInt64}))
	wantCode(t, err, CodeOverflow)
	led, _ := e.store.Ledger(e.ctx, scope)
	if led.Reserved != (Usage{}) {
		t.Fatalf("refused intents reserved %+v", led)
	}
	acts, _ := e.store.Actions(e.ctx, scope)
	if len(acts) != 0 {
		t.Fatalf("refused intents wrote %d actions", len(acts))
	}
	// The pilot ceilings: 24 calls, 200k input, 40k output.
	for i := 0; i < 6; i++ {
		if _, err := e.store.Intend(e.ctx, scope, h, intent("max"+itoa(i), Usage{InputTokens: 32_000, OutputTokens: 4_000})); err != nil {
			t.Fatalf("intent %d: %v", i, err)
		}
	}
	_, err = e.store.Intend(e.ctx, scope, h, intent("over-input", Usage{InputTokens: 32_000, OutputTokens: 1}))
	wantCode(t, err, CodeBudget)
	led, _ = e.store.Ledger(e.ctx, scope)
	if led.Reserved.InputTokens != 192_000 || led.Reserved.Calls != 6 || led.Reserved.CostMicros != 6*(32_000*3+4_000*15+1000) {
		t.Fatalf("ledger %+v", led)
	}
	// The currency cap is explicit and enforced on its own (fresh account,
	// so the token ledger above does not interfere).
	e.auth.Issue("grant-b", Grant{Account: acctB, Operations: map[Operation]bool{OpProviderCall: true, OpJobContinue: true, OpAttemptContinue: true}})
	spec := softwareSpec(SoftwareSteps(false))
	spec.Account, spec.GrantRef = acctB, "grant-b"
	spec.Policy = DefaultPolicy(2_000, testRates())
	_, scope2 := e.createJob(spec)
	h2, err := e.store.Claim(e.ctx, scope2, "reproduce", "runner-b", "ws-1")
	must(t, err)
	_, err = e.store.Intend(e.ctx, scope2, h2, intent("costly", Usage{InputTokens: 1000, OutputTokens: 0}))
	wantCode(t, err, CodeBudget)
	if _, err := e.store.Intend(e.ctx, scope2, h2, intent("cheap", Usage{InputTokens: 100, OutputTokens: 10})); err != nil {
		t.Fatal(err)
	}
}

func TestSettlementRules(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	id, err := e.store.Intend(e.ctx, scope, h, intent("a", Usage{InputTokens: 100, OutputTokens: 50}))
	must(t, err)
	d, err := e.store.Admit(e.ctx, scope, id)
	must(t, err)
	if d.Action != id || d.Hash == "" {
		t.Fatalf("dispatch %+v", d)
	}
	// Unknown usage keeps the reservation open; the action is still done.
	must(t, e.store.Record(e.ctx, scope, id, Receipt{ID: "r-1", Outcome: OutcomeSuccess, Provider: "fake-a"}))
	led, _ := e.store.Ledger(e.ctx, scope)
	if led.Reserved.Calls != 1 || led.Spent.Calls != 0 {
		t.Fatalf("ledger %+v", led)
	}
	a, _ := e.store.GetAction(e.ctx, scope, id)
	if a.State != ActionSucceeded {
		t.Fatalf("action %s", a.State)
	}
	// Late usage under the same receipt settles exactly once.
	usage := &Usage{Calls: 1, InputTokens: 80, OutputTokens: 40, CostMicros: 1000}
	must(t, e.store.Record(e.ctx, scope, id, Receipt{ID: "r-1", Outcome: OutcomeSuccess, Provider: "fake-a", Usage: usage}))
	must(t, e.store.Record(e.ctx, scope, id, Receipt{ID: "r-1", Outcome: OutcomeSuccess, Provider: "fake-a", Usage: usage}))
	led, _ = e.store.Ledger(e.ctx, scope)
	if led.Reserved.Calls != 0 || led.Spent != *usage {
		t.Fatalf("ledger %+v", led)
	}
	other := &Usage{Calls: 1, InputTokens: 81, OutputTokens: 40, CostMicros: 1000}
	wantCode(t, e.store.Record(e.ctx, scope, id, Receipt{ID: "r-1", Outcome: OutcomeSuccess, Provider: "fake-a", Usage: other}), CodeReceiptConflict)
	wantCode(t, e.store.Record(e.ctx, scope, id, Receipt{ID: "r-2", Outcome: OutcomeSuccess, Provider: "fake-a", Usage: usage}), CodeReceiptConflict)
	wantCode(t, e.store.Record(e.ctx, scope, id, Receipt{ID: "r-1", Outcome: OutcomeFailure, Provider: "fake-a"}), CodeReceiptConflict)
	wantCode(t, e.store.Record(e.ctx, scope, id, Receipt{Outcome: OutcomeSuccess}), CodeInvalid)
	wantCode(t, e.store.Record(e.ctx, scope, id, Receipt{ID: "x", Outcome: "maybe"}), CodeUnknownKind)
	// A receipt for an action never admitted is refused.
	id2, err := e.store.Intend(e.ctx, scope, h, intent("b", Usage{InputTokens: 100, OutputTokens: 50}))
	must(t, err)
	wantCode(t, e.store.Record(e.ctx, scope, id2, Receipt{ID: "r-3", Outcome: OutcomeSuccess}), CodeState)
}

func TestLateUsageAfterCancelAndAuditedSettlement(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	dispatched, err := e.store.Intend(e.ctx, scope, h, intent("a", Usage{InputTokens: 100, OutputTokens: 50}))
	must(t, err)
	_, err = e.store.Admit(e.ctx, scope, dispatched)
	must(t, err)
	pending, err := e.store.Intend(e.ctx, scope, h, intent("b", Usage{InputTokens: 100, OutputTokens: 50}))
	must(t, err)
	rep, err := e.store.Cancel(e.ctx, scope, "paul", "stop")
	must(t, err)
	if len(rep.InFlight) != 1 || rep.InFlight[0] != dispatched || len(rep.Revoked) != 1 || rep.Revoked[0] != pending || rep.OpenReserved.Calls != 1 {
		t.Fatalf("cancel %+v", rep)
	}
	_, err = e.store.Admit(e.ctx, scope, pending)
	wantCode(t, err, CodeState)
	// Late receipt for the in-flight action settles; the job stays cancelled.
	usage := &Usage{Calls: 1, InputTokens: 90, OutputTokens: 45, CostMicros: 900}
	must(t, e.store.Record(e.ctx, scope, dispatched, Receipt{ID: "late", Outcome: OutcomeSuccess, Provider: "fake-a", Usage: usage}))
	led, _ := e.store.Ledger(e.ctx, scope)
	if led.Reserved != (Usage{}) || led.Spent != *usage {
		t.Fatalf("ledger %+v", led)
	}
	if j := e.job(scope); j.State != JobCancelled || j.Outcome != "stop" {
		t.Fatalf("job %+v", j)
	}
	// Audited settlement: only open rows, only at the reserved maximum.
	_, scope2 := e.createJob(softwareSpec(SoftwareSteps(false)))
	must(t, e.store.Contain(e.ctx, scope, h.Attempt, "s"))
	h2 := e.claim(scope2, "reproduce", "runner-b", "ws-1")
	id, err := e.store.Intend(e.ctx, scope2, h2, intent("c", Usage{InputTokens: 100, OutputTokens: 50}))
	must(t, err)
	_, err = e.store.Admit(e.ctx, scope2, id)
	must(t, err)
	must(t, e.store.Lost(e.ctx, scope2, id, "timeout"))
	res, _ := e.store.Reservations(e.ctx, scope2)
	_, err = e.store.SettleAudited(e.ctx, scope2, res[0].ID, "", "x")
	wantCode(t, err, CodeInvalid)
	_, err = e.store.SettleAudited(e.ctx, scope, res[0].ID, "ops", "wrong job")
	wantCode(t, err, CodeScope)
	r, err := e.store.SettleAudited(e.ctx, scope2, res[0].ID, "ops", "provider dashboard shows no record")
	must(t, err)
	if r.State != ReservationSettledAudited || r.Settled != r.Reserved || r.SettledBy != "operator:ops" {
		t.Fatalf("audited %+v", r)
	}
	_, err = e.store.SettleAudited(e.ctx, scope2, res[0].ID, "ops", "again")
	wantCode(t, err, CodeState)
	// A receipt arriving after the audit cannot reset the charge.
	wantCode(t, e.store.Record(e.ctx, scope2, id, Receipt{ID: "late", Outcome: OutcomeSuccess, Usage: &Usage{Calls: 1}}), CodeReceiptConflict)
	// The action itself is still uncertain: the audit charged, it did not decide.
	a, _ := e.store.GetAction(e.ctx, scope2, id)
	if a.State != ActionUncertain {
		t.Fatalf("action %s", a.State)
	}
	if !e.hasEvent(scope2, "ledger.settled_audited") {
		t.Fatal("no audit event")
	}
}
