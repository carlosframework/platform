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
// marker", the holder's owner for ActHeld, or the refusal. Until is, for
// ActHeld only, when the lock frees: the owner's expiry, or an unsettled
// marker's opening (MarkerOpensAt).
type Decision struct {
	Action Action
	Reason string
	Until  time.Time
}

// Proofs are the facts DecideAcquire cannot read from the lock.
// SameBoxEmpty proves that nothing of the host still runs on this box
// (Task 12); nil, false or an error refuses the same-box takeover.
// OwnerTerminated asks the cloud whether the instance id is confirmed
// terminated (a stopped or unknown instance is not); nil, false or an
// error refuses the takeover of another box's expired lock.
type Proofs struct {
	// LocalEligible proves this box serves the host pool; nil refuses.
	LocalEligible   func() bool
	SameBoxEmpty    func() (bool, error)
	OwnerTerminated func(iid string) (bool, error)
	// ObserveRefusal receives the classified view after an acquire round refuses.
	ObserveRefusal func(View, Decision)
}

// Refusal reasons, matched by callers and tests.
const (
	ReasonPoolIneligible = "ha_pool_ineligible"
	ReasonAbsent         = "absent"
	ReasonMarker         = "release marker"
	ReasonLeftoverLock   = "leftover lock"
	ReasonBadMarker      = "malformed release marker"
	ReasonSameBoxUnsure  = "same box without emptiness proof"
	ReasonOtherExpired   = "another box's expired lease"
	ReasonSameBox        = "same box, proven empty"
	ReasonTerminated     = "holder terminated"
	// ReasonUnknownField refuses a lock carrying a carlos_ field this
	// binary does not know (View.Unknown): a later release wrote it.
	ReasonUnknownField = "unknown lock field"
)

// DecideAcquire is the HA acquire's one table (I1), for HA hosts only.
// term is the lease term (lease.LeaseTTL in production):
//
//   - absent: create (the caller still proves the prefix empty);
//   - present, carrying a carlos_ field this binary does not know
//     (View.Unknown): refuse, whatever else the lock says. A later release
//     wrote it (a storage-generations lock or release marker), and taking
//     it would ignore what the field means (spec §9, slice 0);
//   - present, not HA-format: refuse, a leftover lock;
//   - a clean or settled release marker: take;
//   - an unsettled release marker: held until its At plus term, then take
//     (MarkerOpensAt). Its holder may have an upload in flight, and the
//     successor writes the same prefix: the wait is the margin N-HA9
//     gives a dead owner's writes. No termination proof applies: the
//     releaser is usually alive, and a proof would not stop a request S3
//     already has;
//   - an unexpired HA owner: held, by that owner;
//   - expired, owned by this box's non-empty instance id: take only with
//     the same-box emptiness proof, else refuse;
//   - expired, owned by another box's non-empty instance id: take only
//     when the cloud confirms that instance terminated, else refuse.
//     Expiry alone never hands an HA lock to another box, and a
//     terminated owner's lock is not taken before it expires (N-HA9);
//   - expired, owned by a box with no instance id: refuse.
func DecideAcquire(v View, self Self, now time.Time, term time.Duration, p Proofs) Decision {
	if p.LocalEligible == nil || !p.LocalEligible() {
		return Decision{Action: ActRefuse, Reason: ReasonPoolIneligible}
	}
	if len(v.Unknown) > 0 {
		return Decision{Action: ActRefuse, Reason: ReasonUnknownField}
	}
	if v.Absent {
		return Decision{Action: ActCreate, Reason: ReasonAbsent}
	}
	if !v.HAOn() {
		return Decision{Action: ActRefuse, Reason: ReasonLeftoverLock}
	}
	if m := v.Lock.Release; m != nil {
		if opens := MarkerOpensAt(*m, term); !opens.IsZero() && !now.After(opens) {
			return Decision{Action: ActHeld, Reason: v.Lock.Owner, Until: opens}
		}
		return Decision{Action: ActTake, Reason: ReasonMarker}
	}
	o, ok := ParseOwner(v.Lock.Owner)
	if !ok {
		// HA-format by its marker owner, but without the marker record.
		return Decision{Action: ActRefuse, Reason: ReasonBadMarker}
	}
	if !now.After(v.Lock.ExpiresAt) {
		return Decision{Action: ActHeld, Reason: v.Lock.Owner, Until: v.Lock.ExpiresAt}
	}
	if o.IID == "" {
		return Decision{Action: ActRefuse, Reason: ReasonOtherExpired}
	}
	if o.IID != self.IID {
		return decideOtherExpired(o, p)
	}
	if p.SameBoxEmpty == nil {
		return Decision{Action: ActRefuse, Reason: ReasonSameBoxUnsure}
	}
	empty, err := p.SameBoxEmpty()
	if err != nil {
		return Decision{Action: ActRefuse, Reason: ReasonSameBoxUnsure + ": " + err.Error()}
	}
	if !empty {
		return Decision{Action: ActRefuse, Reason: ReasonSameBoxUnsure}
	}
	return Decision{Action: ActTake, Reason: ReasonSameBox}
}

// decideOtherExpired is the row for an expired lock of another box's
// non-empty instance id.
func decideOtherExpired(o Owner, p Proofs) Decision {
	if p.OwnerTerminated == nil {
		return Decision{Action: ActRefuse, Reason: ReasonOtherExpired}
	}
	gone, err := p.OwnerTerminated(o.IID)
	if err != nil {
		return Decision{Action: ActRefuse, Reason: ReasonOtherExpired + ": " + err.Error()}
	}
	if !gone {
		return Decision{Action: ActRefuse, Reason: ReasonOtherExpired}
	}
	return Decision{Action: ActTake, Reason: ReasonTerminated}
}
