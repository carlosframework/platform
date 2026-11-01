package team

import (
	"strings"
	"testing"
)

func TestRunCheckOutcomes(t *testing.T) {
	cases := []struct {
		name    string
		repro   []byte
		subject string
		want    CheckOutcome
		run     int
	}{
		{"fail on base", FixtureReproduction, FixtureBaseSource, CheckFail, 3},
		{"pass on fix", FixtureReproduction, FixtureFixedSource, CheckPass, 3},
		{"compile error", FixtureReproduction, "func Sum(a, b int) int { return a +* b }", CheckCompileError, 0},
		{"wrong shape", FixtureReproduction, "func Add(a, b int) int { return a + b }", CheckCompileError, 0},
		{"no tests", []byte(`[]`), FixtureFixedSource, CheckNoTests, 0},
		{"not a list", []byte(`{"name":"x"}`), FixtureFixedSource, CheckNoTests, 0},
		{"unknown field", []byte(`[{"name":"x","a":1,"b":1,"want":2,"timeout":5}]`), FixtureFixedSource, CheckNoTests, 0},
		{"all skipped", []byte(`[{"name":"x","a":1,"b":1,"want":2,"skip":true}]`), FixtureFixedSource, CheckSkipped, 0},
		{"precedence", []byte(`[{"name":"x","a":2,"b":3,"want":11}]`), "func Sum(a, b int) int { return a + b * 3 }", CheckPass, 1},
	}
	for _, c := range cases {
		cr := RunCheck(c.repro, []byte(c.subject))
		if cr.Outcome != c.want || cr.TestsRun != c.run {
			t.Errorf("%s: %+v", c.name, cr)
		}
		if cr.ReproductionHash != hashBytes(c.repro) || cr.SubjectHash != hashBytes([]byte(c.subject)) || cr.CheckDefinitionHash != CheckDefinitionHash {
			t.Errorf("%s: hashes %+v", c.name, cr)
		}
	}
	if cr := RunCheck(FixtureReproduction, []byte(FixtureBaseSource)); !strings.Contains(cr.FailureMessage, FixtureSymptom) {
		t.Fatalf("symptom missing from %q", cr.FailureMessage)
	}
}

