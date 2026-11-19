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
	// GenerationsEligible is whether this box takes a storage-generations
	// lock at all (Option A, 8a3d302 for Paul, 2026-11-19): only a group
	// member whose switch is on or fast. False, the default, refuses every
	// generations lock (View.Generations), held, expired or a release
	// marker, before any other row, the way a slice-0 box refuses one: a
	// fixed box or a box with the switch off never takes or writes one,
	// so it never runs a generations host and an activation below the
	// floor there cannot meet one.
	GenerationsEligible bool
	// GenerationsFast is the box switch's `fast` (CARLOS_HA_GENERATIONS,
	// storage generations spec §5.3, slice 4). It changes the table only
	// for a generations lock (View.Generations): see DecideAcquire.
	GenerationsFast bool
	// LiveOwnerTerminated and LiveSameBoxEmpty are the proofs the `fast`
	// rows ask about an UNEXPIRED generations lock; nil falls back to
	// OwnerTerminated and SameBoxEmpty. A refused proof there is no
	// failure (the owner stays held until its expiry, as without the
	// flag), so a caller wires these without the alarms it raises when
	// an expired lock's proof is refused.
	LiveOwnerTerminated func(iid string) (bool, error)
	LiveSameBoxEmpty    func() (bool, error)
}

// live is p with the live proofs, where set, in place of the ordinary
// ones: what the `fast` rows ask about an unexpired lock.
func (p Proofs) live() Proofs {
	if p.LiveOwnerTerminated != nil {
		p.OwnerTerminated = p.LiveOwnerTerminated
	}
	if p.LiveSameBoxEmpty != nil {
		p.SameBoxEmpty = p.LiveSameBoxEmpty
	}
	return p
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
	// ReasonGenerationsIneligible refuses a storage-generations lock on a
	// box that does not take them (Proofs.GenerationsEligible false).
	ReasonGenerationsIneligible = "generations lock on a box that takes none (a fixed box, or the switch off)"
)

// DecideAcquire is the HA acquire's one table (I1), for HA hosts only.
// term is the lease term (lease.LeaseTTL in production):
//
//   - a storage-generations lock (View.Generations) on a box that is not
//     eligible for them (Proofs.GenerationsEligible false: a fixed box,
//     or a group member with the switch off): refuse, whatever else the
//     lock says (Option A);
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
//
// With p.GenerationsFast (the switch's `fast`) and a generations lock
// (View.Generations), three rows change (spec §5.3, slice 4). Every take
// of such a lock starts its own generation, so a late write of an earlier
// holder lands in that holder's generation, which the successor has
// copied from and no longer reads as current; the waits that kept such a
// write out of the successor's history have nothing left to guard:
//
//   - an unsettled release marker is taken at once (no rev 6.7 wait);
//   - an unexpired owner of another box's non-empty instance id is taken
//     when the cloud confirms that instance terminated (N-HA9's expiry
//     clause goes; the proof stays);
//   - an unexpired owner of this box's non-empty instance id is taken
//     with the same-box emptiness proof (the proof stays).
//
// These two rows ask p's live proofs (LiveOwnerTerminated,
// LiveSameBoxEmpty) where set. A missing, false or failed proof leaves an
// unexpired owner held until its expiry, as without the flag. Every other row, and every row of a
// lock that is not a generations lock, is the table above, whatever the
// flag says.
func DecideAcquire(v View, self Self, now time.Time, term time.Duration, p Proofs) Decision {
	if p.LocalEligible == nil || !p.LocalEligible() {
		return Decision{Action: ActRefuse, Reason: ReasonPoolIneligible}
	}
	if len(v.Unknown) > 0 {
		return Decision{Action: ActRefuse, Reason: ReasonUnknownField}
	}
	if v.Generations() && !p.GenerationsEligible {
		return Decision{Action: ActRefuse, Reason: ReasonGenerationsIneligible}
	}
	if v.Absent {
		return Decision{Action: ActCreate, Reason: ReasonAbsent}
	}
	if !v.HAOn() {
		return Decision{Action: ActRefuse, Reason: ReasonLeftoverLock}
	}
	fast := p.GenerationsFast && v.Generations()
	if m := v.Lock.Release; m != nil {
		if opens := MarkerOpensAt(*m, term); !fast && !opens.IsZero() && !now.After(opens) {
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
		if fast && o.IID != "" {
			var d Decision
			if o.IID != self.IID {
				d = decideOtherBox(o, p.live())
			} else {
				d = decideSameBox(p.live())
			}
			if d.Action == ActTake {
				return d
			}
		}
		return Decision{Action: ActHeld, Reason: v.Lock.Owner, Until: v.Lock.ExpiresAt}
	}
	if o.IID == "" {
		return Decision{Action: ActRefuse, Reason: ReasonOtherExpired}
	}
	if o.IID != self.IID {
		return decideOtherBox(o, p)
	}
	return decideSameBox(p)
}

// decideSameBox is the row for a lock of this box's non-empty instance
// id: taken only on the emptiness proof.
func decideSameBox(p Proofs) Decision {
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

// decideOtherBox is the row for a lock of another box's non-empty
// instance id: taken only on the termination proof. The refusal reasons
// name an expired lease, the only one refused (an unexpired owner whose
// proof fails is held instead).
func decideOtherBox(o Owner, p Proofs) Decision {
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
