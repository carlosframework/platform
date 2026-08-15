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
	// "terminated"|"absent") for a cloud id in region. A cloud id is not
	// routable on its own, so the caller carries the region it recorded
	// when the box was provisioned.
	DescribeBox(ctx context.Context, region, cloudID string) (state string, err error)
	// TerminateBox is idempotent: absent and already-terminated succeed.
	// It is also identity-checked, exactly as EnsureBox is: an instance
	// that EXISTS but does not carry the (fleet) tag is a refusal, not a
	// success and never a termination — the destructive verb must be at
	// least as sure of what it is addressing as the constructive one.
	TerminateBox(ctx context.Context, fleet, region, cloudID string) error
	// ListBoxes answers the cloud ids of every NON-TERMINATED instance
	// carrying the fleet's managed-fleet tag in region — the defensive sweep
	// the console's retention reap runs before it deletes a fleet's bucket and
	// role. A box that was launched but never recorded (a CreateRentedBox that
	// failed and was never repaired by re-run) is invisible to the console's
	// own rows; this is the one way to see it, so the reap can refuse rather
	// than abandon it running and billing.
	ListBoxes(ctx context.Context, region, fleet string) (cloudIDs []string, err error)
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
