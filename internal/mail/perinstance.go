package mail

// Per-instance mode (instance senders design, decisions 2 and 16):
// a switch on the app sender that makes the mailer send every message as
// the route's own instance sender. On is one CAS setting PerInstance AND a
// per-instance pause, so a mailer that predates the mode refuses every
// send rather than sending as the app sender: it fails closed.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

var (
	// ErrInstanceSendersExist refuses turning per-instance mode or
	// submission off while any instance sender exists.
	ErrInstanceSendersExist = errors.New("mail: the app has instance senders; remove them first")
	// ErrAppUserNotReaped refuses per-instance mode while the app-level IAM
	// user still exists (submission §7.4's week): its SMTP credential would
	// bypass the mode.
	ErrAppUserNotReaped = errors.New("mail: the app's SMTP credential has not been retired yet")
)

// instanceSendersExist answers from a strict inventory.
func instanceSendersExist(ctx context.Context, s release.Store, acct, app string) error {
	all, err := ListSendersStrict(ctx, s, acct, app)
	if err != nil {
		return err
	}
	if len(InstanceSenders(all)) > 0 {
		return ErrInstanceSendersExist
	}
	return nil
}

// mutateAppSender applies edit to the app sender under CAS.
func mutateAppSender(ctx context.Context, s release.Store, acct, app string, edit func(*Sender) (bool, error)) (*Sender, error) {
	for attempt := 0; attempt < 8; attempt++ {
		sn, etag, err := GetSender(ctx, s, acct, app, SenderAppID)
		if err != nil {
			return nil, err
		}
		if sn == nil {
			return nil, ErrNotDeclared
		}
		changed, err := edit(sn)
		if err != nil {
			return nil, err
		}
		if !changed {
			return sn, nil
		}
		if _, err := claimUnserializedPutSender(ctx, s, acct, app, sn, etag); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				continue
			}
			return nil, err
		}
		return sn, nil
	}
	return nil, fmt.Errorf("mail: %s/%s: app sender kept changing: %w", acct, app, release.ErrCASConflict)
}

func claimUnserializedSetPerInstance(ctx context.Context, s release.Store, acct, app string, on bool, now time.Time) (*Sender, error) {
	if !on {
		if err := instanceSendersExist(ctx, s, acct, app); err != nil {
			return nil, err
		}
	}
	return mutateAppSender(ctx, s, acct, app, func(sn *Sender) (bool, error) {
		if on {
			if !Switched(sn) {
				return false, ErrSubmissionOff
			}
			if sn.Submission.AppUserReapedAt == nil || sn.Provisioned != nil {
				return false, ErrAppUserNotReaped
			}
			if sn.PerInstance && sn.Pause != nil && sn.Pause.Kind == PauseKindPerInstance {
				return false, nil
			}
			// An app-wide hold already in force (manual, rate, plan) keeps
			// holding every instance: it moves to InstancesPause, which the
			// mailer reads for every instance sender. A CAP pause is the app
			// sender's own daily cap, which no instance sends against (each
			// has its own), so it is not carried (Task 4 review P1-3).
			if sn.Pause != nil && sn.Pause.Kind != PauseKindPerInstance && sn.Pause.Kind != PauseKindCap &&
				sn.InstancesPause == nil {
				sn.InstancesPause = sn.Pause
			}
			sn.PerInstance = true
			sn.Pause = &mailwire.Pause{Kind: PauseKindPerInstance, At: now}
			return true, nil
		}
		if !sn.PerInstance {
			return false, nil
		}
		sn.PerInstance = false
		if sn.Pause != nil && sn.Pause.Kind == PauseKindPerInstance {
			sn.Pause = nil
		}
		// The hold over every instance becomes the app sender's own pause
		// again.
		if sn.InstancesPause != nil && sn.Pause == nil {
			sn.Pause = sn.InstancesPause
		}
		sn.InstancesPause = nil
		return true, nil
	})
}

