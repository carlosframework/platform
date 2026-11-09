package console

import (
	"time"
)

// The money gate: the one place the billing figures' completeness is
// decided. Every money figure declares the inputs it uses (moneyUse), and
// moneyReady shows it only when each of those is complete; otherwise the
// figure is refused with the reason of the first input not complete. A figure is
// never shown from partial inputs.

// moneyInput is one input a money figure may use.
type moneyInput uint8

const (
	inFacts     moneyInput = 1 << iota // every factsRequired account's subscription read is current
	inPayments                         // the payment reconcile is current
	inRates                            // the rates are current and cover the figure's currencies
	inAmounts                          // no factsRequired account's yearly amount is unknown
	inEconomics                        // the Economics read is complete
	inPlatform                         // the figure's month has a CARLOS-only platform cost
)

var moneyInputOrder = []moneyInput{inFacts, inPayments, inRates, inAmounts, inEconomics, inPlatform}

// moneyUse is what one figure declares: the inputs it uses, the
// currencies it converts (for inRates) and its month (for inPlatform).
type moneyUse struct {
	Inputs     moneyInput
	Currencies []string
	Month      string
}

// moneyInputs is the state of every input at Now.
type moneyInputs struct {
	Now               time.Time
	Rates             eurRates        // LatestEURRates, with FetchedAt
	StaleFacts        int             // factsRequired accounts whose FactsReadAt is zero or billingFactsMaxAge old
	Unknown           int             // arrTotals.Unknown: factsRequired accounts with Annual -1
	Reconciled        time.Time       // PaymentsReconciledAt
	EconomicsComplete bool            // Plan 2 fills; false here
	PlatformOK        map[string]bool // Plan 2 fills, by month; nil here
}

// How old each input may be and still count as current. An input exactly
// this old is not current. The rates are fetched every billingRatesEvery
// (20 h), which keeps them current through weekends, when the ECB's newest
// day is Friday's.
const (
	billingFactsMaxAge     = 2 * time.Hour
	billingReconcileMaxAge = 2 * time.Hour
	billingRatesMaxAge     = 26 * time.Hour
)

// Reasons, one per input, in moneyInputOrder; each has an approved text
// (Task 8 here, Plan 2's record on the pages).
const (
	moneyWhyFacts     = "facts"
	moneyWhyPayments  = "payments"
	moneyWhyRates     = "rates"
	moneyWhyAmounts   = "amounts"
	moneyWhyEconomics = "economics"
	moneyWhyPlatform  = "platform"
)

// moneyReady checks only the inputs u declares, in moneyInputOrder; the
// first one not complete is the reason. A time never set (never
// reconciled, never fetched) is not complete.
func moneyReady(in moneyInputs, u moneyUse) (ok bool, why string) {
	current := func(at time.Time, maxAge time.Duration) bool {
		return !at.IsZero() && in.Now.Sub(at) < maxAge
	}
	for _, input := range moneyInputOrder {
		if u.Inputs&input == 0 {
			continue
		}
		switch input {
		case inFacts:
			if in.StaleFacts != 0 {
				return false, moneyWhyFacts
			}
		case inPayments:
			if !current(in.Reconciled, billingReconcileMaxAge) {
				return false, moneyWhyPayments
			}
		case inRates:
			if !current(in.Rates.FetchedAt, billingRatesMaxAge) {
				return false, moneyWhyRates
			}
			for _, c := range u.Currencies {
				if _, ok := in.Rates.eurCents(0, c); !ok {
					return false, moneyWhyRates
				}
			}
		case inAmounts:
			if in.Unknown != 0 {
				return false, moneyWhyAmounts
			}
		case inEconomics:
			if !in.EconomicsComplete {
				return false, moneyWhyEconomics
			}
		case inPlatform:
			if !in.PlatformOK[u.Month] {
				return false, moneyWhyPlatform
			}
		}
	}
	return true, ""
}

// ratesUse is inRates when any currency is not eur, else 0: the one way a
// figure decides whether it declares the rates.
func ratesUse(currencies ...string) moneyInput {
	for _, c := range currencies {
		if c != "eur" {
			return inRates
		}
	}
	return 0
}

// moneyFigure is one figure as the gate saw it: what the invariant tests
// enumerate. Plan 2's opMoneyFigure embeds it.
type moneyFigure struct {
	Name  string
	Use   moneyUse
	Shown bool
	Why   string
}

// moneyInputsFor reads the rates and the reconciled time and counts the
// factsRequired accounts whose subscription read is stale (or never
// happened); Unknown comes from arr, counted over the same set. The cost
// inputs (EconomicsComplete, PlatformOK) stay unset.
func (s *Server) moneyInputsFor(now time.Time, facts []billingFact, arr arrTotals) (moneyInputs, error) {
	rates, err := s.store.LatestEURRates()
	if err != nil {
		return moneyInputs{}, err
	}
	reconciled, err := s.store.PaymentsReconciledAt()
	if err != nil {
		return moneyInputs{}, err
	}
	in := moneyInputs{Now: now, Rates: rates, Reconciled: reconciled, Unknown: arr.Unknown}
	for _, f := range facts {
		if !factsRequired(f, s.store.planExemptID) {
			continue
		}
		if f.FactsReadAt.IsZero() || now.Sub(f.FactsReadAt) >= billingFactsMaxAge {
			in.StaleFacts++
		}
	}
	return in, nil
}