func TestArtifactRegistrationRules(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	prov := Provenance{Producer: "runner-a", Provider: "fake-a", Context: "ctx-1"}
	spec := func(role Role, payload []byte) ArtifactSpec {
		return ArtifactSpec{Role: role, MediaType: "application/json", Payload: payload, Provenance: prov}
	}
	_, err := e.store.Register(e.ctx, scope, h, spec(RoleCandidate, []byte("x")))
	wantCode(t, err, CodeScope)
	_, err = e.store.Register(e.ctx, scope, h, spec("transcript", []byte("x")))
	wantCode(t, err, CodeUnknownKind)
	_, err = e.store.Register(e.ctx, scope, h, spec(RoleReproduction, nil))
	wantCode(t, err, CodeSize)
	_, err = e.store.Register(e.ctx, scope, h, spec(RoleReproduction, make([]byte, MaxArtifactBytes+1)))
	wantCode(t, err, CodeSize)
	_, err = e.store.Register(e.ctx, scope, h, ArtifactSpec{Role: RoleReproduction, MediaType: "application/json", Payload: FixtureReproduction, Provenance: Provenance{Producer: "r"}})
	wantCode(t, err, CodeInvalid)
	// A base result before any reproduction, or under another definition, is refused.
	cr := RunCheck(FixtureReproduction, []byte(FixtureBaseSource))
	_, err = e.store.Register(e.ctx, scope, h, spec(RoleBaseResult, mustJSON(cr)))
	wantCode(t, err, CodeEvidence)
	repro, err := e.store.Register(e.ctx, scope, h, spec(RoleReproduction, FixtureReproduction))
	must(t, err)
	if repro.Hash != hashBytes(FixtureReproduction) || repro.Fence != h.Fence {
		t.Fatalf("artifact %+v", repro)
	}
	other := cr
	other.CheckDefinitionHash = hashBytes([]byte("relaxed"))
	_, err = e.store.Register(e.ctx, scope, h, spec(RoleBaseResult, mustJSON(other)))
	wantCode(t, err, CodeEvidence)
	other = cr
	other.SubjectHash = hashBytes([]byte("not base"))
	_, err = e.store.Register(e.ctx, scope, h, spec(RoleBaseResult, mustJSON(other)))
	wantCode(t, err, CodeEvidence)
	_, err = e.store.Register(e.ctx, scope, h, spec(RoleBaseResult, []byte(`{"reproduction_hash":"x","outcome":"fail","extra":1}`)))
	wantCode(t, err, CodeInvalid)
	_, err = e.store.Register(e.ctx, scope, h, spec(RoleBaseResult, []byte(`{"reproduction_hash":"`+repro.Hash+`","subject_hash":"x","check_definition_hash":"`+CheckDefinitionHash+`","outcome":"flaky","tests_run":1,"tests_failed":1}`)))
	wantCode(t, err, CodeUnknownKind)
	// Nothing was written by the refusals.
	arts, _ := e.store.Artifacts(e.ctx, scope)
	if len(arts) != 1 {
		t.Fatalf("%d artifacts", len(arts))
	}
	_, err = e.store.Register(e.ctx, scope, h, spec(RoleBaseResult, mustJSON(cr)))
	must(t, err)
	must(t, e.store.Complete(e.ctx, scope, h, AttemptResult{Outcome: OutcomeSuccess}))
	must(t, e.store.Contain(e.ctx, scope, h.Attempt, "s"))
	// A candidate freezes the reproduction, even for a reproduce attempt on another job graph.
	hi := e.claim(scope, "implement", "runner-a", "ws-2")
	cand, err := e.store.Register(e.ctx, scope, hi, ArtifactSpec{Role: RoleCandidate, MediaType: "text/x-fixture", Payload: []byte(FixtureFixedSource), Provenance: prov})
	must(t, err)
	must(t, e.store.Complete(e.ctx, scope, hi, AttemptResult{Outcome: OutcomeSuccess}))
	must(t, e.store.Contain(e.ctx, scope, hi.Attempt, "s"))
	hr := e.claim(scope, "review", "runner-b", "ws-3")
	_, err = e.store.Register(e.ctx, scope, hr, ArtifactSpec{Role: RoleReview, MediaType: "application/json", Payload: mustJSON(Review{SubjectHash: hashBytes([]byte("old")), Verdict: VerdictApprove}),
		Provenance: Provenance{Producer: "runner-b", Provider: "fake-b", Context: "ctx-3"}})
	wantCode(t, err, CodeEvidence)
	_, err = e.store.Register(e.ctx, scope, hr, ArtifactSpec{Role: RoleReview, MediaType: "application/json", Payload: mustJSON(Review{SubjectHash: cand.Hash, Verdict: "maybe"}),
		Provenance: Provenance{Producer: "runner-b", Provider: "fake-b", Context: "ctx-3"}})
	wantCode(t, err, CodeUnknownKind)
	// Same provider as the candidate: not independent under the pilot policy.
	_, err = e.store.Register(e.ctx, scope, hr, ArtifactSpec{Role: RoleReview, MediaType: "application/json", Payload: mustJSON(Review{SubjectHash: cand.Hash, Verdict: VerdictApprove}),
		Provenance: Provenance{Producer: "runner-b", Provider: "fake-a", Context: "ctx-3"}})
	wantCode(t, err, CodeEvidence)
}

