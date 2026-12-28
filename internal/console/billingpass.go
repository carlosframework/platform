package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

const (
	// billingSyncInterval is how often every live subscription is re-read:
	// the net under a lost webhook.
	billingSyncInterval = time.Hour
	// billingCheckLong is the readiness retry once the short backoff is
	// spent (plans 6b): a failing provider is asked again every half hour.
	billingCheckLong = 30 * time.Minute
)

// billingCheckDelay is the wait before the next readiness attempt after
// failures consecutive failed ones: 1, 2, 4, 8 and 16 s, then every
// billingCheckLong. Readiness is 34 requests an attempt, so it does not
// hammer a failing provider.
func billingCheckDelay(failures int) time.Duration {
	if failures < 1 {
		failures = 1
	}
	if failures > 5 {
		return billingCheckLong
	}
	return time.Second << (failures - 1)
}

// billingDiscoveryWindow is how long after binding a customer the pass
// asks the provider for its subscriptions, when none is recorded: longer
// than the provider's three days of webhook retries.
const billingDiscoveryWindow = 7 * 24 * time.Hour

// billingDiscoveryProblemAfter is how many consecutive failed discovery
// passes open a discovery_failing problem: a day of hourly passes.
const billingDiscoveryProblemAfter = 24

// billingSyncBatch is the hourly pass's page size; a test shrinks it.
var billingSyncBatch = 200

// billingReadyCheck runs the provider's readiness check against the
// configured book and price map, and marks billing ready when it passes.
// Until then the webhook answers 503 and nothing syncs.
func (s *Server) billingReadyCheck(ctx context.Context) error {
	cfg := s.billing.cfg
	if err := cfg.Provider.Check(ctx, cfg.Book, cfg.Prices); err != nil {
		return err
	}
	s.billing.ready.Store(true)
	s.boxPriceCheck(ctx)
	return nil
}

// boxPriceCheck checks the box prices with the provider until they pass
// once. A failure stops the sale of boxes and nothing else, and the hourly
// round tries again.
func (s *Server) boxPriceCheck(ctx context.Context) {
	cfg := s.billing.cfg
	if cfg.Boxes == nil || s.billing.boxesReady.Load() {
		return
	}
	if err := cfg.Provider.CheckBoxPrices(ctx, cfg.Boxes); err != nil {
		log.Printf("console: billing: box prices are not ready, so no box can be bought: %v", err)
		return
	}
	s.billing.boxesReady.Store(true)
}

