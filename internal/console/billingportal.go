package console

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net/http"
)

// The locked portal (plans 6b, Task 12): an owner's way to the provider's
// hosted page for cards and invoices. The portal configuration is fixed on
// the provider's side to payment methods and invoices (no plan or quantity
// changes), so opening it changes nothing here: the handler takes no billing
// hold and writes nothing locally.

// newPortalNonce is a fresh nonce for one portal request's idempotency key,
// so two opens never share a key.
func newPortalNonce() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// handleBillingPortal is POST /a/{sqid}/billing/portal. Billing off answers
// 404, a member the owner gate's 404, no CSRF 403. A billing system that is
// not ready, an account with no provider customer, and a provider failure
// each go back to the billing page with a flash. Otherwise a fresh sign-in
// proof is required (the step-up redirect when stale) and the owner is sent
// to the provider's page, which returns to the billing page.
func (s *Server) handleBillingPortal(w http.ResponseWriter, r *http.Request) {
	if s.billing == nil {
		http.NotFound(w, r)
		return
	}
	addr, raw, acct, ok := s.owner(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.billingCSRFRefused(w, r)
		return
	}
	back := billingPagePath(acct.Sqid)
	if !s.billing.ready.Load() {
		s.setFlash(w, "err", billingCopy["portal.failed"])
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		log.Printf("console: billing portal %s: %v", acct.Sqid, err)
		s.setFlash(w, "err", billingCopy["portal.failed"])
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if b == nil || b.Customer == "" {
		s.setFlash(w, "err", billingCopy["portal.none"])
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	to, err := s.billing.cfg.Provider.PortalURL(r.Context(), b.Customer, s.cfg.Origin+back,
		"portal:"+b.Customer+":"+newPortalNonce())
	if err != nil {
		log.Printf("console: billing portal %s: %v", acct.Sqid, err)
		s.setFlash(w, "err", billingCopy["portal.failed"])
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}
