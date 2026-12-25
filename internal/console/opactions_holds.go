package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/pushsubmit"
)

// Holding a stopped app's email, push and storage, and putting back what
// was there before (spec 2026-12-23-operator-review-and-suspension §5).

// The parts of an operator action, and how each has gone. Stored and sent;
// keep the strings.
const (
	partApps    = "apps"
	partEmail   = "email"
	partPush    = "push"
	partStorage = "storage"

	partDone   = "done"
	partFailed = "failed"
)

// The kinds of operator_holds row. Stored; keep the strings.
const (
	holdSender    = "sender"    // ref is the sender's id
	holdInstances = "instances" // the app sender's hold over its instances
	holdPush      = "push"
)

// pushHeldBy is who a push pause record names while an operator action
// holds it.
const pushHeldBy = "suspended"

// mailKeys is what switches an email sender's keys on and off. A console
// with no provisioner can't, and says so: the part has failed.
func (s *Server) mailKeys() mail.Provisioner {
	if s.cfg.MailProvisioner == nil {
		return noMailKeys{}
	}
	return s.cfg.MailProvisioner
}

// noMailKeys answers the one call a pause makes.
type noMailKeys struct{ mail.Provisioner }

func (noMailKeys) SetKeyActive(context.Context, string, string, bool) error {
	return errors.New("this console can't switch email keys")
}

func suspendedPause(p *mailwire.Pause) bool {
	return p != nil && p.Kind == mailwire.PauseKindSuspended
}

// convergeHeldMail pauses every sender of the stopped apps, keeping the
// pause each had, and gives the others back theirs.
func (s *Server) convergeHeldMail(ctx context.Context, acct *Account, open []OperatorAction, now time.Time) error {
	if s.cfg.Releases == nil {
		return nil
	}
	return s.convergeHeldApps(ctx, acct, open, func(app string) error {
		return s.holdAppMail(ctx, acct.Sqid, app, now)
	}, func(h operatorHold) error {
		switch h.Kind {
		case holdSender, holdInstances:
			return s.releaseMail(ctx, h)
		}
		return nil
	})
}

// convergeHeldPush does the same with each app's push pause.
func (s *Server) convergeHeldPush(ctx context.Context, acct *Account, open []OperatorAction, now time.Time) error {
	if s.cfg.Releases == nil {
		return nil
	}
	return s.convergeHeldApps(ctx, acct, open, func(app string) error {
		return s.holdPush(ctx, acct, app, now)
	}, func(h operatorHold) error {
		if h.Kind != holdPush {
			return nil
		}
		return s.releasePush(ctx, acct, h, now)
	})
}

// convergeHeldApps calls hold for each app that is stopped and release for
// each hold saved on one that is not. Every one is tried, those in the trash
// too: their keys still work.
func (s *Server) convergeHeldApps(ctx context.Context, acct *Account, open []OperatorAction, hold func(app string) error, release func(operatorHold) error) error {
	apps, err := s.store.AppsIncludingTrashIn(acct.ID)
	if err != nil {
		return err
	}
	var errs []error
	for _, app := range apps {
		if stoppedBy(open, app) == nil {
			continue
		}
		if err := hold(app); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", app, err))
		}
	}
	holds, err := s.store.holdsOf(ctx, acct.Sqid)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, h := range holds {
		if stoppedBy(open, h.App) != nil {
			continue
		}
		if err := release(h); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", h.App, err))
		}
	}
	return errors.Join(errs...)
}

