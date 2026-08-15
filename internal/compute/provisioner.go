package compute

import "context"

// Provisioner is the compute half of the objstore seam: everything the
// console needs a cloud to do for a managed fleet box. Every method is
// idempotent — "already exists" and "already gone" are successes — and
// identity is the deterministic (fleet, label) tag pair, never a state
// file.
type Provisioner interface {
	// EnsureProfile creates (if absent) the per-fleet IAM role + instance
	// profile scoped to exactly bucketARN, and answers the profile name.
	EnsureProfile(ctx context.Context, fleet, bucketARN string) (profile string, err error)
	// EnsureBox launches the instance if no live instance carries the
	// (fleet, label) tags, and answers its cloud id either way. A
	// terminated instance does not count as carrying the tags: EnsureBox
	// after TerminateBox launches a replacement with a new id.
	EnsureBox(ctx context.Context, req BoxRequest) (cloudID string, err error)
	// DescribeBox answers lifecycle state ("pending"|"running"|
	// "terminated"|"absent") for a cloud id.
	DescribeBox(ctx context.Context, cloudID string) (state string, err error)
	// TerminateBox is idempotent: absent and already-terminated succeed.
	TerminateBox(ctx context.Context, cloudID string) error
	// DeleteProfile removes the fleet's role + profile once its last box
	// is gone. Absent succeeds.
	DeleteProfile(ctx context.Context, fleet string) error
}

type BoxRequest struct {
	Fleet, Label string
	Region       string // cloud region from the catalog row
	InstanceType string
	AMI          string
	RootGB       int
	Profile      string // from EnsureProfile
	UserData     string // cloud-init, Task 9
}
