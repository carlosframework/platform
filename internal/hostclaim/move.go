package hostclaim

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Move phases on the claim's op (moves spec §7.5, §19.1). The record
// carries the detailed journal; the claim carries only what the flip,
// the commit and a rollback compare.
const (
	PhaseMoving   = ""         // moving, before the seal
	PhaseSealed   = "sealed"   // moving, after the cut's staged phase
	PhaseAborting = "aborting" // moving, the interim abort has begun
)

// Journal keys the cut and the flip write on the claim's op (moves spec
// §7.4, §7.5). The record carries the detail; the claim carries what the
// flip, the commit and a rollback compare.
const (
	JournalSeal           = "seal"            // the sealed cut's summary
	JournalSrcGen         = "src_gen"         // the source's generation, journalled at the flip
	JournalSourceStamp    = "source_stamp"    // the source installation's stamp S, journalled at the flip
	JournalCutSession     = "cut_session"     // the cut's session
	JournalRevPhase       = "rev_phase"       // a revert's own phase
	JournalEvidenceSource = "evidence_source" // the source's stop evidence (K3)
	JournalEvidenceTarget = "evidence_target" // the target's stop evidence (K3)
)

// journalReleasedMove is the key under which a serving op remembers the
// move that released it (K8).
const journalReleasedMove = "released_move"

// BeginMove is K2: the request door CASes serving → moving, with the move
// id, both participants and exec = the source box. The source must already
// be the executor; nothing moves exec here. Touched is not widened: K12
// has every write site add its own region or box first (Touch). Every
// other claim field (holder, admissions, generation, chores) is left as
// found.
func BeginMove(opID, by, sourceBox, targetBox, targetRegion string, now time.Time) func(*Claim) error {
	return func(c *Claim) error {
		if err := StartGuard(c, []string{targetRegion}, []string{targetBox}); err != nil {
			return err
		}
		if opID == "" || sourceBox == "" || targetBox == "" || targetRegion == "" {
			return fmt.Errorf("%w: a move needs an op id, two boxes and a target region", ErrMalformed)
		}
		if c.Op.Exec != sourceBox {
			return fmt.Errorf("%w: exec is %q, the move's source is %q", ErrWrongState, c.Op.Exec, sourceBox)
		}
		c.Op = Op{Kind: KindMoving, ID: opID, Phase: PhaseMoving, By: by, StartedAt: now.UTC(), Exec: sourceBox,
			Participants: []string{sourceBox, targetBox},
			Intent:       map[string]string{"to": targetRegion, "source": sourceBox, "target": targetBox}}
		return nil
	}
}

// MoveAdmission is what a claim-mode request door proved before its start
// CAS (claim Plan 5 Task 7): the canonical app id, the id of the exact
// "move" registration the control writer minted for this claim observation
// (always the move's op id, so admission draining keeps it while the op
// holds the claim), and both boxes' enrollments from the signed roster.
// hostclaim only records them; hostops.BeginClaimMove does the proving.
type MoveAdmission struct {
	AppID, AdmissionID, SourceEnrollment, TargetEnrollment string
}

// BeginAdmittedMove is BeginMove plus the admission it ran under, in the same
// closure and so the same CAS. The move's own keys ("source", "target", "to")
// are unchanged; "app_id", "admission_id", "source_enrollment" and
// "target_enrollment" are additive. ConvertMovingToRelocating requires the
// first three.
func BeginAdmittedMove(opID, by, sourceBox, targetBox, targetRegion string, now time.Time, a MoveAdmission) func(*Claim) error {
	return func(c *Claim) error {
		if a.AppID == "" || a.AdmissionID == "" || a.AdmissionID != opID || !validEnrollment(a.SourceEnrollment) || !validEnrollment(a.TargetEnrollment) || a.SourceEnrollment == a.TargetEnrollment {
			return fmt.Errorf("%w: an admitted move needs its app, its registration and both enrollments", ErrMalformed)
		}
		if err := BeginMove(opID, by, sourceBox, targetBox, targetRegion, now)(c); err != nil {
			return err
		}
		c.Op.Intent["app_id"] = a.AppID
		c.Op.Intent["admission_id"] = a.AdmissionID
		c.Op.Intent["source_enrollment"] = a.SourceEnrollment
		c.Op.Intent["target_enrollment"] = a.TargetEnrollment
		return nil
	}
}

