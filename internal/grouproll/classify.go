package grouproll

import "time"

// Decision is one decider answer (the script's Decision tuple). Action names
// the next step; Reason is a text key when the step stops; Delay is how long
// a wait sleeps.
type Decision struct {
	Action, Reason string
	Delay          time.Duration
}

// waitDelay is the script's Decision("wait", delay=5).
const waitDelay = 5 * time.Second

func wait() Decision { return Decision{Action: "wait", Delay: waitDelay} }

// Facts are classify's inputs: every key the script's decision_facts builds
// (scripts/region-group-roll.py:1566-1610) and every observation its return,
// resume and rollback loops add. Phase stands in for the raw lifecycle state
// (Absent when the group does not list the member). The script reads a
// missing key as a default; here the zero value is that default except where
// noted: Context "" is "return", ExitState "" is "none", Readiness "" is
// "unknown" and ErrorReason "" is "api". DivergenceRecorded and FloorChecked
// default to true in the script, so callers always set them, as
// decision_facts does.
type Facts struct {
	Context string // "return", "resume" or "rollback"

	// Journal facts.
	Done               bool
	ExitIntent         bool
	ExitState          string // "none", "dispatched", "acknowledged" or "ambiguous"
	Hook               bool
	DivergenceRecorded bool
	HoldStarted        bool
	Prepared           bool
	MinimumIntent      bool
	ActionVerified     bool
	AlreadyRestored    bool
	FloorChecked       bool
	DrainFailed        bool
	N                  int

	// Group facts, meaningful when Observed.
	Observed       bool
	Phase          Phase
	Minimum        *int // nil when the group was not described
	Desired        *int
	Maximum        *int
	MembersMatch   bool
	TemplateMatch  bool
	Deregistered   bool
	TargetsHealthy bool

	// Loop observations.
	TimedOut       bool
	PendingChecked bool
	PeersChecked   bool
	Readiness      string // "unknown", "ok" or "dropped"
	OperationError bool
	DescribeError  bool
	ErrorReason    string
	StatusChecked  bool
	StatusError    bool
}

func eq(p *int, n int) bool { return p != nil && *p == n }

func (f Facts) errorReason() string {
	if f.ErrorReason == "" {
		return "api"
	}
	return f.ErrorReason
}