// StartBillingSyncPass is the billing worker (plans 6a). With billing off
// it returns at once. Otherwise it retries the readiness check, backing off
// per billingCheckDelay, until it passes, logging a failure only when its
// text changes, then runs billingRound (the subscription sync, then the
// money pass) now and every billingSyncInterval.
func (s *Server) StartBillingSyncPass(ctx context.Context) {
	if s.billing == nil {
		return
	}
	last := ""
	failures := 0
	for {
		err := s.billingReadyCheck(ctx)
		if err == nil {
			if last != "" {
				log.Printf("console: billing is ready")
			}
			break
		}
		failures++
		if err.Error() != last {
			last = err.Error()
			log.Printf("console: billing not ready: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(billingCheckDelay(failures)):
		}
	}
	t := time.NewTicker(billingSyncInterval)
	defer t.Stop()
	for {
		_ = s.jobs.Run(ctx, "StartBillingSyncPass", func(ctx context.Context) error { return s.billingRound(ctx, time.Now()) })
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// billingRound is one run of the billing worker, as one billing sync
// (opbilling_sync.go): the subscription sync, then the money pass, whose
// failures fail the job but never undo or stop the sync, then the Billing
// pages' cost inputs when they need it. It waits for a sync a page started.
func (s *Server) billingRound(ctx context.Context, now time.Time) error {
	s.billingSyncHourly(ctx, now)
	return nil
}

// billingSyncPass re-reads every live subscription, serially, paging by
// account id, then observes
// outstanding operations and open restore obligations (plans 6b) and runs
// discovery. One account's error never
// stops the others. The round shares one provider-time recorder: an
// observation at most observationMaxAge old serves every decision in the
// round, and a decision reached after it expires probes again. The pass
// never writes to the provider (Invariant 5). Every part of it skips the
// exempt account (planExempt), which billing never governs.
func (s *Server) billingSyncPass(ctx context.Context, now time.Time) {
	if s.billing == nil || !s.billing.ready.Load() {
		return
	}
	ctx = s.billingClock(ctx)
	s.boxPriceCheck(ctx)
	synced := map[string]bool{}
	var after int64
	for ctx.Err() == nil {
		page, err := s.store.LiveBillingAccounts(after, billingSyncBatch)
		if err != nil {
			log.Printf("console: billing sync pass: %v", err)
			jobFailed(ctx, fmt.Errorf("billing sync pass: %w", err))
			return
		}
		for _, b := range page {
			after = b.AccountID
			if s.store.planExempt(b.AccountID) {
				continue
			}
			if err := s.syncSubscription(ctx, b.Subscription, now); err != nil {
				log.Printf("console: billing sync pass: account %d: %v", b.AccountID, err)
				jobFailed(ctx, fmt.Errorf("billing sync pass: account %d: %w", b.AccountID, err))
			} else {
				synced[b.Subscription] = true
			}
		}
		if len(page) < billingSyncBatch {
			break
		}
	}
	s.boxSyncPass(ctx, now, synced)
	s.billingOpsPass(ctx, now, synced)
	s.billingRestorePass(ctx, now, synced)
	s.billingIntentPass(ctx, now)
	s.billingDiscoveryPass(ctx, now)
}

// billingIntentPass observes every non-terminal Checkout intent (plans 6b):
// an open one gets a session read, which records a completed session (and
// syncs its subscription) or an expired one; a creating one is looked for in
// its customer's session list only once provider time is past its
// ExpiresAt, and abandoned when the list does not hold it (Invariant 1's
// exception). A creating intent inside its window is left to the owner's
// next request, which may resend it. Reads and store writes only: 0 writes
// to the provider.
func (s *Server) billingIntentPass(ctx context.Context, now time.Time) {
	for _, role := range intentRoles {
		s.billingIntentPassFor(ctx, role, now)
	}
}

func (s *Server) billingIntentPassFor(ctx context.Context, role string, now time.Time) {
	var afterCreated time.Time
	var afterAccount int64
	for ctx.Err() == nil {
		page, err := s.store.NonTerminalCheckoutIntentsAfter(role, afterCreated, afterAccount, billingSyncBatch)
		if err != nil {
			log.Printf("console: billing intent pass: %v", err)
			return
		}
		for _, ci := range page {
			afterCreated, afterAccount = ci.CreatedAt, ci.AccountID
			s.observeIntent(ctx, ci, now)
		}
		if len(page) < billingSyncBatch {
			return
		}
	}
}

func (s *Server) observeIntent(ctx context.Context, ci checkoutIntent, now time.Time) {
	if s.store.planExempt(ci.AccountID) {
		return
	}
	acct, err := s.store.AccountByID(ci.AccountID)
	if err != nil || acct == nil {
		log.Printf("console: billing intent pass: intent %s: account %d: %v", ci.ID, ci.AccountID, err)
		return
	}
	if ci.State == intentCreating {
		pnow, err := s.providerNow(ctx)
		if err != nil {
			log.Printf("console: billing intent pass: intent %s: no provider time; not observed this round", ci.ID)
			return
		}
		if pnow.Before(ci.ExpiresAt) {
			return
		}
	}
	h, release, err := s.holdBilling(acct)
	if err != nil {
		return
	}
	defer release()
	cur, err := s.store.CheckoutIntentOf(acct.ID, ci.Role)
	if err != nil || cur == nil || cur.ID != ci.ID || intentTerminal(cur) {
		return
	}
	if err := s.observeIntentLocked(h, ctx, acct, cur, now); err != nil {
		log.Printf("console: billing intent pass: intent %s: %v", ci.ID, err)
	}
}

// billingOpsPass observes every outstanding operation (Call 17, Invariant
// 8): its subscription is synced under the hold, unless this round already
// did, which adopts an orphaned sending row and settles on positive
// evidence; then an operation still sending or unresolved that
// recoveryEligible says can never become eligible again (indeterminate, or
// past its window by the round's provider time) opens operation_unresolved.
// A pending operation never escalates. With no provider time nothing is
// escalated this round. Reads and problems only: 0 writes.
func (s *Server) billingOpsPass(ctx context.Context, now time.Time, synced map[string]bool) {
	after := ""
	for ctx.Err() == nil {
		page, err := s.store.OutstandingBillingOps(after, billingSyncBatch)
		if err != nil {
			log.Printf("console: billing ops pass: %v", err)
			return
		}
		for _, op := range page {
			after = op.ID
			s.observeOp(ctx, op, now, synced)
		}
		if len(page) < billingSyncBatch {
			return
		}
	}
}

func (s *Server) observeOp(ctx context.Context, op billingOp, now time.Time, synced map[string]bool) {
	if s.store.planExempt(op.AccountID) {
		return
	}
	acct, err := s.store.AccountByID(op.AccountID)
	if err != nil || acct == nil {
		log.Printf("console: billing ops pass: operation %s: account %d: %v", op.ID, op.AccountID, err)
		return
	}
	h, release, err := s.holdBilling(acct)
	if err != nil {
		return
	}
	defer release()
	if !synced[op.Subscription] {
		if err := s.syncSubscriptionLocked(h, ctx, acct, op.Subscription, now); err != nil {
			log.Printf("console: billing ops pass: operation %s: %v", op.ID, err)
			return
		}
		synced[op.Subscription] = true
	}
	cur, err := s.store.BillingOp(op.ID)
	if err != nil || cur == nil {
		log.Printf("console: billing ops pass: operation %s: %v", op.ID, err)
		return
	}
	if cur.State != opSending && cur.State != opUnresolved {
		return // settled by the read, or pending, which follows the provider's own lifecycle
	}
	pnow, err := s.providerNow(ctx)
	if err != nil {
		log.Printf("console: billing ops pass: operation %s: no provider time; not escalated this round", cur.ID)
		return
	}
	ok, reason := recoveryEligible(s.resendStateOf(cur, nil, now), pnow)
	if ok || !permanentlyIneligible(reason) {
		return
	}
	detail := fmt.Sprintf("operation %s (%s) has no definite outcome and cannot be resent (%s); check the request log in the dashboard", cur.ID, cur.Kind, reason)
	if err := s.openBillingProblem(acct.ID, acct.Sqid, cur.Subscription, problemOperationUnresolved, detail, now); err != nil {
		log.Printf("console: billing ops pass: operation %s: %v", cur.ID, err)
	}
}

// billingRestorePass syncs, under the hold, every subscription with an open
// restore obligation this round has not already synced (Risk R1): the sync
// runs restoreCheckLocked, so an obligation whose renewal was saved before a
// crash is still checked. Reads and problems only: 0 writes.
func (s *Server) billingRestorePass(ctx context.Context, now time.Time, synced map[string]bool) {
	var afterCreated time.Time
	afterID := ""
	for ctx.Err() == nil {
		page, err := s.store.OpenRestoreChecksAll(afterCreated, afterID, billingSyncBatch)
		if err != nil {
			log.Printf("console: billing restore pass: %v", err)
			return
		}
		for _, c := range page {
			afterCreated, afterID = c.CreatedAt, c.OpID
			if synced[c.Subscription] || s.store.planExempt(c.AccountID) {
				continue
			}
			acct, err := s.store.AccountByID(c.AccountID)
			if err != nil || acct == nil {
				log.Printf("console: billing restore pass: obligation %s: account %d: %v", c.OpID, c.AccountID, err)
				continue
			}
			h, release, err := s.holdBilling(acct)
			if err != nil {
				continue
			}
			err = s.syncSubscriptionLocked(h, ctx, acct, c.Subscription, now)
			release()
			if err != nil {
				log.Printf("console: billing restore pass: obligation %s: %v", c.OpID, err)
				continue
			}
			synced[c.Subscription] = true
		}
		if len(page) < billingSyncBatch {
			return
		}
	}
}

// billingDiscoveryPass asks the provider for the live subscriptions of
// each customer bound within billingDiscoveryWindow that has none
// recorded, or whose last discovery left a candidate unsynced, and syncs
// each one (Astra finding 3): a first purchase whose every event was
// missed, because billing was not ready while the provider retried, is
// still found. The list is exhaustive (Provider.LiveSubscriptions, up to
// billing.MaxListPages pages per such customer per pass).
func (s *Server) billingDiscoveryPass(ctx context.Context, now time.Time) {
	var after int64
	for ctx.Err() == nil {
		page, err := s.store.DiscoverableBillingAccounts(now.Add(-billingDiscoveryWindow), after, billingSyncBatch)
		if err != nil {
			log.Printf("console: billing discovery: %v", err)
			jobFailed(ctx, fmt.Errorf("billing discovery: %w", err))
			return
		}
		for _, b := range page {
			after = b.AccountID
			if !s.store.planExempt(b.AccountID) {
				s.discoverCustomer(ctx, b, now)
			}
		}
		if len(page) < billingSyncBatch {
			return
		}
	}
}

// discoverCustomer is one discovery pass over one customer. The marker
// goes down first (Store.MarkBillingDiscovery), so no candidate commits
// without it, and a customer whose marker cannot be written is skipped
// this pass. Every candidate is then synced; one failure keeps the
// discovery outstanding for the next pass, whatever the others recorded
// (Astra rounds 2 and 3). Only a pass in which every candidate succeeds
// clears the marker. After billingDiscoveryProblemAfter consecutive failed
// passes a discovery_failing problem tells an operator, and retries carry
// on hourly; a pass that succeeds resolves it in the same commit that
// clears the marker (Astra round 4).
func (s *Server) discoverCustomer(ctx context.Context, b billingAccount, now time.Time) {
	if err := s.store.MarkBillingDiscovery(b.AccountID); err != nil {
		log.Printf("console: billing discovery: account %d: marking: %v; skipped this pass", b.AccountID, err)
		jobFailed(ctx, fmt.Errorf("billing discovery: account %d: marking: %w; skipped this pass", b.AccountID, err))
		return
	}
	failed := false
	ids, err := s.billing.cfg.Provider.LiveSubscriptions(ctx, b.Customer)
	switch {
	case errors.Is(err, billing.ErrIncomplete):
		// Discovery observes; it never acts on part of a list (Invariant
		// 3). Nothing is synced, and the discovery stays outstanding.
		failed = true
		ids = nil
		log.Printf("console: billing discovery: account %d: customer %s has more subscriptions than one list may read; nothing changed", b.AccountID, b.Customer)
	case err != nil:
		failed = true
		log.Printf("console: billing discovery: account %d: %v", b.AccountID, err)
		jobFailed(ctx, fmt.Errorf("billing discovery: account %d: %w", b.AccountID, err))
	}
	for _, id := range ids {
		if err := s.syncSubscription(ctx, id, now); err != nil {
			failed = true
			log.Printf("console: billing discovery: account %d: %v", b.AccountID, err)
			jobFailed(ctx, fmt.Errorf("billing discovery: account %d: %w", b.AccountID, err))
		}
	}
	n, err := s.store.EndBillingDiscovery(b.AccountID, failed, now)
	if err != nil {
		// The marker stays down: the next pass tries again.
		log.Printf("console: billing discovery: account %d: %v", b.AccountID, err)
		jobFailed(ctx, fmt.Errorf("billing discovery: account %d: %w", b.AccountID, err))
		return
	}
	if !failed {
		return // marker cleared and any discovery_failing problem resolved, together
	}
	sqid := ""
	if a, err := s.store.AccountByID(b.AccountID); err == nil && a != nil {
		sqid = a.Sqid
	}
	if n >= billingDiscoveryProblemAfter {
		if err := s.openBillingProblem(b.AccountID, sqid, "", problemDiscoveryFailing,
			fmt.Sprintf("discovery of customer %s's subscriptions has failed %d passes in a row; it is retried every hour", b.Customer, n), now); err != nil {
			log.Printf("console: billing discovery: account %d: %v", b.AccountID, err)
			jobFailed(ctx, fmt.Errorf("billing discovery: account %d: %w", b.AccountID, err))
		}
	}
}