// validEnrollment is the roster's enrollment token: 32 lowercase hex.
func validEnrollment(e string) bool {
	if len(e) != 32 {
		return false
	}
	for _, r := range e {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// Touch is K12: a write site adds its region or box to touched before its
// first write there, under the op it serves. Idempotent.
func Touch(opID string, regions, boxes []string) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireOp(opID)(c); err != nil {
			return err
		}
		c.Touched.Regions = union(c.Touched.Regions, regions)
		c.Touched.Boxes = union(c.Touched.Boxes, boxes)
		return nil
	}
}

// RequireMoveOp is K5's revalidation in one closure: op id, kind and phase
// must be what the step expects.
func RequireMoveOp(opID, kind, phase string) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireOp(opID)(c); err != nil {
			return err
		}
		if c.Op.Kind != kind || c.Op.Phase != phase {
			return fmt.Errorf("%w: op is %s/%q, step expects %s/%q", ErrWrongState, c.Op.Kind, c.Op.Phase, kind, phase)
		}
		return nil
	}
}

// ReleaseMove is K8: the interim abort hands the host back to serving. It
// is legal only from moving, before the seal (phase "" or "aborting"), and
// only once no obligation under this op remains. The serving op keeps
// exec and records which move released it: operation-bound completion
// evidence for the abort's crash boundary (RequireReleasedMove).
func ReleaseMove(opID, execBox string) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireOp(opID)(c); err != nil {
			return err
		}
		if c.Op.Kind != KindMoving || (c.Op.Phase != PhaseMoving && c.Op.Phase != PhaseAborting) {
			return fmt.Errorf("%w: op is %s/%q, a release needs moving before the seal", ErrWrongState, c.Op.Kind, c.Op.Phase)
		}
		if execBox == "" {
			return fmt.Errorf("%w: a release names the executor", ErrMalformed)
		}
		for _, o := range c.Obligations {
			if o.Op == opID {
				return fmt.Errorf("%w: %s %s%s is still owed under this move", ErrPendingChore, o.Kind, o.Region, o.Box)
			}
		}
		c.Op = Op{Kind: KindServing, Exec: execBox, Journal: map[string]string{journalReleasedMove: opID}}
		return nil
	}
}

// RequireReleasedMove is the replay rule for a crashed abort: nil when
// the claim is serving and its op records that move opID released it,
// else ErrStaleOp. A plain serving claim, or one released by another
// move, does not satisfy it.
func RequireReleasedMove(opID string) func(*Claim) error {
	return func(c *Claim) error {
		if opID == "" || c.Op.Kind != KindServing || c.Op.Journal[journalReleasedMove] != opID {
			return fmt.Errorf("%w: the claim does not record move %q as released", ErrStaleOp, opID)
		}
		return nil
	}
}

func setJournal(c *Claim, k, v string) {
	if c.Op.Journal == nil {
		c.Op.Journal = map[string]string{}
	}
	c.Op.Journal[k] = v
}

// SetJournal records move journal entries under the op (D1): what the
// claim half must read with the same fresh read as an admission. It names
// the op only, so any kind may use it.
func SetJournal(opID string, kv map[string]string) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireOp(opID)(c); err != nil {
			return err
		}
		for k, v := range kv {
			setJournal(c, k, v)
		}
		return nil
	}
}

// SetMovePhase moves the op's phase one step, under its kind. A replay
// finds the phase already moved and is refused (ErrWrongState).
func SetMovePhase(opID, kind, from, to string) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireMoveOp(opID, kind, from)(c); err != nil {
			return err
		}
		c.Op.Phase = to
		return nil
	}
}

