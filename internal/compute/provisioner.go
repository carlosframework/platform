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
