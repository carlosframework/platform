package console

import (
	"context"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// When nobody pays for an account's boxes any more (managed box billing,
// rules 11 to 13). Unpaid boxes are one more leftover cap in the plan grace
// engine, which keeps the 7 days, the reminders and the record of notice.
// Nothing here stops a box: after the 7 days an alert tells the operators
// (alertboxes.go), who ask the owner to pay or to remove them.

// unpaidBoxes is the account's boxes once nobody pays for them, as last
// read, and since when. It is nil for an account that pays, one whose
// renewal is still being retried, and one that needs no places.
func (s *Server) unpaidBoxes(ctx context.Context, acct *Account) ([]managedBox, time.Time, error) {
	if !s.boxPlacesEnforced(acct) {
		return nil, time.Time{}, nil
	}
	box, err := s.store.BoxBilling(ctx, acct.ID)
	if err != nil || !box.ended() {
		return nil, time.Time{}, err
	}
	boxes, err := managedPlacedBoxes(ctx, s.store.db, acct.Sqid)
	return boxes, box.EndedAt, err
}

// currentCapStates is the account's cap rows for telling someone about them:
// what the last grace pass wrote, but nothing about boxes paid for since.
func (s *Server) currentCapStates(ctx context.Context, accountID int64) ([]capState, error) {
	states, err := s.store.CapStatesContext(ctx, accountID)
	if err != nil {
		return nil, err
	}
	return s.withoutPaidBoxes(ctx, accountID, states), nil
}

// withoutPaidBoxes is states less a capUnpaidBoxes row that isn't true any
// more. A failed read says nothing about boxes either.
func (s *Server) withoutPaidBoxes(ctx context.Context, accountID int64, states []capState) []capState {
	boxes := func(st capState) bool { return st.Cap == capUnpaidBoxes }
	i := slices.IndexFunc(states, boxes)
	if i < 0 {
		return states
	}
	box, err := s.store.BoxBilling(ctx, accountID)
	if err != nil {
		log.Printf("console: unpaid boxes: account %d: %v", accountID, err)
	} else if box.lapsed(states[i]) {
		return states
	}
	return slices.DeleteFunc(slices.Clone(states), boxes)
}

// boxLapseStage is "boxes_grace" during the 7 days and "boxes_due" after.
func boxLapseStage(st capState, now time.Time) string {
	if now.Before(st.GraceEnds) {
		return "boxes_grace"
	}
	return "boxes_due"
}

// boxNoticeDue is noticeDue for unpaid boxes: at once, a reminder a day
// until the 7 days are over, one when they are, then one a week.
func boxNoticeDue(st capState, now time.Time) bool {
	every := 24 * time.Hour
	if boxLapseStage(st, now) == "boxes_due" {
		if st.RemindedAt.Before(st.GraceEnds) {
			return st.Level.over()
		}
		every *= 7
	}
	return st.Level.over() && (st.RemindedAt.Before(st.FirstOver) || !now.Before(st.RemindedAt.Add(every)))
}

// boxLapseText is planNoticeText for unpaid boxes on a "banner" or "cli".
func boxLapseText(n planNotice, surface string) string {
	text := planNoticeCopy[surface+"."+n.Stage]
	if n.Stage == "boxes_grace" {
		return fmt.Sprintf(text, n.GraceEnds.UTC().Format("2 January 2006"))
	}
	return text
}

// unpaidBoxesEmail is the owners' email about them.
func (s *Server) unpaidBoxesEmail(ctx context.Context, acct *Account, st capState, now time.Time) (subject, body string, err error) {
	names, err := s.managedBoxNames(ctx, acct.Sqid)
	if err != nil {
		return "", "", err
	}
	return fmt.Sprintf(planNoticeCopy["email.boxes.subject"], acct.Sqid),
		fmt.Sprintf(planNoticeCopy["email."+boxLapseStage(st, now)], acct.Sqid, names,
			st.GraceEnds.UTC().Format("2 January 2006"), s.cfg.Origin+billingPagePath(acct.Sqid)) + "\n", nil
}

// paidBoxesOutliveThePlan is whether the account's boxes keep renewing after
// its plan ended, which the plan's own notice and the banner then say. A
// failed read says nothing.
func (s *Server) paidBoxesOutliveThePlan(ctx context.Context, acct *Account) bool {
	if !s.boxPlacesEnforced(acct) {
		return false
	}
	box, err := s.store.BoxBilling(ctx, acct.ID)
	if err == nil && (box == nil || !box.Live || box.ended() || box.CancelAtPeriodEnd) {
		return false
	}
	var b *billingAccount
	if err == nil {
		b, err = s.store.BillingAccount(acct.ID)
	}
	if err != nil {
		log.Printf("console: plan notice %s: boxes: %v", acct.Sqid, err)
		return false
	}
	return b == nil || b.State != billing.StatePaid
}
