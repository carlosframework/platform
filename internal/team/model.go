// Package team is the durable core of the team service: jobs made of
// bounded acyclic steps, fenced attempts under short leases, a reservation
// ledger, replay-classified action intents with receipts, immutable
// hash-pinned artifacts and the evidence predicates that decide success.
//
// Design: docs/superpowers/specs/2026-11-01-team-service-design.md and
// docs/superpowers/plans/2026-11-01-team-service.md (M0, M1 and the M5
// fixture workflow). Nothing here opens a network connection, launches a
// goroutine or reads credentials: Authority and adapters are injected, the
// clock is injected, and every read or write binds an account and a job.
//
// This file holds the closed record types. Every enumerated field is a
// closed set checked by a Valid method; a value outside the set fails closed
// wherever it is read or written, including rows found in the database.
package team

import (
	"errors"
	"fmt"
	"time"
)

// Code is a sentinel error class. Callers compare with errors.Is against the
// Err* values below; the Detail of an Error is for operators and logs, not
// for users.
type Code string

const (
	CodeScope                Code = "scope"                 // unknown job, or a job outside the caller's account
	CodeInvalid              Code = "invalid"               // malformed request
	CodeUnknownKind          Code = "unknown_kind"          // schema, state, operation or policy field outside the closed set
	CodeState                Code = "state"                 // transition not allowed from the current state
	CodeRevision             Code = "revision"              // expected revision does not match the stored one
	CodeFence                Code = "fence"                 // handle does not match the stored current fence
	CodeLeaseExpired         Code = "lease_expired"         // attempt's lease deadline has passed
	CodeQuota                Code = "quota"                 // attempt, concurrency or time cap reached
	CodeBudget               Code = "budget"                // reservation would exceed a job, ancestor or account limit
	CodeOverflow             Code = "overflow"              // integer accounting would overflow
	CodeConflict             Code = "conflict"              // same logical key with a different payload, or duplicate identity
	CodeDependency           Code = "dependency"            // step dependencies not yet satisfied
	CodeContainment          Code = "containment"           // a prior attempt is not yet contained
	CodeWorkspace            Code = "workspace"             // workspace identity reused across attempts
	CodeAdmissionPaused      Code = "admission_paused"      // store is in startup or quarantine
	CodeAdmissionExpired     Code = "admission_expired"     // authority admission older than the policy allows
	CodeGrantRevoked         Code = "grant_revoked"         // authority reports the grant revoked or unknown
	CodeGrantStale           Code = "grant_stale"           // authority version or epoch differs from the stored snapshot
	CodeAuthorityUnavailable Code = "authority_unavailable" // authority could not answer; nothing was decided
	CodeReceiptConflict      Code = "receipt_conflict"      // a different receipt or usage for a settled reservation
	CodeUncertain            Code = "uncertain"             // external outcome unknown; reconcile before replaying
	CodeReplayUnsafe         Code = "replay_unsafe"         // operation class forbids replay without a definitive answer
	CodeEvidence             Code = "evidence"              // success predicate not satisfied
	CodeSize                 Code = "size"                  // payload, artifact or event over its byte limit
	CodeStaleStore           Code = "stale_store"           // schema newer than this binary
)

// Error is the one error type the package returns. Is matches on Code so
// callers can test errors.Is(err, ErrFence) regardless of Detail.
type Error struct {
	Code   Code
	Detail string
}

func (e *Error) Error() string {
	if e.Detail == "" {
		return "team: " + string(e.Code)
	}
	return "team: " + string(e.Code) + ": " + e.Detail
}

// Is reports whether target is an *Error with the same Code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}

