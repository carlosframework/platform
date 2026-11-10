package console

import (
	"context"
	"fmt"
	"log"

	"github.com/carlosframework/platform/internal/economics"
)

// costBasisMissing is the basis carlosPlatformCostUSD reports when there is
// no readable bill for the month. It is never stored on a bill.
const costBasisMissing = "missing"

// billTaxService is the Services line Cost Explorer puts tax under. Tax is
// not platform cost, so it comes off the bill total.
const billTaxService = "Tax"

// Approved copy (C1-C4, C7), verbatim.
const (
	costLabelAccount  = "AWS, whole account: CARLOS only"
	costLabelOther    = "AWS, whole account: not only CARLOS"
	costHintUnstated  = "This bill covers the whole AWS account, which may hold more than CARLOS. If the account runs only CARLOS, set CONSOLE_COST_ACCOUNT_CARLOS_ONLY=true on the console."
	costHintNoBillFmt = "No AWS bill on file for %s yet."
	costHintWhole     = "This bill was entered as covering the whole AWS account, CARLOS and other things, so it does not count as CARLOS cost."
)

// effectiveBillBasis is what a stored bill counts as under the declared
// scope. Only an unstated bill is promoted to "account", and only when the
// account is declared CARLOS-only; "account" and "whole" stand as stored.
// Any other value is not something this console wrote, so it reads as
// "whole", which the setting never promotes.
func effectiveBillBasis(b economics.Bill, scope CostScope) string {
	switch b.Basis {
	case economics.BasisUnstated:
		if scope.AccountCarlosOnly {
			return economics.BasisAccount
		}
		return economics.BasisUnstated
	case economics.BasisAccount, economics.BasisWhole:
		return b.Basis
	default:
		return economics.BasisWhole
	}
}

// carlosPlatformCostUSD is month's ("2006-01") CARLOS-only AWS cost: the
// stored bill's total less tax. ok is true only when the bill's effective
// basis is "account". Otherwise usd is 0 and basis says why the figure is
// hidden: the effective basis (unstated or whole), or costBasisMissing when
// there is no readable bill. Callers own caching and currency conversion.
func (s *Server) carlosPlatformCostUSD(ctx context.Context, month string) (usd float64, basis string, ok bool) {
	b, err := s.getBill(ctx, month)
	if err != nil {
		log.Printf("console: platform cost %s: read bill: %v", month, err)
		return 0, costBasisMissing, false
	}
	if b == nil {
		return 0, costBasisMissing, false
	}
	basis = effectiveBillBasis(*b, s.cfg.CostScope)
	if basis != economics.BasisAccount {
		return 0, basis, false
	}
	return b.TotalUSD - b.Services[billTaxService], basis, true
}

// costBasisLabel names what the cost figure covers. deployment is unused
// for now; the tag follow-up will need it.
func costBasisLabel(basis, deployment string) string {
	if basis == economics.BasisAccount {
		return costLabelAccount
	}
	return costLabelOther
}

// costBasisHint is the one-line explanation the Billing pages show in place
// of a hidden cost, or "" when the cost is shown. month is "2006-01".
func costBasisHint(scope CostScope, basis, month string) string {
	switch basis {
	case economics.BasisAccount:
		return ""
	case economics.BasisUnstated:
		return costHintUnstated
	case costBasisMissing:
		return fmt.Sprintf(costHintNoBillFmt, month)
	case costBasisPending:
		return billCopyWhyNotSynced
	default:
		return costHintWhole
	}
}
