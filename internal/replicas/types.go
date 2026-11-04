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

var ErrConsoleUnreachable = errors.New("console unreachable")

var ErrFenced = errors.New("replicas: fenced")
var ErrInvalid = errors.New("replicas: invalid transition")

type Authority interface {
	Err() error
	Lost() <-chan struct{}
	SafeUntil() (time.Time, error)
	Release(context.Context) error
}

type Deploy struct {
	ID          string   `json:"id,omitempty"`
	Incarnation string   `json:"incarnation,omitempty"`
	Target      Build    `json:"target,omitempty"`
	Previous    Build    `json:"previous,omitempty"`
	Phase       string   `json:"phase,omitempty"`
	Term        string   `json:"term,omitempty"`
	Order       []string `json:"order,omitempty"`
	Completed   []string `json:"completed,omitempty"`
	ActiveBox   string   `json:"active_box,omitempty"`
	Revision    uint64   `json:"revision,omitempty"`
}

type ReleaseChange struct {
	Op       string `json:"op,omitempty"`
	ID       string `json:"id,omitempty"`
	Term     string `json:"term,omitempty"`
	Revision uint64 `json:"revision,omitempty"`
	Target   Build  `json:"target,omitempty"`
}