// holdAppMail pauses everything that can send for one app. A per-instance
// app has one hold the mailer reads for every instance; any other app's
// senders are paused one by one.
func (s *Server) holdAppMail(ctx context.Context, acct, app string, now time.Time) error {
	sn, _, err := mail.GetSender(ctx, s.cfg.Releases, acct, app, mail.SenderAppID)
	if err != nil {
		return err
	}
	if sn != nil && sn.PerInstance {
		var saveErr error
		_, err := mail.SetInstancesPauseIf(ctx, s.claimMailStore(), acct, app, &mailwire.Pause{Kind: mailwire.PauseKindSuspended, At: now},
			func(cur *mailwire.Pause) bool {
				if suspendedPause(cur) {
					return false
				}
				saveErr = s.savePause(ctx, operatorHold{Account: acct, App: app, Kind: holdInstances}, cur)
				return saveErr == nil
			})
		return errors.Join(saveErr, err)
	}
	senders, listErr := mail.ListSendersStrict(ctx, s.cfg.Releases, acct, app)
	if listErr != nil {
		// One that can't be read is reported, and holds the others back from
		// nothing.
		senders, err = mail.ReadableSenders(ctx, s.cfg.Releases, acct, app)
		listErr = errors.Join(listErr, err)
	} else if len(senders) == 0 && sn != nil {
		senders = []*mail.Sender{sn} // an app from before senders had records
	}
	errs := []error{listErr}
	for _, sn := range senders {
		if !mail.CanSend(sn) || suspendedPause(mail.EffectivePause(sn)) {
			continue
		}
		var saveErr error
		_, err := mail.SetSenderPausedIf(ctx, s.claimMailStore(), s.mailKeys(), acct, app, sn.ID, true, mailwire.PauseKindSuspended, now,
			func(cur *mail.Sender) bool {
				pz := mail.EffectivePause(cur)
				if suspendedPause(pz) {
					return false
				}
				saveErr = s.savePause(ctx, operatorHold{Account: acct, App: app, Kind: holdSender, Ref: cur.ID}, pz)
				return saveErr == nil
			})
		if errors.Is(err, mail.ErrNotEligible) || errors.Is(err, mail.ErrNotProvisioned) {
			err = nil
		}
		if err = errors.Join(saveErr, err); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", sn.ID, err))
		}
	}
	return errors.Join(errs...)
}

// savePause records the pause a hold is about to replace. It is written
// first, so a run that stops here has lost nothing.
func (s *Server) savePause(ctx context.Context, h operatorHold, pz *mailwire.Pause) error {
	raw, err := json.Marshal(pz)
	if err != nil {
		return err
	}
	h.Prior = string(raw)
	return s.store.saveHold(ctx, h)
}

// releaseMail puts back the pause h replaced, if the operator's is still
// what is there, and forgets h.
func (s *Server) releaseMail(ctx context.Context, h operatorHold) error {
	var prior *mailwire.Pause
	if err := json.Unmarshal([]byte(h.Prior), &prior); err != nil {
		return err
	}
	// An app that has changed mode since carries the hold in the other
	// place, so both are looked at.
	if h.Kind == holdInstances || h.Ref == mail.SenderAppID {
		each := prior
		if each != nil && each.Kind == mail.PauseKindCap {
			each = nil // the app sender's own, which SetPerInstance doesn't carry over either
		}
		if _, err := mail.SetInstancesPauseIf(ctx, s.claimMailStore(), h.Account, h.App, each, suspendedPause); err != nil && !senderGone(err) {
			return err
		}
	}
	id := h.Ref
	if h.Kind == holdInstances {
		id = mail.SenderAppID
	}
	at, kind := s.now(), ""
	if prior != nil {
		at, kind = prior.At, prior.Kind
	}
	_, err := mail.SetSenderPausedIf(ctx, s.claimMailStore(), s.mailKeys(), h.Account, h.App, id, prior != nil, kind, at,
		func(cur *mail.Sender) bool {
			pz := mail.EffectivePause(cur)
			// One that was sending, and still says so, may have been held no
			// further than its keys: a resume switches them back on.
			return suspendedPause(pz) || prior == nil && pz == nil && !cur.PerInstance
		})
	if err != nil && !errors.Is(err, mail.ErrNotEligible) && !senderGone(err) {
		return err
	}
	if id == mail.SenderAppID {
		// The mode may have changed between the two, and taken the hold to
		// the place already looked at.
		sn, _, err := mail.GetSender(ctx, s.cfg.Releases, h.Account, h.App, id)
		if err != nil {
			return err
		}
		if sn != nil && suspendedPause(sn.InstancesPause) {
			return errors.New("the app began to send per instance meanwhile")
		}
	}
	return s.store.dropHold(ctx, h)
}

// senderGone is a sender with nothing left to give back: it was removed, or
// its app was purged.
func senderGone(err error) bool {
	return errors.Is(err, mail.ErrNotDeclared) || errors.Is(err, mail.ErrNotProvisioned) || errors.Is(err, os.ErrNotExist)
}

