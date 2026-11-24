package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"
)

// Delivery of a transfer's operator alerts and owner emails, apart from
// settlement. A notice a transition makes due is owed in the facts the
// transition's own move records (owedNotices); a scheduled alert is due
// from the facts (dueTransferAlerts). Delivery sends each and records it in
// Facts.Alerts in a CAS move of its own. It runs after every pass's action
// on a live purchase, and from transferNoticesPass for an ended purchase
// that still owes one. Settlement never waits on it, and it never changes
// settlement.
//
// Bounded: an owner email is recorded per owner as it goes out
// (Facts.Delivery), so a retry mails only the owners it has not reached.
// A try that fails waits out noticeBackoff before the next: an owner
// email 1 h, 6 h, then daily; an operator alert an hour at most. An owner
// who cannot be reached at all (they blocked the console, or there is no
// email sender) is given up on, and a notice with no one left to reach,
// or whose account is gone, is dropped. The operator's alert
// (alertNoticeDropped, owed once per notice) is owed in the move that
// establishes the loss: an owner given up on, or the account found gone,
// whoever else was reached and whatever retries are still pending. Every
// other failure is transient.
//
// At least once: a crash between a delivery and its record sends it again,
// to that one recipient; a recipient whose delivery is recorded never gets
// it again.

// deliverTransferNotices sends p's outstanding owed notices, then, while p
// is live, the scheduled alerts due, each once its backoff allows. acct is
// nil when the account is gone.
func (s *Server) deliverTransferNotices(ctx context.Context, acct *Account, p *DomainPurchase, scheduled []string) error {
	kinds := outstandingNotices(p.Facts)
	if purchaseLive(p.State) {
		for _, kind := range scheduled {
			if !slices.Contains(kinds, kind) {
				kinds = append(kinds, kind)
			}
		}
	}
	var errs []error
	for _, kind := range kinds {
		if s.transferNow().Before(p.Facts.Delivery[kind].NextAt) {
			continue // waiting out the backoff
		}
		finished, err := s.sendTransferNotice(ctx, acct, p, kind)
		if errors.Is(err, errTransferStopped) || errors.Is(err, ErrPurchaseStateMoved) {
			return errors.Join(append(errs, err)...)
		}
		if err != nil {
			log.Printf("console: transfer %s: notice %s: %v", p.ID, kind, err)
			jobFailed(ctx, err)
			errs = append(errs, err)
		}
		at := s.transferNow()
		// The account gone: an owner email still outstanding misses
		// whoever it has not reached yet.
		missed := acct == nil && strings.HasPrefix(kind, "owner-")
		if err := s.movePurchase(ctx, p, p.State, func(q *DomainPurchase) { recordNoticeTry(q, kind, finished, missed, at) }); err != nil {
			return errors.Join(append(errs, err)...)
		}
	}
	return errors.Join(errs...)
}

// recordNoticeTry records one try of kind on q: finished, it is delivered
// (or, with no one reached, dropped), and owes the dropped alert when
// anyone was missed (missed: the account is gone); otherwise the next try
// waits out the backoff.
func recordNoticeTry(q *DomainPurchase, kind string, finished, missed bool, at time.Time) {
	f := &q.Facts
	f.Delivery = cloneDeliveries(f.Delivery)
	d := f.Delivery[kind]
	if !finished {
		d.Failures++
		d.NextAt = at.Add(noticeBackoff(kind, d.Failures))
		if f.Delivery == nil {
			f.Delivery = map[string]noticeDelivery{}
		}
		f.Delivery[kind] = d
		return
	}
	delete(f.Delivery, kind)
	owner := strings.HasPrefix(kind, "owner-")
	if owner && len(d.To) == 0 {
		f.Dropped = maps.Clone(f.Dropped)
		if f.Dropped == nil {
			f.Dropped = map[string]time.Time{}
		}
		f.Dropped[kind] = at
	} else {
		f.Alerts = maps.Clone(f.Alerts)
		if f.Alerts == nil {
			f.Alerts = map[string]time.Time{}
		}
		f.Alerts[kind] = at
	}
	if owner && (missed || len(d.To) == 0 || len(d.Refused) > 0) {
		oweNoticeDropped(f, kind, at)
	}
}

// oweNoticeDropped owes the operator's alert that kind could not reach an
// owner, once: a notice already owing it keeps its first time.
func oweNoticeDropped(f *transferFacts, kind string, at time.Time) {
	f.Owed = maps.Clone(f.Owed)
	if f.Owed == nil {
		f.Owed = map[string]time.Time{}
	}
	if dropped := alertNoticeDropped + kind; f.Owed[dropped].IsZero() {
		f.Owed[dropped] = at
	}
}

func cloneDeliveries(m map[string]noticeDelivery) map[string]noticeDelivery {
	if m == nil {
		return nil
	}
	out := make(map[string]noticeDelivery, len(m))
	for k, d := range m {
		d.To, d.Refused = slices.Clone(d.To), slices.Clone(d.Refused)
		out[k] = d
	}
	return out
}

