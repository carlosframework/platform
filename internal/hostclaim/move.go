package hostclaim

import (
	"fmt"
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
