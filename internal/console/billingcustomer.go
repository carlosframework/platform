package console

import (
	"context"
	"errors"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// Payment customers use the subscription customer's lock, journal and keys.
// Adding a card alone leaves currency unset; the first purchase fixes it.
func (s *Server) paymentCustomerLocked(h billingHold, ctx context.Context, acct *Account, country, postal string, fixCurrency bool) (*billingAccount, error) {
	now := time.Now()
	if err := s.requireBillingReady(); err != nil {
		return nil, err
	}
	if retiring, err := s.store.BillingRetiring(acct.ID, now); err != nil {
		return nil, err
	} else if retiring {
		return nil, errBillingRetiring
	}
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return nil, err
	}
	if b == nil {
		b = &billingAccount{AccountID: acct.ID, PaidPacks: map[string]int{}, Annual: -1}
	}
	currency := b.Currency
	if fixCurrency && currency == "" {
		currency, err = s.billing.cfg.Book.ChooseCurrency("", country)
		if err != nil {
			return nil, err
		}
		prior, err := s.store.CheckoutIntent(acct.ID)
		if err != nil {
			return nil, err
		}
		if prior != nil && (!intentTerminal(prior) || prior.State == intentCompleted) && prior.Currency != currency {
			return nil, errCheckoutUncertain
		}
	}
	details := billing.CustomerDetails{Country: country, PostalCode: postal}
	members, err := s.store.Members(acct.ID)
	if err != nil {
		return nil, err
	}
	for _, member := range members {
		if member.Role == RoleOwner {
			details.Email = member.Name
			break
		}
	}
	if details.Email == "" {
		return nil, errors.New("billing: account has no owner")
	}
	if _, err := s.ensureCustomerLocked(h, ctx, acct, now, customerSetup{Details: details, Currency: currency}); err != nil {
		return nil, err
	}
	return s.store.BillingAccount(acct.ID)
}
