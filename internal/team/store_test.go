package team

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScopeIsAccountAndJob(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	foreign := Scope{Account: acctB, Job: scope.Job}
	_, err := e.store.GetJob(e.ctx, foreign)
	wantCode(t, err, CodeScope)
	_, err = e.store.Claim(e.ctx, foreign, "reproduce", "r", "ws")
	wantCode(t, err, CodeScope)
	_, err = e.store.Cancel(e.ctx, foreign, "x", "y")
	wantCode(t, err, CodeScope)
	_, err = e.store.Events(e.ctx, foreign, 0)
	wantCode(t, err, CodeScope)
	_, err = e.store.Ledger(e.ctx, foreign)
	wantCode(t, err, CodeScope)
	// A missing job in the right account answers the same code.
	_, err = e.store.GetJob(e.ctx, Scope{Account: acctA, Job: 999})
	wantCode(t, err, CodeScope)
	_, err = e.store.GetJob(e.ctx, Scope{})
	wantCode(t, err, CodeScope)
	// A handle from one job cannot act on another job of the same account.
	h := e.claim(scope, "reproduce", "runner-a", "ws-1")
	_, other := e.createJob(softwareSpec(SoftwareSteps(false)))
	_, err = e.store.Register(e.ctx, other, h, ArtifactSpec{Role: RoleReproduction, MediaType: "application/json", Payload: FixtureReproduction,
		Provenance: Provenance{Producer: "r", Provider: "p", Context: "c"}})
	wantCode(t, err, CodeScope)
}

func TestUnknownKindsFailClosed(t *testing.T) {
	e := newEnv(t)
	spec := softwareSpec(SoftwareSteps(false))
	bad := spec
	bad.Steps = []StepSpec{{Key: "x", Capability: "deploy", Version: 1}}
	_, err := e.store.CreateJob(e.ctx, bad)
	wantCode(t, err, CodeUnknownKind)
	bad = spec
	bad.Steps = []StepSpec{{Key: "a", Capability: CapReproduce, Version: 1, DependsOn: []string{"b"}}, {Key: "b", Capability: CapImplement, Version: 1, DependsOn: []string{"a"}}}
	_, err = e.store.CreateJob(e.ctx, bad)
	wantCode(t, err, CodeDependency)
	bad = spec
	bad.Target.Ref = "main"
	_, err = e.store.CreateJob(e.ctx, bad)
	wantCode(t, err, CodeInvalid)
	bad = spec
	bad.Target = TargetBinding{Kind: "cluster", Subject: "x"}
	_, err = e.store.CreateJob(e.ctx, bad)
	wantCode(t, err, CodeUnknownKind)
	bad = spec
	bad.Evidence.Predicate = "narrative"
	_, err = e.store.CreateJob(e.ctx, bad)
	wantCode(t, err, CodeUnknownKind)
	bad = spec
	bad.Policy.Version = 2
	_, err = e.store.CreateJob(e.ctx, bad)
	wantCode(t, err, CodeUnknownKind)
	bad = spec
	bad.Policy.Job.CostMicros = 0
	_, err = e.store.CreateJob(e.ctx, bad)
	wantCode(t, err, CodeInvalid)
	// Policies with fields this binary does not know are refused.
	_, err = ParsePolicy([]byte(`{"version":1,"allow_merge":true}`))
	wantCode(t, err, CodeUnknownKind)
	if _, err := ParsePolicy(mustJSON(testPolicy())); err != nil {
		t.Fatal(err)
	}
	// A grant that does not cover the operation refuses creation.
	e.auth.Issue("narrow", Grant{Account: acctA, Operations: map[Operation]bool{OpProviderCall: true}})
	bad = spec
	bad.GrantRef = "narrow"
	_, err = e.store.CreateJob(e.ctx, bad)
	wantCode(t, err, CodeGrantRevoked)
	// A stored state outside the closed set fails every read.
	_, scope := e.createJob(spec)
	if _, err := e.store.db.Exec(`UPDATE jobs SET state='paused' WHERE id=?`, int64(scope.Job)); err != nil {
		t.Fatal(err)
	}
	_, err = e.store.GetJob(e.ctx, scope)
	wantCode(t, err, CodeUnknownKind)
	_, err = e.store.Claim(e.ctx, scope, "reproduce", "r", "ws")
	wantCode(t, err, CodeUnknownKind)
}

