package replicas

import (
	"context"
	"errors"
	"time"
)

type Identity struct {
	Account     string `json:"account,omitempty"`
	App         string `json:"app,omitempty"`
	Host        string `json:"host,omitempty"`
	Incarnation string `json:"incarnation,omitempty"`
}

type Build struct {
	Version string `json:"version,omitempty"`
	Digest  string `json:"digest,omitempty"`
}

type Coordinator struct {
	Term      string    `json:"term,omitempty"`
	Box       string    `json:"box,omitempty"`
	BootID    string    `json:"boot_id,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
}

type CoordinatorChange struct {
	Op     string `json:"op,omitempty"`
	Term   string `json:"term,omitempty"`
	Box    string `json:"box,omitempty"`
	BootID string `json:"boot_id,omitempty"`
}

type CoordinatorReply struct {
	Lease       Coordinator `json:"lease,omitempty"`
	RemainingMS int64       `json:"remaining_ms,omitempty"`
}

type CoordinatorHeldError struct{ RetryAt time.Time }

func (e *CoordinatorHeldError) Error() string { return "replicas: coordinator held" }

// ErrConsoleUnreachable is a wire value, not reworded: boxes send its text
// as a rollout reason, and the CLI and console match on it across
// versions (copy SR-1-C14).
var ErrConsoleUnreachable = errors.New("console unreachable")

var ErrFenced = errors.New("replicas: fenced")
var ErrInvalid = errors.New("replicas: invalid transition")

// ReleaseRefused is a release transition the record's writer refused
// (ErrFenced or ErrInvalid, in Err), with the attempt the record held when
// the writer's caller read it in the same call: Current, nil when the
// record held none. A box re-runs its adoption on Current once (#511 F11),
// so a refusal needs no further read.
type ReleaseRefused struct {
	Err     error
	Current *Deploy
}

func (e *ReleaseRefused) Error() string { return e.Err.Error() }
func (e *ReleaseRefused) Unwrap() error { return e.Err }

// ReleaseMark is a box's own evidence of one release attempt it moved to
// releasing (#511 F11): the attempt ID and the term it wrote releasing
// under, whether it then reached the command's exec (Started), and whether
// it later closed that attempt as unknown knowing the command never started
// here (Closed). A box keeps one per host, on its own disk; it is never on
// the record.
type ReleaseMark struct {
	ID      string `json:"id"`
	Term    string `json:"term"`
	Started bool   `json:"started,omitempty"`
	Closed  bool   `json:"closed,omitempty"`
}

type Authority interface {
	Err() error
	Lost() <-chan struct{}
	SafeUntil() (time.Time, error)
	Release(context.Context) error
}

// Deploy is one release run of an instance lifetime and build, and the
// ordered copy swaps that follow a passed release (deploy.go).
type Deploy struct {
	ID          string `json:"id,omitempty"`
	Incarnation string `json:"incarnation,omitempty"`
	Target      Build  `json:"target,omitempty"`
	// Previous is the baseline the writer set at begin: the build a copy
	// runs while this attempt's target is not allowed on it.
	Previous Build `json:"previous,omitempty"`
	// Baselines overrides Previous for the boxes whose baseline differs
	// from it: the per-box build each was authorised to run when this
	// attempt began (CarryBaselines). A box absent from it has Previous.
	// The writer sets it at begin and carries it unchanged; only a new
	// attempt after a halted swap needs it.
	Baselines map[string]Build `json:"baselines,omitempty"`
	// BaselineSet says the writer set Previous and Baselines at begin
	// (CarryBaselines), so they are every box's explicit baseline: an
	// empty Previous, or an empty entry in Baselines, means the box may
	// run nothing until it holds a permit (#511 micro-fix, P1a). Only a
	// legacy record lacks it, and only its empty Previous falls back to
	// LastGood (Deploy.Baseline).
	BaselineSet bool `json:"baseline_set,omitempty"`
	// Phase is the release phase: pending, releasing, released, failed,
	// unknown, or done once every ordered copy switched.
	Phase string `json:"phase,omitempty"`
	Term  string `json:"term,omitempty"`
	// LastGood is the target of this lifetime's last attempt whose release
	// passed. The writer sets it at released and carries it forward on every
	// begin; failed and unknown never clear it.
	LastGood Build `json:"last_good,omitzero"`
	// RetryOf equal to ID asks for one explicit retry of this failed or
	// unknown attempt. On a different ID it names the attempt whose retry
	// this attempt consumed.
	RetryOf string `json:"retry_of,omitempty"`
	// RetryRequest names the explicit retry request that wrote RetryOf. It
	// rides onto the attempt that consumes the retry, so a replay of the
	// same request finishes only the records it has not reached.
	RetryRequest string `json:"retry_request,omitempty"`
	// Swap is the box-by-box switch after a passed release.
	Swap     Swap   `json:"swap,omitzero"`
	Revision uint64 `json:"revision,omitempty"`
}

// Swap holds at most one outstanding permit. ActiveBox is unresolved from
// grant until its matching ACK; Permit is the deploy revision that granted it.
type Swap struct {
	Order     []string `json:"order,omitempty"`
	Completed []string `json:"completed,omitempty"`
	ActiveBox string   `json:"active_box,omitempty"`
	Permit    uint64   `json:"permit,omitempty"`
	Halted    bool     `json:"halted,omitempty"`
	// Bootstrap marks an order made when no assigned box was up: its first
	// copy started alone, so it was not an availability-preserving rollout.
	Bootstrap bool `json:"bootstrap,omitempty"`
	// WorkersFailed names the box whose switch completed while the new
	// build's workers failed there; it halted the deploy (DeployChange).
	WorkersFailed string `json:"workers_failed,omitempty"`
	// WebFailed names the box whose switch completed and whose new build
	// then failed there (DeployChange.WebFailed); it halted the deploy.
	WebFailed string `json:"web_failed,omitempty"`
}

type ReleaseChange struct {
	Op       string `json:"op,omitempty"`
	ID       string `json:"id,omitempty"`
	Term     string `json:"term,omitempty"`
	Revision uint64 `json:"revision,omitempty"`
	Target   Build  `json:"target,omitempty"`
	// RetryOf is set only on the begin that consumes an explicit retry.
	RetryOf string `json:"retry_of,omitempty"`
}
