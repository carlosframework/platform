package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// Box subscriptions beside the plan (managed box billing, rule 2).
//
// An account can have two subscriptions on one customer: its yearly plan and
// its monthly boxes. Every read of a subscription goes through
// applyReadLocked, which gives it to the one it belongs to. A subscription
// already on record belongs to what recorded it, whatever its metadata says
// today, so its end is never missed. Any other goes by its role and its
// prices together, and one where the two disagree belongs to neither.

// boxInput is what one read of a subscription that isn't the plan's shows.
type boxInput struct {
	Prev        *boxBilling // nil for none
	AccountID   int64
	AccountSqid string
	LiveMode    bool
	Sub         *billing.Subscription
	Places      map[string]int
	Unknown     error // why it isn't a box subscription, nil when it is
	Now         time.Time
}

// boxDecision is what the read changes.
type boxDecision struct {
	Save    bool
	Next    boxBilling
	Problem *problemNote
}

// identityProblem is a subscription in the other mode, or one whose metadata
// names another account: nothing about it is believed.
func identityProblem(sub *billing.Subscription, sqid string, liveMode bool) *problemNote {
	if sub.LiveMode != liveMode {
		return &problemNote{problemModeMismatch, fmt.Sprintf("subscription live mode is %v", sub.LiveMode)}
	}
	if sub.Account != sqid {
		return &problemNote{problemAccountMismatch, fmt.Sprintf("subscription metadata names account %q", sub.Account)}
	}
	return nil
}

// decideBoxes is decideBilling's counterpart for everything that isn't the
// plan, first match wins:
//
//   - the wrong mode or account: a problem, nothing saved;
//   - not on record, and not a box subscription: a problem while it is live,
//     nothing once it has ended;
//   - not on record, and ended: nothing;
//   - another one is on record and live: a second subscription, a problem;
//   - otherwise its facts are saved. One on record that is no longer a box
//     subscription keeps its place on record with no boxes paid for, and
//     opens a problem while it is live.
func decideBoxes(in boxInput) boxDecision {
	sub := in.Sub
	if p := identityProblem(sub, in.AccountSqid, in.LiveMode); p != nil {
		return boxDecision{Problem: p}
	}
	var problem *problemNote
	if in.Unknown != nil && sub.Live {
		problem = &problemNote{problemUnrecognised, in.Unknown.Error()}
	}
	if in.Prev == nil || in.Prev.Subscription != sub.ID {
		switch {
		case in.Unknown != nil:
			return boxDecision{Problem: problem}
		case !sub.Live:
			return boxDecision{}
		case in.Prev != nil && in.Prev.Live:
			return boxDecision{Problem: &problemNote{problemSecondSubscription,
				fmt.Sprintf("box subscription %s is still %s", in.Prev.Subscription, in.Prev.ProviderStatus)}}
		}
	}
	return boxDecision{Save: true, Next: boxFacts(in.AccountID, sub, in.Places, in.Now), Problem: problem}
}

// planPurchase is billing.Recognise for the plan's subscription, which also
// refuses one that has come to carry a role or a box price. Such a plan
// keeps what it had, gains nothing, and still ends when the provider says.
func (s *Server) planPurchase(sub *billing.Subscription) (billing.Purchase, error) {
	cfg := s.billing.cfg
	if kind, _, why := billing.ClassifySubscription(sub, cfg.Boxes); kind == billing.SubBoxes {
		return billing.Purchase{}, fmt.Errorf("%w: it has become a box subscription", billing.ErrUnrecognised)
	} else if kind == billing.SubUnknown {
		return billing.Purchase{}, why
	}
	return billing.Recognise(sub, cfg.Prices, s.cfg.PlanCatalog, cfg.Book.Version)
}

