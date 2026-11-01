package team

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// This file is the offline fixture: a trusted check definition over a
// tiny deterministic language, fake provider/forge/tracker adapters, and
// the workflow driver TestFixture runs. Nothing here is a product
// surface; it exists so the durable core can be exercised end to end
// without a model, a forge or a network.

// CheckDefinition is the trusted check definition the fixture pins by
// hash. A check result registered under another hash is refused.
const CheckDefinition = "fixturecheck/v1: parse the subject as `func Sum(a, b int) int { return <expr> }` with integer literals, a, b, + - * and parentheses; run every reproduction case; a case fails when Sum(a, b) != want"

// CheckDefinitionHash is CheckDefinition's content hash.
var CheckDefinitionHash = hashBytes([]byte(CheckDefinition))

// FixtureCase is one reproduction case: Sum(A, B) must equal Want.
type FixtureCase struct {
	Name string `json:"name"`
	A    int64  `json:"a"`
	B    int64  `json:"b"`
	Want int64  `json:"want"`
	Skip bool   `json:"skip,omitempty"`
}

// RunCheck executes the reproduction (a JSON list of FixtureCase) against
// the subject source under CheckDefinition and reports what happened. It
// is the fixture's verifier: it reads only the bytes it is given.
func RunCheck(reproduction, subject []byte) CheckResult {
	cr := CheckResult{ReproductionHash: hashBytes(reproduction), SubjectHash: hashBytes(subject), CheckDefinitionHash: CheckDefinitionHash}
	var cases []FixtureCase
	if err := strictJSON(reproduction, &cases); err != nil || len(cases) == 0 {
		cr.Outcome = CheckNoTests
		return cr
	}
	fn, err := parseSum(string(subject))
	if err != nil {
		cr.Outcome, cr.FailureMessage = CheckCompileError, err.Error()
		return cr
	}
	var msgs []string
	for _, c := range cases {
		if c.Skip {
			continue
		}
		cr.TestsRun++
		got := fn(c.A, c.B)
		if got != c.Want {
			cr.TestsFailed++
			msgs = append(msgs, fmt.Sprintf("%s: Sum(%d, %d) = %d, want %d", c.Name, c.A, c.B, got, c.Want))
		}
	}
	switch {
	case cr.TestsRun == 0:
		cr.Outcome = CheckSkipped
	case cr.TestsFailed > 0:
		cr.Outcome, cr.FailureMessage = CheckFail, strings.Join(msgs, "; ")
	default:
		cr.Outcome = CheckPass
	}
	return cr
}

// parseSum compiles the one-function subject language.
func parseSum(src string) (func(a, b int64) int64, error) {
	const head = "func Sum(a, b int) int {"
	s := strings.TrimSpace(src)
	if !strings.HasPrefix(s, head) || !strings.HasSuffix(s, "}") {
		return nil, fmt.Errorf("compile: expected %q ... \"}\"", head)
	}
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, head), "}"))
	if !strings.HasPrefix(body, "return ") {
		return nil, fmt.Errorf("compile: body must be a return statement")
	}
	p := &exprParser{src: strings.TrimPrefix(body, "return ")}
	node, err := p.expr()
	if err != nil {
		return nil, err
	}
	p.skip()
	if p.pos != len(p.src) {
		return nil, fmt.Errorf("compile: unexpected %q", p.src[p.pos:])
	}
	return node, nil
}

type exprParser struct {
	src string
	pos int
}

func (p *exprParser) skip() {
	for p.pos < len(p.src) && unicode.IsSpace(rune(p.src[p.pos])) {
		p.pos++
	}
}

func (p *exprParser) expr() (func(a, b int64) int64, error) {
	left, err := p.term()
	if err != nil {
		return nil, err
	}
	for {
		p.skip()
		if p.pos >= len(p.src) || (p.src[p.pos] != '+' && p.src[p.pos] != '-') {
			return left, nil
		}
		op := p.src[p.pos]
		p.pos++
		right, err := p.term()
		if err != nil {
			return nil, err
		}
		l := left
		if op == '+' {
			left = func(a, b int64) int64 { return l(a, b) + right(a, b) }
		} else {
			left = func(a, b int64) int64 { return l(a, b) - right(a, b) }
		}
	}
}