func fail(code Code, format string, args ...any) error {
	return &Error{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// CodeOf returns the Code of err when it is a team Error, else "".
func CodeOf(err error) Code {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

var (
	ErrScope                = &Error{Code: CodeScope}
	ErrInvalid              = &Error{Code: CodeInvalid}
	ErrUnknownKind          = &Error{Code: CodeUnknownKind}
	ErrState                = &Error{Code: CodeState}
	ErrRevision             = &Error{Code: CodeRevision}
	ErrFence                = &Error{Code: CodeFence}
	ErrLeaseExpired         = &Error{Code: CodeLeaseExpired}
	ErrQuota                = &Error{Code: CodeQuota}
	ErrBudget               = &Error{Code: CodeBudget}
	ErrOverflow             = &Error{Code: CodeOverflow}
	ErrConflict             = &Error{Code: CodeConflict}
	ErrDependency           = &Error{Code: CodeDependency}
	ErrContainment          = &Error{Code: CodeContainment}
	ErrWorkspace            = &Error{Code: CodeWorkspace}
	ErrAdmissionPaused      = &Error{Code: CodeAdmissionPaused}
	ErrAdmissionExpired     = &Error{Code: CodeAdmissionExpired}
	ErrGrantRevoked         = &Error{Code: CodeGrantRevoked}
	ErrGrantStale           = &Error{Code: CodeGrantStale}
	ErrAuthorityUnavailable = &Error{Code: CodeAuthorityUnavailable}
	ErrReceiptConflict      = &Error{Code: CodeReceiptConflict}
	ErrUncertain            = &Error{Code: CodeUncertain}
	ErrReplayUnsafe         = &Error{Code: CodeReplayUnsafe}
	ErrEvidence             = &Error{Code: CodeEvidence}
	ErrSize                 = &Error{Code: CodeSize}
	ErrStaleStore           = &Error{Code: CodeStaleStore}
)

// Identifiers. Rows are SQLite integer keys; the typed wrappers keep a step
// id from being passed where an attempt id is wanted.
type (
	AccountID     string
	JobID         int64
	StepID        int64
	AttemptID     int64
	ActionID      int64
	ArtifactID    int64
	ReservationID int64
)

// Scope binds every read and write to one account and one job. A job that
// exists in another account is indistinguishable from one that does not
// exist: both answer ErrScope.
type Scope struct {
	Account AccountID
	Job     JobID
}

func (s Scope) validate() error {
	if s.Account == "" || s.Job <= 0 {
		return fail(CodeScope, "empty scope")
	}
	return nil
}

// JobState is the closed job state set from the spec.
type JobState string

const (
	JobQueued    JobState = "queued"
	JobRunning   JobState = "running"
	JobWaiting   JobState = "waiting"
	JobVerifying JobState = "verifying"
	JobSucceeded JobState = "succeeded"
	JobFailed    JobState = "failed"
	JobCancelled JobState = "cancelled"
)

func (s JobState) Valid() bool {
	switch s {
	case JobQueued, JobRunning, JobWaiting, JobVerifying, JobSucceeded, JobFailed, JobCancelled:
		return true
	}
	return false
}

// Terminal reports whether the state admits no further transition.
func (s JobState) Terminal() bool {
	return s == JobSucceeded || s == JobFailed || s == JobCancelled
}

// WaitReason types a waiting job. Only the listed reasons exist.
type WaitReason string

const (
	WaitNone              WaitReason = ""
	WaitApproval          WaitReason = "approval"
	WaitProviderLimit     WaitReason = "provider_limit"
	WaitBudget            WaitReason = "budget"
	WaitDependency        WaitReason = "dependency"
	WaitRunnerUnavailable WaitReason = "runner_unavailable"
	WaitUncertainOutcome  WaitReason = "uncertain_external_outcome"
)

func (w WaitReason) Valid() bool {
	switch w {
	case WaitNone, WaitApproval, WaitProviderLimit, WaitBudget, WaitDependency, WaitRunnerUnavailable, WaitUncertainOutcome:
		return true
	}
	return false
}

// claimable reports whether a runner may claim a step while the job waits
// for this reason. Uncertain outcomes, budget and approval need an explicit
// resolution first; the others resolve by trying again.
func (w WaitReason) claimable() bool {
	switch w {
	case WaitProviderLimit, WaitDependency, WaitRunnerUnavailable:
		return true
	}
	return false
}

// TargetKind closes the set of things a job can be bound to.
type TargetKind string

const (
	TargetRepository TargetKind = "repository"
	TargetBusiness   TargetKind = "business"
)

// TargetBinding is the explicit account-side mapping of a job to what it
// works on. Nothing is inferred from names; a repository target needs a
// repository and a base revision, a business target needs a subject.
type TargetBinding struct {
	Kind TargetKind `json:"kind"`
	// Repository is the forge-qualified repository name, Ref the branch the
	// job may publish to, BaseRevision the exact base identity (a hash).
	// DefaultRef names the protected default branch; publication to it is
	// refused by the store before any adapter sees it.
	Repository   string `json:"repository,omitempty"`
	Ref          string `json:"ref,omitempty"`
	DefaultRef   string `json:"default_ref,omitempty"`
	BaseRevision string `json:"base_revision,omitempty"`
	App          string `json:"app,omitempty"`
	// Subject identifies a business target (a ledger period, a customer
	// file). No Git fields are required or allowed.
	Subject string `json:"subject,omitempty"`
}

func (t TargetBinding) validate() error {
	switch t.Kind {
	case TargetRepository:
		if t.Repository == "" || t.Ref == "" || t.DefaultRef == "" || t.BaseRevision == "" {
			return fail(CodeInvalid, "repository target needs repository, ref, default_ref and base_revision")
		}
		if t.Ref == t.DefaultRef {
			return fail(CodeInvalid, "repository target ref is the default branch")
		}
		if t.Subject != "" {
			return fail(CodeInvalid, "repository target carries a business subject")
		}
	case TargetBusiness:
		if t.Subject == "" {
			return fail(CodeInvalid, "business target needs a subject")
		}
		if t.Repository != "" || t.Ref != "" || t.DefaultRef != "" || t.BaseRevision != "" || t.App != "" {
			return fail(CodeInvalid, "business target carries repository fields")
		}
	default:
		return fail(CodeUnknownKind, "target kind %q", t.Kind)
	}
	return nil
}

// Predicate names the success predicate a job is held to.
type Predicate string

const (
	// PredicateSoftwareFix: frozen reproduction fails on base and passes on
	// the candidate under the trusted check definition, an independent
	// reviewer approved that exact candidate, and that exact candidate was
	// published with a receipt.
	PredicateSoftwareFix Predicate = "software_fix"
	// PredicateAttestedReconciliation: a reconciliation over at least
	// RequiredSources source records, with explicit discrepancies, approved
	// by an independent reviewer.
	PredicateAttestedReconciliation Predicate = "attested_reconciliation"
)

func (p Predicate) Valid() bool {
	return p == PredicateSoftwareFix || p == PredicateAttestedReconciliation
}

// EvidenceRequirement is the job's configured success predicate and its
// parameters. ExpectedSymptom must appear in the base failure message;
// CheckDefinitionHash pins the trusted check definition every result must
// have run under.
type EvidenceRequirement struct {
	Predicate           Predicate `json:"predicate"`
	ExpectedSymptom     string    `json:"expected_symptom,omitempty"`
	CheckDefinitionHash string    `json:"check_definition_hash,omitempty"`
	RequiredSources     int       `json:"required_sources,omitempty"`
}

func (e EvidenceRequirement) validate(kind TargetKind) error {
	switch e.Predicate {
	case PredicateSoftwareFix:
		if kind != TargetRepository {
			return fail(CodeInvalid, "software_fix predicate needs a repository target")
		}
		if e.ExpectedSymptom == "" || e.CheckDefinitionHash == "" {
			return fail(CodeInvalid, "software_fix predicate needs expected_symptom and check_definition_hash")
		}
	case PredicateAttestedReconciliation:
		if kind != TargetBusiness {
			return fail(CodeInvalid, "attested_reconciliation predicate needs a business target")
		}
		if e.RequiredSources < 1 {
			return fail(CodeInvalid, "attested_reconciliation predicate needs required_sources >= 1")
		}
	default:
		return fail(CodeUnknownKind, "predicate %q", e.Predicate)
	}
	return nil
}

// GrantSnapshot is the locally observed view of the console-owned grant:
// a reference and the version/epoch last confirmed online. It is an audit
// record, never an authorization source; admission compares it with a fresh
// Admission and refuses when they differ.
type GrantSnapshot struct {
	Ref        string    `json:"ref"`
	Version    int64     `json:"version"`
	Epoch      int64     `json:"epoch"`
	ObservedAt time.Time `json:"observed_at"`
}

// Job is the durable job record.
type Job struct {
	ID            JobID
	Account       AccountID
	Parent        JobID // 0 when top-level
	Requester     string
	Target        TargetBinding
	Evidence      EvidenceRequirement
	PolicyVersion int
	Policy        Policy
	Grant         GrantSnapshot
	State         JobState
	Wait          WaitReason
	Revision      int64
	Outcome       string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Capability closes the set of step capabilities. Each one admits a fixed
// set of artifact roles (see roleAllowed) so an implementer cannot register
// a reproduction and a reviewer cannot register a candidate.
type Capability string

const (
	CapReproduce Capability = "reproduce"
	CapImplement Capability = "implement"
	CapReview    Capability = "review"
	CapVerify    Capability = "verify"
	CapPublish   Capability = "publish"
	CapCollect   Capability = "collect"
	CapReconcile Capability = "reconcile"
)

func (c Capability) Valid() bool {
	switch c {
	case CapReproduce, CapImplement, CapReview, CapVerify, CapPublish, CapCollect, CapReconcile:
		return true
	}
	return false
}

// StepState is the closed step state set.
type StepState string

const (
	StepPending   StepState = "pending"
	StepRunning   StepState = "running"
	StepSucceeded StepState = "succeeded"
	StepFailed    StepState = "failed"
	StepCancelled StepState = "cancelled"
)

func (s StepState) Valid() bool {
	switch s {
	case StepPending, StepRunning, StepSucceeded, StepFailed, StepCancelled:
		return true
	}
	return false
}

// StepSpec describes one step at job creation. DependsOn names other steps
// of the same job by Key; the graph must be acyclic and at most MaxSteps.
type StepSpec struct {
	Key        string     `json:"key"`
	Capability Capability `json:"capability"`
	Version    int        `json:"version"`
	DependsOn  []string   `json:"depends_on,omitempty"`
}

// Step is the durable step record. Fence increases monotonically on every
// claim and every cancellation; an attempt is current only while its fence
// equals the step's.
type Step struct {
	ID         StepID
	Job        JobID
	Key        string
	Capability Capability
	Version    int
	DependsOn  []string
	State      StepState
	Fence      int64
	Holder     AttemptID // active attempt, 0 when none
	Attempts   int
}

// AttemptState is the closed attempt state set.
type AttemptState string

const (
	AttemptActive    AttemptState = "active"
	AttemptStopping  AttemptState = "stopping"  // stop requested, not yet acknowledged
	AttemptExpired   AttemptState = "expired"   // lease deadline passed; containment pending until acknowledged
	AttemptReleased  AttemptState = "released"  // runner gave the step back (waiting)
	AttemptStopped   AttemptState = "stopped"   // stop acknowledged
	AttemptSucceeded AttemptState = "succeeded" //
	AttemptFailed    AttemptState = "failed"    //
)

func (s AttemptState) Valid() bool {
	switch s {
	case AttemptActive, AttemptStopping, AttemptExpired, AttemptReleased, AttemptStopped, AttemptSucceeded, AttemptFailed:
		return true
	}
	return false
}

// Containment records whether the runner supervisor has confirmed the
// attempt's whole containment unit is gone. A step cannot be reclaimed while
// any prior attempt is still pending; the partial unique index on attempts
// (step_id) WHERE containment='pending' enforces one live attempt per step.
type Containment string

const (
	ContainmentPending   Containment = "pending"
	ContainmentContained Containment = "contained"
)

// Attempt is the durable attempt record.
type Attempt struct {
	ID            AttemptID
	Job           JobID
	Step          StepID
	Number        int
	Runner        string
	Workspace     string
	Fence         int64
	LeaseDeadline time.Time
	State         AttemptState
	Containment   Containment
	StopRequested time.Time
	StopAcked     time.Time
	Provider      string
	Model         string
	Effort        string
	Outcome       string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Handle is what a runner presents on every call after a claim. The store
// never trusts it: each field is compared with the stored attempt and step,
// and a mismatch is ErrFence. It carries no authority.
type Handle struct {
	Attempt AttemptID
	Fence   int64
	Runner  string
}

// Outcome closes the ways an attempt or action can end.
type Outcome string

const (
	OutcomeSuccess Outcome = "success"
	OutcomeFailure Outcome = "failure"
)

func (o Outcome) Valid() bool { return o == OutcomeSuccess || o == OutcomeFailure }

// AttemptResult is a runner's terminal report for its attempt.
type AttemptResult struct {
	Outcome Outcome
	Detail  string
}

// Operation closes the set of external operations an action may name.
type Operation string

const (
	OpProviderCall    Operation = "provider.call"
	OpForgePublish    Operation = "forge.publish_branch"
	OpTrackerPublish  Operation = "tracker.publish_event"
	OpJobContinue     Operation = "job.continue"     // authority check at startup
	OpAttemptContinue Operation = "attempt.continue" // authority check at renewal
)

func (o Operation) Valid() bool {
	switch o {
	case OpProviderCall, OpForgePublish, OpTrackerPublish, OpJobContinue, OpAttemptContinue:
		return true
	}
	return false
}

// external reports whether the operation is dispatched through an adapter.
func (o Operation) external() bool {
	return o == OpProviderCall || o == OpForgePublish || o == OpTrackerPublish
}

func operationAllowed(cap Capability, op Operation) bool {
	switch op {
	case OpProviderCall:
		return cap.Valid()
	case OpForgePublish, OpTrackerPublish:
		return cap == CapPublish
	default:
		return false
	}
}

// ReplayClass is the adapter's classification of an operation.
type ReplayClass string

const (
	ReplayReadOnly     ReplayClass = "read_only"    // replay freely
	ReplayIdempotent   ReplayClass = "idempotent"   // same key replays safely upstream
	ReplayReconcilable ReplayClass = "reconcilable" // ask the adapter by key before replaying
	ReplayUnsafe       ReplayClass = "unsafe"       // never replay without a receipt
)

func (c ReplayClass) Valid() bool {
	switch c {
	case ReplayReadOnly, ReplayIdempotent, ReplayReconcilable, ReplayUnsafe:
		return true
	}
	return false
}

// ActionState is the closed action state set. Terminal states: succeeded,
// failed, revoked. Uncertain is not terminal and blocks replay until an
// adapter receipt or definitive absence resolves it.
type ActionState string

const (
	ActionIntent      ActionState = "intent"      // persisted with its reservation, not admitted
	ActionDispatching ActionState = "dispatching" // admitted in a transaction; the adapter may be running
	ActionUncertain   ActionState = "uncertain"   // dispatched, reply lost
	ActionSucceeded   ActionState = "succeeded"
	ActionFailed      ActionState = "failed"
	ActionRevoked     ActionState = "revoked" // cancelled before dispatch; nothing was spent
)

func (s ActionState) Valid() bool {
	switch s {
	case ActionIntent, ActionDispatching, ActionUncertain, ActionSucceeded, ActionFailed, ActionRevoked:
		return true
	}
	return false
}

func (s ActionState) Terminal() bool {
	return s == ActionSucceeded || s == ActionFailed || s == ActionRevoked
}

// inFlight reports whether an external effect may exist and is unresolved.
func (s ActionState) inFlight() bool { return s == ActionDispatching || s == ActionUncertain }

// IntentSpec is what a runner asks the broker to record before anything
// external happens. Payload must be a JSON object; it is canonicalised and
// hashed, and a later intent under the same Key with a different hash is
// ErrConflict. Reserve is the maximum usage the dispatch may consume and is
// reserved in the same transaction.
type IntentSpec struct {
	Key       string
	Operation Operation
	Payload   []byte
	Reserve   Usage
}

// Action is the durable action record.
type Action struct {
	AdmittedIncarnation int64
	ID                  ActionID
	Job                 JobID
	Step                StepID
	Attempt             AttemptID
	Fence               int64
	Key                 string
	Operation           Operation
	Class               ReplayClass
	PayloadHash         string
	Payload             []byte
	State               ActionState
	Reservation         ReservationID
	Grant               GrantSnapshot
	AdmittedAt          time.Time
	AdmissionEnds       time.Time
	Receipt             *Receipt
	LastError           string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// Dispatch is the admitted, immutable request an adapter executes.
type Dispatch struct {
	Action    ActionID
	Key       string
	Operation Operation
	Payload   []byte
	Hash      string
}

// Receipt is an adapter's definitive answer. Usage nil means the adapter
// could not measure usage; the reservation then stays open. Two receipts
// for one action must carry the same ID and the same content, otherwise
// the second is ErrReceiptConflict.
type Receipt struct {
	ID       string            `json:"id"`
	Outcome  Outcome           `json:"outcome"`
	Usage    *Usage            `json:"usage,omitempty"`
	Provider string            `json:"provider,omitempty"`
	Model    string            `json:"model,omitempty"`
	Effort   string            `json:"effort,omitempty"`
	Detail   string            `json:"detail,omitempty"`
	Fields   map[string]string `json:"fields,omitempty"`
}

func (r Receipt) validate() error {
	if r.ID == "" {
		return fail(CodeInvalid, "receipt without id")
	}
	if !r.Outcome.Valid() {
		return fail(CodeUnknownKind, "receipt outcome %q", r.Outcome)
	}
	if r.Usage != nil {
		if err := r.Usage.validate(); err != nil {
			return err
		}
	}
	return nil
}

// ReconcileResult is an adapter's answer to "did key happen?". Definitive
// with a nil Receipt means the adapter proves it did not; non-definitive
// absence means wait.
type ReconcileResult struct {
	Receipt    *Receipt
	Definitive bool
}

// Event is one entry of a job's append-only log, appended in the same
// transaction as the change it records.
type Event struct {
	Job      JobID
	Seq      int64
	Type     string
	Actor    string
	Payload  []byte
	SourceAt time.Time
}

// Role closes the set of artifact roles.
type Role string

const (
	RoleReproduction    Role = "reproduction"     // frozen reproduction, registered by reproduce before any candidate
	RoleBaseResult      Role = "base_result"      // CheckResult of the reproduction on the base
	RoleCandidate       Role = "candidate"        // candidate identity and content
	RoleCandidateResult Role = "candidate_result" // CheckResult of the reproduction on the candidate
	RoleReview          Role = "review"           // Review of an exact candidate or reconciliation
	RoleSourceRecord    Role = "source_record"    // business input
	RoleReconciliation  Role = "reconciliation"   // business output over source records
)

func (r Role) Valid() bool {
	switch r {
	case RoleReproduction, RoleBaseResult, RoleCandidate, RoleCandidateResult, RoleReview, RoleSourceRecord, RoleReconciliation:
		return true
	}
	return false
}

// roleAllowed is the closed capability -> role table.
func roleAllowed(c Capability, r Role) bool {
	switch c {
	case CapReproduce:
		return r == RoleReproduction || r == RoleBaseResult
	case CapImplement:
		return r == RoleCandidate
	case CapReview:
		return r == RoleReview
	case CapVerify:
		return r == RoleCandidateResult || r == RoleBaseResult
	case CapCollect:
		return r == RoleSourceRecord
	case CapReconcile:
		return r == RoleReconciliation
	}
	return false
}

// Provenance records who produced an artifact: the producer identity, the
// provider and model behind it and the context (conversation or session)
// it came from. Independence of a review is decided on these three.
type Provenance struct {
	Producer string `json:"producer"`
	Provider string `json:"provider"`
	Model    string `json:"model,omitempty"`
	Context  string `json:"context"`
}

func (p Provenance) validate() error {
	if p.Producer == "" || p.Provider == "" || p.Context == "" {
		return fail(CodeInvalid, "provenance needs producer, provider and context")
	}
	return nil
}

// ArtifactSpec is a registration request. The store computes the hash.
type ArtifactSpec struct {
	Role       Role
	MediaType  string
	Payload    []byte
	Provenance Provenance
}

// Artifact is the immutable registered record.
type Artifact struct {
	ID         ArtifactID
	Job        JobID
	Step       StepID
	Attempt    AttemptID
	Fence      int64
	Role       Role
	Hash       string
	MediaType  string
	Size       int64
	Provenance Provenance
	Payload    []byte
	CreatedAt  time.Time
}

// CheckOutcome closes the ways a check run can end. Only Fail counts as the
// expected base failure and only Pass as a candidate pass; everything else
// is invalid evidence.
type CheckOutcome string

const (
	CheckPass         CheckOutcome = "pass"
	CheckFail         CheckOutcome = "fail"
	CheckCompileError CheckOutcome = "compile_error"
	CheckSkipped      CheckOutcome = "skipped"
	CheckNoTests      CheckOutcome = "no_tests"
)

func (c CheckOutcome) Valid() bool {
	switch c {
	case CheckPass, CheckFail, CheckCompileError, CheckSkipped, CheckNoTests:
		return true
	}
	return false
}

// CheckResult is the JSON payload of base_result and candidate_result
// artifacts: which reproduction ran, on what, under which check
// definition, and what happened.
type CheckResult struct {
	ReproductionHash    string       `json:"reproduction_hash"`
	SubjectHash         string       `json:"subject_hash"`
	CheckDefinitionHash string       `json:"check_definition_hash"`
	Outcome             CheckOutcome `json:"outcome"`
	TestsRun            int          `json:"tests_run"`
	TestsFailed         int          `json:"tests_failed"`
	FailureMessage      string       `json:"failure_message,omitempty"`
}

// Verdict closes a review's answer.
type Verdict string

const (
	VerdictApprove Verdict = "approve"
	VerdictReject  Verdict = "reject"
)

func (v Verdict) Valid() bool { return v == VerdictApprove || v == VerdictReject }

// Review is the JSON payload of a review artifact: the exact subject hash
// (candidate or reconciliation) and the verdict. Independence comes from
// the artifact's Provenance, not from this payload.
type Review struct {
	SubjectHash string  `json:"subject_hash"`
	Verdict     Verdict `json:"verdict"`
	Notes       string  `json:"notes,omitempty"`
}

// Reconciliation is the JSON payload of a reconciliation artifact.
type Reconciliation struct {
	SourceHashes  []string      `json:"source_hashes"`
	Matched       int           `json:"matched"`
	Discrepancies []Discrepancy `json:"discrepancies"`
}

// Discrepancy is one explicit unresolved difference between sources.
type Discrepancy struct {
	Key    string `json:"key"`
	Detail string `json:"detail"`
}

// Usage is integer accounting. CostMicros is in micro-units of the
// configured currency. All fields are non-negative; arithmetic on them is
// checked and refuses overflow.
type Usage struct {
	Calls        int64 `json:"calls"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	CostMicros   int64 `json:"cost_micros"`
}

func (u Usage) validate() error {
	if u.Calls < 0 || u.InputTokens < 0 || u.OutputTokens < 0 || u.CostMicros < 0 {
		return fail(CodeInvalid, "negative usage")
	}
	return nil
}

func (u Usage) add(v Usage) (Usage, error) {
	var out Usage
	var err error
	if out.Calls, err = addChecked(u.Calls, v.Calls); err != nil {
		return out, err
	}
	if out.InputTokens, err = addChecked(u.InputTokens, v.InputTokens); err != nil {
		return out, err
	}
	if out.OutputTokens, err = addChecked(u.OutputTokens, v.OutputTokens); err != nil {
		return out, err
	}
	if out.CostMicros, err = addChecked(u.CostMicros, v.CostMicros); err != nil {
		return out, err
	}
	return out, nil
}

// within reports whether u fits under l.
func (u Usage) within(l Limits) bool {
	return u.Calls <= l.Calls && u.InputTokens <= l.InputTokens && u.OutputTokens <= l.OutputTokens && u.CostMicros <= l.CostMicros
}

func addChecked(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, fail(CodeInvalid, "negative accounting value")
	}
	s := a + b
	if s < a {
		return 0, fail(CodeOverflow, "sum overflows")
	}
	return s, nil
}

func mulChecked(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, fail(CodeInvalid, "negative accounting value")
	}
	if a == 0 || b == 0 {
		return 0, nil
	}
	p := a * b
	if p/b != a {
		return 0, fail(CodeOverflow, "product overflows")
	}
	return p, nil
}

// ReservationState closes the ledger row states.
type ReservationState string

const (
	ReservationOpen           ReservationState = "open"
	ReservationSettled        ReservationState = "settled"
	ReservationSettledAudited ReservationState = "settled_audited" // conservative operator settlement at the reserved maximum
	ReservationReleased       ReservationState = "released"        // intent revoked before anything was dispatched
)

func (s ReservationState) Valid() bool {
	switch s {
	case ReservationOpen, ReservationSettled, ReservationSettledAudited, ReservationReleased:
		return true
	}
	return false
}

// Reservation is one ledger row.
type Reservation struct {
	ID        ReservationID
	Account   AccountID
	Job       JobID
	Step      StepID
	Attempt   AttemptID
	Action    ActionID
	Reserved  Usage
	Settled   Usage
	State     ReservationState
	ReceiptID string
	SettledBy string
	CreatedAt time.Time
	SettledAt time.Time
}

// LedgerSummary is reserved-plus-spent accounting for one scope. Reserved
// counts open reservations at their reserved maximum; Spent counts settled
// ones at their settled usage. Charged is the sum both limits are checked
// against.
type LedgerSummary struct {
	Reserved Usage
	Spent    Usage
	Charged  Usage
}

// Limits bounds usage. Every field is a hard cap.
type Limits struct {
	Calls        int64 `json:"calls"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	CostMicros   int64 `json:"cost_micros"`
}

func (l Limits) validate(what string) error {
	if l.Calls <= 0 || l.InputTokens <= 0 || l.OutputTokens <= 0 || l.CostMicros <= 0 {
		return fail(CodeInvalid, "%s limits must all be positive and explicit", what)
	}
	return nil
}

// CancelReport is what Cancel returns: the job is cancelled, but stops may
// still be pending and external effects may be in flight. Neither is
// claimed complete here.
type CancelReport struct {
	Children     []CancelReport // descendant scopes whose workers must also stop
	Job          JobID
	Revision     int64
	StopsPending []AttemptID
	InFlight     []ActionID
	Revoked      []ActionID
	OpenReserved Usage
}

// Status is the store's startup/quarantine state.
type Status struct {
	Incarnation     int64
	AdmissionPaused bool
	Quarantine      bool
	QuarantineWhy   string
	SchemaVersion   int
}
