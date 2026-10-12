package hostclaim

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/carlosframework/platform/internal/release"
)

const KindRelocating = "relocating"

// PreFlipGuard verifies the durable pre-flip conversion decision in the
// authoritative instance record. That decision's record CAS competes with
// MoveFlip and makes the move terminal for every cutting/flip transition.
// It preserves the old move journal for replay, and binds this op, incarnation,
// source and exact fence reference. A snapshot of an undecided record is not
// an implementation of this interface. While the claim is moving the source
// is its "source" and the region is the record's; once relocating they are
// its "source_box" and "region". The returned region is the verified engine
// identity of the record placement, never an empty placement code.
type PreFlipGuard interface {
	CheckMovingBeforeFlip(context.Context, Observed, string, FenceRef) (string, error)
}

// RelocationRecoveryOwner reports replay ownership, never execution authority.
func RelocationRecoveryOwner(c *Claim) (string, error) {
	if c == nil || c.Op.Kind != KindRelocating || c.Op.Intent["region"] == "" {
		return "", ErrWrongState
	}
	return "region:" + c.Op.Intent["region"], nil
}

func validateRelocating(c *Claim) error {
	if c.Op.Kind != KindRelocating {
		return nil
	}
	if c.Holder == nil || c.Op.Intent["region"] == "" || !validBoxReference(c.Op.Intent["source_box"]) || c.Op.Intent["source_box"] == "none" {
		return ErrMalformed
	}
	switch c.Op.Phase {
	case "starting", "releasing":
		if c.Op.Exec != c.Op.Intent["source_box"] && c.Op.Exec != "none" {
			return ErrMalformed
		}
	case "pinning":
		if c.Op.Exec != "none" {
			return ErrMalformed
		}
	case "installing", "installed", "probing", "probe-failed", "serving":
		if !validBoxReference(c.Op.Exec) || c.Op.Exec == "none" || c.Op.Exec != c.Op.Intent["target_box"] {
			return ErrMalformed
		}
	default:
		return ErrMalformed
	}
	return nil
}

// ConvertMovingToRelocating performs exactly one claim CAS. It deliberately
// exposes no transition capable of granting relocation execution. Callers must
// be claim-enabled and first persist the record conversion decision.
func ConvertMovingToRelocating(ctx context.Context, s release.Store, observed Observed, opID string, ref FenceRef, authority FenceAuthority, guard PreFlipGuard) (Observed, error) {
	if guard == nil || observed.Absent || observed.Claim == nil || observed.ETag == "" {
		return Observed{}, ErrWrongState
	}
	before := observed.Claim
	if opID == "" || before.Op.ID != opID {
		return Observed{}, ErrStaleOp
	}
	// The move's own intent, as BeginAdmittedMove writes it: "source" and
	// "target", the source enrollment from the signed roster, and the app
	// admission the request ran under (claim Plan 5 Task 7).
	source := before.Op.Intent["source"]
	if before.Holder == nil || !validBoxReference(source) || source == "none" || before.Op.Intent["source_enrollment"] == "" || before.Op.Intent["app_id"] == "" || before.Op.Intent["admission_id"] != before.Op.ID || before.Holder.Family != "instance" || before.Op.Kind != KindMoving || before.Op.Phase == "landing" || before.Op.Phase == "committed" {
		return Observed{}, ErrWrongState
	}
	// Check the instance record even while the claim still says moving: the
	// instance flip is earlier than final commit and can precede claim landing.
	region, err := guard.CheckMovingBeforeFlip(ctx, observed, opID, ref)
	if err != nil {
		return Observed{}, err
	}
	fence, err := VerifyFence(ctx, s, authority, ref)
	if err != nil {
		return Observed{}, err
	}
	// The region is the guard's (the authoritative record) and must equal the
	// fence's roster binding; the claim names only the target region.
	if region == "" || region != fence.binding.Region || source != fence.record.Box || before.Op.Intent["source_enrollment"] != ref.Enrollment || (before.Op.Exec != fence.record.Box && before.Op.Exec != "none" && before.Op.Exec != "") {
		return Observed{}, ErrFence
	}
	raw, err := json.Marshal(ref)
	if err != nil {
		return Observed{}, err
	}
	decisionDigest := ""
	if bound, ok := guard.(interface {
		ConversionDecisionDigest(context.Context, Observed, string, FenceRef) (string, error)
	}); ok {
		decisionDigest, err = bound.ConversionDecisionDigest(ctx, observed, opID, ref)
		if err != nil {
			return Observed{}, err
		}
		if !isHex64(decisionDigest) {
			return Observed{}, ErrWrongState
		}
	}
	return Update(ctx, s, observed, func(c *Claim) error {
		if c.Op.ID != opID || c.Op.Kind != KindMoving || c.Op.Phase != before.Op.Phase {
			return ErrStaleOp
		}
		key := "fence." + fence.record.Box
		if old, ok := c.Op.Journal[key]; ok && old != string(raw) {
			return fmt.Errorf("%w: fence reference already bound", ErrFence)
		}
		// Recheck the durable record decision immediately before the claim CAS.
		// Its terminal state prevents any intervening flip.
		currentRegion, err := guard.CheckMovingBeforeFlip(ctx, observed, opID, ref)
		if err != nil {
			return err
		}
		if currentRegion != region {
			return ErrWrongState
		}
		if c.Op.Journal == nil {
			c.Op.Journal = map[string]string{}
		}
		c.Op.Journal[key] = string(raw)
		c.Op.Journal["reason"] = "source-terminated-before-flip"
		c.Op.Journal["source_stamp"] = strconv.FormatUint(c.Holder.Stamp, 10)
		c.Op.Journal["source_generation"] = c.Holder.Generation
		c.Op.Journal["roster_revision"] = strconv.FormatUint(fence.binding.RosterRevision, 10)
		c.Op.Journal["roster_etag"] = fence.binding.RosterETag
		c.Op.Journal["app_id"] = before.Op.Intent["app_id"]
		c.Op.Journal["admission_id"] = before.Op.Intent["admission_id"]
		c.Op.Journal["conversion_claim_gen"] = strconv.FormatUint(before.Gen, 10)
		c.Op.Journal["conversion_claim_etag"] = observed.ETag
		if decisionDigest != "" {
			c.Op.Journal["conversion_decision_sha256"] = decisionDigest
		}
		c.Op.Kind, c.Op.Phase, c.Op.Exec = KindRelocating, "pinning", "none"
		if c.Op.Intent == nil {
			c.Op.Intent = map[string]string{}
		}
		c.Op.Intent["region"] = region
		c.Op.Intent["source_box"] = source
		// The original move target is in a different region. It is not a selected
		// same-region replacement. Keep the move history without authorizing it.
		for from, to := range map[string]string{"target": "move_target_box", "to": "move_to_region", "target_enrollment": "move_target_enrollment"} {
			if v := c.Op.Intent[from]; v != "" {
				c.Op.Intent[to] = v
			}
			delete(c.Op.Intent, from)
		}
		delete(c.Op.Intent, "source")
		participants := make([]string, 0, len(c.Op.Participants))
		for _, box := range c.Op.Participants {
			if box != fence.record.Box {
				participants = append(participants, box)
			}
		}
		c.Op.Participants = participants
		return nil
	})
}

// Box and Region expose a verified fence's terminated box and its roster
// region binding, so a caller binds them to the authoritative record rather
// than to a decoded reference.
func (v VerifiedFence) Box() string    { return v.record.Box }
func (v VerifiedFence) Region() string { return v.binding.Region }