func (p *exprParser) term() (func(a, b int64) int64, error) {
	left, err := p.factor()
	if err != nil {
		return nil, err
	}
	for {
		p.skip()
		if p.pos >= len(p.src) || p.src[p.pos] != '*' {
			return left, nil
		}
		p.pos++
		right, err := p.factor()
		if err != nil {
			return nil, err
		}
		l := left
		left = func(a, b int64) int64 { return l(a, b) * right(a, b) }
	}
}

func (p *exprParser) factor() (func(a, b int64) int64, error) {
	p.skip()
	if p.pos >= len(p.src) {
		return nil, fmt.Errorf("compile: unexpected end of expression")
	}
	switch c := p.src[p.pos]; {
	case c == '(':
		p.pos++
		n, err := p.expr()
		if err != nil {
			return nil, err
		}
		p.skip()
		if p.pos >= len(p.src) || p.src[p.pos] != ')' {
			return nil, fmt.Errorf("compile: missing )")
		}
		p.pos++
		return n, nil
	case c == 'a' || c == 'b':
		p.pos++
		if c == 'a' {
			return func(a, _ int64) int64 { return a }, nil
		}
		return func(_, b int64) int64 { return b }, nil
	case c >= '0' && c <= '9':
		start := p.pos
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			p.pos++
		}
		v, err := strconv.ParseInt(p.src[start:p.pos], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("compile: %v", err)
		}
		return func(_, _ int64) int64 { return v }, nil
	}
	return nil, fmt.Errorf("compile: unexpected %q", p.src[p.pos:])
}

// FakeProvider answers provider.call dispatches from a canned table keyed
// by the payload's "task". It reports usage from byte counts so the
// ledger has something to settle. Unavailable makes every call a
// definitive failure receipt (the provider refused; nothing ran).
type FakeProvider struct {
	Name  string
	Model string

	mu          sync.Mutex
	responses   map[string]string
	unavailable bool
	loseReply   bool
	calls       int
}

// NewFakeProvider returns a provider with the given canned responses.
func NewFakeProvider(name, model string, responses map[string]string) *FakeProvider {
	r := map[string]string{}
	for k, v := range responses {
		r[k] = v
	}
	return &FakeProvider{Name: name, Model: model, responses: r}
}

// Respond sets the canned answer for task.
func (p *FakeProvider) Respond(task, answer string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.responses[task] = answer
}

// SetUnavailable toggles refusal.
func (p *FakeProvider) SetUnavailable(v bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.unavailable = v
}

// SetLoseReply makes Execute run the call (and count it) but lose the
// reply, the paid-inference lost-response case.
func (p *FakeProvider) SetLoseReply(v bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loseReply = v
}

// Calls counts executed dispatches.
func (p *FakeProvider) Calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *FakeProvider) Classify(op Operation) (ReplayClass, error) {
	if op != OpProviderCall {
		return "", fail(CodeUnknownKind, "provider cannot %s", op)
	}
	return ReplayUnsafe, nil // paid inference: never replay blind
}

type providerPayload struct {
	Task   string `json:"task"`
	Prompt string `json:"prompt"`
}

