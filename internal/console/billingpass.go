package console

import (
	"context"
	"fmt"
	"log"
	"time"
)

const (
	// billingSyncInterval is how often every live subscription is re-read:
	// the net under a lost webhook.
	billingSyncInterval = time.Hour
	// billingCheckRetry is how often a failed readiness check is retried.
	billingCheckRetry = time.Minute
)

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
	return nil
}

// StartBillingSyncPass is the billing worker (plans 6a). With billing off
// it returns at once. Otherwise it retries the readiness check every
// billingCheckRetry until it passes, logging a failure only when its text
// changes, then syncs every live subscription now and every
// billingSyncInterval.
func (s *Server) StartBillingSyncPass(ctx context.Context) {
	if s.billing == nil {
		return
	}
	last := ""
	for {
		err := s.billingReadyCheck(ctx)
		if err == nil {
			if last != "" {
				log.Printf("console: billing is ready")
			}
			break
		}
		if err.Error() != last {
			last = err.Error()
			log.Printf("console: billing not ready: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(billingCheckRetry):
		}
	}
	t := time.NewTicker(billingSyncInterval)
	defer t.Stop()
	for {
		_ = s.jobs.Run(ctx, "StartBillingSyncPass", func(ctx context.Context) error { s.billingSyncPass(ctx, time.Now()); return nil })
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// billingSyncPass re-reads every live subscription, serially, paging by
// account id. One account's error never stops the others.
func (s *Server) billingSyncPass(ctx context.Context, now time.Time) {
	if s.billing == nil || !s.billing.ready.Load() {
		return
	}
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
			if err := s.syncSubscription(ctx, b.Subscription, now); err != nil {
				log.Printf("console: billing sync pass: account %d: %v", b.AccountID, err)
				jobFailed(ctx, fmt.Errorf("billing sync pass: account %d: %w", b.AccountID, err))
			}
		}
		if len(page) < billingSyncBatch {
			break
		}
	}
	s.billingDiscoveryPass(ctx, now)
}

// billingDiscoveryPass asks the provider for the subscriptions of each
// customer bound within billingDiscoveryWindow that has none recorded, or
// whose last discovery left a candidate unsynced, and syncs each one
// (Astra finding 3): a first purchase whose every event was
// missed, because billing was not ready while the provider retried, is
// still found. One list request per such customer per pass.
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
			s.discoverCustomer(ctx, b, now)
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
	ids, err := s.billing.cfg.Provider.CustomerSubscriptions(ctx, b.Customer)
	if err != nil {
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