// ExecToNone is K3: the participant that holds execution and has written
// stop evidence for this op gives it up, citing the evidence under
// journalKey (evidence_source or evidence_target). Nobody moves exec from
// one box to another. A replay after a crash finds exec already empty and
// the same evidence journalled: that is idempotent, not a conflict.
func ExecToNone(opID, box, evidenceKey, journalKey string) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireOp(opID)(c); err != nil {
			return err
		}
		if box == "" || evidenceKey == "" || (journalKey != JournalEvidenceSource && journalKey != JournalEvidenceTarget) {
			return fmt.Errorf("%w: execution is given up by a named executor, citing evidence", ErrMalformed)
		}
		if c.Op.Exec == "" && c.Op.Journal[journalKey] == evidenceKey {
			return nil
		}
		if c.Op.Exec != box {
			return fmt.Errorf("%w: exec is %q, not %q", ErrWrongState, c.Op.Exec, box)
		}
		c.Op.Exec = ""
		setJournal(c, journalKey, evidenceKey)
		return nil
	}
}

// phaseLandingChecking is the landing's first phase, the one the flip writes.
const phaseLandingChecking = "checking"

// Flip is the claim half of the record's flip (§7.5, K4): moving/sealed to
// landing/checking, exec none to the target, citing the source's evidence.
// holder.stamp becomes the gen this CAS produces (the target's installation
// stamp F; Update sets gen = observed + 1 after the transition runs, as
// CompleteCreate relies on); the source's stamp S and generation are
// journalled for a rollback's return. holder.generation is not touched.
//
// Either participant may write it (G12: the target after a source crash),
// so a second write of the same flip is a no-op: the claim is already
// landing/checking for this op and target with the same journalled S and
// generation. It does not restamp the holder. Any other flip over an
// already-flipped claim is refused.
func Flip(opID, targetBox string, sourceStamp uint64, srcGen string) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireOp(opID)(c); err != nil {
			return err
		}
		if c.Op.Kind == KindLanding && c.Op.Phase == phaseLandingChecking && c.Op.Exec == targetBox &&
			len(c.Op.Participants) == 2 && c.Op.Participants[1] == targetBox &&
			c.Op.Journal[JournalSourceStamp] == strconv.FormatUint(sourceStamp, 10) && c.Op.Journal[JournalSrcGen] == srcGen {
			return nil
		}
		if err := RequireMoveOp(opID, KindMoving, PhaseSealed)(c); err != nil {
			return err
		}
		if c.Holder == nil {
			return fmt.Errorf("%w: the flip needs the holder", ErrWrongState)
		}
		if c.Op.Exec != "" || c.Op.Journal[JournalEvidenceSource] == "" {
			return fmt.Errorf("%w: the flip needs exec none and the source's evidence", ErrWrongState)
		}
		// The first flip names the source's own installation: its stamp S and
		// generation are what a rollback returns to (§6.4, §7.8), so they
		// must be what the claim holds now, before the stamp is overwritten.
		if sourceStamp != c.Holder.Stamp || srcGen != c.Holder.Generation {
			return fmt.Errorf("%w: the flip names stamp %d generation %q, the holder is at %d and %q", ErrWrongState, sourceStamp, srcGen, c.Holder.Stamp, c.Holder.Generation)
		}
		if len(c.Op.Participants) != 2 || targetBox == "" || c.Op.Participants[1] != targetBox {
			return fmt.Errorf("%w: %q is not the move's target", ErrWrongState, targetBox)
		}
		c.Op.Kind, c.Op.Phase, c.Op.Exec = KindLanding, phaseLandingChecking, targetBox
		setJournal(c, JournalSourceStamp, strconv.FormatUint(sourceStamp, 10))
		setJournal(c, JournalSrcGen, srcGen)
		c.Holder.Stamp = c.Gen + 1
		return nil
	}
}

