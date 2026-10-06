package hostbox

import (
	"context"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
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
	switch s.Action {
	case "held-config", "held-release", "held-timers":
		if hold != s.Op {
			return ErrChanged
		}
	case "restore", "spawn", "seed", "writer", "install":
		if hold != "" {
			if hold != s.Op {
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

const RequestLimit = 120 * time.Second
