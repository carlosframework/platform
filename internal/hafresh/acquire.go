package hafresh

import "time"

// Action is what an HA acquire does with the lock it read.
type Action int

const (
	ActCreate Action = iota + 1 // the lock is absent: create it, if the prefix is empty
	ActTake                     // write over the lock, conditional on its ETag
	ActHeld                     // someone holds it: refuse, naming them
	ActRefuse                   // refuse: Reason says why
)

func (a Action) String() string {
	switch a {
	case ActCreate:
		return "create"
	case ActTake:
		return "take"
	case ActHeld:
		return "held"
	case ActRefuse:
		return "refuse"
	}
	return "unknown"
}

// Decision is DecideAcquire's answer. Reason is "absent", "release
// marker", the holder's owner for ActHeld, or the refusal.
type Decision struct {
	Action Action
	Reason string
}

// Proofs are the facts DecideAcquire cannot read from the lock.
// SameBoxEmpty proves that nothing of the host still runs on this box
// (Task 12); nil, false or an error refuses the same-box takeover.
type Proofs struct{ SameBoxEmpty func() (bool, error) }

// Refusal reasons, matched by callers and tests.
const (
	ReasonAbsent        = "absent"
	ReasonMarker        = "release marker"
	ReasonLeftoverLock  = "leftover lock"
	ReasonBadMarker     = "malformed release marker"
	ReasonSameBoxUnsure = "same box without emptiness proof"
	ReasonOtherExpired  = "another box's expired lease"
)

// DecideAcquire is the HA acquire's one table (I1), for HA hosts only:
//
//   - absent: create (the caller still proves the prefix empty);
//   - present, not HA-format: refuse, a leftover lock;
//   - a release marker, clean or not: take;
//   - an unexpired HA owner: held, by that owner;
//   - expired, owned by this box's non-empty instance id: take only with
//     the same-box emptiness proof, else refuse;
//   - expired, any other box: refuse. Expiry alone never hands an HA lock
//     to another box.
func DecideAcquire(v View, self Self, now time.Time, p Proofs) Decision {
	if v.Absent {
		return Decision{ActCreate, ReasonAbsent}
	}
	if !v.HAOn() {
		return Decision{ActRefuse, ReasonLeftoverLock}
	}
	if v.Lock.Release != nil {
		return Decision{ActTake, ReasonMarker}
	}
	o, ok := ParseOwner(v.Lock.Owner)
	if !ok {
		// HA-format by its marker owner, but without the marker record.
		return Decision{ActRefuse, ReasonBadMarker}
	}
	if !now.After(v.Lock.ExpiresAt) {
		return Decision{ActHeld, v.Lock.Owner}
	}
	if self.IID == "" || o.IID != self.IID {
		return Decision{ActRefuse, ReasonOtherExpired}
	}
	if p.SameBoxEmpty == nil {
		return Decision{ActRefuse, ReasonSameBoxUnsure}
	}
	empty, err := p.SameBoxEmpty()
	if err != nil {
		return Decision{ActRefuse, ReasonSameBoxUnsure + ": " + err.Error()}
	}
	if !empty {
		return Decision{ActRefuse, ReasonSameBoxUnsure}
	}
	return Decision{ActTake, "same box, proven empty"}
}
