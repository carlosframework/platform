package grouproll

import "context"

// Phase is a member's provider-neutral lifecycle phase (spec §5.2). The core
// decides on phases; each adapter maps its raw states to exactly one, and the
// journal keeps the raw state beside the phase for operators.
type Phase string

const (
	Serving    Phase = "Serving"    // InService
	Parking    Phase = "Parking"    // EnteringStandby
	Parked     Phase = "Parked"     // Standby
	Returning  Phase = "Returning"  // Pending, PreInService, Pending:Proceed
	ReturnHeld Phase = "ReturnHeld" // Pending:Wait
	Leaving    Phase = "Leaving"    // every Terminat* state
	Absent     Phase = "Absent"     // not in the group
	Unknown    Phase = "Unknown"    // anything else (warm pools, detach, ...)
)

// Member is one group member as the group description lists it.
type Member struct {
	Phase   Phase
	Raw     string
	Healthy bool
}

// GroupView is the script's "group" response: the group's identity, its
// capacity, its members and the launch template it pins. Template holds the
// provider's template reference exactly as described (nil when the group has
// none); the core compares it whole.
type GroupView struct {
	Name, ARN, Deployment, Region string
	Minimum, Desired, Maximum     int
	Members                       map[string]Member
	Template                      map[string]any
	TargetGroups                  []string
}

// MemberRow is one member's own membership row (the script's "instance"
// response), which the probe reconciles against Describe.
type MemberRow struct {
	IID      string
	Group    string
	Template map[string]any
	Raw      string
	Phase    Phase
	Healthy  bool
}

// Activity is one scaling activity naming a member, classified as the
// script's "activities" response does. Kind is "enter", "exit" or
// "terminate"; Status is the provider's status code ("" when absent). Time
// is the activity's start in integer milliseconds since the epoch (the
// script held float seconds; format 2 journals hold integers only).
type Activity struct {
	ID, Kind, Status string
	Time             int64
}

// Hook is the group's launch lifecycle hook as described.
type Hook struct {
	Name       string
	Timeout    int
	Default    string
	Transition string
}

// InstanceState is whether an instance still exists (close-lost evidence).
// State is the provider's instance state, or "not-found" when a successful,
// filtered describe returned no instance; an error is never absence.
// Describe holds the fields of the describe response the adapter read.
type InstanceState struct {
	IID      string
	State    string
	Describe map[string]any
}

// WriteResult is a provider write's outcome. Activity is the write's activity
// id when the response named exactly one. Uncertain is set when the provider
// answered success without one ("uncertain-success" in the script): a
// describe must settle the outcome before another write. Response keeps the
// provider's answer for the journal.
type WriteResult struct {
	Activity  string
	Uncertain bool
	Response  any
}

// Group is the provider's group calls (spec §5.1). Every failed or malformed
// provider call is an Uncertain{Key: "api"}; validation failures are a
// Refusal. No method can lower desired capacity except Park, which parks one
// member with decrement (H4).
type Group interface {
	Describe(ctx context.Context) (GroupView, error)
	Targets(ctx context.Context, arn string) (map[string]string, error)
	Hook(ctx context.Context) (Hook, error)
	Online(ctx context.Context, iid string) (bool, error)
	Activities(ctx context.Context, iid string) ([]Activity, error)
	Membership(ctx context.Context, iid string) (row MemberRow, found bool, err error)
	Instance(ctx context.Context, iid string) (InstanceState, error)
	TemplateRelease(ctx context.Context, tpl map[string]any) (string, error)
	// TemplateData is the launch template version's data with its user data
	// removed (spec §7.1): what must be identical for the provider
	// observation to carry across a re-pin.
	TemplateData(ctx context.Context, tpl map[string]any) (map[string]any, error)
	SetMinimum(ctx context.Context, n int) (WriteResult, error)
	RaiseDesired(ctx context.Context, n int) (WriteResult, error)
	Park(ctx context.Context, iid string) (WriteResult, error)
	Unpark(ctx context.Context, iid string) (WriteResult, error)
	Terminate(ctx context.Context, iid string) (WriteResult, error)
}
