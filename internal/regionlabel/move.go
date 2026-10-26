package regionlabel

import "github.com/carlosframework/platform/internal/provision"

// moveClass is where a move stands against its flip (spec §3.3). rec.Move
// stays on the record through landing, opening, finishing and a return, so
// "has a move" is not "moving forward".
type moveClass int

const (
	moveUnknown moveClass = iota
	moveBeforeFlip
	moveArriving
	moveReturning
)

// moveClasses maps every Phase 1 and offline state. TestEveryMoveStateHasAPhrase
// fails when either const block grows a state this map does not name.
var moveClasses = map[string]moveClass{
	provision.MovePreparing:    moveBeforeFlip,
	provision.MoveReady:        moveBeforeFlip,
	provision.MoveCutting:      moveBeforeFlip,
	provision.OfflineStaging:   moveBeforeFlip,
	provision.OfflineStopping:  moveBeforeFlip,
	provision.OfflineSealing:   moveBeforeFlip,
	provision.OfflineSealed:    moveBeforeFlip,
	provision.MoveLanding:      moveArriving,
	provision.MoveCommitted:    moveArriving,
	provision.OfflineLanding:   moveArriving,
	provision.OfflineLanded:    moveArriving,
	provision.OfflineOpen:      moveArriving,
	provision.OfflineFinishing: moveArriving,
	provision.MoveAborting:     moveReturning,
	provision.MoveReverting:    moveReturning,
	provision.MoveRollingBack:  moveReturning,
	provision.MoveStuck:        moveReturning,
	provision.OfflineReverting: moveReturning,
}

// The move phrases (copy row RC-4).
const (
	phraseMovingTo      = "moving to "
	phraseArrivingFrom  = "arriving from "
	phraseReturningFrom = "returning from "
)

// MovePhrase is the phrase beside an instance's label while its record
// carries a move: "" with none, and "" for a state this build does not know
// (never a guess). The label itself is always the record's region.
func MovePhrase(rec provision.Record, home string, n Names) string {
	m := rec.Move
	if m == nil {
		return ""
	}
	switch moveClasses[m.State] {
	case moveBeforeFlip:
		return phraseMovingTo + ForCode(m.To, home, n).Text
	case moveArriving:
		return phraseArrivingFrom + ForCode(m.From, home, n).Text
	case moveReturning:
		return phraseReturningFrom + ForCode(m.To, home, n).Text
	}
	return ""
}