// sendTransferNotice delivers one notice: an owner email for the owner
// kinds, else an operator alert. finished is whether it needs no further
// try.
func (s *Server) sendTransferNotice(ctx context.Context, acct *Account, p *DomainPurchase, kind string) (finished bool, err error) {
	if subject, body, ok := transferOwnerNotice(p, kind); ok {
		return s.deliverOwnerNotice(ctx, acct, p, kind, subject, body)
	}
	account := fmt.Sprintf("#%d", p.AccountID) // the account is gone
	if acct != nil {
		account = acct.Sqid
	}
	log.Printf("console: domain transfer: account=%s domain=%s purchase=%s alert=%s", account, p.Domain, p.ID, kind)
	// The kind on its own line, so the alert says which one it is whatever
	// its wording.
	body := fmt.Sprintf(domainPurchaseCopy.OperatorBody, p.Domain, p.ID, account, transferAlertReasonFor(kind, p.Facts)) + "Alert: " + kind + "\n"
	if err := s.alertOperator(ctx, domainPurchaseCopy.OperatorSubject, body); err != nil {
		return false, err
	}
	if err := transferStep("notice:delivered:" + kind); err != nil {
		return false, err
	}
	return true, nil
}

// deliverOwnerNotice emails each owner of acct not yet reached for kind,
// recording each delivery in its own move as it goes. An owner who cannot
// be reached (deliveryPermanent) is given up on, recorded likewise. It is
// finished once no owner is left to try; the account gone, at once.
func (s *Server) deliverOwnerNotice(ctx context.Context, acct *Account, p *DomainPurchase, kind, subject, body string) (bool, error) {
	if acct == nil {
		return true, nil
	}
	members, err := s.store.Members(acct.ID)
	if err != nil {
		return false, fmt.Errorf("owners: %w", err)
	}
	var errs []error
	for _, member := range members {
		d := p.Facts.Delivery[kind]
		if member.Role != RoleOwner || slices.Contains(d.To, member.Name) || slices.Contains(d.Refused, member.Name) {
			continue
		}
		_, err := s.deliver(ctx, member.Name, subject, body, 8*time.Second)
		refused := err != nil && deliveryPermanent(err)
		if err != nil && !refused {
			errs = append(errs, err)
			continue
		}
		if err == nil {
			if err := transferStep("notice:delivered:" + kind); err != nil {
				return false, err
			}
		} else {
			log.Printf("console: transfer %s: notice %s: an owner cannot be reached, giving up on them: %v", p.ID, kind, err)
		}
		name, at := member.Name, s.transferNow()
		if err := s.movePurchase(ctx, p, p.State, func(q *DomainPurchase) {
			q.Facts.Delivery = cloneDeliveries(q.Facts.Delivery)
			if q.Facts.Delivery == nil {
				q.Facts.Delivery = map[string]noticeDelivery{}
			}
			d := q.Facts.Delivery[kind]
			if refused {
				// The loss is known now: the operator hears of it whatever
				// happens to the other owners.
				d.Refused = append(d.Refused, name)
				oweNoticeDropped(&q.Facts, kind, at)
			} else {
				d.To = append(d.To, name)
			}
			q.Facts.Delivery[kind] = d
		}); err != nil {
			return false, err
		}
	}
	return len(errs) == 0, errors.Join(errs...)
}

// deliveryPermanent says whether deliver's error means no retry will reach
// the address: the recipient blocked the console on Keymail, or there is
// no email sender configured. deliver can tell nothing more; any other
// error is transient.
func deliveryPermanent(err error) bool {
	return IsKeymailBlocked(err) || errors.Is(err, errNoEmailSender)
}

// transferOwnerNotice is the owner email for an owner notice kind, from
// the purchase as it ended.
func transferOwnerNotice(p *DomainPurchase, kind string) (subject, body string, ok bool) {
	switch kind {
	case noticeOwnerDone:
		return fmt.Sprintf(transferOwnerCopy.DoneSubject, p.Domain), transferOwnerCopy.DoneBody, true
	case noticeOwnerUnpaid:
		return fmt.Sprintf(transferOwnerCopy.UnpaidSubject, p.Domain), transferOwnerCopy.UnpaidBody, true
	case noticeOwnerFailed:
		money := transferOwnerCopy.FailedNothingTaken
		if p.Facts.Payment == pCaptured {
			money = transferOwnerCopy.FailedRefunded
		}
		return fmt.Sprintf(transferOwnerCopy.FailedSubject, p.Domain), transferFailureWords(p.Facts.RegistrarReason) + " " + money, true
	}
	return "", "", strings.HasPrefix(kind, "owner-")
}

// transferNoticesPass delivers what ended transfers still owe. Run by the
// purchase pass after the live purchases. A purchase whose account is gone
// drops its owner emails, with the operator's alert.
func (s *Server) transferNoticesPass(ctx context.Context) error {
	owing, err := s.store.TransfersOwingNotices(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for i := range owing {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		p := &owing[i]
		if !transferNoticeDue(p.Facts, s.transferNow()) {
			continue
		}
		acct, err := s.store.AccountByID(p.AccountID)
		if err == nil {
			err = s.purchaseMutation(ctx, p, func(ctx context.Context) error { return s.deliverTransferNotices(ctx, acct, p, nil) })
		}
		if err != nil && !errors.Is(err, ErrPurchaseStateMoved) {
			log.Printf("console: transfer %s: notices: %v", p.ID, err)
			jobFailed(ctx, err)
			errs = append(errs, fmt.Errorf("transfer %s: %w", p.ID, err))
		}
	}
	return errors.Join(errs...)
}

// transferNoticeDue says whether any of f's outstanding notices may be
// tried at now.
func transferNoticeDue(f transferFacts, now time.Time) bool {
	for _, kind := range outstandingNotices(f) {
		if !now.Before(f.Delivery[kind].NextAt) {
			return true
		}
	}
	return false
}
