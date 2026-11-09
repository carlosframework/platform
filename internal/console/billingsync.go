package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// Plan sync (plans 6a). Every webhook and the hourly pass end here: the
// subscription is read fresh from the provider, under the account's lock,
// and a pure decision turns that read and the stored billing row into what
// to save, what plan to write and what problem to open. An event body is
// never trusted: it only names the subscription to read.

// billingInput is everything decideBilling looks at.
type billingInput struct {
	Prev         *billingAccount // the row for the subscription's customer; never nil here
	Sub          *billing.Subscription
	Purchase     billing.Purchase
	Unrecognised error // from Recognise; nil when Purchase is good
	AccountSqid  string
	LiveMode     bool
	DefaultPlan  string
}

type planChange struct {
	Plan   string
	Packs  map[string]int
	Seats  int // the paid seat count (plans 6b): PaidSeats, 0 for non-team plans
	Reason string
}

type problemNote struct{ Reason, Detail string }

// billingDecision is what one fresh read changes.
type billingDecision struct {
	Save    bool
	Next    billingAccount
	Plan    *planChange
	Problem *problemNote
}

func liveState(s billing.State) bool { return s == billing.StatePaid || s == billing.StatePending }

// decideBilling is the sync's whole policy, first match wins:
//
//   - the subscription is in the other mode, or names another account: a
//     problem, nothing saved (an identity contradiction never moves a plan);
//   - another subscription of this account is still live and this one is
//     too: a second subscription, a problem, nothing saved;
//   - another subscription is recorded and this one has ended: an old
//     subscription ending, nothing to do;
//   - pending: adopt it, change no plan;
//   - paid but not recognised: adopt it, open a problem, change no plan;
//   - paid and recognised: adopt it and write the plan with the period's
//     highest paid pack quantities and, on a team plan, seats (PaidSeats);
//   - ended, and it is the current subscription (or none is recorded): the
//     default plan, packs and team fields cleared.
//
// Every saved decision carries the read's provider facts (Live,
// Collecting, PendingUpdate, PendingExpires) and, from a fresh read only,
// its yearly amount (-1 when the read could not tell); a write's answer
// keeps the stored amount.
func decideBilling(in billingInput) billingDecision {
	sub, prev := in.Sub, in.Prev
	if sub.LiveMode != in.LiveMode {
		return billingDecision{Problem: &problemNote{problemModeMismatch, fmt.Sprintf("subscription live mode is %v", sub.LiveMode)}}
	}
	if sub.Account != in.AccountSqid {
		return billingDecision{Problem: &problemNote{problemAccountMismatch, fmt.Sprintf("subscription metadata names account %q", sub.Account)}}
	}
	other := prev.Subscription != "" && prev.Subscription != sub.ID
	if other && liveState(prev.State) && liveState(sub.State) {
		return billingDecision{Problem: &problemNote{problemSecondSubscription, fmt.Sprintf("subscription %s is still %s", prev.Subscription, prev.ProviderStatus)}}
	}
	if other && sub.State == billing.StateEnded {
		return billingDecision{}
	}

	next := *prev
	next.PaidPacks = maps.Clone(prev.PaidPacks)
	if next.PaidPacks == nil {
		next.PaidPacks = map[string]int{}
	}
	next.Subscription = sub.ID
	next.ProviderStatus = sub.ProviderStatus
	next.State = sub.State
	next.Currency = sub.Currency
	next.PeriodEnd = sub.PeriodEnd
	next.CancelAtPeriodEnd = sub.CancelAtPeriodEnd
	// The provider facts of this read (plans 6b), whatever its state.
	next.Live, next.Collecting = sub.Live, sub.Collecting
	next.Billable, next.RenewalFailing = sub.Billable, sub.RenewalFailing
	next.PendingUpdate, next.PendingExpires = sub.PendingUpdate, sub.PendingExpires
	if sub.FreshRead {
		next.Annual = -1
		if sub.AnnualKnown {
			next.Annual = sub.Annual
		}
	}
	if other {
		// A new subscription after the old one ended: nothing of the old
		// period carries over, its seats included.
		next.PaidPacks, next.PaidPeriodEnd, next.Book = map[string]int{}, time.Time{}, ""
		next.Plan, next.Seats, next.PaidSeats = "", 0, 0
	}
	d := billingDecision{Save: true, Next: next}
	// Adopting a replacement for a subscription that has ended (a fresh
	// read says so; Astra round 2 finding 2): when the replacement grants
	// no recognised entitlement yet, the old one's end applies now, in the
	// same commit as the adoption, or its paid limits would outlive it.
	oldEnded := func() *planChange {
		if !other {
			return nil
		}
		return &planChange{Plan: in.DefaultPlan, Reason: fmt.Sprintf("subscription %s ended (%s); %s is %s",
			prev.Subscription, prev.ProviderStatus, sub.ID, sub.ProviderStatus)}
	}

	switch sub.State {
	case billing.StatePending:
		d.Plan = oldEnded()
		return d
	case billing.StatePaid:
		if in.Unrecognised != nil {
			d.Problem = &problemNote{problemUnrecognised, in.Unrecognised.Error()}
			d.Plan = oldEnded()
			return d
		}
		d.Next.Book = in.Purchase.Book
		// Seats (plans 6b): a new period, plan or subscription starts the
		// paid count again at the billed quantity; within one, the highest
		// paid for holds until renewal, as packs do.
		if !d.Next.PaidPeriodEnd.Equal(sub.PeriodEnd) || prev.Plan != in.Purchase.Plan || prev.Subscription != sub.ID {
			d.Next.PaidSeats = in.Purchase.Seats
		} else {
			d.Next.PaidSeats = max(d.Next.PaidSeats, in.Purchase.Seats)
		}
		d.Next.Plan, d.Next.Seats = in.Purchase.Plan, in.Purchase.Seats
		if !d.Next.PaidPeriodEnd.Equal(sub.PeriodEnd) {
			// A new period: reductions made in the last one take effect.
			d.Next.PaidPacks = maps.Clone(in.Purchase.Packs)
			if d.Next.PaidPacks == nil {
				d.Next.PaidPacks = map[string]int{}
			}
			d.Next.PaidPeriodEnd = sub.PeriodEnd
		} else {
			// The same period: keep the highest quantity paid for. A pack
			// whose item was removed keeps its stored quantity.
			for name, q := range in.Purchase.Packs {
				d.Next.PaidPacks[name] = max(d.Next.PaidPacks[name], q)
			}
		}
		d.Plan = &planChange{Plan: in.Purchase.Plan, Packs: maps.Clone(d.Next.PaidPacks), Seats: d.Next.PaidSeats,
			Reason: fmt.Sprintf("subscription %s %s", sub.ID, sub.ProviderStatus)}
		return d
	default: // ended, and it is the current subscription or none is recorded
		d.Next.PaidPacks, d.Next.PaidPeriodEnd = map[string]int{}, time.Time{}
		d.Next.Plan, d.Next.Seats, d.Next.PaidSeats = "", 0, 0
		d.Plan = &planChange{Plan: in.DefaultPlan, Reason: fmt.Sprintf("subscription %s ended (%s)", sub.ID, sub.ProviderStatus)}
		return d
	}
}

