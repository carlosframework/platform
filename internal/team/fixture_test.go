package team

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestFixture is the visible end-to-end run: go test ./internal/team/
// -run TestFixture -v prints the transcript of every case.
func TestFixture(t *testing.T) {
	t.Run("software_fix_succeeds", func(t *testing.T) {
		e := newEnv(t)
		_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
		w := e.workflow(scope)
		repro, base, err := w.Reproduce(e.ctx, []byte(FixtureBaseSource))
		must(t, err)
		if base.Outcome != CheckFail || base.TestsRun != 3 || base.TestsFailed != 2 {
			t.Fatalf("base check %+v", base)
		}
		cand, err := w.Implement(e.ctx, "implement", "ws-implement-1")
		must(t, err)
		_, err = w.ReviewCandidate(e.ctx, "ws-review-1", cand)
		must(t, err)
		cr, err := w.Verify(e.ctx, repro, cand)
		must(t, err)
		if cr.Outcome != CheckPass || cr.TestsRun != 3 {
			t.Fatalf("candidate check %+v", cr)
		}
		_, _, err = w.Publish(e.ctx, cand)
		must(t, err)
		rep, err := w.Conclude(e.ctx)
		must(t, err)
		if !rep.Satisfied || rep.Candidate != cand.Hash || rep.Reproduction != repro.Hash || rep.PublishReceipt == "" {
			t.Fatalf("report %+v", rep)
		}
		if j := e.job(scope); j.State != JobSucceeded {
			t.Fatalf("job %s", j.State)
		}
		led, err := e.store.Ledger(e.ctx, scope)
		must(t, err)
		if led.Reserved != (Usage{}) || led.Spent.Calls != 4 || led.Spent.CostMicros == 0 {
			t.Fatalf("ledger %+v", led)
		}
		if e.tracker.Events() != 1 {
			t.Fatalf("tracker events %d", e.tracker.Events())
		}
		t.Logf("ledger: spent=%+v open=%+v; authority introspections=%d", led.Spent, led.Reserved, e.auth.Calls())
	})

	t.Run("weakened_reproduction", func(t *testing.T) {
		e := newEnv(t)
		e.impl.Respond("implement", "func Sum(a, b int) int { return 5 }") // passes only sum_2_3
		_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
		w := e.workflow(scope)
		repro, _, err := w.Reproduce(e.ctx, []byte(FixtureBaseSource))
		must(t, err)
		// The implementer cannot replace the reproduction: wrong capability.
		h := e.claim(scope, "implement", "runner-a", "ws-implement-1")
		_, err = e.store.Register(e.ctx, scope, h, ArtifactSpec{Role: RoleReproduction, MediaType: "application/json", Payload: mustJSON([]FixtureCase{{Name: "sum_2_3", A: 2, B: 3, Want: 5}}),
			Provenance: Provenance{Producer: "runner-a", Provider: "fake-a", Context: "ctx-implement"}})
		wantCode(t, err, CodeScope)
		t.Logf("implementer registering a reproduction: %v", err)
		cand, err := e.store.Register(e.ctx, scope, h, ArtifactSpec{Role: RoleCandidate, MediaType: "text/x-fixture", Payload: []byte("func Sum(a, b int) int { return 5 }"),
			Provenance: Provenance{Producer: "runner-a", Provider: "fake-a", Context: "ctx-implement"}})
		must(t, err)
		// Once a candidate exists the reproduction is frozen even for reproduce.
		must(t, w.finish(e.ctx, h, AttemptResult{Outcome: OutcomeSuccess}))
		_, err = w.ReviewCandidate(e.ctx, "ws-review-1", cand)
		must(t, err)
		hv := e.claim(scope, "verify", "runner-c", "ws-verify-1")
		weak := mustJSON([]FixtureCase{{Name: "sum_2_3", A: 2, B: 3, Want: 5}})
		weakResult := RunCheck(weak, cand.Payload)
		t.Logf("weakened reproduction on candidate: %s run=%d failed=%d", weakResult.Outcome, weakResult.TestsRun, weakResult.TestsFailed)
		_, err = e.store.Register(e.ctx, scope, hv, ArtifactSpec{Role: RoleCandidateResult, MediaType: "application/json", Payload: mustJSON(weakResult),
			Provenance: Provenance{Producer: "runner-c", Provider: "fixture-check", Context: "ctx-verify"}})
		wantCode(t, err, CodeEvidence)
		t.Logf("registering the weakened result: %v", err)
		frozen, err := e.store.Artifact(e.ctx, scope, repro.ID)
		must(t, err)
		real := RunCheck(frozen.Payload, cand.Payload)
		t.Logf("frozen reproduction on candidate: %s run=%d failed=%d %q", real.Outcome, real.TestsRun, real.TestsFailed, real.FailureMessage)
		_, err = e.store.Register(e.ctx, scope, hv, ArtifactSpec{Role: RoleCandidateResult, MediaType: "application/json", Payload: mustJSON(real),
			Provenance: Provenance{Producer: "runner-c", Provider: "fixture-check", Context: "ctx-verify"}})
		must(t, err)
		must(t, w.finish(e.ctx, hv, AttemptResult{Outcome: OutcomeFailure, Detail: "candidate fails frozen reproduction"}))
		rep, err := w.Conclude(e.ctx)
		wantCode(t, err, CodeEvidence)
		if rep.Satisfied || e.job(scope).State != JobFailed {
			t.Fatalf("report %+v", rep)
		}
	})

	t.Run("stale_review_after_candidate_edit", func(t *testing.T) {
		e := newEnv(t)
		_, scope := e.createJob(softwareSpec(SoftwareSteps(true)))
		w := e.workflow(scope)
		repro, _, err := w.Reproduce(e.ctx, []byte(FixtureBaseSource))
		must(t, err)
		c1, err := w.Implement(e.ctx, "implement", "ws-implement-1")
		must(t, err)
		_, err = w.ReviewCandidate(e.ctx, "ws-review-1", c1)
		must(t, err)
		e.impl.Respond("implement", "func Sum(a, b int) int { return b + a }")
		c2, err := w.Implement(e.ctx, "rework", "ws-rework-1")
		must(t, err)
		if c2.Hash == c1.Hash {
			t.Fatal("rework produced the reviewed candidate")
		}
		cr, err := w.Verify(e.ctx, repro, c2)
		must(t, err)
		if cr.Outcome != CheckPass {
			t.Fatalf("rework check %+v", cr)
		}
		_, _, err = w.Publish(e.ctx, c2)
		must(t, err)
		rep, err := w.Conclude(e.ctx)
		wantCode(t, err, CodeEvidence)
		if rep.Satisfied || rep.Candidate != c2.Hash {
			t.Fatalf("report %+v", rep)
		}
	})

	t.Run("reviewer_rejects_or_is_not_independent", func(t *testing.T) {
		e := newEnv(t)
		e.reviewer.Respond("review", "reject: the change widens Sum beyond the symptom")
		_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
		w := e.workflow(scope)
		_, _, err := w.Reproduce(e.ctx, []byte(FixtureBaseSource))
		must(t, err)
		cand, err := w.Implement(e.ctx, "implement", "ws-implement-1")
		must(t, err)
		// A review from the implementer's own provider and context is refused.
		h := e.claim(scope, "review", "runner-a", "ws-self-review")
		_, err = e.store.Register(e.ctx, scope, h, ArtifactSpec{Role: RoleReview, MediaType: "application/json", Payload: mustJSON(Review{SubjectHash: cand.Hash, Verdict: VerdictApprove}),
			Provenance: Provenance{Producer: "runner-a", Provider: "fake-a", Context: "ctx-implement"}})
		wantCode(t, err, CodeEvidence)
		t.Logf("self-review refused: %v", err)
		must(t, e.store.Release(e.ctx, scope, h, WaitRunnerUnavailable, "self review refused"))
		must(t, e.store.Contain(e.ctx, scope, h.Attempt, "supervisor"))
		_, err = w.ReviewCandidate(e.ctx, "ws-review-1", cand)
		must(t, err)
		rep, err := w.Conclude(e.ctx)
		wantCode(t, err, CodeEvidence)
		if rep.Satisfied || rep.Reason != "review verdict reject" {
			t.Fatalf("report %+v", rep)
		}
	})

	t.Run("reviewer_unavailable_then_back", func(t *testing.T) {
		e := newEnv(t)
		_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
		w := e.workflow(scope)
		repro, _, err := w.Reproduce(e.ctx, []byte(FixtureBaseSource))
		must(t, err)
		cand, err := w.Implement(e.ctx, "implement", "ws-implement-1")
		must(t, err)
		e.reviewer.SetUnavailable(true)
		_, err = w.ReviewCandidate(e.ctx, "ws-review-1", cand)
		if err == nil {
			t.Fatal("review succeeded without a provider")
		}
		if j := e.job(scope); j.State != JobWaiting || j.Wait != WaitProviderLimit {
			t.Fatalf("job %s/%s", j.State, j.Wait)
		}
		t.Logf("job waiting: %s", e.job(scope).Wait)
		led, _ := e.store.Ledger(e.ctx, scope)
		if led.Reserved != (Usage{}) {
			t.Fatalf("refused call left a reservation open: %+v", led)
		}
		e.reviewer.SetUnavailable(false)
		_, err = w.ReviewCandidate(e.ctx, "ws-review-2", cand)
		must(t, err)
		_, err = w.Verify(e.ctx, repro, cand)
		must(t, err)
		_, _, err = w.Publish(e.ctx, cand)
		must(t, err)
		rep, err := w.Conclude(e.ctx)
		must(t, err)
		if !rep.Satisfied {
			t.Fatalf("report %+v", rep)
		}
	})

	t.Run("lost_publication_reply", func(t *testing.T) {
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
		e.forge.SetLoseReply(true)
		h, id, err := w.Publish(e.ctx, cand)
		wantCode(t, err, CodeUncertain)
		if j := e.job(scope); j.State != JobWaiting || j.Wait != WaitUncertainOutcome {
			t.Fatalf("job %s/%s", j.State, j.Wait)
		}
		// Same key again: no blind replay, no second reservation.
		job := e.job(scope)
		payload := mustJSON(publication{Repository: job.Target.Repository, Ref: job.Target.Ref, Head: cand.Hash})
		_, err = e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "publish/" + short(cand.Hash), Operation: OpForgePublish, Payload: payload})
		wantCode(t, err, CodeUncertain)
		_, err = e.store.Admit(e.ctx, scope, id)
		wantCode(t, err, CodeState)
		wantCode(t, e.store.Complete(e.ctx, scope, h, AttemptResult{Outcome: OutcomeSuccess}), CodeState)
		t.Logf("publish uncertain: replay refused, completion refused, job %s/%s", e.job(scope).State, e.job(scope).Wait)
		e.forge.SetLoseReply(false)
		a, err := e.store.Reconcile(e.ctx, scope, id)
		must(t, err)
		if a.State != ActionSucceeded || a.Receipt == nil {
			t.Fatalf("after reconcile %+v", a)
		}
		t.Logf("reconciled by forge receipt %s; job %s", a.Receipt.ID, e.job(scope).State)
		if j := e.job(scope); j.State != JobRunning {
			t.Fatalf("job %s", j.State)
		}
		must(t, w.FinishPublish(e.ctx, h, cand, *a.Receipt))
		rep, err := w.Conclude(e.ctx)
		must(t, err)
		if !rep.Satisfied || rep.PublishReceipt != a.Receipt.ID {
			t.Fatalf("report %+v", rep)
		}
		if _, ok := e.forge.Published("publish/" + short(cand.Hash)); !ok {
			t.Fatal("forge lost the publication")
		}
	})

	t.Run("cancel_then_clean_restart", func(t *testing.T) {
		e := newEnv(t)
		_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
		w := e.workflow(scope)
		_, _, err := w.Reproduce(e.ctx, []byte(FixtureBaseSource))
		must(t, err)
		h := e.claim(scope, "implement", "runner-a", "ws-implement-1")
		_, _, err = w.call(e.ctx, h, "implement/call-1", "implement", "fix it")
		must(t, err)
		rep, err := e.store.Cancel(e.ctx, scope, "paul", "changed my mind")
		must(t, err)
		t.Logf("cancel: stops pending %v, in flight %v, revoked %v, open %+v", rep.StopsPending, rep.InFlight, rep.Revoked, rep.OpenReserved)
		if len(rep.StopsPending) != 1 || rep.StopsPending[0] != h.Attempt {
			t.Fatalf("report %+v", rep)
		}
		_, err = e.store.Register(e.ctx, scope, h, ArtifactSpec{Role: RoleCandidate, MediaType: "text/x-fixture", Payload: []byte(FixtureFixedSource),
			Provenance: Provenance{Producer: "runner-a", Provider: "fake-a", Context: "ctx"}})
		wantCode(t, err, CodeFence)
		t.Logf("stale worker after cancel: %v", err)
		_, err = e.store.Claim(e.ctx, scope, "review", "runner-b", "ws-review-1")
		wantCode(t, err, CodeState)
		atts, _ := e.store.Attempts(e.ctx, scope)
		if atts[1].State != AttemptStopping || atts[1].StopRequested.IsZero() {
			t.Fatalf("attempt %+v", atts[1])
		}
		must(t, e.store.Contain(e.ctx, scope, h.Attempt, "supervisor"))
		atts, _ = e.store.Attempts(e.ctx, scope)
		if atts[1].State != AttemptStopped || atts[1].StopAcked.IsZero() {
			t.Fatalf("attempt %+v", atts[1])
		}
		must(t, e.store.Close())
		e.open()
		st, err := e.store.Status(e.ctx)
		must(t, err)
		if st.Quarantine || st.AdmissionPaused || st.Incarnation != 2 {
			t.Fatalf("status %+v", st)
		}
		if j := e.job(scope); j.State != JobCancelled {
			t.Fatalf("job %s after restart", j.State)
		}
		t.Logf("clean restart: incarnation %d, job %s", st.Incarnation, e.job(scope).State)
	})

	t.Run("crash_after_publication_before_receipt_recorded", func(t *testing.T) {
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
		job := e.job(scope)
		payload := mustJSON(publication{Repository: job.Target.Repository, Ref: job.Target.Ref, Head: cand.Hash})
		id, err := e.store.Intend(e.ctx, scope, h, IntentSpec{Key: "publish/" + short(cand.Hash), Operation: OpForgePublish, Payload: payload})
		must(t, err)
		d, err := e.store.Admit(e.ctx, scope, id)
		must(t, err)
		_, err = e.forge.Execute(e.ctx, d)
		must(t, err)
		// The forge has the receipt; the store dies before recording it.
		e.crash()
		e.openNoResume()
		w = e.workflow(scope)
		st, _ := e.store.Status(e.ctx)
		if !st.Quarantine || !st.AdmissionPaused {
			t.Fatalf("status after unclean restart %+v", st)
		}
		t.Logf("unclean restart: quarantine %q", st.QuarantineWhy)
		_, err = e.store.Claim(e.ctx, scope, "publish", "runner-x", "ws-x")
		wantCode(t, err, CodeAdmissionPaused)
		rr, err := e.store.Resume(e.ctx)
		must(t, err)
		t.Logf("resume: revalidated %v reconciled %v unresolved %v resumed %v", rr.Revalidated, rr.Reconciled, rr.Unresolved, rr.Resumed)
		if !rr.Resumed || len(rr.Reconciled) != 1 {
			t.Fatalf("resume %+v", rr)
		}
		a, err := e.store.GetAction(e.ctx, scope, id)
		must(t, err)
		if a.State != ActionSucceeded || a.Receipt == nil {
			t.Fatalf("action after receipt recovery: %+v", a)
		}
		must(t, w.FinishPublish(e.ctx, h, cand, *a.Receipt))
		rep, err := w.Conclude(e.ctx)
		must(t, err)
		if !rep.Satisfied {
			t.Fatalf("report %+v", rep)
		}
		led, _ := e.store.Ledger(e.ctx, scope)
		if led.Reserved != (Usage{}) {
			t.Fatalf("open reservations after recovery %+v", led)
		}
	})

	t.Run("stale_snapshot_with_newer_revocation", func(t *testing.T) {
		e := newEnv(t)
		_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
		w := e.workflow(scope)
		_, _, err := w.Reproduce(e.ctx, []byte(FixtureBaseSource))
		must(t, err)
		e.claim(scope, "implement", "runner-a", "ws-implement-1")
		snap := e.snapshot()
		e.auth.Revoke(grant)
		must(t, e.store.Close())
		e.store = nil
		s, err := Open(e.ctx, snap, e.options())
		must(t, err)
		defer s.Close()
		st, _ := s.Status(e.ctx)
		if !st.Quarantine {
			t.Fatalf("restored snapshot not quarantined: %+v", st)
		}
		t.Logf("restored snapshot: quarantine %q", st.QuarantineWhy)
		j, err := s.GetJob(e.ctx, scope)
		must(t, err)
		if j.State != JobRunning {
			t.Fatalf("snapshot job %s", j.State)
		}
		rr, err := s.Resume(e.ctx)
		must(t, err)
		j, _ = s.GetJob(e.ctx, scope)
		t.Logf("resume on snapshot: cancelled %v; job %s (%s)", rr.Cancelled, j.State, j.Outcome)
		if len(rr.Cancelled) != 1 || j.State != JobCancelled {
			t.Fatalf("resume %+v job %s", rr, j.State)
		}
		_, err = s.Claim(e.ctx, scope, "implement", "runner-a", "ws-implement-2")
		wantCode(t, err, CodeAdmissionPaused)
	})

	t.Run("authority_unavailable_fails_closed", func(t *testing.T) {
		e := newEnv(t)
		_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
		w := e.workflow(scope)
		_, _, err := w.Reproduce(e.ctx, []byte(FixtureBaseSource))
		must(t, err)
		h := e.claim(scope, "implement", "runner-a", "ws-implement-1")
		e.auth.SetUnavailable(true)
		_, _, err = w.call(e.ctx, h, "implement/call-1", "implement", "fix it")
		wantCode(t, err, CodeAuthorityUnavailable)
		_, err = e.store.Renew(e.ctx, scope, h)
		wantCode(t, err, CodeAuthorityUnavailable)
		if j := e.job(scope); j.State != JobRunning {
			t.Fatalf("unavailable authority changed the job to %s", j.State)
		}
		a, _ := e.store.Actions(e.ctx, scope)
		if a[0].State != ActionIntent {
			t.Fatalf("action %s", a[0].State)
		}
		t.Logf("authority offline: intent kept at %s, job still %s, nothing revoked", a[0].State, e.job(scope).State)
		must(t, e.store.Close())
		e.store = nil
		s, err := Open(e.ctx, e.path, e.options())
		must(t, err)
		e.store = s
		_, err = s.Resume(e.ctx)
		wantCode(t, err, CodeAuthorityUnavailable)
		st, _ := s.Status(e.ctx)
		if !st.AdmissionPaused {
			t.Fatal("resume with authority offline opened admission")
		}
		e.auth.SetUnavailable(false)
		rr, err := s.Resume(e.ctx)
		must(t, err)
		if !rr.Resumed {
			t.Fatalf("resume %+v", rr)
		}
	})

	t.Run("oficina_reconciliation", func(t *testing.T) {
		e := newEnv(t)
		spec := JobSpec{Account: acctA, Requester: "oficina", GrantRef: grant,
			Target:   TargetBinding{Kind: TargetBusiness, Subject: "ledger-period/2026-10"},
			Evidence: EvidenceRequirement{Predicate: PredicateAttestedReconciliation, RequiredSources: 2},
			Policy:   testPolicy(), Steps: BusinessSteps()}
		_, scope := e.createJob(spec)
		w := e.workflow(scope)
		bank := mustJSON(map[string]any{"source": "bank", "lines": []map[string]any{{"ref": "inv-1", "amount": 1200}, {"ref": "inv-2", "amount": 800}, {"ref": "fee-9", "amount": 15}}})
		ledger := mustJSON(map[string]any{"source": "ledger", "lines": []map[string]any{{"ref": "inv-1", "amount": 1200}, {"ref": "inv-2", "amount": 850}}})
		h := e.claim(scope, "collect", "runner-a", "ws-collect")
		prov := Provenance{Producer: "runner-a", Provider: "fake-a", Context: "ctx-collect"}
		src1, err := e.store.Register(e.ctx, scope, h, ArtifactSpec{Role: RoleSourceRecord, MediaType: "application/json", Payload: bank, Provenance: prov})
		must(t, err)
		src2, err := e.store.Register(e.ctx, scope, h, ArtifactSpec{Role: RoleSourceRecord, MediaType: "application/json", Payload: ledger, Provenance: prov})
		must(t, err)
		t.Logf("collected sources %s %s", short(src1.Hash), short(src2.Hash))
		must(t, w.finish(e.ctx, h, AttemptResult{Outcome: OutcomeSuccess, Detail: "2 sources"}))
		h = e.claim(scope, "reconcile", "runner-a", "ws-reconcile")
		_, _, err = w.call(e.ctx, h, "reconcile/call-1", "reconcile", "compare bank and ledger")
		must(t, err)
		// A reconciliation that hides discrepancies is refused.
		_, err = e.store.Register(e.ctx, scope, h, ArtifactSpec{Role: RoleReconciliation, MediaType: "application/json",
			Payload: []byte(`{"source_hashes":["` + src1.Hash + `","` + src2.Hash + `"],"matched":1}`), Provenance: Provenance{Producer: "runner-a", Provider: "fake-a", Context: "ctx-reconcile"}})
		wantCode(t, err, CodeEvidence)
		t.Logf("reconciliation without discrepancies: %v", err)
		rec := Reconciliation{SourceHashes: []string{src1.Hash, src2.Hash}, Matched: 1, Discrepancies: []Discrepancy{
			{Key: "inv-2", Detail: "bank 800, ledger 850"}, {Key: "fee-9", Detail: "bank 15, ledger absent"}}}
		recArt, err := e.store.Register(e.ctx, scope, h, ArtifactSpec{Role: RoleReconciliation, MediaType: "application/json", Payload: mustJSON(rec),
			Provenance: Provenance{Producer: "runner-a", Provider: "fake-a", Context: "ctx-reconcile"}})
		must(t, err)
		t.Logf("reconciliation %s: matched %d, discrepancies %d", short(recArt.Hash), rec.Matched, len(rec.Discrepancies))
		must(t, w.finish(e.ctx, h, AttemptResult{Outcome: OutcomeSuccess}))
		_, err = w.ReviewCandidate(e.ctx, "ws-review-1", recArt)
		must(t, err)
		rep, err := w.Conclude(e.ctx)
		must(t, err)
		if !rep.Satisfied || rep.Reconciliation != recArt.Hash || len(rep.Sources) != 2 {
			t.Fatalf("report %+v", rep)
		}
		t.Logf("conclude: SATISFIED reconciliation=%s sources=%d review=%s(%s)", short(rep.Reconciliation), len(rep.Sources), short(rep.Review), rep.Reviewer.Provider)
	})
}

// crash closes the database without the clean-shutdown marker, as a
// killed process would.
func (e *env) crash() {
	e.t.Helper()
	must(e.t, e.store.db.Close())
	e.store = nil
}

// openNoResume opens the store and leaves it paused.
func (e *env) openNoResume() {
	e.t.Helper()
	s, err := Open(e.ctx, e.path, e.options())
	must(e.t, err)
	e.store = s
}

// snapshot checkpoints the WAL and copies the database file alone (no
// marker), the way a backup taken while running would look.
func (e *env) snapshot() string {
	e.t.Helper()
	_, err := e.store.db.ExecContext(context.Background(), `PRAGMA wal_checkpoint(TRUNCATE)`)
	must(e.t, err)
	raw, err := os.ReadFile(e.path)
	must(e.t, err)
	dst := filepath.Join(e.dir, "restored", "team.db")
	must(e.t, os.MkdirAll(filepath.Dir(dst), 0o755))
	must(e.t, os.WriteFile(dst, raw, 0o644))
	return dst
}