func (s *Server) holdPush(ctx context.Context, acct *Account, app string, now time.Time) error {
	return s.swapHeldPush(ctx, acct, app, true, func(raw []byte) (*pushsubmit.Pause, error) {
		return &pushsubmit.Pause{Paused: true, By: pushHeldBy, At: now.UTC().Format(time.RFC3339)},
			s.store.saveHold(ctx, operatorHold{Account: acct.Sqid, App: app, Kind: holdPush, Prior: string(raw)})
	})
}

func (s *Server) releasePush(ctx context.Context, acct *Account, h operatorHold, now time.Time) error {
	if err := s.swapHeldPush(ctx, acct, h.App, false, func([]byte) (*pushsubmit.Pause, error) {
		if h.Prior == "" {
			return &pushsubmit.Pause{At: now.UTC().Format(time.RFC3339)}, nil
		}
		return parsePushPause([]byte(h.Prior))
	}); err != nil {
		return err
	}
	return s.store.dropHold(ctx, h)
}

func pushHeld(p *pushsubmit.Pause) bool { return p != nil && p.Paused && p.By == pushHeldBy }

// swapHeldPush holds an app's push pause, or takes the hold away, writing
// what next answers for the record it replaces. The write is conditional on
// that same read, so a pause or a resume made meanwhile is never lost. One
// already as asked is left alone.
func (s *Server) swapHeldPush(ctx context.Context, acct *Account, app string, held bool, next func(raw []byte) (*pushsubmit.Pause, error)) error {
	cur, err := s.pushPause(ctx, acct.Sqid, app)
	if err != nil || pushHeld(cur) == held {
		return err
	}
	if err := s.claimAppMutation(ctx, acct, app, "push-pause", func(ctx context.Context) error {
		return s.swapPushPause(ctx, acct.Sqid, app, func(raw []byte) (*pushsubmit.Pause, error) {
			if cur, err := parsePushPause(raw); err != nil || pushHeld(cur) == held {
				return nil, err
			}
			return next(raw)
		})
	}); err != nil {
		return err
	}
	s.bumpSerial(ctx)
	return nil
}

// convergeHeldStores refuses everything on the stores of the stopped apps
// and takes that back on the others. The objects stay as they are, and so
// does a plan's own refusal of uploads.
func (s *Server) convergeHeldStores(ctx context.Context, acct *Account, open []OperatorAction, now time.Time) error {
	if s.cfg.Releases == nil {
		return nil
	}
	apps, err := s.store.AppsIncludingTrashIn(acct.ID)
	if err != nil {
		return err
	}
	var errs []error
	for _, app := range apps {
		var sus *objstore.Suspended
		if stoppedBy(open, app) != nil {
			sus = &objstore.Suspended{At: now}
		}
		envs, err := objstore.StoreEnvironments(ctx, s.cfg.Releases, acct.Sqid, app)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", app, err))
			continue
		}
		for _, env := range append([]string{""}, envs...) {
			if err := s.convergeHeldStore(ctx, acct, app, env, sus); err != nil {
				errs = append(errs, fmt.Errorf("%s/%s: %w", app, env, err))
			}
		}
	}
	return errors.Join(errs...)
}

// convergeHeldStore holds the account lock, as every writer of a store
// user's policy does, and then the store's walk lock.
func (s *Server) convergeHeldStore(ctx context.Context, acct *Account, app, env string, sus *objstore.Suspended) error {
	defer s.lockAccount(acct.Sqid)()
	defer s.storeWalks.lock(acct.Sqid, app, env)()
	rec, _, err := objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, env)
	if err != nil || rec == nil || rec.Provisioned == nil {
		return err
	}
	if sus == nil && rec.Suspended == nil && !rec.SuspendPending {
		return nil // not held, and nothing left to take back
	}
	if s.cfg.StoreProvisioner == nil {
		if sus != nil && rec.Suspended != nil && !rec.SuspendPending {
			return nil // held already
		}
		return errors.New("this console can't change a store's policy")
	}
	return s.claimAppMutation(ctx, acct, app, "suspend-store", func(ctx context.Context) error {
		return objstore.ConvergeSuspension(ctx, s.cfg.Releases, s.cfg.StoreProvisioner, acct.Sqid, app, env, sus)
	})
}