// syncSubscription reads one subscription and applies the decision. It
// returns nil when a problem was opened, when the provider has no such
// subscription (subscriptionMissing), and when the account is gone; a
// transient provider or store error is returned so the caller can retry
// (the webhook answers 503 and the provider redelivers).
//
// It reads the subscription twice: once to learn its customer and so its
// account, and again under that account's lock, so the read that decides
// is the latest. When another subscription of the account is recorded as
// live, that one is re-read too before this one is refused as a second
// subscription (Astra finding 1): events arrive out of order, and the
// stored state may be older than the provider's.
func (s *Server) syncSubscription(ctx context.Context, subscriptionID string, now time.Time) error {
	if s.billing == nil {
		return nil
	}
	cfg := s.billing.cfg
	first, err := cfg.Provider.Subscription(ctx, subscriptionID)
	if errors.Is(err, billing.ErrNotFound) {
		if err := s.restoreStallsForMissing(ctx, subscriptionID, now); err != nil {
			return err
		}
		return s.subscriptionMissing(subscriptionID, now)
	}
	if err != nil {
		return fmt.Errorf("billing: reading subscription %s: %w", subscriptionID, err)
	}
	bound, err := s.store.BillingAccountByCustomer(first.Customer)
	if err != nil {
		return err
	}
	if bound == nil {
		var accountID int64
		if first.Account != "" {
			if a, err := s.store.AccountBySqid(first.Account); err != nil {
				return err
			} else if a != nil {
				accountID = a.ID
			}
		}
		return s.openBillingProblem(accountID, first.Account, subscriptionID, problemUnknownCustomer,
			fmt.Sprintf("customer %s is not bound to any account", first.Customer), now)
	}
	acct, err := s.store.AccountByID(bound.AccountID)
	if err != nil {
		return err
	}
	if acct == nil {
		log.Printf("console: billing: subscription %s belongs to deleted account %d; nothing changed", subscriptionID, bound.AccountID)
		return nil
	}
	h, release, err := s.holdBilling(acct)
	if err != nil {
		log.Printf("console: billing: subscription %s belongs to %s, which billing never governs; nothing changed", subscriptionID, acct.Sqid)
		return nil
	}
	defer release()
	return s.syncSubscriptionLocked(h, ctx, acct, subscriptionID, now)
}