// SetPerInstance turns per-instance mode on or off (decision 2). Every
// refusal is decided before the one write.
func SetPerInstance(ctx context.Context, s release.Store, acct, app string, on bool, _ string, now time.Time) (*Sender, error) {
	defer lockMailApp(acct, app)()
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedSetPerInstance(ctx, s, acct, app, on, now)
	}
	var out *Sender
	err := WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}}, func(ctx context.Context) error {
			var err error
			out, err = claimUnserializedSetPerInstance(ctx, s, acct, app, on, now)
			return err
		})
	})
	return out, err
}

func claimUnserializedSetInstancesPause(ctx context.Context, s release.Store, acct, app string, p *mailwire.Pause,
	cond func(cur *mailwire.Pause) bool) (*Sender, error) {
	return mutateAppSender(ctx, s, acct, app, func(sn *Sender) (bool, error) {
		if !sn.PerInstance {
			return false, nil
		}
		// The condition is asked of the hold as read inside this CAS, on every
		// retry, so a newer or stronger hold written meanwhile is never
		// replaced or cleared (as SetSenderPausedIf asks its own).
		if cond != nil && !cond(sn.InstancesPause) {
			return false, nil
		}
		if p == nil && sn.InstancesPause == nil {
			return false, nil
		}
		sn.InstancesPause = p
		return true, nil
	})
}

// SetAppPause is the app-wide operator pause and resume (Paul's ruling on
// #1581, 2026-11-30): where the pause goes is decided and written inside
// the same (account, app) lock SetPerInstance holds, so a pause can never
// land on the wrong target while the mode changes. In per-instance mode it
// is the manual hold over every instance (InstancesPause), which the mailer
// reads for each instance sender; otherwise it is the app sender's own
// pause, as SetPaused writes it. A manual pause never lifts on its own.
func SetAppPause(ctx context.Context, s release.Store, p Provisioner, acct, app string, paused bool, now time.Time) (*Record, error) {
	defer lockMailApp(acct, app)()
	sn, _, err := GetSender(ctx, s, acct, app, SenderAppID)
	if err != nil {
		return nil, err
	}
	if sn != nil && sn.PerInstance {
		var hold *mailwire.Pause
		if paused {
			hold = &mailwire.Pause{At: now}
		}
		if _, err := setInstancesPauseAdmitted(ctx, s, acct, app, hold, nil); err != nil {
			return nil, err
		}
		rec, _, err := Get(ctx, s, acct, app)
		return rec, err
	}
	return setPausedAdmitted(ctx, s, p, acct, app, paused, "", now)
}

// SetInstancesPauseIf writes (or, nil, clears) the app sender's hold over
// every instance sender of a per-instance app (decision 16 (a)), only when
// cond holds of the current hold as read inside the CAS. A nil cond always
// writes.
func SetInstancesPauseIf(ctx context.Context, s release.Store, acct, app string, p *mailwire.Pause,
	cond func(cur *mailwire.Pause) bool) (*Sender, error) {
	defer lockMailApp(acct, app)()
	return setInstancesPauseAdmitted(ctx, s, acct, app, p, cond)
}

// setInstancesPauseAdmitted is SetInstancesPauseIf for a caller holding the
// app lock.
func setInstancesPauseAdmitted(ctx context.Context, s release.Store, acct, app string, p *mailwire.Pause,
	cond func(cur *mailwire.Pause) bool) (*Sender, error) {
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedSetInstancesPause(ctx, s, acct, app, p, cond)
	}
	var out *Sender
	err := WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}}, func(ctx context.Context) error {
			var err error
			out, err = claimUnserializedSetInstancesPause(ctx, s, acct, app, p, cond)
			return err
		})
	})
	return out, err
}

// SetInstancesPause is SetInstancesPauseIf with no condition.
func SetInstancesPause(ctx context.Context, s release.Store, acct, app string, p *mailwire.Pause) (*Sender, error) {
	return SetInstancesPauseIf(ctx, s, acct, app, p, nil)
}
