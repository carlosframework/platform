package console

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"
)

// The Business row of the dashboard (billing on only): MRR, paying
// accounts, payment failures and cancellations, and the three paying
// accounts with the lowest margin for the last complete month. Every figure
// is Billing's own, through the same inputs and the same gate; nothing here
// reads the bucket.
const (
	// dashBusinessHeading is dash.business.heading.
	dashBusinessHeading = "Business"
	// dashBusinessMarginsHeading is dash.business.margins.heading; %s is
	// the last complete month.
	dashBusinessMarginsHeading = "Lowest margin, %s"
	// dashBusinessMarginsLink is dash.business.margins.link.
	dashBusinessMarginsLink = "All by margin"
	// dashBusinessMarginsEmpty is dash.business.margins.empty; %s is the
	// last complete month.
	dashBusinessMarginsEmpty = "No account has a margin for %s yet."

	// dashBusinessMarginsHref is Accounts, paying accounts, lowest margin
	// first.
	dashBusinessMarginsHref = "/fleet/accounts?show=paying&sort=margin"
	// dashMarginRows is how many accounts the list shows.
	dashMarginRows = 3
)

// dashMarginRow is one line of the lowest-margin list.
type dashMarginRow struct{ Name, Href, Margin, Earns string }

// dashBusiness is the Business section. Margins is up to three paying
// accounts, lowest margin first; MarginsWhy stands in for the list when who
// is paying is not known, or any paying account's margin is refused;
// MarginsEmpty when there are known to be no paying accounts. Note is the
// costs note under a list. TestMode is Stripe's test mode.
type dashBusiness struct {
	TestMode     bool
	Stats        []opStat
	MarginsHead  string
	Margins      []dashMarginRow
	MarginsWhy   string
	MarginsEmpty string
	MarginsHref  string
	Note         string
}

// Heading, MarginsLink and the column heads are the template's words (it cannot read package
// constants).
func (b *dashBusiness) Heading() string     { return dashBusinessHeading }
func (b *dashBusiness) MarginsLink() string { return dashBusinessMarginsLink }
func (b *dashBusiness) ColAccount() string  { return billCopyColAccount }
func (b *dashBusiness) ColMargin() string   { return billCopyColMargin }
func (b *dashBusiness) ColEarns() string    { return billCopyColEarns }

// dashBusinessUnavailable is the section when its inputs could not be
// read: each figure Not available yet and no list.
func dashBusinessUnavailable() *dashBusiness {
	stat := func(label string) opStat { return opStat{Label: label, Value: billCopyNotAvailable} }
	mrr := stat(billCopyTileMRR)
	mrr.Lead = true
	return &dashBusiness{Stats: []opStat{mrr, stat(billCopyDashTile), stat(billCopyStatusFailing), stat(billCopyStatusCancels)}}
}

// dashBusinessRow builds the section at now from the inputs Billing's
// accounts list reads, from the last complete month's snapshots on (the
// margins need that month's days). A failed read returns the section with
// every figure Not available yet, and the error for the caller to log.
func (s *Server) dashBusinessRow(ctx context.Context, now time.Time) (*dashBusiness, error) {
	today := opMidnight(now)
	in, err := s.opBillingAccountInputs(ctx, now, today.AddDate(0, -1, 1-today.Day()))
	b := dashBusinessUnavailable()
	if err == nil {
		b = buildDashBusiness(in)
	}
	b.TestMode = s.billingTestMode()
	return b, err
}

// buildDashBusiness is the section from in. Pure.
func buildDashBusiness(in opBillingInput) *dashBusiness {
	var figs []opMoneyFigure
	arrUse := opBillingUse(inFacts|inPayments|inAmounts, slices.Sorted(maps.Keys(in.Rev.ByCurrency)), "")
	mrr := opBillingMRR(&figs, in, arrUse)
	mrrTile := opStat{Label: billCopyTileMRR, Value: mrr.Text, Lead: true, Note: opBillingWithNative(billCopyMRRNote, mrr, in)}
	if !mrr.Shown {
		mrrTile.Note = mrr.Reason
	}
	paying, _ := billingDashStat(in.Rev, in.Gate)

	rows := accountMoneyRows(in.Facts, in.ExemptID, in.Earned, in.LastRows, in.CostUSD, in.Near, in.Rates)
	var payingRows []accountMoney
	failing, cancelling := 0, 0
	for _, a := range rows {
		if a.Group != groupPaying {
			continue
		}
		payingRows = append(payingRows, a)
		if a.Fact.RenewalFailing {
			failing++
		}
		if a.Fact.CancelAtPeriodEnd {
			cancelling++
		}
	}
	count := func(name, label string, n int) opStat {
		f := opMoney(&figs, name, in.Gate, moneyUse{Inputs: inFacts | inPayments}, in.Platform, func() string { return opNumber(n) })
		st := opStat{Label: label, Value: f.Text}
		if !f.Shown {
			st.Note = f.Reason
		}
		return st
	}
	b := &dashBusiness{
		Stats: []opStat{mrrTile, paying,
			count("dash.failing", billCopyStatusFailing, failing),
			count("dash.cancelling", billCopyStatusCancels, cancelling)},
		MarginsHref: dashBusinessMarginsHref,
	}
	month := opBillingMonthLabel(in.LastMonth, in.Now)
	b.MarginsHead = fmt.Sprintf(dashBusinessMarginsHeading, month)
	// The list declares the facts and the payments, as Billing's paying list
	// does (opBillingPayingList): without them who is paying is not known.
	population := opMoney(&figs, "dash.margins", in.Gate, moneyUse{Inputs: inFacts | inPayments}, in.Platform, func() string { return "" })
	if !population.Shown {
		b.MarginsWhy = population.Reason
		return b
	}
	if len(payingRows) == 0 {
		b.MarginsEmpty = fmt.Sprintf(dashBusinessMarginsEmpty, month)
		return b
	}

	type ranked struct {
		a      accountMoney
		margin int64
		earns  string
		text   string
	}
	var list []ranked
	for _, a := range payingRows {
		earns, _, margin := accountFigures(&figs, a, in.Covered, in.Gate, in.Rates, "dash."+a.Fact.Sqid)
		if !margin.Shown {
			// As Billing's list does: one refused margin and the list
			// cannot be ordered, so its reason stands in for it.
			b.MarginsWhy = margin.Reason
			return b
		}
		earned, cost := a.amounts(in.Rates)
		list = append(list, ranked{a: a, margin: earned - cost, earns: earns.Text, text: margin.Text})
	}
	slices.SortStableFunc(list, func(x, y ranked) int {
		if c := cmp.Compare(x.margin, y.margin); c != 0 {
			return c
		}
		if c := y.a.Fact.Created.Compare(x.a.Fact.Created); c != 0 {
			return c
		}
		return cmp.Compare(y.a.Fact.AccountID, x.a.Fact.AccountID)
	})
	for _, r := range list[:min(len(list), dashMarginRows)] {
		b.Margins = append(b.Margins, dashMarginRow{Name: r.a.Fact.Name, Href: opAccountHref(r.a.Fact.Sqid), Margin: r.text, Earns: r.earns})
	}
	b.Note = costsNoteS3
	return b
}