func TestPredicateRejectsInvalidEvidence(t *testing.T) {
	e := newEnv(t)
	prov := Provenance{Producer: "runner-a", Provider: "fake-a", Context: "ctx-1"}
	run := func(name string, base CheckResult, symptom string) EvidenceReport {
		spec := softwareSpec(SoftwareSteps(false))
		if symptom != "" {
			spec.Evidence.ExpectedSymptom = symptom
		}
		_, scope := e.createJob(spec)
		h := e.claim(scope, "reproduce", "runner-a", "ws-"+name)
		_, err := e.store.Register(e.ctx, scope, h, ArtifactSpec{Role: RoleReproduction, MediaType: "application/json", Payload: FixtureReproduction, Provenance: prov})
		must(t, err)
		_, err = e.store.Register(e.ctx, scope, h, ArtifactSpec{Role: RoleBaseResult, MediaType: "application/json", Payload: mustJSON(base), Provenance: prov})
		must(t, err)
		must(t, e.store.Complete(e.ctx, scope, h, AttemptResult{Outcome: OutcomeSuccess}))
		must(t, e.store.Contain(e.ctx, scope, h.Attempt, "s"))
		rep, err := e.store.Conclude(e.ctx, scope, "test")
		wantCode(t, err, CodeEvidence)
		if j := e.job(scope); j.State != JobFailed {
			t.Fatalf("%s: job %s", name, j.State)
		}
		return rep
	}
	good := RunCheck(FixtureReproduction, []byte(FixtureBaseSource))
	compile := good
	compile.Outcome, compile.TestsRun, compile.TestsFailed = CheckCompileError, 0, 0
	if rep := run("compile", compile, ""); !strings.Contains(rep.Reason, "compile_error") {
		t.Fatalf("compile: %s", rep.Reason)
	}
	skipped := good
	skipped.Outcome, skipped.TestsRun, skipped.TestsFailed = CheckSkipped, 0, 0
	if rep := run("skipped", skipped, ""); !strings.Contains(rep.Reason, "skipped") {
		t.Fatalf("skipped: %s", rep.Reason)
	}
	zero := good
	zero.TestsRun, zero.TestsFailed = 0, 0
	if rep := run("zero", zero, ""); !strings.Contains(rep.Reason, "0 run") {
		t.Fatalf("zero: %s", rep.Reason)
	}
	passing := good
	passing.Outcome, passing.TestsFailed, passing.FailureMessage = CheckPass, 0, ""
	if rep := run("pass", passing, ""); !strings.Contains(rep.Reason, "expected a failing test") {
		t.Fatalf("pass: %s", rep.Reason)
	}
	if rep := run("symptom", good, "panic: index out of range"); !strings.Contains(rep.Reason, "symptom") {
		t.Fatalf("symptom: %s", rep.Reason)
	}
	if rep := run("no-candidate", good, ""); rep.Reason != "no candidate" {
		t.Fatalf("no candidate: %s", rep.Reason)
	}
}

func TestArtifactsOfUnfinishedAttemptsAreNotEvidence(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	w := e.workflow(scope)
	_, _, err := w.Reproduce(e.ctx, []byte(FixtureBaseSource))
	must(t, err)
	h := e.claim(scope, "implement", "runner-a", "ws-1")
	_, err = e.store.Register(e.ctx, scope, h, ArtifactSpec{Role: RoleCandidate, MediaType: "text/x-fixture", Payload: []byte(FixtureFixedSource),
		Provenance: Provenance{Producer: "runner-a", Provider: "fake-a", Context: "ctx-1"}})
	must(t, err)
	must(t, e.store.Complete(e.ctx, scope, h, AttemptResult{Outcome: OutcomeFailure, Detail: "gave up"}))
	must(t, e.store.Contain(e.ctx, scope, h.Attempt, "s"))
	rep, err := e.store.Conclude(e.ctx, scope, "test")
	wantCode(t, err, CodeEvidence)
	if rep.Reason != "no candidate" {
		t.Fatalf("reason %q", rep.Reason)
	}
	// Conclude refuses while an attempt is live.
	_, scope2 := e.createJob(softwareSpec(SoftwareSteps(false)))
	e.claim(scope2, "reproduce", "runner-a", "ws-1")
	_, err = e.store.Conclude(e.ctx, scope2, "test")
	wantCode(t, err, CodeState)
	_, err = e.store.Conclude(e.ctx, scope, "test")
	wantCode(t, err, CodeState)
}