// Revert is §7.4 reverting: the source takes execution back with its own
// evidence, before the flip. The target region's staging park is queued in
// the same write (§7.11: the revert's `opened` waits for it), owned by the
// target region and scoped to this move's own lane, moves/<host>/<op>, with
// the holder's incarnation and the writers' horizon the caller computed
// (G7). Nothing here may park the live location, the host-wide staging
// prefix or another move's lane. A park already owed under this op for the
// region is not queued twice.
//
// A replay after a crash finds the claim already reverting, with this op's
// source, region, rev_phase "evidence" and the same staging park: that is
// a no-op and allocates no ids.
func Revert(opID, sourceBox, targetRegion string, stagingScope *ParkScope, newID func() string) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireOp(opID)(c); err != nil {
			return err
		}
		if c.Op.Kind == KindReverting {
			if c.Op.Exec == sourceBox && sourceBox != "" && len(c.Op.Participants) > 0 && c.Op.Participants[0] == sourceBox &&
				c.Op.Journal[JournalEvidenceSource] != "" && c.Op.Journal[JournalRevPhase] == "evidence" &&
				targetRegion != "" && c.Op.Intent["to"] == targetRegion && stagingScope != nil {
				for _, o := range c.Obligations {
					if o.Op == opID && o.Kind == "park-replica" && o.Region == targetRegion && o.Park != nil && sameParkScope(*o.Park, *stagingScope) {
						return nil
					}
				}
			}
			return fmt.Errorf("%w: the op is reverting, and not with this revert's source, region and staging park", ErrWrongState)
		}
		if c.Op.Kind != KindMoving || c.Op.Exec != "" || c.Op.Journal[JournalEvidenceSource] == "" {
			return fmt.Errorf("%w: revert needs a moving op with exec none and the source's evidence", ErrWrongState)
		}
		if len(c.Op.Participants) == 0 || sourceBox == "" || c.Op.Participants[0] != sourceBox {
			return fmt.Errorf("%w: %q is not the move's source", ErrWrongState, sourceBox)
		}
		if targetRegion == "" || c.Op.Intent["to"] != targetRegion {
			return fmt.Errorf("%w: %q is not the move's target region", ErrWrongState, targetRegion)
		}
		if stagingScope == nil || newID == nil || c.Holder == nil {
			return fmt.Errorf("%w: a revert names the staging lane it leaves behind", ErrMalformed)
		}
		if err := stagingScope.Validate(c.Host); err != nil {
			return err
		}
		if stagingScope.Location != "moves/"+c.Host+"/"+opID || stagingScope.Incarnation != c.Holder.Incarnation {
			return fmt.Errorf("%w: the revert's park must be this move's own lane and this holder's incarnation", ErrMalformed)
		}
		c.Op.Kind, c.Op.Exec = KindReverting, sourceBox
		if c.Op.Journal[JournalRevPhase] == "" {
			setJournal(c, JournalRevPhase, "evidence")
		}
		for _, o := range c.Obligations {
			if o.Op == opID && o.Kind == "park-replica" && o.Region == targetRegion {
				return nil
			}
		}
		s := *stagingScope
		c.Obligations = append(c.Obligations, Obligation{ID: newID(), Op: opID, Kind: "park-replica", Region: targetRegion, Retirement: newID(), Owner: "region:" + targetRegion, Park: &s})
		return nil
	}
}

func sameParkScope(a, b ParkScope) bool {
	return a.Location == b.Location && a.Incarnation == b.Incarnation && a.EvidenceAt.Equal(b.EvidenceAt) && a.RequestLimit == b.RequestLimit
}

// Park queue helpers for move retirements (moves spec §6.4, index D6). A
// move adds no obligation kind: a staging lane is a park-replica scoped to
// moves/<host>/<op>; a whole location retired where it is no longer
// authoritative is a park-replica scoped to instances/<host>[/<inc>]; a
// landing's earlier-stay residue is one park-generation per generation
// (RootGeneration for the origin); the box's own artifacts are a park-local.
// Claim.Validate accepts all of them unchanged, and the park engine archives
// them under parked/<incarnation>/<host>/<retirement>/ with the op in the
// manifest.
//
// Each helper changes obligations only, is idempotent per its key (a replay
// allocates no ids), and refuses a replay that names the same chore with a
// different scope rather than overwriting it.

