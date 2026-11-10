package grouproll

import "sort"

// The terminate recovery bounds (scripts/region-group-roll.py). Times are
// integer milliseconds, like Activity.Time.
const (
	TerminateRetries = 2      // resends per tool run; a later resume starts again
	TerminateSettle  = 120000 // ms for the group to show a received terminate
	TerminatePending = 600000 // ms a running terminate activity may take
	terminateSkew    = 5000   // ms an activity may start before the intent
)

// activityFailed and activityPending are AWS ScalingActivityStatusCode
// values: "Successful" and these are known; any other status is unknown.
var (
	activityFailed  = map[string]bool{"Failed": true, "Cancelled": true}
	activityPending = map[string]bool{
		"PendingSpotBidPlacement": true, "WaitingForSpotInstanceRequestId": true,
		"WaitingForSpotInstanceId": true, "WaitingForInstanceId": true, "PreInService": true,
		"InProgress": true, "WaitingForELBConnectionDraining": true, "MidLifecycleAction": true,
		"WaitingForInstanceWarmup": true, "WaitingForConnectionDraining": true,
		"WaitingForInPlaceUpdateToStart": true, "WaitingForInPlaceUpdateToFinalize": true,
		"InPlaceUpdateInProgress": true,
	}
)

// TerminateFacts are terminate_decision's inputs (the script's depart_watch
// builds them). Phase is the member's phase in the group (Absent when
// unlisted). Answered says the latest intent got a response, ActivityID is
// the activity that response named ("" for none), PreviousIDs are activity
// IDs known from earlier attempts, Activities are the member's terminate
// activities. IntentAt and Now are milliseconds since the epoch; IntentSeq
// is the intent's journal sequence, journaled with the facts; Retries counts
// resends in this run.
type TerminateFacts struct {
	Phase       Phase
	Answered    bool
	ActivityID  string
	PreviousIDs []string
	Activities  []Activity
	IntentAt    int64
	IntentSeq   int
	Now         int64
	Retries     int
}

// TerminateDecision is the script's terminate_decision(): the one decision
// for a terminate after its durable intent. It returns exactly one of done,
// wait, retry, or fail with the text key of an explicit, recoverable stop.
//
// For an answered attempt that named its activity, only that activity
// decides (until it is listed, the attempt gets its settlement allowance).
// Otherwise an activity that started no earlier than 5 s before the latest
// intent and whose ID no earlier attempt owns decides, so an old attempt's
// failure never decides a new one.
func TerminateDecision(f TerminateFacts) Decision {
	if f.Phase == Absent || f.Phase == Leaving {
		return Decision{Action: "done"}
	}
	if f.Phase != Parked {
		return Decision{Action: "fail", Reason: "terminate_left_standby"}
	}
	age := f.Now - f.IntentAt
	retry := Decision{Action: "retry"}
	if f.Retries >= TerminateRetries {
		retry = Decision{Action: "fail", Reason: "terminate_failed"}
	}
	previous := make(map[string]bool, len(f.PreviousIDs))
	for _, id := range f.PreviousIDs {
		previous[id] = true
	}
	var mine []Activity
	for _, a := range f.Activities {
		if f.ActivityID != "" {
			if a.ID == f.ActivityID {
				mine = append(mine, a)
			}
		} else if a.Time >= f.IntentAt-terminateSkew && !previous[a.ID] {
			mine = append(mine, a)
		}
	}
	// The script's sorted() is stable: among equal times the last listed decides.
	sort.SliceStable(mine, func(i, j int) bool { return mine[i].Time < mine[j].Time })
	if len(mine) > 0 {
		status := mine[len(mine)-1].Status
		switch {
		case activityFailed[status]:
			return retry
		case status == "Successful":
			if age < TerminateSettle {
				return wait()
			}
			return Decision{Action: "fail", Reason: "terminate_unsettled"}
		case activityPending[status]:
			if age < TerminatePending {
				return wait()
			}
			return Decision{Action: "fail", Reason: "terminate_stuck"}
		}
		return Decision{Action: "fail", Reason: "terminate_status"}
	}
	if f.Answered && age < TerminateSettle {
		return wait()
	}
	return retry
}
