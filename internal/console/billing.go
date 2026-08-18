// billing.go: the member-facing surface of Carloku Stripe billing (spec
// 2026-08-18) — the settings page's Billing section and the two doors that
// leave the console for Stripe (Checkout, the billing portal). Both doors
// share the mandated gate order: unconfigured (before anything — nil stripe
// must be indistinguishable from an unknown route) → method → owner
// (byte-identical 404) → CSRF → requireFreshAuth LAST. The secret key never
// reaches a log line or a rendered page; stripeClient.do already keeps it
// out of every error string (stripe.go).
package console

import (
	"crypto/subtle"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
)

// billingView is the settings page's owner-only Billing section. It is
// built from local state only — rendering never calls Stripe (spec:
// "no non-billing page ever waits on Stripe", and this page only waits
// on it inside its POST doors).
type billingView struct {
	TierWord    string // "Free pool", "Try", "Hosted", "Fleet", "Dedicated"
	Apps        int    // len(AppsIn), the count quantity true-up uses
	Monthly     string // "$3" for hosted (max(1,apps)×1), "$0" otherwise
	CanUpgrade  bool   // tier ∈ {"", "pool", "try"}
	HasCustomer bool   // stripe_customer_id != "" → Manage billing button
}

// billingTierWord renders an account tier (store.go's validAccountTiers) as
// the Billing section's plan name — its own vocabulary, distinct from the
// economics dashboard's tierWord template func ("unassigned" vs a chip
// label): this is member-facing copy, not an operator's data chip.
func billingTierWord(tier string) string {
	switch tier {
	case "", "pool":
		return "Free pool"
	case "try":
		return "Try"
	case "hosted":
		return "Hosted"
	case "fleet":
		return "Fleet"
	case "dedicated":
		return "Dedicated"
	default:
		return tier
	}
}

// billingInfo builds the settings page's Billing section from local state
// only: the account's tier, its app count, and its cached Stripe customer
// id. Never calls Stripe — see billingView's doc comment.
func (s *Server) billingInfo(acct *Account) (*billingView, error) {
	tiers, err := s.store.AccountTiers()
	if err != nil {
		return nil, err
	}
	apps, err := s.store.AppsIn(acct.ID)
	if err != nil {
		return nil, err
	}
	custID, _, err := s.store.AccountStripeIDs(acct.ID)
	if err != nil {
		return nil, err
	}
	tier := tiers[acct.Sqid]
	monthly := "$0"
	if tier == "hosted" {
		monthly = fmt.Sprintf("$%d", max(1, len(apps)))
	}
	canUpgrade := false
	switch tier {
	case "", "pool", "try":
		canUpgrade = true
	}
	return &billingView{
		TierWord:    billingTierWord(tier),
		Apps:        len(apps),
		Monthly:     monthly,
		CanUpgrade:  canUpgrade,
		HasCustomer: custID != "",
	}, nil
}