// Classify is the script's classify(), branch for branch. The tool never
// sends a lifecycle completion or ABANDON: a return hook blocks success, a
// terminated or replaced member is a failure, and provider-driven InService
// goes to the hold even without readiness.
func Classify(f Facts) Decision {
	context, phase, n := f.Context, f.Phase, f.N
	if context == "" {
		context = "return"
	}
	ready := f.Readiness
	if ready == "" {
		ready = "unknown"
	}
	minimum, desired := f.Minimum, f.Desired
	if context == "rollback" {
		if f.TimedOut {
			return Decision{Action: "resumable", Reason: "uncertain_action"}
		}
		if f.StatusError {
			return wait()
		}
		if f.StatusChecked {
			return Decision{Action: "inspect-rollback"}
		}
		return Decision{Action: "observe-status"}
	}
	if context == "resume" {
		if f.Done {
			return Decision{Action: "finish"}
		}
		// A failed drain stops the transaction: return the member and the shape.
		if f.ExitIntent || f.Hook || f.HoldStarted || f.DrainFailed {
			return Decision{Action: "return"}
		}
		if f.OperationError || f.DescribeError {
			return Decision{Action: "resumable", Reason: f.errorReason()}
		}
		if !f.PendingChecked {
			return Decision{Action: "observe-action"}
		}
		if !f.Prepared {
			return Decision{Action: "prepare"}
		}
	}
	if context == "return" && f.Hook && !f.DivergenceRecorded {
		return Decision{Action: "diverged", Reason: "return_hook"}
	}
	if f.DescribeError || f.OperationError {
		return Decision{Action: "resumable", Reason: f.errorReason()}
	}
	if !f.Observed {
		return Decision{Action: "describe"}
	}
	if context == "return" && phase == ReturnHeld {
		return Decision{Action: "diverged", Reason: "return_hook"}
	}

	gone := phase == Absent || phase == Leaving
	sent := f.ExitState != "" && f.ExitState != "none"
	if context == "return" && (sent || f.Hook) {
		if gone || !f.MembersMatch {
			return Decision{Action: "failed", Reason: "lost_member"}
		}
		switch phase {
		case Parked, Parking, Returning, ReturnHeld, Serving:
		default:
			return Decision{Action: "failed", Reason: "unknown_phase"}
		}
	}
	shape := f.MembersMatch && f.TemplateMatch && eq(f.Maximum, n) && n >= 2
	held := eq(minimum, n-1) && eq(desired, n-1)
	if context == "return" && (f.Hook || f.HoldStarted) {
		if !shape || gone {
			return Decision{Action: "resumable", Reason: "members"}
		}
		if f.TimedOut {
			return Decision{Action: "resumable", Reason: "return_phase"}
		}
		if (phase == Parked || phase == Parking) && f.HoldStarted {
			if !held {
				return Decision{Action: "resumable", Reason: "held"}
			}
			if phase == Parked && f.Deregistered {
				return Decision{Action: "held"}
			}
			return wait()
		}
		if phase == Serving {
			if eq(minimum, n-1) && eq(desired, n) {
				return Decision{Action: "hold"}
			}
			return Decision{Action: "resumable", Reason: "held"}
		}
		return Decision{Action: "resumable", Reason: "return_phase"}
	}

	if !shape {
		return Decision{Action: "resumable", Reason: "members"}
	}
	if f.TimedOut {
		if phase == Parked {
			return Decision{Action: "resumable", Reason: "timeout"}
		}
		return Decision{Action: "resumable", Reason: "return_phase"}
	}
	minimumOK := eq(minimum, n-1) || eq(minimum, n)

	if context == "resume" {
		switch phase {
		case Serving:
			if !eq(desired, n) || !minimumOK || (eq(minimum, n-1) && !f.MinimumIntent) {
				return Decision{Action: "resumable", Reason: "shape"}
			}
			if !f.PeersChecked {
				return Decision{Action: "check-peers"}
			}
			// The floor decides the rule (drain or DR-4) before any group write.
			if !f.FloorChecked {
				return Decision{Action: "floor"}
			}
			if eq(minimum, n) {
				return Decision{Action: "lower-minimum"}
			}
			return Decision{Action: "enter"}
		case Parked, Parking:
			if !held {
				return Decision{Action: "resumable", Reason: "held"}
			}
			if phase != Parked || !f.Deregistered {
				return wait()
			}
			if !f.ActionVerified && !f.AlreadyRestored {
				return Decision{Action: "mutate"}
			}
			if ready == "unknown" {
				return Decision{Action: "observe-ready"}
			}
			if ready == "ok" {
				return Decision{Action: "return"}
			}
			return wait()
		}
		return Decision{Action: "resumable", Reason: "held"}
	}

	if phase == Parked {
		if !held {
			return Decision{Action: "resumable", Reason: "held"}
		}
		if !f.Deregistered {
			return wait()
		}
		if ready == "unknown" {
			return Decision{Action: "observe-ready"}
		}
		if ready == "ok" {
			return Decision{Action: "exit"}
		}
		return wait()
	}
	if !f.ExitIntent {
		return Decision{Action: "resumable", Reason: "return_intent"}
	}
	if !eq(desired, n) || !minimumOK {
		return Decision{Action: "resumable", Reason: "members"}
	}
	if phase == Returning {
		return wait()
	}
	if phase == Serving {
		if !f.TargetsHealthy {
			return wait()
		}
		if ready == "unknown" {
			return Decision{Action: "observe-ready"}
		}
		if ready != "ok" {
			return wait()
		}
		if !eq(minimum, n) {
			return Decision{Action: "restore-minimum"}
		}
		return Decision{Action: "finish-return"}
	}
	return Decision{Action: "resumable", Reason: "return_phase"}
}