func (p *FakeProvider) Execute(ctx context.Context, d Dispatch) (Receipt, error) {
	var in providerPayload
	if err := strictJSON(d.Payload, &in); err != nil {
		return Receipt{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	id := "prov-" + p.Name + "-" + short(d.Hash)
	if p.unavailable {
		return Receipt{ID: id, Outcome: OutcomeFailure, Provider: p.Name, Model: p.Model, Usage: &Usage{Calls: 1}, Detail: "provider unavailable"}, nil
	}
	out, ok := p.responses[in.Task]
	if !ok {
		return Receipt{ID: id, Outcome: OutcomeFailure, Provider: p.Name, Model: p.Model, Usage: &Usage{Calls: 1}, Detail: "no canned answer for " + in.Task}, nil
	}
	if p.loseReply {
		return Receipt{}, fmt.Errorf("stream closed before the final usage event")
	}
	return Receipt{ID: id, Outcome: OutcomeSuccess, Provider: p.Name, Model: p.Model, Effort: "fixture",
		Usage:  &Usage{Calls: 1, InputTokens: int64(len(in.Prompt)), OutputTokens: int64(len(out)), CostMicros: int64(len(in.Prompt) + 3*len(out))},
		Fields: map[string]string{"output": out}}, nil
}

func (p *FakeProvider) Reconcile(ctx context.Context, d Dispatch) (ReconcileResult, error) {
	// Paid inference has no key-based lookup in this fixture: nothing is
	// definitive, so an uncertain call stays uncertain.
	return ReconcileResult{}, nil
}

// FakeForge records publications by logical key. LoseReply makes Execute
// perform the publication and then fail to answer, the lost-reply case.
// Definitive controls whether Reconcile may assert absence.
type FakeForge struct {
	mu         sync.Mutex
	published  map[string]Receipt
	loseReply  bool
	definitive bool
}

// NewFakeForge returns a forge whose Reconcile answers definitively.
func NewFakeForge() *FakeForge {
	return &FakeForge{published: map[string]Receipt{}, definitive: true}
}

// SetLoseReply toggles the lost-reply fault.
func (f *FakeForge) SetLoseReply(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loseReply = v
}

// SetDefinitive toggles whether an absent key is a definitive answer.
func (f *FakeForge) SetDefinitive(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.definitive = v
}

// Published returns the receipt recorded for key, if any.
func (f *FakeForge) Published(key string) (Receipt, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.published[key]
	return r, ok
}

func (f *FakeForge) Classify(op Operation) (ReplayClass, error) {
	if op != OpForgePublish {
		return "", fail(CodeUnknownKind, "forge cannot %s", op)
	}
	return ReplayReconcilable, nil
}

func (f *FakeForge) Execute(ctx context.Context, d Dispatch) (Receipt, error) {
	var p publication
	if err := strictJSON(d.Payload, &p); err != nil {
		return Receipt{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.published[d.Key]; ok {
		return r, nil
	}
	r := Receipt{ID: "forge-" + short(d.Hash), Outcome: OutcomeSuccess, Provider: "fake-forge", Usage: &Usage{Calls: 1},
		Fields: map[string]string{"repository": p.Repository, "ref": p.Ref, "head": p.Head, "review_url": "fake://" + p.Repository + "/review/" + short(p.Head)}}
	f.published[d.Key] = r
	if f.loseReply {
		return Receipt{}, fmt.Errorf("connection reset after publish")
	}
	return r, nil
}

func (f *FakeForge) Reconcile(ctx context.Context, d Dispatch) (ReconcileResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.published[d.Key]; ok {
		return ReconcileResult{Receipt: &r, Definitive: true}, nil
	}
	return ReconcileResult{Definitive: f.definitive}, nil
}

// FakeTracker is the outbox destination: milestone events published
// under idempotent keys through the same action path.
type FakeTracker struct {
	mu     sync.Mutex
	events map[string]Receipt
}

// NewFakeTracker returns an empty tracker.
func NewFakeTracker() *FakeTracker { return &FakeTracker{events: map[string]Receipt{}} }

// Events returns the number of distinct published events.
func (t *FakeTracker) Events() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.events)
}

func (t *FakeTracker) Classify(op Operation) (ReplayClass, error) {
	if op != OpTrackerPublish {
		return "", fail(CodeUnknownKind, "tracker cannot %s", op)
	}
	return ReplayIdempotent, nil
}

func (t *FakeTracker) Execute(ctx context.Context, d Dispatch) (Receipt, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if r, ok := t.events[d.Key]; ok {
		return r, nil
	}
	r := Receipt{ID: "tracker-" + short(d.Hash), Outcome: OutcomeSuccess, Provider: "fake-tracker", Usage: &Usage{Calls: 1}}
	t.events[d.Key] = r
	return r, nil
}

func (t *FakeTracker) Reconcile(ctx context.Context, d Dispatch) (ReconcileResult, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if r, ok := t.events[d.Key]; ok {
		return ReconcileResult{Receipt: &r, Definitive: true}, nil
	}
	return ReconcileResult{Definitive: true}, nil
}

// The fixture bug: Sum subtracts.
const (
	FixtureBaseSource  = "func Sum(a, b int) int { return a - b }"
	FixtureFixedSource = "func Sum(a, b int) int { return a + b }"
	FixtureSymptom     = "Sum(2, 3) = -1, want 5"
)

// FixtureReproduction is the reproduction the reproduce step freezes.
var FixtureReproduction = mustJSON([]FixtureCase{
	{Name: "sum_2_3", A: 2, B: 3, Want: 5},
	{Name: "sum_0_0", A: 0, B: 0, Want: 0},
	{Name: "sum_neg", A: -4, B: 1, Want: -3},
})

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// Workflow drives the fixture against a Store. Every step is a runner
// in this process: claim, provider calls through the broker, artifact
// registration under the current fence, completion and containment. Log
// receives a transcript line per visible transition.
type Workflow struct {
	Store       *Store
	Scope       Scope
	Implementer *FakeProvider
	Reviewer    *FakeProvider
	Forge       *FakeForge
	Tracker     *FakeTracker
	Supervisor  string
	Log         func(format string, args ...any)
}

func (w *Workflow) logf(format string, args ...any) {
	if w.Log != nil {
		w.Log(format, args...)
	}
}

// claim claims the step and returns the handle.
func (w *Workflow) claim(ctx context.Context, step, runner, workspace string) (Handle, error) {
	h, err := w.Store.Claim(ctx, w.Scope, step, runner, workspace)
	if err != nil {
		return h, err
	}
	w.logf("claim %-9s attempt=%d fence=%d runner=%s workspace=%s", step, h.Attempt, h.Fence, runner, workspace)
	return h, nil
}

// call runs one provider call through intent, admission and dispatch and
// returns the provider's output.
func (w *Workflow) call(ctx context.Context, h Handle, key, task, prompt string) (string, Receipt, error) {
	payload := mustJSON(providerPayload{Task: task, Prompt: prompt})
	id, err := w.Store.Intend(ctx, w.Scope, h, IntentSpec{Key: key, Operation: OpProviderCall, Payload: payload,
		Reserve: Usage{InputTokens: 32_000, OutputTokens: 4_000}})
	if err != nil {
		return "", Receipt{}, err
	}
	rc, err := w.Store.Dispatch(ctx, w.Scope, id)
	if err != nil {
		return "", Receipt{}, err
	}
	w.logf("  call %s action=%d receipt=%s outcome=%s usage=%+v", key, id, rc.ID, rc.Outcome, *rc.Usage)
	if rc.Outcome != OutcomeSuccess {
		return "", rc, fail(CodeState, "provider: %s", rc.Detail)
	}
	return rc.Fields["output"], rc, nil
}

// finish completes the attempt and has the supervisor contain it.
func (w *Workflow) finish(ctx context.Context, h Handle, r AttemptResult) error {
	if err := w.Store.Complete(ctx, w.Scope, h, r); err != nil {
		return err
	}
	w.logf("  complete attempt=%d outcome=%s %s", h.Attempt, r.Outcome, r.Detail)
	return w.Store.Contain(ctx, w.Scope, h.Attempt, w.Supervisor)
}

// Reproduce freezes the reproduction and records the base failure.
func (w *Workflow) Reproduce(ctx context.Context, base []byte) (Artifact, CheckResult, error) {
	h, err := w.claim(ctx, "reproduce", "runner-a", "ws-reproduce-"+strconv.Itoa(int(w.Scope.Job)))
	if err != nil {
		return Artifact{}, CheckResult{}, err
	}
	prov := Provenance{Producer: "runner-a", Provider: w.Implementer.Name, Model: w.Implementer.Model, Context: "ctx-reproduce"}
	repro, err := w.Store.Register(ctx, w.Scope, h, ArtifactSpec{Role: RoleReproduction, MediaType: "application/json", Payload: FixtureReproduction, Provenance: prov})
	if err != nil {
		return Artifact{}, CheckResult{}, err
	}
	w.logf("  reproduction frozen hash=%s", short(repro.Hash))
	cr := RunCheck(FixtureReproduction, base)
	w.logf("  base check: %s run=%d failed=%d %q", cr.Outcome, cr.TestsRun, cr.TestsFailed, cr.FailureMessage)
	if _, err := w.Store.Register(ctx, w.Scope, h, ArtifactSpec{Role: RoleBaseResult, MediaType: "application/json", Payload: mustJSON(cr), Provenance: prov}); err != nil {
		return repro, cr, err
	}
	outcome := OutcomeSuccess
	if cr.Outcome != CheckFail {
		outcome = OutcomeFailure
	}
	return repro, cr, w.finish(ctx, h, AttemptResult{Outcome: outcome, Detail: "base " + string(cr.Outcome)})
}

// Implement asks the implementation provider for a candidate and
// registers it. step names the implement step to claim.
func (w *Workflow) Implement(ctx context.Context, step, workspace string) (Artifact, error) {
	h, err := w.claim(ctx, step, "runner-a", workspace)
	if err != nil {
		return Artifact{}, err
	}
	out, rc, err := w.call(ctx, h, step+"/call-1", "implement", "fix Sum so that "+FixtureSymptom+" passes")
	if err != nil {
		return Artifact{}, err
	}
	prov := Provenance{Producer: "runner-a", Provider: rc.Provider, Model: rc.Model, Context: "ctx-" + step}
	cand, err := w.Store.Register(ctx, w.Scope, h, ArtifactSpec{Role: RoleCandidate, MediaType: "text/x-fixture", Payload: []byte(out), Provenance: prov})
	if err != nil {
		return Artifact{}, err
	}
	w.logf("  candidate hash=%s by %s/%s", short(cand.Hash), prov.Provider, prov.Context)
	return cand, w.finish(ctx, h, AttemptResult{Outcome: OutcomeSuccess, Detail: "candidate " + short(cand.Hash)})
}

// ReviewCandidate obtains an independent review of the latest candidate.
// A provider refusal releases the attempt and leaves the job waiting on
// the provider.
func (w *Workflow) ReviewCandidate(ctx context.Context, workspace string, subject Artifact) (Artifact, error) {
	h, err := w.claim(ctx, "review", "runner-b", workspace)
	if err != nil {
		return Artifact{}, err
	}
	out, rc, err := w.call(ctx, h, "review/call-"+workspace, "review", "review candidate "+subject.Hash+" against the brief")
	if err != nil {
		if rc.Outcome == OutcomeFailure {
			w.logf("  reviewer unavailable: %s; releasing attempt %d", rc.Detail, h.Attempt)
			if rerr := w.Store.Release(ctx, w.Scope, h, WaitProviderLimit, rc.Detail); rerr != nil {
				return Artifact{}, rerr
			}
			return Artifact{}, errorsJoin(err, w.Store.Contain(ctx, w.Scope, h.Attempt, w.Supervisor))
		}
		return Artifact{}, err
	}
	verdict := VerdictReject
	if strings.HasPrefix(out, "approve") {
		verdict = VerdictApprove
	}
	prov := Provenance{Producer: "runner-b", Provider: rc.Provider, Model: rc.Model, Context: "ctx-review-" + workspace}
	rv, err := w.Store.Register(ctx, w.Scope, h, ArtifactSpec{Role: RoleReview, MediaType: "application/json",
		Payload: mustJSON(Review{SubjectHash: subject.Hash, Verdict: verdict, Notes: out}), Provenance: prov})
	if err != nil {
		return Artifact{}, err
	}
	w.logf("  review %s of %s by %s/%s", verdict, short(subject.Hash), prov.Provider, prov.Context)
	return rv, w.finish(ctx, h, AttemptResult{Outcome: OutcomeSuccess, Detail: "review " + string(verdict)})
}

// Verify runs the frozen reproduction (fetched from the store, not the
// workspace) on the candidate and registers the result.
func (w *Workflow) Verify(ctx context.Context, repro Artifact, candidate Artifact) (CheckResult, error) {
	h, err := w.claim(ctx, "verify", "runner-c", "ws-verify-"+strconv.Itoa(int(w.Scope.Job)))
	if err != nil {
		return CheckResult{}, err
	}
	frozen, err := w.Store.Artifact(ctx, w.Scope, repro.ID)
	if err != nil {
		return CheckResult{}, err
	}
	cr := RunCheck(frozen.Payload, candidate.Payload)
	w.logf("  candidate check: %s run=%d failed=%d %q (reproduction %s on %s)", cr.Outcome, cr.TestsRun, cr.TestsFailed, cr.FailureMessage, short(cr.ReproductionHash), short(cr.SubjectHash))
	prov := Provenance{Producer: "runner-c", Provider: "fixture-check", Context: "ctx-verify"}
	if _, err := w.Store.Register(ctx, w.Scope, h, ArtifactSpec{Role: RoleCandidateResult, MediaType: "application/json", Payload: mustJSON(cr), Provenance: prov}); err != nil {
		return cr, err
	}
	outcome := OutcomeSuccess
	if cr.Outcome != CheckPass {
		outcome = OutcomeFailure
	}
	return cr, w.finish(ctx, h, AttemptResult{Outcome: outcome, Detail: "candidate " + string(cr.Outcome)})
}

// Publish publishes the candidate to the bound review branch and then
// the milestone to the tracker, both through the action path. It returns
// the publish action id; on a lost reply the attempt is left open with
// the action uncertain so the test can reconcile it.
func (w *Workflow) Publish(ctx context.Context, candidate Artifact) (Handle, ActionID, error) {
	h, err := w.claim(ctx, "publish", "runner-a", "ws-publish-"+strconv.Itoa(int(w.Scope.Job)))
	if err != nil {
		return h, 0, err
	}
	job, err := w.Store.GetJob(ctx, w.Scope)
	if err != nil {
		return h, 0, err
	}
	payload := mustJSON(publication{Repository: job.Target.Repository, Ref: job.Target.Ref, Head: candidate.Hash})
	id, err := w.Store.Intend(ctx, w.Scope, h, IntentSpec{Key: "publish/" + short(candidate.Hash), Operation: OpForgePublish, Payload: payload})
	if err != nil {
		return h, 0, err
	}
	rc, err := w.Store.Dispatch(ctx, w.Scope, id)
	if err != nil {
		w.logf("  publish action=%d: %v", id, err)
		return h, id, err
	}
	w.logf("  published head=%s receipt=%s %s", short(candidate.Hash), rc.ID, rc.Fields["review_url"])
	return h, id, w.FinishPublish(ctx, h, candidate, rc)
}

// FinishPublish publishes the milestone event and completes the attempt.
func (w *Workflow) FinishPublish(ctx context.Context, h Handle, candidate Artifact, forge Receipt) error {
	ev := mustJSON(map[string]string{"event": "review_opened", "head": candidate.Hash, "receipt": forge.ID})
	id, err := w.Store.Intend(ctx, w.Scope, h, IntentSpec{Key: "milestone/review_opened/" + short(candidate.Hash), Operation: OpTrackerPublish, Payload: ev})
	if err != nil {
		return err
	}
	rc, err := w.Store.Dispatch(ctx, w.Scope, id)
	if err != nil {
		return err
	}
	w.logf("  milestone published action=%d receipt=%s", id, rc.ID)
	return w.finish(ctx, h, AttemptResult{Outcome: OutcomeSuccess, Detail: "published " + forge.ID})
}

// Conclude evaluates the evidence and logs the report.
func (w *Workflow) Conclude(ctx context.Context) (EvidenceReport, error) {
	rep, err := w.Store.Conclude(ctx, w.Scope, "coordinator")
	if rep.Satisfied {
		w.logf("conclude: SATISFIED reproduction=%s base=%s candidate=%s result=%s review=%s(%s) publication=%d/%s",
			short(rep.Reproduction), short(rep.BaseResult), short(rep.Candidate), short(rep.CandidateResult), short(rep.Review), rep.Reviewer.Provider, rep.Publication, rep.PublishReceipt)
	} else {
		w.logf("conclude: NOT SATISFIED: %s", rep.Reason)
	}
	return rep, err
}

func errorsJoin(a, b error) error {
	if b != nil {
		return b
	}
	return a
}

// SoftwareSteps is the fixture's software graph. withRework adds a second
// implement step after review, the post-review edit case.
func SoftwareSteps(withRework bool) []StepSpec {
	steps := []StepSpec{
		{Key: "reproduce", Capability: CapReproduce, Version: 1},
		{Key: "implement", Capability: CapImplement, Version: 1, DependsOn: []string{"reproduce"}},
		{Key: "review", Capability: CapReview, Version: 1, DependsOn: []string{"implement"}},
	}
	verifyDeps := []string{"review"}
	if withRework {
		steps = append(steps, StepSpec{Key: "rework", Capability: CapImplement, Version: 1, DependsOn: []string{"review"}})
		verifyDeps = []string{"rework"}
	}
	return append(steps,
		StepSpec{Key: "verify", Capability: CapVerify, Version: 1, DependsOn: verifyDeps},
		StepSpec{Key: "publish", Capability: CapPublish, Version: 1, DependsOn: []string{"verify"}},
	)
}

// BusinessSteps is the Oficina-shaped graph: collect, reconcile, review.
func BusinessSteps() []StepSpec {
	return []StepSpec{
		{Key: "collect", Capability: CapCollect, Version: 1},
		{Key: "reconcile", Capability: CapReconcile, Version: 1, DependsOn: []string{"collect"}},
		{Key: "review", Capability: CapReview, Version: 1, DependsOn: []string{"reconcile"}},
	}
}
