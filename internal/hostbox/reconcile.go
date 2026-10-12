package hostbox

import (
	"context"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/park"
	"github.com/carlosframework/platform/internal/release"
)

type RecordSelection struct {
	Host, Key, ETag, Incarnation, Family string
	Layout                               string
	Paths                                []string
	DryRun                               bool
}
type Reconciler struct {
	HomeRegion  string
	Claims      release.Store
	Guard       hostguard.Guard
	Local       park.Local
	Writes      hostwrite.Config
	Box, Region string
	Now         func() time.Time
	// CheckRecord directly checks the selected record ETag and ownership acquisition.
	CheckRecord func(context.Context, RecordSelection) error
	// CheckLocal includes complete census and journal recovery before initialization.
	CheckLocal func(context.Context, hostclaim.Observed, RecordSelection) error
	// Adopt is Plan 5's #232 backfill coordinator, never a second adoption rule.
	Adopt func(context.Context, RecordSelection) (hostclaim.Observed, error)
}
type activationReader struct {
	r        Reconciler
	selected RecordSelection
}

func (a activationReader) Read(ctx context.Context, host string) (hostclaim.Observed, error) {
	if host != a.selected.Host {
		return hostclaim.Observed{}, ErrChanged
	}
	obs, err := hostclaim.Read(ctx, a.r.Claims, host)
	if err != nil {
		return obs, err
	}
	if err := a.r.check(ctx, obs, a.selected); err != nil {
		return hostclaim.Observed{}, err
	}
	return obs, nil
}
func (r Reconciler) check(ctx context.Context, obs hostclaim.Observed, selected RecordSelection) error {
	if r.Claims == nil || r.CheckRecord == nil || r.CheckLocal == nil || r.Now == nil || r.Box == "" || r.Region == "" || selected.ETag == "" || obs.Absent || obs.Claim == nil || obs.Claim.Holder == nil {
		return ErrUnsupported
	}
	h := obs.Claim.Holder
	if obs.Host != selected.Host || h.Key != selected.Key || h.Incarnation != selected.Incarnation || h.Family != selected.Family || h.Stamp == 0 {
		return ErrChanged
	}
	if err := Serving(obs.Claim, Selection{Box: r.Box}); err != nil {
		return err
	}
	if until := park.QuietUntil(obs.Claim.QuietAfter, r.HomeRegion, r.Region); !until.IsZero() && !r.Now().After(until) {
		return ErrChanged
	}
	if err := r.CheckRecord(ctx, selected); err != nil {
		return err
	}
	return r.CheckLocal(ctx, obs, selected)
}
func (r Reconciler) Install(ctx context.Context, selected RecordSelection, write func() error) error {
	if !r.Writes.Enabled {
		if selected.DryRun {
			return nil
		}
		return write()
	}
	if write == nil || r.Claims == nil {
		return ErrUnsupported
	}
	obs, err := hostclaim.Read(ctx, r.Claims, selected.Host)
	if err != nil {
		return err
	}
	if obs.Absent {
		if selected.DryRun {
			return ErrUnsupported
		}
		if r.Adopt == nil {
			return ErrUnsupported
		}
		obs, err = r.Adopt(ctx, selected)
		if err != nil {
			return err
		}
	}
	if err := r.check(ctx, obs, selected); err != nil {
		return err
	}
	if selected.DryRun {
		return nil
	}
	// Activate's participant callback is not an admission validator for executors.
	// The reader validates EVERY fresh read while Activate holds hostguard.
	guard := r.Guard
	guard.Claims = activationReader{r: r, selected: selected}
	if err := guard.Activate(ctx, selected.Host, r.Box, nil); err != nil {
		return err
	}
	captured, err := hostguard.Capture(guard.DataDir, selected.Host)
	if err != nil {
		return err
	}
	selector, ok := r.Writes.Selector.(interface {
		SelectAt(context.Context, string, string, hostguard.Captured) (hostwrite.Work, error)
	})
	if !ok {
		return ErrUnsupported
	}
	work, err := selector.SelectAt(ctx, selected.Host, "reconcile", captured)
	if err != nil {
		return err
	}
	local := r.Local
	local.Guard = guard
	check := func(c *hostclaim.Claim) error {
		return r.check(ctx, hostclaim.Observed{Host: selected.Host, Claim: c}, selected)
	}
	if err := local.RecordInventory(ctx, selected.Host, captured, selected.Layout, selected.Paths, check); err != nil {
		return err
	}
	return work.With(ctx, hostwrite.Identity{}, write)
}