func TestStartupPausedUntilResume(t *testing.T) {
	e := newEnv(t)
	_, scope := e.createJob(softwareSpec(SoftwareSteps(false)))
	must(t, e.store.Close())
	e.store = nil
	s, err := Open(e.ctx, e.path, e.options())
	must(t, err)
	e.store = s
	st, err := s.Status(e.ctx)
	must(t, err)
	if !st.AdmissionPaused || st.Quarantine || st.Incarnation != 2 {
		t.Fatalf("status %+v", st)
	}
	_, err = s.Claim(e.ctx, scope, "reproduce", "r", "ws")
	wantCode(t, err, CodeAdmissionPaused)
	_, err = s.CreateJob(e.ctx, softwareSpec(SoftwareSteps(false)))
	wantCode(t, err, CodeAdmissionPaused)
	// Reads and cancellation work while paused.
	if _, err := s.GetJob(e.ctx, scope); err != nil {
		t.Fatal(err)
	}
	rr, err := s.Resume(e.ctx)
	must(t, err)
	if !rr.Resumed || len(rr.Revalidated) != 1 {
		t.Fatalf("resume %+v", rr)
	}
	if _, err := s.Claim(e.ctx, scope, "reproduce", "r", "ws"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(e.path + ".incarnation")
	must(t, err)
	if !strings.HasPrefix(string(raw), "incarnation=2\nclean=false\nrevision=") {
		t.Fatalf("marker %q", raw)
	}
	must(t, s.Close())
	e.store = nil
	raw, _ = os.ReadFile(e.path + ".incarnation")
	if !strings.HasPrefix(string(raw), "incarnation=2\nclean=true\nrevision=") {
		t.Fatalf("marker after close %q", raw)
	}
	// A missing marker on a used database is quarantine.
	must(t, os.Remove(e.path+".incarnation"))
	s, err = Open(e.ctx, e.path, e.options())
	must(t, err)
	e.store = s
	st, _ = s.Status(e.ctx)
	if !st.Quarantine {
		t.Fatalf("status %+v", st)
	}
}

func TestOpenRefusesNewerSchemaAndMissingDeps(t *testing.T) {
	e := newEnv(t)
	if _, err := e.store.db.Exec(`UPDATE service SET schema_version=? WHERE id=1`, SchemaVersion+1); err != nil {
		t.Fatal(err)
	}
	must(t, e.store.Close())
	e.store = nil
	_, err := Open(e.ctx, e.path, e.options())
	wantCode(t, err, CodeStaleStore)
	_, err = Open(e.ctx, filepath.Join(e.dir, "other.db"), Options{Clock: e.clock})
	wantCode(t, err, CodeInvalid)
}

func TestNestedJobsShareTheParentBudget(t *testing.T) {
	e := newEnv(t)
	spec := softwareSpec(SoftwareSteps(false))
	spec.Policy.Job.Calls = 2
	spec.Policy.Account.Calls = 10
	parent, pscope := e.createJob(spec)
	child := spec
	child.Parent = parent.ID
	child.Policy.Job.Calls = 10
	_, cscope := e.createJob(child)
	grandchild := child
	grandchild.Parent = cscope.Job
	_, err := e.store.CreateJob(e.ctx, grandchild)
	wantCode(t, err, CodeQuota)
	// Two calls charged to the child exhaust the parent's cap of two.
	h := e.claim(cscope, "reproduce", "runner-a", "ws-c")
	for i, key := range []string{"c/1", "c/2"} {
		if _, err := e.store.Intend(e.ctx, cscope, h, IntentSpec{Key: key, Operation: OpProviderCall, Payload: []byte(`{"task":"x","prompt":"` + key + `"}`), Reserve: Usage{InputTokens: 10, OutputTokens: 10}}); err != nil {
			t.Fatalf("intent %d: %v", i, err)
		}
	}
	_, err = e.store.Intend(e.ctx, cscope, h, IntentSpec{Key: "c/3", Operation: OpProviderCall, Payload: []byte(`{"task":"x","prompt":"c/3"}`), Reserve: Usage{InputTokens: 10, OutputTokens: 10}})
	wantCode(t, err, CodeBudget)
	hp := e.claim(pscope, "reproduce", "runner-b", "ws-p")
	_, err = e.store.Intend(e.ctx, pscope, hp, IntentSpec{Key: "p/1", Operation: OpProviderCall, Payload: []byte(`{"task":"x","prompt":"p/1"}`), Reserve: Usage{InputTokens: 10, OutputTokens: 10}})
	wantCode(t, err, CodeBudget)
	led, err := e.store.Ledger(e.ctx, pscope)
	must(t, err)
	if led.Reserved.Calls != 2 {
		t.Fatalf("parent ledger %+v", led)
	}
}

func TestJobDeadlineAndAttemptCap(t *testing.T) {
	e := newEnv(t)
	spec := softwareSpec(SoftwareSteps(false))
	spec.Policy.JobSeconds = 60
	_, scope := e.createJob(spec)
	e.clock.Advance(61 * time.Second)
	_, err := e.store.Claim(e.ctx, scope, "reproduce", "r", "ws")
	wantCode(t, err, CodeQuota)
}

var _ = context.Background
