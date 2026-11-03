package console

import (
	"context"
	"crypto/subtle"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

func (s *Server) handleBillingCard(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.billingOwner(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.billingCSRFRefused(w, r)
		return
	}
	back := billingPagePath(acct.Sqid)
	if !s.domainBuyReady() || s.checkCustomDomains(acct) != nil {
		s.setFlash(w, "err", billingCopy["card.failed"])
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	h, release, err := s.holdBilling(acct)
	if err != nil {
		s.holdRefused(w, r, acct, err)
		return
	}
	ctx, cancel := context.WithTimeout(s.billingClock(r.Context()), 30*time.Second)
	defer cancel()
	to, err := s.cardSetupLocked(h, ctx, acct)
	release()
	if err != nil {
		log.Printf("console: billing card %s: %v", acct.Sqid, err)
		s.setFlash(w, "err", billingCopy["card.failed"])
		to = back
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *Server) cardSetupLocked(h billingHold, ctx context.Context, acct *Account) (string, error) {
	b, err := s.paymentCustomerLocked(h, ctx, acct, "", "", false)
	if err != nil {
		return "", err
	}
	stamp, err := s.providerNow(ctx)
	if err != nil {
		return "", errNoProviderTimeRefusal
	}
	back := s.cfg.Origin + billingPagePath(acct.Sqid)
	// Like a portal open, each attempt gets a fresh session. It cannot charge
	// money or change a subscription, and an unknown response is never replayed.
	req, err := s.billing.cfg.Provider.PrepareSetupCheckout(billing.SetupCheckoutRequest{AccountSqid: acct.Sqid, Customer: b.Customer, SuccessURL: back, CancelURL: back, Key: "card:" + b.Customer + ":" + newPortalNonce()})
	if err != nil {
		return "", err
	}
	now, err := s.providerNow(ctx)
	if err != nil {
		return "", errNoProviderTimeRefusal
	}
	if ok, _ := recoveryEligible(resendState{State: opSending, FirstSent: stamp, ContextCurrent: ctx.Err() == nil}, now); !ok {
		return "", errCheckoutFailed
	}
	result, err := s.sendPreparedLocked(h, ctx, req)
	if err != nil {
		return "", err
	}
	if result.Checkout == nil || result.Checkout.ID == "" || result.Checkout.URL == "" || result.Checkout.Customer != b.Customer {
		return "", billing.ErrIndeterminate
	}
	return result.Checkout.URL, nil
}