// syncSubscriptionLocked is the sync proper, under the account's billing
// hold: the deciding read, the decision and its commit, then what the read
// proves about the subscription's outstanding operation (settleOpsLocked)
// and its open restore obligations (restoreCheckLocked). ctx should carry a
// provider-time recorder (billingClock) so those decisions have provider
// time without a probe.
func (s *Server) syncSubscriptionLocked(h billingHold, ctx context.Context, acct *Account, subscriptionID string, now time.Time) error {
	_, err := s.syncSubscriptionReadLocked(h, ctx, acct, subscriptionID, now)
	return err
}

// syncSubscriptionReadLocked is syncSubscriptionLocked answering the
// deciding read too: nil when the provider has no such subscription. The
// retirement gate judges what it shows.
func (s *Server) syncSubscriptionReadLocked(h billingHold, ctx context.Context, acct *Account, subscriptionID string, now time.Time) (*billing.Subscription, error) {
	cfg := s.billing.cfg
	ctx = s.billingClock(ctx)
	sub, err := cfg.Provider.Subscription(ctx, subscriptionID)
	if errors.Is(err, billing.ErrNotFound) {
		if err := s.restoreStallsForMissingLocked(h, ctx, subscriptionID, now); err != nil {
			return nil, err
		}
		return nil, s.subscriptionMissing(subscriptionID, now)
	}
	if err != nil {
		return nil, fmt.Errorf("billing: reading subscription %s: %w", subscriptionID, err)
	}
	// The provider has the subscription: a missing-subscription problem
	// for it is resolved (Astra round 2 finding 3), so a close racing this
	// sync finds it closed rather than ending a live purchase.
	if err := s.store.ResolveBillingProblem(acct.ID, sub.ID, problemSubscriptionMissing,
		"the provider has the subscription again", now); err != nil {
		return nil, err
	}
	prev, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return nil, err
	}
	if prev == nil || prev.Customer != sub.Customer {
		// The customer changed between the two reads: settle it next time.
		return nil, fmt.Errorf("billing: subscription %s changed customer during the sync", subscriptionID)
	}
	if prev.Subscription != "" && prev.Subscription != sub.ID && liveState(prev.State) && liveState(sub.State) {
		old, err := cfg.Provider.Subscription(ctx, prev.Subscription)
		switch {
		case errors.Is(err, billing.ErrNotFound):
			// The recorded one is unknown to the provider: it is not shown
			// to have ended, so this one is still a second subscription.
		case err != nil:
			return nil, fmt.Errorf("billing: reading the recorded subscription %s before adopting %s: %w", prev.Subscription, subscriptionID, err)
		default:
			prev.State, prev.ProviderStatus = old.State, old.ProviderStatus
		}
	}
	if err := s.applyBillingRead(ctx, acct, prev, sub, now); err != nil {
		return nil, err
	}
	if err := s.settleOpsLocked(h, acct, sub, now); err != nil {
		return nil, err
	}
	return sub, s.restoreCheckLocked(h, ctx, acct, sub, now)
}

