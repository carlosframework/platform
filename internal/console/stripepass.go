// stripepass.go: the convergence half of the no-webhook billing design.
// Stripe is the truth for the hosted tier; this pass makes the console
// agree with it — promotion, demotion (the ONLY demotion path), id-cache
// rebuild after a DB restore, quantity true-up, ghost cancellation. Like
// the economics pass, it degrades by logging: Stripe being down changes
// nothing locally.
package console

import (
	"context"
	"log"
	"sort"
	"time"
)

const stripePassInterval = 15 * time.Minute

// StartStripePass runs stripePass immediately and then every
// stripePassInterval until ctx is done. Started from cmd/console's serve(),
// never from NewServer — the StartAlertWatcher rule: constructing a Server
// (every console test does) must never start a goroutine. A nil s.stripe
// (billing unconfigured) is a no-op, not a wait loop.
func (s *Server) StartStripePass(ctx context.Context) {
	if s.stripe == nil {
		return
	}
	// Mirrors StartEconomicsPass (economicspass.go:38): run once
	// immediately, then on the ticker; started from main, never NewServer.
	t := time.NewTicker(stripePassInterval)
	defer t.Stop()
	if err := s.stripePass(ctx, time.Now()); err != nil {
		log.Printf("console: stripe pass: %v", err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if err := s.stripePass(ctx, now); err != nil {
				log.Printf("console: stripe pass: %v", err)
			}
		}
	}
}

// stripePass converges every account's tier and cached Stripe ids against
// Stripe's subscription listing. Correctness note that must survive
// implementation: this converges per ACCOUNT, not per subscription — the
// buckets below group live and lapsed subscriptions per account_sqid
// first, so an account with any live subscription is hosted-shaped even
// when old canceled subscriptions for the same account are also in the
// listing (the resubscribe case). Demotion fires only when an account has
// lapsed subscriptions, no live ones, and its current tier is "hosted".
//
// Every failure degrades: a Stripe error, a store error, or an individual
// account's error is a log line and the pass moves on (or returns nil) —
// a Stripe outage must never change local state.
func (s *Server) stripePass(ctx context.Context, now time.Time) error {
	if s.stripe == nil {
		return nil
	}
	subs, err := s.stripe.ListSubscriptions(ctx)
	if err != nil {
		log.Printf("console: stripe pass: list: %v", err)
		return nil
	}
	tiers, err := s.store.AccountTiers()
	if err != nil {
		log.Printf("console: stripe pass: tiers: %v", err)
		return nil
	}
	type buckets struct{ live, lapsed []stripeSubscription }
	byAcct := map[string]*buckets{}
	for _, sub := range subs {
		if !stripeLive(sub.Status) && !stripeLapsed(sub.Status) {
			continue // incomplete (abandoned checkout), paused, unknown: not ours to act on
		}
		if sub.AccountSqid == "" {
			if stripeLive(sub.Status) {
				// A live subscription we cannot attribute might still be
				// the customer's intent — an operator can hand-create a
				// comp subscription in the Stripe dashboard with no
				// account_sqid metadata. "Never auto-cancel a paid
				// subscription that might be intent" governs here just as
				// it does for duplicates: log for an operator, don't act.
				log.Printf("console: stripe pass: subscription %s has no account_sqid — cannot attribute, operator attention (not cancelled)", sub.ID)
			}
			continue
		}
		b := byAcct[sub.AccountSqid]
		if b == nil {
			b = &buckets{}
			byAcct[sub.AccountSqid] = b
		}
		if stripeLive(sub.Status) {
			b.live = append(b.live, sub)
		} else {
			b.lapsed = append(b.lapsed, sub)
		}
	}
	for sqid, b := range byAcct {
		acct, err := s.store.AccountBySqid(sqid)
		if err != nil {
			log.Printf("console: stripe pass: account %s: %v", sqid, err)
			continue
		}
		if acct == nil {
			for _, sub := range b.live { // ghost: deleted account still paying
				log.Printf("console: stripe pass: cancelling subscription %s for missing account %s", sub.ID, sqid)
				if err := s.stripe.CancelSubscription(ctx, sub.ID); err != nil {
					log.Printf("console: stripe pass: cancel ghost %s: %v", sub.ID, err)
				}
			}
			continue
		}
		if len(b.live) == 0 {
			// Lapsed only. Demote hosted back to the pool; a hand-set
			// tier or an already-pooled account is left alone. Demotion
			// deletes nothing — apps keep running under pool rules.
			if len(b.lapsed) > 0 && tiers[sqid] == "hosted" {
				log.Printf("console: stripe pass: %s subscription lapsed, back to pool", sqid)
				if err := s.store.SetAccountTier(acct.ID, ""); err != nil {
					log.Printf("console: stripe pass: demote %s: %v", sqid, err)
				}
			}
			continue
		}
		sort.Slice(b.live, func(i, j int) bool { return b.live[i].Created < b.live[j].Created })
		keep := b.live[0]
		for _, dup := range b.live[1:] {
			// Never auto-cancel a paid subscription that might be intent.
			log.Printf("console: stripe pass: %s has duplicate live subscription %s (keeping %s) — operator attention", sqid, dup.ID, keep.ID)
		}
		switch tiers[sqid] {
		case "fleet", "dedicated":
			log.Printf("console: stripe pass: %s pays a subscription but is tiered %s — operator attention", sqid, tiers[sqid])
		default:
			if err := s.promoteHosted(acct.ID, sqid, tiers); err != nil {
				log.Printf("console: stripe pass: promote %s: %v", sqid, err)
			}
		}
		if c0, s0, err := s.store.AccountStripeIDs(acct.ID); err == nil && (c0 != keep.Customer || s0 != keep.ID) {
			if err := s.store.SetAccountStripeIDs(acct.ID, keep.Customer, keep.ID); err != nil {
				log.Printf("console: stripe pass: cache ids %s: %v", sqid, err)
			}
		}
		if keep.ItemID != "" {
			apps, err := s.store.AppsIn(acct.ID)
			if err != nil {
				log.Printf("console: stripe pass: apps %s: %v", sqid, err)
				continue
			}
			if q := int64(max(1, len(apps))); q != keep.Quantity {
				log.Printf("console: stripe pass: %s quantity %d -> %d", sqid, keep.Quantity, q)
				if err := s.stripe.SetSubscriptionQuantity(ctx, keep.ItemID, q); err != nil {
					log.Printf("console: stripe pass: true-up %s: %v", sqid, err)
				}
			}
		}
	}
	return nil
}
