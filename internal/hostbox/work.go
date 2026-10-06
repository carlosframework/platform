package hostbox

import (
	"context"
	"errors"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostwrite"
)

var ErrChanged = errors.New("hostbox: selected authority changed")
var ErrUnsupported = errors.New("hostbox: unresolved lifecycle contract")

type Selection struct {
	Host, Action, Box, Region   string
	Captured                    hostguard.Captured
	Kind, Op, Phase, Generation string
	Session                     uint64
}

type WorkSource struct {
	Guard       hostguard.Guard
	Box, Region string
	Now         func() time.Time
	// Policy checks the action's role/phase and the selected config/release.
	Policy func(context.Context, *hostclaim.Claim, Selection, hostwrite.Identity) error
	// Local checks quarantine, execution deadlines and failed cleanup under flock.
	Local func(context.Context, *hostclaim.Claim, Selection) error
}

type selectedWork struct {
	source    WorkSource
	selection Selection
}

func (s WorkSource) Select(ctx context.Context, host, action string) (hostwrite.Work, error) {
	if ctx == nil || s.Box == "" || s.Region == "" || action == "" || s.Guard.Claims == nil || s.Policy == nil || s.Local == nil || s.Now == nil {
		return nil, ErrUnsupported
	}
	captured, err := hostguard.Capture(s.Guard.DataDir, host)
	if err != nil {
		return nil, err
	}
	obs, err := s.Guard.Claims.Read(ctx, host)
	if err != nil {
		return nil, err
	}
	if obs.Absent || obs.Host != host || obs.Claim == nil || obs.Claim.Holder == nil || obs.Claim.Host != host {
		return nil, ErrChanged
	}
	c := obs.Claim
	if c.Holder.Incarnation != captured.Incarnation || c.Holder.Stamp != captured.Stamp || captured.Stamp == 0 {
		return nil, ErrChanged
	}
	w := selectedWork{source: s, selection: Selection{Host: host, Action: action, Box: s.Box, Region: s.Region, Captured: captured, Kind: c.Op.Kind, Op: c.Op.ID, Phase: c.Op.Phase, Generation: c.Holder.Generation, Session: c.Holder.Session}}
	return w, nil
}

func (w selectedWork) With(ctx context.Context, identity hostwrite.Identity, fn func() error) error {
	s, selected := w.source, w.selection
	return s.Guard.With(ctx, selected.Host, selected.Captured, func(c *hostclaim.Claim) error {
		if c.Op.Kind != selected.Kind || c.Op.ID != selected.Op || c.Op.Phase != selected.Phase || c.Holder.Stamp != selected.Captured.Stamp || c.Holder.Session != selected.Session || c.Holder.Generation != selected.Generation {
			return ErrChanged
		}
		switch selected.Action {
		case "install", "restore", "spawn", "seed", "writer":
			if until, ok := c.QuietAfter[s.Region]; ok && !s.Now().After(until) {
				return ErrChanged
			}
		}
		if err := s.Local(ctx, c, selected); err != nil {
			return err
		}
		return s.Policy(ctx, c, selected, identity)
	}, fn)
}

// Serving permits ordinary host writes only. Operations need their own policy.
func Serving(c *hostclaim.Claim, selected Selection) error {
	if c.Holder == nil || c.Op.Kind != hostclaim.KindServing || c.Op.ID != "" || c.Op.Phase != "" || c.Op.Exec != selected.Box {
		return ErrChanged
	}
	for _, box := range c.Lost {
		if box == selected.Box {
			return ErrChanged
		}
	}
	return nil
}

// SelectAt captures an already chosen installation without relabelling it.
func (s WorkSource) SelectAt(ctx context.Context, host, action string, captured hostguard.Captured) (hostwrite.Work, error) {
	work, err := s.Select(ctx, host, action)
	if err != nil {
		return nil, err
	}
	selected := work.(selectedWork)
	if selected.selection.Captured != captured {
		return nil, ErrChanged
	}
	return work, nil
}
