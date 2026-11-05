package hairpin

import (
	"context"
	"errors"
	"os"
	"time"
)

// Operations runs while the root process holds the cross-process hairpin lock.
// The deny refresher and both probes take the same lock. Configuration and
// addresses are captured by root, never supplied in the agent's request.
type Operations struct {
	Install   func(context.Context) error
	Verify    func(context.Context) error
	Addresses func(context.Context, bool) error
	Exempt    func(context.Context, bool) error
	Save      func(active, closed bool) error
}

func (o Operations) Enable(ctx context.Context) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(err, o.Rollback(ctx))
		}
	}()
	if err = o.Install(ctx); err != nil {
		return err
	}
	if err = o.Verify(ctx); err != nil {
		return err
	}
	if err = o.Addresses(ctx, true); err != nil {
		return err
	}
	if err = o.Exempt(ctx, true); err != nil {
		return err
	}
	return o.Save(true, false)
}

// The dormant fence stays installed. Removal of a fence is reserved for root
// reseeding under maintenance, after removal of all addresses and exemptions.
// Even a failed address removal attempts to restore the full #367 deny.
// Revocation invariant: a live process is tombstoned only by an act of
// revocation: explicit disable, maintenance clear, exit cleanup, or a genuine
// non-context readback failure of an active exemption. Only Revoke grants that
// authority; all other deactivation uses Rollback and leaves retries open.
func (o Operations) Revoke(ctx context.Context) error {
	return o.deactivate(ctx, true)
}

func (o Operations) Rollback(ctx context.Context) error {
	return o.deactivate(ctx, false)
}

func (o Operations) deactivate(ctx context.Context, closed bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	saved := o.Save(false, closed)
	removed := o.Addresses(ctx, false)
	denied := o.Exempt(ctx, false)
	if saved != nil {
		// A transient write failure must not leave the preceding active state
		// on disk for the next lease or a restarted control service to adopt.
		saved = errors.Join(saved, o.Save(false, closed))
	}
	return errors.Join(saved, removed, denied)
}

const RuntimeDir = "/run/carlos-hairpin"

type Process struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
	Boot  string `json:"boot"`
}
type State struct {
	Process Process `json:"process"`
	Active  bool    `json:"active"`
	Closed  bool    `json:"closed"`
}
type Lease struct {
	Config Config
	State  State
	lock   *os.File
}
