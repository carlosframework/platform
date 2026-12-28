package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"
)

// No box without a place (managed box billing, rules 1 to 3).
//
// Where box prices are configured, a managed box may only be reserved for an
// account that has paid for it. What it paid for is read from the provider
// for each reservation, under the billing hold, and compared in the
// reservation's own transaction with what the account already has.

// boxPlaces is what an account has paid for, by size, read just now. A nil
// one means places aren't enforced here.
type boxPlaces struct {
	Paid map[string]int
	// Retrying is whether this month's payment is still being retried, which
	// is why Paid is empty.
	Retrying bool
	URL      string // where an owner buys more, or pays
}

// Approved 2026-12-28.
const (
	msgManagedPlacesRetrying = "this month's payment for this account's boxes hasn't gone through, so you can't create one yet. an owner can pay it at %s"
	msgManagedNoPlaces       = "this account doesn't pay for any %s boxes. an owner can buy them at %s"
	msgManagedNoPlace        = "this account pays for %d %s and uses %d. an owner can buy more at %s"
	msgManagedPlacesUnread   = "could not check what this account pays for. nothing changed. try again in a few minutes"
	msgManagedPlacesLinked   = "managed fleets aren't available to an account another platform runs"
	managedRefusalPlaceCode  = "places"
)

// boxPlacesNeeded is whether a box needs a place on this console.
func (s *Server) boxPlacesNeeded() bool {
	return s.billing != nil && (s.billing.cfg.Boxes != nil || s.billing.cfg.BoxesBroken)
}

// boxPlacesEnforced is whether the account's boxes need one: every
// account's but the operator's own.
func (s *Server) boxPlacesEnforced(acct *Account) bool {
	return s.boxPlacesNeeded() && !s.store.planExempt(acct.ID)
}

// holdBoxPlaces takes the account's billing hold and reads its places. The
// caller keeps the hold until its reservation commits, so no purchase, stop
// or sync moves them in between.
//
// LOCK ORDER: after the platform lifecycle lock and before the fleet lock.
func (s *Server) holdBoxPlaces(ctx context.Context, acct *Account, now time.Time) (*boxPlaces, func(), error) {
	none := func() {}
	if !s.boxPlacesEnforced(acct) {
		return nil, none, nil
	}
	h, release, err := s.holdBilling(acct)
	if errors.Is(err, errBillingPlatform) {
		return nil, none, managedRefusal(http.StatusConflict, msgManagedPlacesLinked, "")
	}
	if err == nil {
		var places *boxPlaces
		if places, err = s.boxPlacesLocked(h, s.billingClock(ctx), acct, now); err == nil {
			places.URL = s.cfg.Origin + billingPagePath(acct.Sqid)
			return places, release, nil
		}
		release()
	}
	var refusal *managedStoreError
	if errors.As(err, &refusal) {
		return nil, none, refusal
	}
	log.Printf("console: managed places %s: %v", acct.Sqid, err)
	return nil, none, managedRefusal(http.StatusServiceUnavailable, msgManagedPlacesUnread, "")
}

// boxPlacesLocked reads what the account pays for now. An account with no
// customer never bought any, and costs no request.
func (s *Server) boxPlacesLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (*boxPlaces, error) {
	if s.billing.cfg.BoxesBroken || !s.billing.ready.Load() {
		return nil, errors.New("billing or its box prices are not ready")
	}
	// Prices the provider hasn't confirmed could count a small box paid for
	// as a large one.
	if s.boxPriceCheck(ctx); !s.billing.boxesReady.Load() {
		return nil, errors.New("the provider has not confirmed the box prices")
	}
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return nil, err
	}
	if b == nil || b.Customer == "" {
		return &boxPlaces{}, nil
	}
	box, _, read, err := s.readBoxesLocked(h, ctx, acct, b, now)
	if err != nil {
		return nil, err
	}
	// A read of the plan that names another account, or finds nothing, changes
	// nothing on record, so what is on record isn't proof of a paid plan.
	if b.Subscription != "" && liveState(b.State) {
		plan := read[b.Subscription]
		if plan == nil {
			return nil, fmt.Errorf("plan subscription %s is missing at the provider", b.Subscription)
		}
		if p := identityProblem(plan, acct.Sqid, s.billing.cfg.LiveMode); p != nil {
			return nil, fmt.Errorf("plan subscription %s: %s", plan.ID, p.Detail)
		}
	}
	// The read may have ended the plan the door looked at.
	if b, err = s.store.BillingAccount(acct.ID); err != nil {
		return nil, err
	}
	if err := s.boxPlanRefusal(acct, b); errors.Is(err, errBoxesPlan) {
		return nil, &managedStoreError{Status: http.StatusConflict, Code: "cap", Reason: billingCopy["boxes.plan"]}
	} else if err != nil {
		return nil, err
	}
	return &boxPlaces{Paid: box.granted(), Retrying: box.retrying()}, nil
}

type managedQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// managedPlacedBoxes is every box of the account that takes a place: neither
// terminated nor confirmed lost, the ones the limits count too.
func managedPlacedBoxes(ctx context.Context, q managedQuerier, account string) ([]managedBox, error) {
	return managedLoadBoxes(ctx, q, `WHERE account=? AND state!='terminated' AND json_extract(launch,'$.lost.confirmed_at') IS NULL`, account)
}

// managedPlacesUsed is how many places the account's boxes take, by size:
// managedPlacedBoxes, and every box an open operation asked for and hasn't
// made yet.
func managedPlacesUsed(ctx context.Context, q managedQuerier, account string) (map[string]int, error) {
	boxes, err := managedPlacedBoxes(ctx, q, account)
	if err != nil {
		return nil, err
	}
	used := map[string]int{}
	for _, b := range boxes {
		used[b.Size]++
	}
	rows, err := q.QueryContext(ctx, `SELECT o.size, o.requested - (SELECT count(*) FROM managed_boxes b WHERE b.op_id = o.id) FROM managed_ops o WHERE o.account=? AND o.state='open'`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var size string
		var waiting int
		if err := rows.Scan(&size, &waiting); err != nil {
			return nil, err
		}
		used[size] += max(waiting, 0)
	}
	return used, rows.Err()
}

// refuse is why n more boxes of size can't be had, nil when they can.
func (p *boxPlaces) refuse(ctx context.Context, q managedQuerier, account, size string, n int) error {
	if p == nil {
		return nil
	}
	used, err := managedPlacesUsed(ctx, q, account)
	if err != nil {
		return err
	}
	if paid := p.Paid[size]; n > paid-used[size] {
		why := fmt.Sprintf(msgManagedNoPlace, paid, boxCount(paid, size), used[size], p.URL)
		switch {
		case p.Retrying:
			why = fmt.Sprintf(msgManagedPlacesRetrying, p.URL)
		case paid == 0:
			why = fmt.Sprintf(msgManagedNoPlaces, size, p.URL)
		}
		return &managedStoreError{Status: http.StatusConflict, Code: managedRefusalPlaceCode, Reason: why}
	}
	return nil
}

// boxCount is "small box" or "small boxes", for n of them.
func boxCount(n int, size string) string {
	if n == 1 {
		return size + " box"
	}
	return size + " boxes"
}

// fleetShowPlaces is what the account pays for and uses of one size.
type fleetShowPlaces struct {
	Size string `json:"size"`
	Paid int    `json:"paid"`
	Used int    `json:"used"`
}

// showPlaces is the places of size as last recorded, nil where none are
// needed. It makes no provider request.
func (s *Server) showPlaces(ctx context.Context, account, size string) (*fleetShowPlaces, error) {
	if s.billing == nil {
		return nil, nil
	}
	acct, err := s.store.AccountBySqidContext(ctx, account)
	if err != nil || acct == nil || !s.boxPlacesEnforced(acct) {
		return nil, err
	}
	box, err := s.store.BoxBilling(ctx, acct.ID)
	if err != nil {
		return nil, err
	}
	used, err := managedPlacesUsed(ctx, s.store.db, account)
	if err != nil {
		return nil, err
	}
	return &fleetShowPlaces{Size: size, Paid: box.granted()[size], Used: used[size]}, nil
}
