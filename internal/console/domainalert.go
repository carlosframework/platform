package console

import (
	"context"
	"fmt"
	"log"

	"github.com/carlosframework/platform/internal/alerting"
)

// pageDomainPurchase is the operator paging sink domain purchases and
// transfers use. A TEST SEAM.
var pageDomainPurchase = alerting.Page

// alertOperator pages the operator and says whether the page was delivered:
// a nil error is delivered (or, with no sink configured at all, logged by
// alerting as undeliverable once and treated as sent, so an unconfigured
// console never retries forever). A caller that must alert exactly once
// records the alert only when this returns nil, and tries again otherwise.
func (s *Server) alertOperator(ctx context.Context, subject, body string) error {
	if err := pageDomainPurchase(ctx, alerting.LevelWarning, subject, body); err != nil {
		return fmt.Errorf("operator alert: %w", err)
	}
	return nil
}

// purchaseAlert is the best-effort alert: it logs the reason, pages, and
// logs (and fails the job on) a page that was not delivered.
func (s *Server) purchaseAlert(ctx context.Context, acct *Account, domain, id, reason string) {
	log.Printf("console: domain purchase: account=%s domain=%s purchase=%s reason=%s", acct.Sqid, domain, id, reason)
	body := fmt.Sprintf(domainPurchaseCopy.OperatorBody, domain, id, acct.Sqid, reason)
	if err := s.alertOperator(ctx, domainPurchaseCopy.OperatorSubject, body); err != nil {
		log.Printf("console: purchase %s: %v", id, err)
		jobFailed(ctx, err)
	}
}
