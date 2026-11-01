package team

import (
	"time"
)

// PolicyVersion is the one policy shape this binary understands. A stored
// policy with another version, or any field outside Policy, fails closed.
const PolicyVersion = 1

// Byte limits. Payloads, events and artifacts above these are refused
// before any state changes.
const (
	MaxPayloadBytes  = 64 << 10
	MaxArtifactBytes = 1 << 20
	MaxEventBytes    = 16 << 10
	MaxSteps         = 16
)

// Policy is a job's finite execution policy. It is bound at creation,
// stored with the job, and compared by version at every admission. The
// Rates make the currency reservation explicit: a reservation's cost is
// computed from its token and call maxima at these rates, and a policy
// without a positive cost cap is refused.
type Policy struct {
	Version int `json:"version"`
	// Job caps the job's own ledger (its reservations plus its children's).
	Job Limits `json:"job"`
	// Account caps the account's ledger across all its jobs.
	Account Limits `json:"account"`
	// PerCall caps one provider call's reservation. Calls is 1.
	PerCall Limits `json:"per_call"`
	Rates   Rates  `json:"rates"`

	MaxAttemptsPerStep    int `json:"max_attempts_per_step"`
	MaxConcurrentAttempts int `json:"max_concurrent_attempts"` // per job and per account
	MaxDepth              int `json:"max_depth"`               // 1: a job may have children but no grandchildren
	LeaseSeconds          int `json:"lease_seconds"`
	AdmissionSeconds      int `json:"admission_seconds"`
	JobSeconds            int `json:"job_seconds"`
	AttemptSeconds        int `json:"attempt_seconds"`

	// RequireDistinctReviewProvider makes a review count only when its
	// provider differs from the candidate's. The pilot has it on; turning it
	// off needs a policy grant and is not the fixture's business.
	RequireDistinctReviewProvider bool `json:"require_distinct_review_provider"`
}

// Rates is the versioned price table in micro-units per token or call.
type Rates struct {
	Version          int   `json:"version"`
	InputMicrosPer   int64 `json:"input_micros_per_token"`
	OutputMicrosPer  int64 `json:"output_micros_per_token"`
	CallMicrosPer    int64 `json:"call_micros"`
	ForgeMicrosPer   int64 `json:"forge_call_micros"`
	TrackerMicrosPer int64 `json:"tracker_call_micros"`
}

// DefaultPolicy returns the pilot ceilings from the spec: two concurrent
// attempts, depth one, two attempts per step, 24 provider calls, 45 minutes
// per job and 20 per attempt, 200,000 input and 40,000 generated tokens in
// total, 32,000 input and 4,000 generated per call. The cost cap and rates
// are the caller's: there is no default currency ceiling.
func DefaultPolicy(costCapMicros int64, rates Rates) Policy {
	return Policy{
		Version:                       PolicyVersion,
		Job:                           Limits{Calls: 24, InputTokens: 200_000, OutputTokens: 40_000, CostMicros: costCapMicros},
		Account:                       Limits{Calls: 24, InputTokens: 200_000, OutputTokens: 40_000, CostMicros: costCapMicros},
		PerCall:                       Limits{Calls: 1, InputTokens: 32_000, OutputTokens: 4_000, CostMicros: costCapMicros},
		Rates:                         rates,
		MaxAttemptsPerStep:            2,
		MaxConcurrentAttempts:         2,
		MaxDepth:                      1,
		LeaseSeconds:                  60,
		AdmissionSeconds:              5,
		JobSeconds:                    45 * 60,
		AttemptSeconds:                20 * 60,
		RequireDistinctReviewProvider: true,
	}
}

