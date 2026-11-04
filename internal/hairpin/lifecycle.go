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
	Save      func(bool) error
}

func (o Operations) Enable(ctx context.Context) (err error) {
	defer func() {
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			err = errors.Join(err, o.Disable(cleanup))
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
	return o.Save(true)
}

// The dormant fence stays installed. Removal of a fence is reserved for root
// reseeding under maintenance, after removal of all addresses and exemptions.
// Even a failed address removal attempts to restore the full #367 deny.
func (o Operations) Disable(ctx context.Context) error {
	saved := o.Save(false)
	removed := o.Addresses(ctx, false)
	denied := o.Exempt(ctx, false)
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