// refreshLocked is the plain sync of the account's recorded subscription
// under the hold (Invariant 4): one read, applied, with the operation
// settlement and restore checks every read gets. It returns the billing row
// as it then stands and the read; the read is nil when the account records
// no subscription, or the provider has none (a subscription_missing problem
// opens, as in any sync). It makes no period requirement.
func (s *Server) refreshLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (*billingAccount, *billing.Subscription, error) {
	prev, err := s.store.BillingAccount(acct.ID)
	if err != nil || prev == nil || prev.Subscription == "" {
		return prev, nil, err
	}
	cfg := s.billing.cfg
	sub, err := cfg.Provider.Subscription(ctx, prev.Subscription)
	if errors.Is(err, billing.ErrNotFound) {
		if err := s.restoreStallsForMissingLocked(h, ctx, prev.Subscription, now); err != nil {
			return nil, nil, err
		}
		return prev, nil, s.subscriptionMissing(prev.Subscription, now)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("billing: reading subscription %s: %w", prev.Subscription, err)
	}
	if prev.Customer != sub.Customer {
		return nil, nil, fmt.Errorf("billing: subscription %s belongs to customer %s, not the account's %s", sub.ID, sub.Customer, prev.Customer)
	}
	if err := s.applyBillingRead(ctx, acct, prev, sub, now); err != nil {
		return nil, nil, err
	}
	if err := s.settleOpsLocked(h, acct, sub, now); err != nil {
		return nil, nil, err
	}
	if err := s.restoreCheckLocked(h, ctx, acct, sub, now); err != nil {
		return nil, nil, err
	}
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return nil, nil, err
	}
	return b, sub, nil
}

// The allowance refusals: what a quantity change or a join needs is a live,
// paid, recognised subscription whose paid period the row agrees with.
var (
	errAllowanceEnded    = billingRefusal{Key: "change.failed"}
	errAllowanceMismatch = billingRefusal{Key: "change.retry"}
)

// allowanceLocked is refreshLocked plus what a quantity change or a join on
// a paid subscription needs (Invariant 4): the read live and paid, recognised
// against the subscription's book, and the row's paid period equal to the
// read's (a renewal the console had not seen is applied by the refresh
// first, so it passes). Otherwise a billingRefusal.
func (s *Server) allowanceLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (*billingAccount, *billing.Subscription, billing.Purchase, error) {
	b, sub, err := s.refreshLocked(h, ctx, acct, now)
	if err != nil {
		return nil, nil, billing.Purchase{}, err
	}
	if sub == nil || !sub.Live || sub.State != billing.StatePaid {
		return nil, nil, billing.Purchase{}, errAllowanceEnded
	}
	purchase, unrecognised := billing.Recognise(sub, s.billing.cfg.Prices, s.cfg.PlanCatalog)
	if unrecognised != nil || b == nil || b.Subscription != sub.ID || !b.PaidPeriodEnd.Equal(sub.PeriodEnd) {
		return nil, nil, billing.Purchase{}, errAllowanceMismatch
	}
	return b, sub, purchase, nil
}