// parkQueueGuard is the check every helper shares: the op is current, the
// claim has its holder, the scope is valid for this host and names this
// holder's incarnation.
func parkQueueGuard(c *Claim, opID, region string, scope ParkScope, newID func() string) (ParkScope, error) {
	if err := RequireOp(opID)(c); err != nil {
		return scope, err
	}
	if c.Holder == nil || newID == nil || region == "" {
		return scope, fmt.Errorf("%w: a move's park names its region and holder and has a way to mint ids", ErrMalformed)
	}
	scope.Location = strings.TrimSuffix(scope.Location, "/")
	if err := scope.Validate(c.Host); err != nil {
		return scope, err
	}
	if scope.Incarnation != c.Holder.Incarnation {
		return scope, fmt.Errorf("%w: the park's incarnation is not this holder's", ErrMalformed)
	}
	return scope, nil
}

// requireHolderLocation: location and residue parks name holder.location
// (§6.4), in whichever form the holder uses, not the other one.
func requireHolderLocation(c *Claim, scope ParkScope) error {
	if isStagingLocation(scope.Location) {
		return fmt.Errorf("%w: a location park is not a staging lane", ErrMalformed)
	}
	if scope.Location != strings.TrimSuffix(c.Holder.Location, "/") {
		return fmt.Errorf("%w: the park names %q, the holder's location is %q", ErrMalformed, scope.Location, c.Holder.Location)
	}
	return nil
}

func isStagingLocation(location string) bool { return strings.HasPrefix(location, "moves/") }

// queueReplicaPark appends a park-replica for the region unless this op
// already owes one of the same class (a lane or a location) there. It
// reports whether it appended.
func queueReplicaPark(c *Claim, opID, region string, scope ParkScope, newID func() string) (bool, error) {
	for _, o := range c.Obligations {
		if o.Op == opID && o.Kind == "park-replica" && o.Region == region && o.Park != nil && isStagingLocation(o.Park.Location) == isStagingLocation(scope.Location) {
			if !sameParkScope(*o.Park, scope) {
				return false, fmt.Errorf("%w: %s already owes a park in %s with another scope", ErrWrongState, opID, region)
			}
			return false, nil
		}
	}
	s := scope
	c.Obligations = append(c.Obligations, Obligation{ID: newID(), Op: opID, Kind: "park-replica", Region: region, Retirement: newID(), Owner: "region:" + region, Park: &s})
	return true, nil
}

// queueLocalPark appends a park-local for the box unless this op has one.
func queueLocalPark(c *Claim, opID, box string, newID func() string) {
	for _, o := range c.Obligations {
		if o.Op == opID && o.Kind == "park-local" && o.Box == box {
			return
		}
	}
	c.Obligations = append(c.Obligations, Obligation{ID: newID(), Op: opID, Kind: "park-local", Box: box, Retirement: newID(), Owner: "box:" + box})
}

// Claim states in which a region's whole location is retired (§6.4, §7.8):
// the landing after the commit, and a rollback from the target's release.
const (
	PhaseCommitted         = "committed"
	phaseRestoringReleased = "released"
	phaseRestoringClaimed  = "claimed"
)

// requireRetiredRegion is QueueLocationPark's lifecycle check. A whole
// location is parked only where the region has stopped being authoritative:
//   - the source's region (any region but the move's target) once the op is
//     landing/committed;
//   - the target's region once the op is restoring and the target has
//     released (released, or claimed by the source).
//
// The source before the commit and the target after it are live, and so is
// every other state, which is ErrWrongState. A box, when named, is the retiring
// side's box. The claim records the target region and both boxes at the start
// of the move (Intent), not the source's region, so a region that is neither
// is not told apart from the source here.
func requireRetiredRegion(c *Claim, region, box string) error {
	to := c.Op.Intent["to"]
	switch {
	case c.Op.Kind == KindLanding && c.Op.Phase == PhaseCommitted:
		if to != "" && region != to && (box == "" || box == c.Op.Intent["source"]) {
			return nil
		}
	case c.Op.Kind == KindRestoring && (c.Op.Phase == phaseRestoringReleased || c.Op.Phase == phaseRestoringClaimed):
		if to != "" && region == to && (box == "" || box == c.Op.Intent["target"]) {
			return nil
		}
	}
	return fmt.Errorf("%w: a location park in %s is not legal for %s/%q (the source's after the commit, a rolled-back target's after its release)", ErrWrongState, region, c.Op.Kind, c.Op.Phase)
}