// applyReadLocked gives one fresh read to what it belongs to and answers
// which that was: the plan (applyBillingRead), the boxes, or neither.
func (s *Server) applyReadLocked(h billingHold, ctx context.Context, acct *Account, prev *billingAccount, sub *billing.Subscription, now time.Time) (billing.SubscriptionKind, error) {
	_ = h
	cfg := s.billing.cfg
	if prev.Subscription == sub.ID {
		return billing.SubPlan, s.applyBillingRead(ctx, acct, prev, sub, now)
	}
	// What was read is kept, even if whoever asked has gone.
	kept := context.WithoutCancel(ctx)
	box, err := s.store.BoxBilling(kept, acct.ID)
	if err != nil {
		return billing.SubUnknown, err
	}
	recorded := box != nil && box.Subscription == sub.ID
	kind, places, why := billing.ClassifySubscription(sub, cfg.Boxes)
	if kind == billing.SubPlan && !recorded {
		if err := s.refreshPrevLocked(h, ctx, prev, sub); err != nil {
			return kind, err
		}
		return kind, s.applyBillingRead(ctx, acct, prev, sub, now)
	}
	if kind == billing.SubPlan {
		why = fmt.Errorf("%w: the box subscription has lost its role", billing.ErrUnrecognised)
	}
	if cfg.BoxesBroken && (recorded || sub.Role != "") {
		// Our own setting is at fault, so nothing about the subscription is
		// judged by it: the row stays, no problem opens, and no box can be
		// bought or created meanwhile (boxPlacesLocked).
		log.Printf("console: billing: subscription %s of %s was not read: the box prices can't be used", sub.ID, acct.Sqid)
		if !recorded {
			return billing.SubUnknown, nil // it may be a plan, for all anyone can tell
		}
		return billing.SubBoxes, nil
	}
	if !recorded && box != nil && box.Live && sub.Live {
		// The recorded one may have ended since: ask before calling this one
		// a second subscription.
		old, err := cfg.Provider.Subscription(ctx, box.Subscription)
		switch {
		case errors.Is(err, billing.ErrNotFound):
		case err != nil:
			return kind, fmt.Errorf("billing: reading the recorded box subscription %s before adopting %s: %w", box.Subscription, sub.ID, err)
		default:
			box.Live, box.ProviderStatus = old.Live, old.ProviderStatus
		}
	}
	d := decideBoxes(boxInput{Prev: box, AccountID: acct.ID, AccountSqid: acct.Sqid, LiveMode: cfg.LiveMode, Sub: sub, Places: places, Unknown: why, Now: now})
	if d.Save {
		d.Next.Earlier = earlierSizes(sub, cfg.Boxes)
		if err := s.store.PutBoxBilling(kept, d.Next); err != nil {
			return kind, err
		}
	}
	if d.Problem != nil {
		err = s.openBillingProblem(acct.ID, acct.Sqid, sub.ID, d.Problem.Reason, d.Problem.Detail, now)
	} else if d.Save && why == nil {
		err = s.resolveUnrecognised(acct.ID, sub.ID, now)
	}
	if recorded {
		kind = billing.SubBoxes
	}
	return kind, err
}

// earlierSizes is the sizes sub pays for at a price no longer sold.
func earlierSizes(sub *billing.Subscription, prices *billing.BoxPrices) []string {
	var out []string
	for _, item := range sub.Items {
		if ref, ok := prices.Lookup(item.PriceID); ok && prices.Sizes[ref.Size][ref.Currency].Price != item.PriceID {
			out = append(out, ref.Size)
		}
	}
	return out
}

// resolveUnrecognised closes the problem that said a subscription wasn't one
// the console sells, once a read recognises it: the prices were corrected,
// or the subscription was.
func (s *Server) resolveUnrecognised(accountID int64, subscription string, now time.Time) error {
	return s.store.ResolveBillingProblem(accountID, subscription, problemUnrecognised, "the subscription is recognised now", now)
}

// endMissingBoxes records that the provider has no such box subscription. No
// box was ever allowed by the row alone, so there is nothing to keep while
// an operator looks. It reports whether the subscription was a recorded one.
func (s *Server) endMissingBoxes(ctx context.Context, subscription string, now time.Time) (bool, error) {
	box, err := s.store.BoxBillingBySubscription(ctx, subscription)
	if err != nil || box == nil {
		return false, err
	}
	if !box.Live {
		return true, nil
	}
	log.Printf("console: billing: box subscription %s not found at the provider; recorded as ended", subscription)
	box.ProviderStatus, box.Live, box.PeriodPaid, box.Collecting, box.PendingUpdate, box.SyncedAt = "missing", false, false, false, false, now
	return true, s.store.PutBoxBilling(ctx, *box)
}

// boxSyncPass is the hourly sync of the box subscriptions on record. An
// account without one costs no request.
func (s *Server) boxSyncPass(ctx context.Context, now time.Time, synced map[string]bool) {
	var after int64
	for ctx.Err() == nil {
		page, err := s.store.LiveBoxBilling(ctx, after, billingSyncBatch)
		if err != nil {
			log.Printf("console: billing box sync: %v", err)
			jobFailed(ctx, fmt.Errorf("billing box sync: %w", err))
			return
		}
		for _, b := range page {
			after = b.AccountID
			if s.store.planExempt(b.AccountID) {
				continue
			}
			if err := s.syncSubscription(ctx, b.Subscription, now); err != nil {
				log.Printf("console: billing box sync: account %d: %v", b.AccountID, err)
				jobFailed(ctx, fmt.Errorf("billing box sync: account %d: %w", b.AccountID, err))
			} else {
				synced[b.Subscription] = true
			}
		}
		if len(page) < billingSyncBatch {
			return
		}
	}
}
