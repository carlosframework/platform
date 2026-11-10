package grouprollaws

import (
	"strings"

	"github.com/carlosframework/platform/internal/grouproll"
)

// MapPhase maps an Auto Scaling LifecycleState to exactly one phase (spec
// §5.2). The table is total: a state it does not list is Unknown, which the
// core refuses as unknown_phase. Absent is never a state; it is a member the
// group does not list.
func MapPhase(state string) grouproll.Phase {
	switch state {
	case "InService":
		return grouproll.Serving
	case "EnteringStandby":
		return grouproll.Parking
	case "Standby":
		return grouproll.Parked
	case "Pending", "PreInService", "Pending:Proceed":
		return grouproll.Returning
	case "Pending:Wait":
		return grouproll.ReturnHeld
	}
	if strings.HasPrefix(state, "Terminat") {
		return grouproll.Leaving
	}
	return grouproll.Unknown
}
