package compute

import (
	"context"
	"errors"
	"time"
)

// ErrLaunchRejected is a definitive refusal of one request with no side
// effect. It says nothing about an earlier dispatch of the same token.
// ErrLaunchConflict means the client token was already used with other
// parameters: an instance may exist, so it is ambiguity, never a rejection.
// ErrLaunchNotSent means the call failed before the launch request was
// dispatched (a pre-launch read failed, for one): this call launched
// nothing. Like ErrLaunchRejected it says nothing about an earlier dispatch
// of the same token.
var (
	ErrLaunchRejected   = errors.New("launch rejected")
	ErrLaunchConflict   = errors.New("launch conflict")
	ErrLaunchNotSent    = errors.New("launch not sent")
	ErrIdentityMismatch = errors.New("instance identity mismatch")
)

// LaunchReason is the provider-neutral reason a launch was rejected. It is
// one of the four fixed values below: adapters map their own error codes to
// it and keep the provider's message to themselves, so a reason can be
// persisted and shown to a member as it is.
type LaunchReason string

const (
	LaunchReasonCapacity      LaunchReason = "capacity"
	LaunchReasonInstanceLimit LaunchReason = "instance_limit"
	LaunchReasonSettings      LaunchReason = "settings"
	LaunchReasonOther         LaunchReason = "other"
)

// LaunchRejection is an ErrLaunchRejected that says why.
type LaunchRejection struct{ Reason LaunchReason }

func (r LaunchRejection) Error() string { return "launch rejected: " + string(r.Reason) }
func (r LaunchRejection) Unwrap() error { return ErrLaunchRejected }

// LaunchRejectionReason is the reason err carries: LaunchReasonOther unless
// err wraps a LaunchRejection with one of the four fixed reasons.
func LaunchRejectionReason(err error) LaunchReason {
	var r LaunchRejection
	if errors.As(err, &r) {
		switch r.Reason {
		case LaunchReasonCapacity, LaunchReasonInstanceLimit, LaunchReasonSettings:
			return r.Reason
		}
	}
	return LaunchReasonOther
}

type Identity struct{ Deployment, Fleet, Label, Operation string }
type LaunchSpec struct {
	Identity
	Region, InstanceType, Image, Subnet string
	SecurityGroups                      []string
	RootGB                              int
	UserData                            string
	ClientToken                         string
}
type State string

const (
	StatePending      State = "pending"
	StateRunning      State = "running"
	StateStopping     State = "stopping"
	StateStopped      State = "stopped"
	StateShuttingDown State = "shutting-down"
	StateTerminated   State = "terminated"
)

type Instance struct {
	CloudID, Region string
	Identity        Identity
	State           State
	Reason          string
	LaunchedAt      time.Time
}
type Provisioner interface {
	Launch(ctx context.Context, s LaunchSpec) (Instance, error)
	Find(ctx context.Context, region string, id Identity) ([]Instance, error)
	// Lookup addresses the exact cloud ID, without filtering by identity tags.
	// Only definitive absence of that ID in the region returns os.ErrNotExist.
	Lookup(ctx context.Context, region, cloudID string) (Instance, error)
	Terminate(ctx context.Context, region, cloudID string, want Identity) error
	ListDeployment(ctx context.Context, region, deployment string) ([]Instance, error)
	ConsoleOutput(ctx context.Context, region, cloudID string) (string, error)
}
