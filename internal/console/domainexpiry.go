package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"
)

// domainExpiryLead is how long before a registration expires the operator
// is alerted. Nothing renews domains yet (auto-renew is off at the
// registrar), so this alert is the only warning.
const domainExpiryLead = 60 * 24 * time.Hour

// domainExpiryEvery is how often the purchase pass loop runs the expiry pass.
const domainExpiryEvery = 24 * time.Hour

// domainExpiryPass alerts the operator once for each registration, bought
// or transferred in, that expires within domainExpiryLead of now, and marks
// it alerted only when the alert was delivered: an undelivered alert is
// tried again on the next pass. It reads and writes console.db only.
func (s *Server) domainExpiryPass(ctx context.Context, now time.Time) error {
	// Expiries are whole seconds: one second on makes the bound inclusive.
	regs, err := s.store.RegistrationsExpiringBefore(ctx, now.Add(domainExpiryLead+time.Second))
	if err != nil {
		return fmt.Errorf("expiring registrations: %w", err)
	}
	var errs []error
	for _, r := range regs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		account := "#" + strconv.FormatInt(r.AccountID, 10)
		acct, err := s.store.AccountByIDContext(ctx, r.AccountID)
		if err != nil {
			// The alert still goes out, naming the account by its id.
			log.Printf("console: domain expiry %s: account %d: %v", r.Domain, r.AccountID, err)
			jobFailed(ctx, err)
			errs = append(errs, fmt.Errorf("domain expiry %s: %w", r.Domain, err))
		} else if acct != nil {
			account = acct.Sqid
		}
		date := r.Expires.UTC().Format("2 January 2006")
		subjectCopy, bodyCopy := domainExpiryCopy.OperatorSubject, domainExpiryCopy.OperatorBody
		if !r.Expires.After(now) {
			subjectCopy, bodyCopy = domainExpiryCopy.ExpiredSubject, domainExpiryCopy.ExpiredBody
		}
		subject := fmt.Sprintf(subjectCopy, r.Domain, date)
		body := fmt.Sprintf(bodyCopy, r.Domain, account, date)
		if err := s.alertOperator(ctx, subject, body); err != nil {
			log.Printf("console: domain expiry %s: %v", r.Domain, err)
			jobFailed(ctx, err)
			errs = append(errs, fmt.Errorf("domain expiry %s: %w", r.Domain, err))
			continue
		}
		if err := s.store.MarkExpiryAlerted(ctx, r.Domain, now); err != nil {
			log.Printf("console: domain expiry %s: mark alerted: %v", r.Domain, err)
			jobFailed(ctx, err)
			errs = append(errs, fmt.Errorf("domain expiry %s: mark alerted: %w", r.Domain, err))
		}
	}
	return errors.Join(errs...)
}

// domainExpiryDaily runs the expiry pass from the purchase pass loop on its
// first run and then at most once every domainExpiryEvery, whatever the
// outcome (a failed alert waits a day rather than paging every tick). It is
// held by one loop, so it needs no lock.
type domainExpiryDaily struct{ next time.Time }

func (d *domainExpiryDaily) pass(ctx context.Context, s *Server) error {
	now := s.transferNow()
	if now.Before(d.next) {
		return nil
	}
	d.next = now.Add(domainExpiryEvery)
	return s.domainExpiryPass(ctx, now)
}