// applyBillingRead decides on one fresh read and commits the billing row
// and the plan change together through applyBillingPlan (Plan 4d's
// transition). The caller holds the billing account lock.
func (s *Server) applyBillingRead(ctx context.Context, acct *Account, prev *billingAccount, sub *billing.Subscription, now time.Time) error {
	cfg := s.billing.cfg
	purchase, unrecognised := billing.Recognise(sub, cfg.Prices, s.cfg.PlanCatalog)
	d := decideBilling(billingInput{
		Prev: prev, Sub: sub, Purchase: purchase, Unrecognised: unrecognised,
		AccountSqid: acct.Sqid, LiveMode: cfg.LiveMode, DefaultPlan: s.cfg.PlanCatalog.DefaultPlan,
	})
	var next *billingAccount
	if d.Save {
		d.Next.SyncedAt = now
		if sub.FreshRead {
			d.Next.FactsReadAt = now
		}
		next = &d.Next
	}
	_, owned, err := s.applyBillingPlan(ctx, acct, next, d.Plan, now)
	if err != nil {
		return err
	}
	if d.Plan != nil && !owned && sub.State == billing.StatePaid {
		if err := s.openBillingProblem(acct.ID, acct.Sqid, sub.ID, problemNotBillingOwned,
			"the account's plan was set by an operator; billing leaves it alone", now); err != nil {
			return err
		}
	}
	if d.Problem != nil {
		return s.openBillingProblem(acct.ID, acct.Sqid, sub.ID, d.Problem.Reason, d.Problem.Detail, now)
	}
	return nil
}

// subscriptionMissing handles the provider answering not found for a
// subscription (Astra finding 4). One the console never recorded is only
// logged. For an account's current, live subscription it opens one
// deduplicated subscription_missing problem and keeps the paid limits
// while an operator looks; closing that problem, with the provider still
// answering not found, ends the subscription (endMissingSubscription).
func (s *Server) subscriptionMissing(subscriptionID string, now time.Time) error {
	b, err := s.store.BillingAccountBySubscription(subscriptionID)
	if err != nil {
		return err
	}
	if b == nil || !liveState(b.State) {
		log.Printf("console: billing: subscription %s not found at the provider; nothing changed", subscriptionID)
		return nil
	}
	sqid := ""
	if a, err := s.store.AccountByID(b.AccountID); err == nil && a != nil {
		sqid = a.Sqid
	}
	return s.openBillingProblem(b.AccountID, sqid, subscriptionID, problemSubscriptionMissing,
		"the provider has no such subscription; paid limits are kept until this problem is closed", now)
}

// endMissingSubscriptionLocked is the resolution of a subscription_missing
// problem: the provider still has no such subscription (a read the caller
// made under this account's billing lock), so the console treats it as
// ended and drops the account to the default plan, through the same
// decision and commit as any ended subscription. A subscription the
// account has since replaced, or that a sync has since found ended, is
// left alone. The caller holds the account's billing hold.
func (s *Server) endMissingSubscriptionLocked(h billingHold, ctx context.Context, acct *Account, subscriptionID string, now time.Time) error {
	_ = h
	prev, err := s.store.BillingAccount(acct.ID)
	if err != nil || prev == nil || prev.Subscription != subscriptionID || !liveState(prev.State) {
		return err
	}
	ended := &billing.Subscription{ID: subscriptionID, Customer: prev.Customer, Account: acct.Sqid,
		ProviderStatus: "missing", State: billing.StateEnded, LiveMode: s.billing.cfg.LiveMode,
		Currency: prev.Currency, PeriodEnd: prev.PeriodEnd, ItemsComplete: true}
	return s.applyBillingRead(ctx, acct, prev, ended, now)
}

// openBillingProblem opens a problem and logs it once, when it opens.
func (s *Server) openBillingProblem(accountID int64, sqid, subscription, reason, detail string, now time.Time) error {
	opened, err := s.store.OpenBillingProblem(accountID, subscription, reason, detail, now)
	if err != nil {
		return err
	}
	if opened {
		log.Printf("console: billing problem opened: account %q subscription %s reason %s", sqid, subscription, reason)
	}
	return nil
}
