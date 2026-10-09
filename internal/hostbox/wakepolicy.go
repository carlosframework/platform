package hostbox

import (
	"context"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/provision"
)

// WakePhase is the K6 execution table. Participant membership alone never starts code.
func WakePhase(c *hostclaim.Claim, box string, probe bool) error {
	if c == nil || c.Holder == nil || box == "" || c.Op.Exec != box {
		return ErrChanged
	}
	for _, lost := range c.Lost {
		if lost == box {
			return ErrChanged
		}
	}
	switch c.Op.Kind {
	case hostclaim.KindServing:
		if !probe && c.Op.ID == "" && c.Op.Phase == "" {
			return nil
		}
	case hostclaim.KindLanding:
		if c.Op.ID != "" && ((!probe && c.Op.Phase == "committed") || (probe && c.Op.Phase == "probing")) {
			return nil
		}
	case hostclaim.KindReverting, hostclaim.KindRestoring:
		if c.Op.ID != "" && ((!probe && (c.Op.Phase == "probed" || c.Op.Phase == "opened")) || (probe && c.Op.Phase == "probing")) {
			return nil
		}
	}
	return ErrChanged
}

// Policy separates ordinary writes from the moves-owned held actions.
// Moves validates roles, held inputs and phase-specific rights with the same capture.
type Policy struct {
	Inputs func(context.Context, *hostclaim.Claim, Selection, hostwrite.Identity) error
	Moves  func(context.Context, *hostclaim.Claim, Selection, hostwrite.Identity) error
	Held   func(context.Context, string) (string, error)
}

func (p Policy) Check(ctx context.Context, c *hostclaim.Claim, s Selection, id hostwrite.Identity) error {
	if c == nil || p.Held == nil {
		return ErrUnsupported
	}
	hold, err := p.Held(ctx, s.Host)
	if err != nil {
		return err
	}
	if c.Op.Kind == hostclaim.KindServing {
		if id.Config != "" || id.Release != "" {
			if p.Inputs == nil {
				return ErrUnsupported
			}
			if err := p.Inputs(ctx, c, s, id); err != nil {
				return err
			}
		}
		if hold != "" {
			return ErrChanged
		}
		return Serving(c, s)
	}
	if p.Moves == nil || s.Op == "" || c.Op.ID != s.Op || c.Op.Exec != s.Box {
		return ErrChanged
	}
	owner, owned := movesHoldOwner(c, s)
	switch s.Action {
	case "held-config", "held-release", "held-timers":
		if !owned || hold != owner {
			return ErrChanged
		}
	case "restore", "spawn", "seed", "writer", "install":
		if hold != "" {
			if !owned || hold != owner {
				return ErrChanged
			}
		} else if err := WakePhase(c, s.Box, false); err != nil {
			return err
		}
	default:
		return ErrChanged
	}
	return p.Moves(ctx, c, s, id)
}

// movesHoldOwner is the op a moves selection's registry hold must name, and
// false when no hold can be the selection's. A landing, a moving op and a
// revert hold the row by their op id, the selection's. A rollback keeps the
// move id as the claim's op id (hostclaim.RollBack) and hands the row to the
// rollback id (ruling J3), so a restoring op in the source's recovery phases
// expects the rollback id. That id comes only from the claim's
// intent.rollback, as RollBack recorded it, never from the selection, the
// request or a registry field, and it must be a valid rollback id. A
// restoring op without one, or outside those phases, matches no hold and
// never falls back to the selection's op (Plan 4 Task 3b fix round 1).
func movesHoldOwner(c *hostclaim.Claim, s Selection) (string, bool) {
	if c.Op.Kind != hostclaim.KindRestoring {
		return s.Op, true
	}
	rb := c.Op.Intent["rollback"]
	if !restoringHoldPhases[c.Op.Phase] || !provision.ValidRollbackID(rb) {
		return "", false
	}
	return rb, true
}

// restoringHoldPhases are the source's recovery phases of a rollback
// (hostclaim.RecoveryPhaseOrder(KindRestoring) from claimed on): the source
// executes, and its registry row is held by the rollback id.
var restoringHoldPhases = map[string]bool{
	hostclaim.PhaseClaimed: true, hostclaim.PhaseProbing: true, hostclaim.PhaseProbed: true, hostclaim.PhaseOpened: true,
}

const RequestLimit = 120 * time.Second