// handleBillingUpgrade starts a Stripe Checkout session for the account:
// one subscription line at the hosted price, quantity = max(1, app count) —
// the same true-up quantity the resync pass (Task 5) keeps current
// afterwards. Refuses when the account's tier already covers its apps
// (hosted/fleet/dedicated) rather than sending it through Checkout for
// nothing.
func (s *Server) handleBillingUpgrade(w http.ResponseWriter, r *http.Request) {
	if s.stripe == nil { // before anything: unconfigured is indistinguishable from unknown
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	addr, raw, acct, ok := s.owner(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	settings := "/a/" + url.PathEscape(acct.Sqid) + "/settings"
	back := func(kind, msg string) {
		if msg != "" {
			s.setFlash(w, kind, msg)
		}
		http.Redirect(w, r, settings, http.StatusSeeOther)
	}
	tiers, err := s.store.AccountTiers()
	if err != nil {
		back("err", "Could not read the account. Please try again.")
		return
	}
	switch tiers[acct.Sqid] {
	case "", "pool", "try": // upgradeable
	default:
		back("err", "This account's plan already covers its apps.")
		return
	}
	apps, err := s.store.AppsIn(acct.ID)
	if err != nil {
		back("err", "Could not read your apps. Please try again.")
		return
	}
	custID, _, err := s.store.AccountStripeIDs(acct.ID)
	if err != nil {
		back("err", "Could not read the account. Please try again.")
		return
	}
	p := checkoutParams{
		Price:      s.cfg.StripePriceHosted,
		Quantity:   strconv.Itoa(max(1, len(apps))),
		Sqid:       acct.Sqid,
		Customer:   custID,
		SuccessURL: s.cfg.Origin + settings + "?session_id={CHECKOUT_SESSION_ID}",
		CancelURL:  s.cfg.Origin + settings,
	}
	if custID == "" {
		p.CustomerEmail = addr
	}
	dest, err := s.stripe.CreateCheckoutSession(r.Context(), p)
	if err != nil {
		log.Printf("console: billing upgrade %s: %v", acct.Sqid, err)
		back("err", "Stripe is unreachable right now. Please try again shortly.")
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

// handleBillingPortal opens Stripe's hosted billing portal for the
// account's existing customer — invoices, payment method, cancellation.
// Same gate shape as handleBillingUpgrade; refuses when the account has no
// cached customer id yet (nothing to manage before a first Checkout).
func (s *Server) handleBillingPortal(w http.ResponseWriter, r *http.Request) {
	if s.stripe == nil { // before anything: unconfigured is indistinguishable from unknown
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	addr, raw, acct, ok := s.owner(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	settings := "/a/" + url.PathEscape(acct.Sqid) + "/settings"
	back := func(kind, msg string) {
		if msg != "" {
			s.setFlash(w, kind, msg)
		}
		http.Redirect(w, r, settings, http.StatusSeeOther)
	}
	custID, _, err := s.store.AccountStripeIDs(acct.ID)
	if err != nil {
		back("err", "Could not read the account. Please try again.")
		return
	}
	if custID == "" {
		back("err", "No billing on file for this account yet.")
		return
	}
	dest, err := s.stripe.CreatePortalSession(r.Context(), custID, s.cfg.Origin+settings)
	if err != nil {
		log.Printf("console: billing portal %s: %v", acct.Sqid, err)
		back("err", "Stripe is unreachable right now. Please try again shortly.")
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

// billingSyncReturn is the instant half of the no-webhook design: the
// member just came back from Checkout, so ask Stripe about that one
// session and converge. It converges ONCE per session and then refuses —
// the liveness and identity guards below — rather than re-writing state on
// every replay. Every failure and every refusal is a log line and a no-op:
// the resync pass, not this path, is the authority on what the account
// should be.
func (s *Server) billingSyncReturn(w http.ResponseWriter, r *http.Request, acct *Account, sessionID string) {
	sess, err := s.stripe.GetCheckoutSession(r.Context(), sessionID)
	if err != nil {
		log.Printf("console: billing return %s: %v", acct.Sqid, err)
		return
	}
	if sess.ClientReferenceID != acct.Sqid || sess.Status != "complete" || sess.Subscription == "" {
		return
	}
	// Liveness guard, the load-bearing one: a Checkout session stays
	// "complete" in Stripe forever, so the session's own status proves only
	// that money once changed hands. Acting requires the subscription it
	// created to be LIVE right now (stripeLive: active/trialing/past_due).
	// Without this, an owner holding two historical success_urls could
	// alternate them — each one's subscription id differs from the other's,
	// so the identity guard below never fires — and re-promote themselves
	// indefinitely between resync demotions. Refusing here also stops the
	// "Welcome to Hosted" flash on a dead-session replay.
	if !stripeLive(sess.SubscriptionStatus) {
		log.Printf("console: billing return %s: session %s subscription %s is %q, not live — ignored",
			acct.Sqid, sess.ID, sess.Subscription, sess.SubscriptionStatus)
		return
	}
	// Replay guard: a bookmarked or history-replayed success_url for a still
	// live subscription can return long after the fact. The first return for
	// a session finds "" (or another id) stored -> proceeds; any replay of
	// the same session finds its own subscription id already stored -> no-op
	// (no re-store, no re-promote, no flash); a genuine re-subscribe arrives
	// with a NEW session/subscription id and proceeds normally. The resync
	// pass stays authoritative for whatever happened to the account since.
	_, storedSub, err := s.store.AccountStripeIDs(acct.ID)
	if err != nil {
		log.Printf("console: billing return %s: read ids: %v", acct.Sqid, err)
		return
	}
	if storedSub == sess.Subscription {
		log.Printf("console: billing return %s: session %s already applied — ignored", acct.Sqid, sess.ID)
		return
	}
	if err := s.store.SetAccountStripeIDs(acct.ID, sess.Customer, sess.Subscription); err != nil {
		log.Printf("console: billing return %s: store ids: %v", acct.Sqid, err)
		return
	}
	tiers, err := s.store.AccountTiers()
	if err != nil {
		log.Printf("console: billing return %s: tiers: %v", acct.Sqid, err)
		return
	}
	if err := s.promoteHosted(acct.ID, acct.Sqid, tiers); err != nil {
		log.Printf("console: billing return %s: promote: %v", acct.Sqid, err)
		return
	}
	s.setFlash(w, "ok", "Welcome to Hosted — this account's apps are now on the paid plan.")
}

// promoteHosted applies the one promotion rule both the return path and
// the resync pass share: hosted is only ever set over ""/pool/try. A
// hand-set fleet or dedicated tier out-ranks a subscription and is never
// overwritten here (the resync pass logs that mismatch).
func (s *Server) promoteHosted(acctID int64, sqid string, tiers map[string]string) error {
	switch tiers[sqid] {
	case "", "pool", "try":
		return s.store.SetAccountTier(acctID, "hosted")
	}
	return nil
}