// QueueLocationPark queues the park of a whole location in a region where it
// is no longer authoritative: the source's after the commit, a rolled-back
// target's at cleaning (requireRetiredRegion; any other state is
// ErrWrongState with nothing queued). The scope is holder.location, exactly.
// With a box, the box's park-local is queued in the same write. Idempotent
// per (op, region) and (op, box).
func QueueLocationPark(opID, region, box string, scope ParkScope, newID func() string) func(*Claim) error {
	return func(c *Claim) error {
		var err error
		if scope, err = parkQueueGuard(c, opID, region, scope, newID); err != nil {
			return err
		}
		if err := requireHolderLocation(c, scope); err != nil {
			return err
		}
		if err := requireRetiredRegion(c, region, box); err != nil {
			return err
		}
		if _, err := queueReplicaPark(c, opID, region, scope, newID); err != nil {
			return err
		}
		if box != "" {
			queueLocalPark(c, opID, box, newID)
		}
		return nil
	}
}

// QueueStagingPark queues the park of this move's own staging lane in a
// region. The scope's location must be exactly moves/<host>/<op>: not the
// live location, not the host-wide staging prefix, not another move's lane.
// A lane park a revert already queued under the op is the same chore.
// Idempotent per (op, region). EvidenceAt is the recorded writers' bound
// (G7); the caller computes it.
func QueueStagingPark(opID, region string, scope ParkScope, newID func() string) func(*Claim) error {
	return func(c *Claim) error {
		var err error
		if scope, err = parkQueueGuard(c, opID, region, scope, newID); err != nil {
			return err
		}
		// Restates moves.ScopeLocation(host, op); moves imports hostclaim, so
		// it cannot be called from here. Keep the two together.
		if scope.Location != "moves/"+c.Host+"/"+opID {
			return fmt.Errorf("%w: a staging park is this move's own lane, moves/%s/%s", ErrMalformed, c.Host, opID)
		}
		_, err = queueReplicaPark(c, opID, region, scope, newID)
		return err
	}
}

// QueueLocalPark queues a park-local for the box alone, for the landing's
// local phase: park.Local runs only against a persisted park-local chore of
// the claim and treats an unknown id as already completed, so the chore must
// be in the claim before the call. Idempotent per (op, box). Queue it only
// when InventoryHasStamp says the box has paths of the earlier stay (G5).
func QueueLocalPark(opID, box string, newID func() string) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireOp(opID)(c); err != nil {
			return err
		}
		if box == "" || newID == nil {
			return fmt.Errorf("%w: a local park names its box and has a way to mint ids", ErrMalformed)
		}
		queueLocalPark(c, opID, box, newID)
		return nil
	}
}

// InventoryHasStamp reports whether the box's inventory lists any path
// tagged with the stamp: the landing's earlier stay S' (G5). A first landing
// has none, and then no park-local is queued and none is retired.
func InventoryHasStamp(c *Claim, box string, stamp uint64) bool {
	if c == nil || stamp == 0 {
		return false
	}
	for _, s := range c.Inventory[box].Paths {
		if s == stamp {
			return true
		}
	}
	return false
}

// CompleteLocalPark is the replay of a local phase that finds the box's
// park-local chore and no paths of the earlier stamp left: there is nothing
// to retire, so the chore is completed under the op (CompleteObligation).
// With paths of that stamp still listed it refuses (ErrWrongState): the
// retirement has to run. No chore is a no-op.
func CompleteLocalPark(opID, box string, earlierStamp uint64) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireOp(opID)(c); err != nil {
			return err
		}
		if box == "" {
			return fmt.Errorf("%w: a local park names its box", ErrMalformed)
		}
		for _, o := range c.Obligations {
			if o.Op == opID && o.Kind == "park-local" && o.Box == box {
				if InventoryHasStamp(c, box, earlierStamp) {
					return fmt.Errorf("%w: %s still lists paths of stamp %d", ErrWrongState, box, earlierStamp)
				}
				return CompleteObligation(opID, o.ID)(c)
			}
		}
		return nil
	}
}

