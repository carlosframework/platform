package console

import (
	"context"
	"time"
)

func (s *Server) pdfPlanCheck(ctx context.Context, acct *Account, now time.Time) error {
	if s.store.planExempt(acct.ID) {
		return nil
	}
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil || l.PDFRendersMonth == 0 {
		return err
	}
	if l.PDFRendersMonth >= sponsorMost {
		return nil
	}
	used, err := s.store.AccountPDFRenders(ctx, acct.Sqid, pdfMonthStart(now))
	if err != nil {
		return err
	}
	limit := int64(l.PDFRendersMonth)
	if used/2 >= limit {
		return &planCapError{msg: capMessage("cli.cap.pdf_renders", used, limit)}
	}
	return nil
}

func pdfMonthStart(now time.Time) time.Time {
	u := now.UTC()
	return time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
}