// Validate checks the policy is finite, explicit and the known version.
func (p Policy) Validate() error {
	if p.Version != PolicyVersion {
		return fail(CodeUnknownKind, "policy version %d", p.Version)
	}
	if err := p.Job.validate("job"); err != nil {
		return err
	}
	if err := p.Account.validate("account"); err != nil {
		return err
	}
	if err := p.PerCall.validate("per_call"); err != nil {
		return err
	}
	if p.PerCall.Calls != 1 {
		return fail(CodeInvalid, "per_call.calls must be 1")
	}
	if p.Rates.Version <= 0 || p.Rates.InputMicrosPer < 0 || p.Rates.OutputMicrosPer < 0 || p.Rates.CallMicrosPer < 0 || p.Rates.ForgeMicrosPer < 0 || p.Rates.TrackerMicrosPer < 0 {
		return fail(CodeInvalid, "rates need a positive version and non-negative prices")
	}
	if p.MaxAttemptsPerStep <= 0 || p.MaxConcurrentAttempts <= 0 || p.MaxDepth < 0 || p.LeaseSeconds <= 0 || p.AdmissionSeconds <= 0 || p.AdmissionSeconds > 5 || p.JobSeconds <= 0 || p.AttemptSeconds <= 0 {
		return fail(CodeInvalid, "policy counts and durations must be positive; admission at most 5s")
	}
	if p.MaxDepth > 1 {
		return fail(CodeInvalid, "this prototype supports at most one child-job level")
	}
	maxSeconds := int64(time.Duration(1<<63-1) / time.Second)
	for _, seconds := range []int{p.LeaseSeconds, p.AdmissionSeconds, p.JobSeconds, p.AttemptSeconds} {
		if int64(seconds) > maxSeconds {
			return fail(CodeInvalid, "policy duration exceeds time.Duration")
		}
	}
	// A per-call reservation must itself be priceable without overflow.
	if _, err := p.price(OpProviderCall, Usage{Calls: 1, InputTokens: p.PerCall.InputTokens, OutputTokens: p.PerCall.OutputTokens}); err != nil {
		return err
	}
	return nil
}

// ParsePolicy decodes a stored or supplied policy. Unknown fields and
// unknown versions fail closed.
func ParsePolicy(raw []byte) (Policy, error) {
	var p Policy
	if err := strictJSON(raw, &p); err != nil {
		return Policy{}, fail(CodeUnknownKind, "policy: %v", err)
	}
	if err := p.Validate(); err != nil {
		return Policy{}, err
	}
	return p, nil
}

func (p Policy) lease() time.Duration     { return time.Duration(p.LeaseSeconds) * time.Second }
func (p Policy) admission() time.Duration { return time.Duration(p.AdmissionSeconds) * time.Second }

// price fills Usage.CostMicros from the token and call maxima of a
// reservation at the policy's rates, with overflow checks. The caller's own
// CostMicros is added on top (an adapter-declared fixed charge).
func (p Policy) price(op Operation, u Usage) (Usage, error) {
	var perCall int64
	switch op {
	case OpProviderCall:
		perCall = p.Rates.CallMicrosPer
	case OpForgePublish:
		perCall = p.Rates.ForgeMicrosPer
	case OpTrackerPublish:
		perCall = p.Rates.TrackerMicrosPer
	default:
		return Usage{}, fail(CodeUnknownKind, "operation %q has no price", op)
	}
	in, err := mulChecked(u.InputTokens, p.Rates.InputMicrosPer)
	if err != nil {
		return Usage{}, err
	}
	out, err := mulChecked(u.OutputTokens, p.Rates.OutputMicrosPer)
	if err != nil {
		return Usage{}, err
	}
	calls, err := mulChecked(u.Calls, perCall)
	if err != nil {
		return Usage{}, err
	}
	total := u.CostMicros
	for _, v := range []int64{in, out, calls} {
		if total, err = addChecked(total, v); err != nil {
			return Usage{}, err
		}
	}
	u.CostMicros = total
	return u, nil
}

// reserveLimits is the per-reservation ceiling for an operation. Provider
// calls are bounded by PerCall; forge and tracker publications carry no
// tokens and exactly one call.
func (p Policy) reserveLimits(op Operation) Limits {
	switch op {
	case OpProviderCall:
		return p.PerCall
	default:
		return Limits{Calls: 1, InputTokens: 0, OutputTokens: 0, CostMicros: p.PerCall.CostMicros}
	}
}