// Commit is the claim half of the record's commit (§7.5, §7.9 step 1): the
// landing goes to committed and, in the same write, the parks the commit owes
// are queued through the Plan 2 helpers: the source region's whole location
// (QueueLocationPark, which holds the lifecycle and exact-location checks),
// the source box's park-local, and the target region's staging lane
// (QueueStagingPark). The source's park-local is queued only when the source
// box lists paths of the journalled source stamp S (InventoryHasStamp, H5b);
// otherwise none is. CoverRegionPredecessors then covers the source region's
// admission records. holder.stamp, session and generation are not touched
// (R10-3, H3).
//
// Idempotent under the op: a landing already committed returns nil and queues
// nothing. A refused commit leaves the claim as it found it.
func Commit(opID, sourceRegion, sourceBox, targetRegion string, sourceScope, stagingScope ParkScope, newID func() string) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireOp(opID)(c); err != nil {
			return err
		}
		if c.Op.Kind != KindLanding {
			return fmt.Errorf("%w: kind %q", ErrWrongState, c.Op.Kind)
		}
		if c.Op.Phase == PhaseCommitted {
			return nil
		}
		if c.Op.Phase != "probing" && c.Op.Phase != "probed" {
			return fmt.Errorf("%w: phase %q", ErrWrongState, c.Op.Phase)
		}
		if len(c.Op.Participants) != 2 || c.Op.Exec != c.Op.Participants[1] {
			return fmt.Errorf("%w: exec %q is not the target", ErrWrongState, c.Op.Exec)
		}
		if sourceBox != c.Op.Participants[0] {
			return fmt.Errorf("%w: %q is not the move's source", ErrWrongState, sourceBox)
		}
		parkBox := ""
		if stamp, err := strconv.ParseUint(c.Op.Journal[JournalSourceStamp], 10, 64); err == nil && InventoryHasStamp(c, sourceBox, stamp) {
			parkBox = sourceBox
		}
		phase, obligations := c.Op.Phase, len(c.Obligations)
		c.Op.Phase = PhaseCommitted
		for _, step := range []func(*Claim) error{
			QueueLocationPark(opID, sourceRegion, parkBox, sourceScope, newID),
			QueueStagingPark(opID, targetRegion, stagingScope, newID),
			CoverRegionPredecessors(opID, PhaseCommitted, sourceRegion),
		} {
			if err := step(c); err != nil {
				c.Op.Phase, c.Obligations = phase, c.Obligations[:obligations]
				return err
			}
		}
		return nil
	}
}

// QueueResidueParks queues one park-generation per listed generation for a
// landing's earlier-stay residue in the target region: RootGeneration for
// the origin, the generation name for the rest, all scoped to the same
// location. Deduplicated by (op, region, generation); a generation already
// queued with another scope is refused, and nothing is queued then.
func QueueResidueParks(opID, region string, location ParkScope, generations []string, newID func() string) func(*Claim) error {
	return func(c *Claim) error {
		var err error
		if location, err = parkQueueGuard(c, opID, region, location, newID); err != nil {
			return err
		}
		if err := requireHolderLocation(c, location); err != nil {
			return err
		}
		for _, g := range generations {
			if g == "" {
				return fmt.Errorf("%w: a residue generation has a name", ErrMalformed)
			}
		}
		queued := map[string]bool{}
		for _, o := range c.Obligations {
			if o.Op == opID && o.Kind == "park-generation" && o.Region == region {
				if o.Park == nil || !sameParkScope(*o.Park, location) {
					for _, g := range generations {
						if g == o.Generation {
							return fmt.Errorf("%w: %s already owes generation %q in %s with another scope", ErrWrongState, opID, g, region)
						}
					}
				}
				queued[o.Generation] = true
			}
		}
		for _, g := range generations {
			if queued[g] {
				continue
			}
			queued[g] = true
			s := location
			c.Obligations = append(c.Obligations, Obligation{ID: newID(), Op: opID, Kind: "park-generation", Region: region, Generation: g, Retirement: newID(), Owner: "region:" + region, Park: &s})
		}
		return nil
	}
}
