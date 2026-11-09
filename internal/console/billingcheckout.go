package console

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// Checkout (plans 6b, Task 9): start, continue, start over and return.
//
// Every write to the provider here is a prepared request persisted before
// its first send and resent only verbatim under its key, as operations are
// (Invariant 1): the customer create on the billing row (customer:<sqid>:<n>),
// the Checkout create on the intent (checkout:<intent id>) and its expiry
// (expire:<intent id>). Each has one sender, gated by recoveryEligible, and
// the stamps and windows are provider time (Invariant 9).
//
//   - The customer create has no id to read, so its same-key resend is its
//     own check. A cached 5xx or a closed window retires the attempt, and the
//     next attempt has a new key (Risks R3: an orphan customer is harmless).
//   - The Checkout create is checked by the customer's exhaustive session
//     list since the intent's stamp, looking for the intent id. A create that
//     ends indeterminate, or whose window closes, is abandoned when that list
//     does not hold it (Invariant 1's stated exception; Risks R2).
//   - The expiry is checked by a read of the session, which decides: expired,
//     or complete (then the subscription is synced and the intent completed).
//
// Observation (observeIntentLocked, the pass, the webhook, the return) only
// reads the provider and records what the reads show.

const (
	// checkoutLifetime is how long a Checkout session stays payable:
	// expires_at is provider time plus this.
	checkoutLifetime = time.Hour
	// continueMargin: Continue sends the buyer to a session only while it has
	// more than this left, in provider time.
	continueMargin = 5 * time.Minute
	// customerAttemptsPerRequest bounds the fresh customer attempts one
	// request starts: a retired attempt gets one more, then the request is
	// refused.
	customerAttemptsPerRequest = 2
)

// The Checkout refusals, each a billingCopy key.
var (
	errCheckoutAlready   = billingRefusal{Key: "checkout.already"}
	errCheckoutFailed    = billingRefusal{Key: "checkout.failed"}
	errCheckoutUncertain = billingRefusal{Key: "checkout.uncertain"}
	errBillingRetiring   = billingRefusal{Key: "billing.retiring"}
	errCheckoutOperator  = billingRefusal{Key: "notice.operator_plan"}
	errCheckoutProblem   = billingRefusal{Key: "notice.problem"}
	errCurrencyUnshown   = billingRefusal{Key: "currency.refused_unshown"}
)

// currencyFixedRefusal refuses a currency other than the account's own
// (Call 3), naming it.
type currencyFixedRefusal struct{ Currency string }

func (r currencyFixedRefusal) Error() string {
	return "billing: refused: currency is fixed at " + r.Currency
}

// checkoutAsk is what the buy form (or Start over) asks for.
type checkoutAsk struct {
	Plan, Currency string
	Packs          map[string]int
	StartOver      bool
}

func billingPagePath(sqid string) string { return "/a/" + url.PathEscape(sqid) + "/billing" }

// newIntentID is a fresh Checkout intent id.
func newIntentID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return "ci_" + hex.EncodeToString(b[:])
}

// checkoutRefusalText is the flash text for an error a Checkout door
// returns: a refusal's copy, else checkout.failed (logged by the caller).
func checkoutRefusalText(err error) string {
	var fixed currencyFixedRefusal
	if errors.As(err, &fixed) {
		return fmt.Sprintf(billingCopy["currency.fixed"], fixed.Currency)
	}
	var ref billingRefusal
	if errors.As(err, &ref) && ref != errNoProviderTimeRefusal {
		if text, ok := billingCopy[ref.Key]; ok {
			return text
		}
	}
	return billingCopy["checkout.failed"]
}

// parseCheckoutForm reads the buy form: a paid catalog plan, an explicit
// currency the book sells exactly as written (empty is none), and pack
// quantities the plan offers within their bounds. A refusal is its flash
// text.
func (s *Server) parseCheckoutForm(r *http.Request) (checkoutAsk, string) {
	cat, book := s.cfg.PlanCatalog, s.billing.cfg.Book
	ask := checkoutAsk{Plan: r.PostFormValue("plan"), Packs: map[string]int{}, StartOver: r.PostFormValue("start_over") == "1"}
	plan, ok := cat.Plans[ask.Plan]
	if !ok || !plan.Paid {
		return ask, billingCopy["checkout.failed"]
	}
	if raw := r.PostFormValue("currency"); raw != "" {
		code, refused, shown := currencyQuery(raw, book)
		switch {
		case refused && shown != "":
			return ask, fmt.Sprintf(billingCopy["currency.refused"], shown)
		case refused:
			return ask, billingCopy["currency.refused_unshown"]
		}
		ask.Currency = code
	}
	for name, pk := range cat.Packs {
		raw := r.PostFormValue("pack_" + name)
		if raw == "" {
			continue
		}
		q, err := strconv.Atoi(raw)
		if err != nil || q < 0 || q > pk.MaxQuantity || (q > 0 && !slices.Contains(plan.Packs, name)) {
			return ask, billingCopy["checkout.failed"]
		}
		if q > 0 {
			ask.Packs[name] = q
		}
	}
	return ask, ""
}

// handleBillingCheckout is POST /a/{sqid}/billing/checkout: an owner buys a
// plan through a Checkout session, or Starts over. Billing off answers 404,
// a member the owner gate's 404, no CSRF 403. Success is a redirect to the
// payment page; anything else goes back to the billing page with a flash.
func (s *Server) handleBillingCheckout(w http.ResponseWriter, r *http.Request) {
	_, raw, acct, ok := s.billingOwner(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	back := billingPagePath(acct.Sqid)
	if !s.billing.ready.Load() {
		s.setFlash(w, "err", billingCopy["checkout.failed"])
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	ask, refused := s.parseCheckoutForm(r)
	if refused != "" {
		s.setFlash(w, "err", refused)
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	ctx := s.billingClock(r.Context())
	now := time.Now()
	h, release, err := s.holdBilling(acct)
	if err != nil {
		s.holdRefused(w, r, acct, err)
		return
	}
	to, err := s.checkoutLocked(h, ctx, acct, ask, now)
	release()
	if err != nil {
		var ref billingRefusal
		var fixed currencyFixedRefusal
		if !errors.As(err, &ref) && !errors.As(err, &fixed) {
			log.Printf("console: billing checkout %s: %v", acct.Sqid, err)
		}
		s.setFlash(w, "err", checkoutRefusalText(err))
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// checkoutLocked is the Checkout POST under the account's billing hold. It
// answers the payment page to send the buyer to, or a refusal.
func (s *Server) checkoutLocked(h billingHold, ctx context.Context, acct *Account, ask checkoutAsk, now time.Time) (string, error) {
	cfg := s.billing.cfg
	// Refusals that need no provider request.
	if retiring, err := s.store.BillingRetiring(acct.ID, now); err != nil {
		return "", err
	} else if retiring {
		return "", errBillingRetiring
	}
	row, err := s.store.AccountPlan(acct.ID)
	if err != nil {
		return "", err
	}
	if row != nil && (row.Source == PlanSourceOperator || row.Source == PlanSourceSponsored) {
		return "", errCheckoutOperator
	}
	if problems, err := s.store.OpenBillingProblemReasons(acct.ID); err != nil {
		return "", err
	} else if len(problems) > 0 {
		return "", errCheckoutProblem
	}
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return "", err
	}
	if b != nil && b.Currency != "" {
		// Call 3: an account's currency is fixed after its first purchase.
		if ask.Currency == "" {
			ask.Currency = b.Currency
		}
		if ask.Currency != b.Currency {
			return "", currencyFixedRefusal{Currency: b.Currency}
		}
	}
	if ask.Currency == "" {
		return "", errCurrencyUnshown
	}
	if _, err := s.houseCoupon(acct); err != nil {
		return "", err
	}
	want := checkoutIntent{AccountID: acct.ID, Book: cfg.Book.Version, Plan: ask.Plan, Currency: ask.Currency, Packs: ask.Packs}
	if want.Seats, err = s.checkoutSeats(acct, ask.Plan); err != nil {
		return "", err
	}
	if _, err := s.checkoutItems(&want); err != nil {
		return "", err
	}

	// The recorded subscription, then every subscription of the customer
	// (Invariant 6: judged from an exhaustive list, never from an intent).
	b, sub, err := s.refreshLocked(h, ctx, acct, now)
	if err != nil {
		return "", err
	}
	if sub != nil && sub.Live {
		return "", errCheckoutAlready
	}
	if b != nil && b.Subscription != "" && sub == nil {
		return "", errCheckoutFailed // the provider has no such subscription: a problem is open
	}
	if b != nil && b.Customer != "" {
		ids, err := cfg.Provider.LiveSubscriptions(ctx, b.Customer)
		if err != nil {
			log.Printf("console: billing checkout %s: listing subscriptions: %v", acct.Sqid, err)
			return "", errCheckoutFailed
		}
		for _, id := range ids {
			if err := s.syncSubscriptionLocked(h, ctx, acct, id, now); err != nil {
				log.Printf("console: billing checkout %s: syncing %s: %v", acct.Sqid, id, err)
			}
		}
		if len(ids) > 0 {
			return "", errCheckoutAlready
		}
	}

	// A prior intent that is not history yet.
	prior, err := s.store.CheckoutIntent(acct.ID)
	if err != nil {
		return "", err
	}
	if prior != nil && !intentTerminal(prior) {
		if prior.State == intentCreating {
			err = s.finishCreateLocked(h, ctx, acct, prior, now)
		} else {
			err = s.observeIntentLocked(h, ctx, acct, prior, now)
		}
		if err != nil {
			return "", err
		}
		switch prior.State {
		case intentCompleted:
			return "", errCheckoutAlready
		case intentCreating:
			return "", errCheckoutUncertain
		case intentOpen:
			if !ask.StartOver && sameCheckout(prior, &want) {
				pnow, err := s.providerNow(ctx)
				if err != nil {
					return "", errCheckoutFailed
				}
				if prior.URL != "" && prior.ExpiresAt.After(pnow.Add(continueMargin)) {
					return prior.URL, nil
				}
			}
			if err := s.replaceIntentLocked(h, ctx, acct, prior, now); err != nil {
				return "", err
			}
			switch {
			case prior.State == intentCompleted:
				return "", errCheckoutAlready
			case !intentTerminal(prior):
				return "", errCheckoutUncertain
			}
		}
	}

	// The customer, then the new intent and its create.
	if _, err := s.ensureCustomerLocked(h, ctx, acct, now); err != nil {
		return "", err
	}
	want.ID = newIntentID()
	if err := s.createSessionLocked(h, ctx, acct, &want, now); err != nil {
		return "", err
	}
	switch want.State {
	case intentOpen:
		if want.URL != "" {
			return want.URL, nil
		}
		return "", errCheckoutFailed
	case intentCompleted:
		return "", errCheckoutAlready
	case intentCreating:
		return "", errCheckoutUncertain
	}
	return "", errCheckoutFailed
}

// sameCheckout is two intents asking for the same purchase.
func sameCheckout(a, b *checkoutIntent) bool {
	held := func(p map[string]int) map[string]int {
		out := map[string]int{}
		for k, v := range p {
			if v > 0 {
				out[k] = v
			}
		}
		return out
	}
	return a.Book == b.Book && a.Plan == b.Plan && a.Currency == b.Currency && a.Seats == b.Seats && maps.Equal(held(a.Packs), held(b.Packs))
}

// houseCoupon is the coupon id a house account's Checkout carries, read
// from the configuration now, "" for an account that is not a house one.
// A house account with no coupon configured is refused before anything is
// prepared or sent.
func (s *Server) houseCoupon(acct *Account) (string, error) {
	house, err := s.store.BillingHouse(acct.ID)
	if err != nil || !house {
		return "", err
	}
	coupon := s.billing.cfg.HouseCoupon
	if coupon == "" {
		log.Printf("console: billing checkout %s: %v", acct.Sqid, billing.ErrNoHouseCoupon)
		return "", errCheckoutFailed
	}
	return coupon, nil
}

// checkoutSeats is a team plan's billed seats for the account's members now
// (at least the plan's minimum), 0 off team plans.
func (s *Server) checkoutSeats(acct *Account, plan string) (int, error) {
	p := s.cfg.PlanCatalog.Plans[plan]
	if p.Team == nil {
		return 0, nil
	}
	members, err := s.store.MemberCount(acct.ID)
	if err != nil {
		return 0, err
	}
	return p.Team.Billed(members), nil
}

// checkoutItems resolves an intent's purchase into provider prices: the
// plan at 1, or at its seats on a team plan, then each held pack by name.
// Anything the book or the price map does not price is refused.
func (s *Server) checkoutItems(ci *checkoutIntent) ([]billing.CheckoutItem, error) {
	cfg, cat := s.billing.cfg, s.cfg.PlanCatalog
	plan, ok := cat.Plans[ci.Plan]
	if !ok || !plan.Paid {
		return nil, errCheckoutFailed
	}
	if _, ok := cfg.Book.PlanPrice(ci.Plan, ci.Currency); !ok {
		return nil, errCheckoutFailed
	}
	id, ok := cfg.Prices.ID(billing.PriceRef{Book: ci.Book, Kind: billing.KindPlan, Name: ci.Plan, Currency: ci.Currency})
	if !ok {
		return nil, errCheckoutFailed
	}
	qty := int64(1)
	if plan.Team != nil {
		if ci.Seats < plan.Team.MinMembers {
			return nil, errCheckoutFailed
		}
		qty = int64(ci.Seats)
	}
	items := []billing.CheckoutItem{{PriceID: id, Quantity: qty}}
	for _, name := range heldPacks(ci.Packs) {
		if _, ok := cfg.Book.PackPrice(name, ci.Currency); !ok || !slices.Contains(plan.Packs, name) {
			return nil, errCheckoutFailed
		}
		id, ok := cfg.Prices.ID(billing.PriceRef{Book: ci.Book, Kind: billing.KindPack, Name: name, Currency: ci.Currency})
		if !ok {
			return nil, errCheckoutFailed
		}
		items = append(items, billing.CheckoutItem{PriceID: id, Quantity: int64(ci.Packs[name])})
	}
	return items, nil
}

// ---- the customer -------------------------------------------------------------

// customerOutcome is what one customer-create attempt came to.
type customerOutcome int

const (
	customerUnknown customerOutcome = iota // no definite answer yet: the attempt stays, to be resent inside its window
	customerBound                          // a definite answer, bound to the account
	customerRetired                        // a cached 5xx or a closed window: the attempt is over, a new one may start
	customerRefused                        // a definite refusal: the attempt is over and the request refused
)

func customerKey(sqid string, attempt int) string {
	return fmt.Sprintf("customer:%s:%d", sqid, attempt)
}

type customerSetup struct {
	Details  billing.CustomerDetails
	Currency string
}

// ensureCustomerLocked is the account's provider customer, created if
// needed. An attempt already stored and not bound is finished first, by
// resending its bytes while recoveryEligible; one that is over is replaced by
// a new attempt with a new key. A new attempt is prepared and stored, with
// its provider-time stamp, before its first send; with no provider time
// nothing is stored or sent. Only a definite answer is bound.
func (s *Server) ensureCustomerLocked(h billingHold, ctx context.Context, acct *Account, now time.Time, setup ...customerSetup) (string, error) {
	var currency string
	var details []billing.CustomerDetails
	if len(setup) > 0 {
		currency = setup[0].Currency
		details = []billing.CustomerDetails{setup[0].Details}
	}
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return "", err
	}
	if b == nil {
		b = &billingAccount{AccountID: acct.ID, PaidPacks: map[string]int{}, Annual: -1}
	}
	if b.Customer != "" {
		if currency != "" {
			if err := s.store.SetBillingCustomer(acct.ID, b.Customer, now, currency); err != nil {
				return "", err
			}
		}
		return b.Customer, nil
	}
	started := 0
	for {
		recovering := b.CustomerPrepared != nil
		if !recovering {
			if started == customerAttemptsPerRequest {
				return "", errCheckoutFailed
			}
			started++
			if err := s.startCustomerLocked(h, ctx, acct, b, details...); err != nil {
				return "", err
			}
		}
		out, err := s.sendCustomerLocked(h, ctx, acct, b, recovering, handlerRetries, now, currency)
		if err != nil {
			return "", err
		}
		switch out {
		case customerBound:
			return b.Customer, nil
		case customerUnknown:
			return "", errCheckoutUncertain
		case customerRefused:
			return "", errCheckoutFailed
		}
	}
}

// startCustomerLocked prepares the next customer attempt and stores it on
// the billing row with its provider-time stamp, before anything is sent.
func (s *Server) startCustomerLocked(h billingHold, ctx context.Context, acct *Account, b *billingAccount, details ...billing.CustomerDetails) error {
	_ = h
	if err := s.requireBillingReady(); err != nil {
		return err
	}
	pnow, err := s.providerNow(ctx)
	if err != nil {
		return errNoProviderTimeRefusal
	}
	attempt := b.CustomerAttempt + 1
	p, err := s.billing.cfg.Provider.PrepareCustomer(acct.Sqid, customerKey(acct.Sqid, attempt), details...)
	if err != nil {
		return err
	}
	next := *b
	next.CustomerAttempt, next.CustomerPrepared, next.CustomerFirstSentAt = attempt, &p, pnow.Truncate(time.Second)
	if err := s.store.PutBillingState(next); err != nil {
		return err
	}
	*b = next
	return nil
}

// customerResendState is the stored attempt's resend state: delivery
// unknown, its window the key lifetime from its first send.
func customerResendState(b *billingAccount) resendState {
	return resendState{State: opUnresolved, FirstSent: b.CustomerFirstSentAt, ContextCurrent: true}
}

// sendCustomerLocked sends the stored customer create: first, when this
// request just stored it; otherwise as a recovery, gated first and sent at
// most once whatever retries says (budget F). An unknown delivery (no
// response, 409, 429) on a first send is resent up to retries times, each after
// the backoff and only while recoveryEligible; there is no read to make, so
// the resend is the check, and provider time comes from the request's
// recorder or one probe.
func (s *Server) sendCustomerLocked(h billingHold, ctx context.Context, acct *Account, b *billingAccount, recovering bool, retries int, now time.Time, currency ...string) (customerOutcome, error) {
	if recovering {
		retries = 0 // a recovery is F: at most one resend, whoever calls
	}
	for attempt := 0; ; attempt++ {
		if recovering || attempt > 0 {
			if attempt > 0 {
				s.waitBackoff(ctx, handlerBackoff(attempt))
			}
			pnow, err := s.providerNow(ctx)
			if err != nil {
				log.Printf("console: billing: account %s: customer create: no provider time; not resent", acct.Sqid)
				return customerUnknown, nil
			}
			if ok, reason := recoveryEligible(customerResendState(b), pnow); !ok {
				log.Printf("console: billing: account %s: customer create %s not resent (%s)", acct.Sqid, b.CustomerPrepared.Key, reason)
				if permanentlyIneligible(reason) {
					return s.retireCustomerLocked(h, b, customerRetired)
				}
				return customerUnknown, nil
			}
		}
		res, err := s.sendPreparedLocked(h, ctx, *b.CustomerPrepared)
		if !retryableSend(err) || attempt == retries {
			return s.recordCustomerLocked(h, acct, b, res, err, now, currency...)
		}
	}
}

// recordCustomerLocked records a customer create's answer: a definite one is
// bound; a refusal or a cached 5xx retires the attempt; an unknown delivery or
// a reused key leaves it to be resent. An error outside every class (a crash)
// is returned at once with nothing recorded.
func (s *Server) recordCustomerLocked(h billingHold, acct *Account, b *billingAccount, res billing.Result, err error, now time.Time, currency ...string) (customerOutcome, error) {
	switch {
	case err == nil && res.Customer != "":
		if err := s.store.SetBillingCustomer(acct.ID, res.Customer, now, currency...); err != nil {
			return customerUnknown, err
		}
		b.Customer = res.Customer
		return customerBound, nil
	case err == nil:
		log.Printf("console: billing: account %s: customer create answered with no customer; left unresolved", acct.Sqid)
		return customerUnknown, nil
	case errors.Is(err, billing.ErrRefused), errors.Is(err, billing.ErrPaymentFailed):
		log.Printf("console: billing: account %s: customer create refused: %v", acct.Sqid, err)
		return s.retireCustomerLocked(h, b, customerRefused)
	case errors.Is(err, billing.ErrIndeterminate):
		log.Printf("console: billing: account %s: customer create %s indeterminate; a new attempt replaces it", acct.Sqid, b.CustomerPrepared.Key)
		return s.retireCustomerLocked(h, b, customerRetired)
	case errors.Is(err, billing.ErrIdempotencyMismatch):
		log.Printf("console: billing: account %s: customer create: %v (a programming error; left unresolved)", acct.Sqid, err)
		return customerUnknown, nil
	case retryableSend(err):
		return customerUnknown, nil
	}
	return customerUnknown, err
}

// retireCustomerLocked ends the stored attempt without a customer: the next
// attempt prepares a new key. The provider may hold an orphan customer from
// it, which is never bound (Risks R3).
func (s *Server) retireCustomerLocked(h billingHold, b *billingAccount, out customerOutcome) (customerOutcome, error) {
	_ = h
	next := *b
	next.CustomerPrepared, next.CustomerFirstSentAt = nil, time.Time{}
	if err := s.store.PutBillingState(next); err != nil {
		return customerUnknown, err
	}
	*b = next
	return out, nil
}

// ---- the Checkout create ------------------------------------------------------

// intentResendState is a create's resend state: delivery unknown, its window
// the key lifetime from its first send, cut off at the session's expiry. A
// create that got a cached 5xx is indeterminate (CreateIndeterminate), which
// recoveryEligible never resends (Invariant 8).
func intentResendState(ci *checkoutIntent) resendState {
	return resendState{State: opUnresolved, Indeterminate: ci.CreateIndeterminate, FirstSent: ci.FirstSentAt,
		ResendUntil: ci.ExpiresAt, ContextCurrent: true}
}

// gateProviderNow is the provider time a resend gate needs: none for an
// indeterminate request, whose answer the gate gives without it (so no
// probe is spent); otherwise providerNow.
func (s *Server) gateProviderNow(ctx context.Context, indeterminate bool) (time.Time, error) {
	if indeterminate {
		return time.Time{}, nil
	}
	return s.providerNow(ctx)
}

// createSessionLocked prepares the intent's Checkout create with every
// parameter resolved (the price ids, the house coupon as configured now,
// the URLs, and expires_at at provider time plus checkoutLifetime), puts the
// intent creating with that request and its first-send stamp, and sends it
// with the handler's retries. ci carries what it buys (ID, Book, Plan,
// Currency, Seats, Packs); on return its State says how it ended: open,
// abandoned, or still creating. With no provider time nothing is written
// or sent.
func (s *Server) createSessionLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, now time.Time) error {
	cfg := s.billing.cfg
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return err
	}
	if b == nil || b.Customer == "" {
		return fmt.Errorf("billing: account %s has no customer for a Checkout", acct.Sqid)
	}
	if err := s.requireBillingReady(); err != nil {
		return err // before the intent: nothing stored that cannot be sent
	}
	coupon, err := s.houseCoupon(acct)
	if err != nil {
		return err
	}
	items, err := s.checkoutItems(ci)
	if err != nil {
		return err
	}
	pnow, err := s.providerNow(ctx)
	if err != nil {
		return errNoProviderTimeRefusal
	}
	stamp := pnow.Truncate(time.Second)
	base := s.cfg.Origin + billingPagePath(acct.Sqid)
	p, err := cfg.Provider.PrepareCheckout(billing.CheckoutRequest{
		Customer: b.Customer, AccountSqid: acct.Sqid, IntentID: ci.ID, Book: ci.Book, Currency: ci.Currency, Items: items,
		SuccessURL: base + "/done?session={CHECKOUT_SESSION_ID}", CancelURL: base, Coupon: coupon,
		ExpiresAt: stamp.Add(checkoutLifetime), IdempotencyKey: "checkout:" + ci.ID,
	})
	if err != nil {
		return err
	}
	ci.AccountID, ci.Prepared, ci.State, ci.CreatedAt = acct.ID, p, intentCreating, now
	ci.FirstSentAt, ci.ExpiresAt = stamp, stamp.Add(checkoutLifetime)
	if err := s.store.PutCheckoutIntent(*ci); err != nil {
		return err
	}
	return s.sendCreateLocked(h, ctx, acct, ci, false, now)
}

// finishCreateLocked is a later request finishing a create left creating
// (no answer, or a crash after the send): the customer's session list is
// read for the intent id, and otherwise the same bytes are sent once more
// while recoveryEligible. A create whose window has closed and that the list
// does not hold is abandoned.
func (s *Server) finishCreateLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, now time.Time) error {
	if ci.State != intentCreating {
		return nil
	}
	return s.sendCreateLocked(h, ctx, acct, ci, true, now)
}

// sendCreateLocked is the one sender of a Checkout create. A first send goes
// at once; a recovery (and every in-handler retry, after the backoff) first
// reads the customer's sessions since the intent's stamp, which settles it
// when the intent id is there, then resends the same bytes only while
// recoveryEligible. A recovery sends at most once.
func (s *Server) sendCreateLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, recovering bool, now time.Time) error {
	retries := handlerRetries
	if recovering {
		retries = 0
	}
	for attempt := 0; ; attempt++ {
		if recovering || attempt > 0 {
			if attempt > 0 {
				s.waitBackoff(ctx, handlerBackoff(attempt))
			}
			found, err := s.findIntentSessionLocked(h, ctx, acct, ci, now)
			if err != nil || found != sessionMissing {
				return err // recorded, or the list could not be read: settled later
			}
			pnow, err := s.gateProviderNow(ctx, ci.CreateIndeterminate)
			if err != nil {
				log.Printf("console: billing: intent %s: no provider time; not resent", ci.ID)
				return nil
			}
			if ok, reason := recoveryEligible(intentResendState(ci), pnow); !ok {
				log.Printf("console: billing: intent %s: create not resent (%s)", ci.ID, reason)
				if permanentlyIneligible(reason) {
					// Not in the exhaustive list, and indeterminate or past its
					// window: a late session would be unusable (Invariant 1's
					// exception, Risks R2).
					return s.endIntentLocked(h, ci, intentAbandoned, now)
				}
				return nil
			}
		}
		res, err := s.sendPreparedLocked(h, ctx, ci.Prepared)
		if !retryableSend(err) || attempt == retries {
			return s.recordCreateLocked(h, ctx, acct, ci, res, err, now)
		}
	}
}

// recordCreateLocked records a create's answer: the session it made; a
// refusal abandons; a cached 5xx is decided by the customer's session list
// (found, recorded; not found, abandoned); an unknown delivery or a reused
// key stays creating. An error outside every class (a crash) is returned at
// once with the intent left creating.
func (s *Server) recordCreateLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, res billing.Result, err error, now time.Time) error {
	switch {
	case err == nil && res.Checkout != nil:
		return s.recordSessionLocked(h, ctx, acct, ci, *res.Checkout, now)
	case err == nil:
		log.Printf("console: billing: intent %s: the create answered with no session; left creating", ci.ID)
		return nil
	case errors.Is(err, billing.ErrRefused), errors.Is(err, billing.ErrPaymentFailed):
		log.Printf("console: billing: intent %s: create refused: %v", ci.ID, err)
		return s.endIntentLocked(h, ci, intentAbandoned, now)
	case errors.Is(err, billing.ErrIndeterminate):
		// Recorded before any observation, so a failed read cannot lose it:
		// from here only an observation moves the intent on.
		ci.CreateIndeterminate = true
		if err := s.store.PutCheckoutIntent(*ci); err != nil {
			return err
		}
		found, err := s.findIntentSessionLocked(h, ctx, acct, ci, now)
		if err != nil || found != sessionMissing {
			return err
		}
		return s.endIntentLocked(h, ci, intentAbandoned, now)
	case errors.Is(err, billing.ErrIdempotencyMismatch):
		log.Printf("console: billing: intent %s: %v (a programming error; left creating)", ci.ID, err)
		return nil
	case retryableSend(err):
		return nil
	}
	return err
}

// sessionSearch is what a look for an intent's session found.
type sessionSearch int

const (
	sessionUnread  sessionSearch = iota // the list could not be read
	sessionFound                        // the intent's session, now recorded
	sessionMissing                      // the exhaustive list does not hold it
)

// findIntentSessionLocked reads every session of the account's customer
// created at or after the intent's whole-second stamp (exhaustive) and
// records the one carrying the intent's id.
func (s *Server) findIntentSessionLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, now time.Time) (sessionSearch, error) {
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return sessionUnread, err
	}
	if b == nil || b.Customer == "" {
		log.Printf("console: billing: intent %s: the account has no customer to list", ci.ID)
		return sessionUnread, nil
	}
	list, err := s.billing.cfg.Provider.CustomerCheckouts(ctx, b.Customer, ci.FirstSentAt.Truncate(time.Second))
	if err != nil {
		log.Printf("console: billing: intent %s: listing sessions: %v", ci.ID, err)
		return sessionUnread, nil
	}
	for _, info := range list {
		if info.IntentID == ci.ID {
			return sessionFound, s.recordSessionLocked(h, ctx, acct, ci, info, now)
		}
	}
	return sessionMissing, nil
}

// recordSessionLocked records what a read (or an answer) shows of the
// intent's session: open, expired, or complete, which also syncs the
// subscription the session made.
func (s *Server) recordSessionLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, info billing.CheckoutInfo, now time.Time) error {
	if info.ID != "" {
		ci.Session = info.ID
	}
	if info.URL != "" {
		ci.URL = info.URL
	}
	switch info.State {
	case billing.CheckoutOpen:
		ci.State = intentOpen
	case billing.CheckoutComplete:
		ci.State, ci.ResolvedAt = intentCompleted, now
	case billing.CheckoutExpired:
		ci.State, ci.ResolvedAt = intentExpired, now
	default:
		log.Printf("console: billing: intent %s: session %s in an unknown state; nothing recorded", ci.ID, info.ID)
		return nil
	}
	if err := s.store.PutCheckoutIntent(*ci); err != nil {
		return err
	}
	if ci.State == intentCompleted && info.Subscription != "" {
		return s.syncSubscriptionLocked(h, ctx, acct, info.Subscription, now)
	}
	return nil
}

// endIntentLocked makes the intent terminal.
func (s *Server) endIntentLocked(h billingHold, ci *checkoutIntent, state string, now time.Time) error {
	_ = h
	ci.State, ci.ResolvedAt = state, now
	return s.store.PutCheckoutIntent(*ci)
}

// observeIntentLocked reads what the provider has for a non-terminal intent
// and records it: an open intent's session is read; a creating one is looked
// for in the customer's session list, and abandoned when it is not there and
// its window has closed by the read's provider time. It reads only: nothing
// is sent.
func (s *Server) observeIntentLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, now time.Time) error {
	switch ci.State {
	case intentOpen:
		info, err := s.billing.cfg.Provider.Checkout(ctx, ci.Session)
		if err != nil {
			return fmt.Errorf("billing: reading session %s of intent %s: %w", ci.Session, ci.ID, err)
		}
		return s.recordSessionLocked(h, ctx, acct, ci, info, now)
	case intentCreating:
		found, err := s.findIntentSessionLocked(h, ctx, acct, ci, now)
		if err != nil || found != sessionMissing {
			return err
		}
		pnow, err := s.gateProviderNow(ctx, ci.CreateIndeterminate)
		if err != nil {
			return nil
		}
		if ok, reason := recoveryEligible(intentResendState(ci), pnow); !ok && permanentlyIneligible(reason) {
			return s.endIntentLocked(h, ci, intentAbandoned, now)
		}
	}
	return nil
}

// ---- expiry: Start over and retirement ------------------------------------------

// replaceIntentLocked clears the way for another purchase (Start over, a
// different request, or retirement): a creating intent's create is finished
// first; an open one's session is expired. On return ci's State is
// terminal, or still non-terminal when nothing definite could be learned;
// completed means the buyer paid first.
func (s *Server) replaceIntentLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, now time.Time) error {
	if ci.State == intentCreating {
		if err := s.finishCreateLocked(h, ctx, acct, ci, now); err != nil {
			return err
		}
	}
	if ci.State != intentOpen {
		return nil
	}
	return s.expireIntentLocked(h, ctx, acct, ci, now)
}

// expireResendState is an expiry's resend state: delivery unknown, its
// window the key lifetime from its own first send, cut off at the session's
// expiry (after which the provider has expired it anyway).
func expireResendState(ci *checkoutIntent) resendState {
	return resendState{State: opUnresolved, Indeterminate: ci.ExpireIndeterminate, FirstSent: ci.ExpireFirstSentAt,
		ResendUntil: ci.ExpiresAt, ContextCurrent: true}
}

// expireIntentLocked is the one sender of an intent's expiry. The first
// time, the expiry is prepared and stored on the intent with its
// provider-time stamp before it is sent. A stored one is a recovery, read
// first, and sends at most once (budget F). An unknown delivery on a first
// send is retried after the backoff with a read of the session, which
// decides when it is no longer open, then the same bytes only while
// recoveryEligible. While billing is not ready nothing is stored, read or
// sent (errBillingNotReady).
func (s *Server) expireIntentLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, now time.Time) error {
	cfg := s.billing.cfg
	recovering := ci.ExpirePrepared != nil
	// A recovery is F: one read and at most one resend, no in-handler
	// retries (as sendCreateLocked).
	retries := handlerRetries
	if recovering {
		retries = 0
	}
	if err := s.requireBillingReady(); err != nil {
		return err // before the expiry is stored or anything read or sent
	}
	if !recovering {
		pnow, err := s.providerNow(ctx)
		if err != nil {
			return errNoProviderTimeRefusal
		}
		p, err := cfg.Provider.PrepareExpire(ci.Session, "expire:"+ci.ID)
		if err != nil {
			return err
		}
		next := *ci
		next.ExpirePrepared, next.ExpireFirstSentAt = &p, pnow.Truncate(time.Second)
		if err := s.store.PutCheckoutIntent(next); err != nil {
			return err
		}
		*ci = next
	}
	for attempt := 0; ; attempt++ {
		if recovering || attempt > 0 {
			if attempt > 0 {
				s.waitBackoff(ctx, handlerBackoff(attempt))
			}
			info, err := cfg.Provider.Checkout(ctx, ci.Session)
			if err != nil {
				log.Printf("console: billing: intent %s: reading session %s before resending its expiry: %v", ci.ID, ci.Session, err)
				return nil
			}
			if info.State != billing.CheckoutOpen {
				return s.recordSessionLocked(h, ctx, acct, ci, info, now)
			}
			pnow, err := s.gateProviderNow(ctx, ci.ExpireIndeterminate)
			if err != nil {
				return nil
			}
			if ok, reason := recoveryEligible(expireResendState(ci), pnow); !ok {
				log.Printf("console: billing: intent %s: expiry not resent (%s)", ci.ID, reason)
				return nil
			}
		}
		res, err := s.sendPreparedLocked(h, ctx, *ci.ExpirePrepared)
		if !retryableSend(err) || attempt == retries {
			return s.recordExpireLocked(h, ctx, acct, ci, res, err, now)
		}
	}
}

// recordExpireLocked records an expiry's answer: the expired session; a
// refusal (the session was no longer open) or a cached 5xx (recorded first as
// ExpireIndeterminate, so it is never resent) is decided by a read of the
// session; an unknown delivery or a reused key leaves the intent
// open. An error outside every class is returned at once.
func (s *Server) recordExpireLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, res billing.Result, err error, now time.Time) error {
	switch {
	case err == nil && res.Checkout != nil:
		return s.recordSessionLocked(h, ctx, acct, ci, *res.Checkout, now)
	case err == nil:
		log.Printf("console: billing: intent %s: the expiry answered with no session", ci.ID)
		return nil
	case errors.Is(err, billing.ErrRefused), errors.Is(err, billing.ErrPaymentFailed), errors.Is(err, billing.ErrIndeterminate):
		if errors.Is(err, billing.ErrIndeterminate) {
			// Recorded before the read, so a failed read cannot lose it: the
			// expiry is never resent, and only a read of the session moves
			// the intent on (expired, or complete).
			ci.ExpireIndeterminate = true
			if perr := s.store.PutCheckoutIntent(*ci); perr != nil {
				return perr
			}
		}
		info, rerr := s.billing.cfg.Provider.Checkout(ctx, ci.Session)
		if rerr != nil {
			log.Printf("console: billing: intent %s: reading session %s after its expiry (%v): %v", ci.ID, ci.Session, err, rerr)
			return nil
		}
		return s.recordSessionLocked(h, ctx, acct, ci, info, now)
	case errors.Is(err, billing.ErrIdempotencyMismatch):
		log.Printf("console: billing: intent %s: %v (a programming error; left open)", ci.ID, err)
		return nil
	case retryableSend(err):
		return nil
	}
	return err
}

// ---- Confirm now ----------------------------------------------------------------

// confirmCheckoutLocked is Confirm now's Checkout work: a customer create
// left without an answer is resent once while recoveryEligible; a create
// left creating is finished. It answers the flash's kind and copy key, ""
// for none.
func (s *Server) confirmCheckoutLocked(h billingHold, ctx context.Context, acct *Account, b *billingAccount, now time.Time) (kind, key string, err error) {
	if b != nil && b.Customer == "" && b.CustomerPrepared != nil {
		out, err := s.sendCustomerLocked(h, ctx, acct, b, true, 0, now)
		if err != nil {
			return "", "", err
		}
		if out == customerUnknown {
			return "err", "checkout.uncertain", nil
		}
	}
	ci, err := s.store.CheckoutIntent(acct.ID)
	if err != nil || ci == nil || ci.State != intentCreating {
		return "", "", err
	}
	if err := s.finishCreateLocked(h, ctx, acct, ci, now); err != nil {
		return "", "", err
	}
	switch ci.State {
	case intentCreating:
		return "err", "checkout.uncertain", nil
	case intentAbandoned, intentExpired:
		return "err", "checkout.failed", nil
	}
	return "", "", nil
}

// ---- Continue and the return ------------------------------------------------------

// handleBillingContinue is GET /a/{sqid}/billing/continue: the owner goes
// back to the open payment page. The session is read first; it is offered
// only while open with more than continueMargin left in the read's provider
// time. Otherwise a flash and back to the billing page.
func (s *Server) handleBillingContinue(w http.ResponseWriter, r *http.Request) {
	_, _, acct, ok := s.billingOwner(w, r)
	if !ok {
		return
	}
	back := billingPagePath(acct.Sqid)
	if !s.billing.ready.Load() {
		s.setFlash(w, "err", billingCopy["checkout.failed"])
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	ctx := s.billingClock(r.Context())
	now := time.Now()
	h, release, err := s.holdBilling(acct)
	if err != nil {
		s.holdRefused(w, r, acct, err)
		return
	}
	to, key, err := s.continueLocked(h, ctx, acct, now)
	release()
	if err != nil {
		log.Printf("console: billing continue %s: %v", acct.Sqid, err)
		key = "checkout.failed"
	}
	if to != "" {
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	s.setFlash(w, "err", billingCopy[key])
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (s *Server) continueLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (to, key string, err error) {
	ci, err := s.store.CheckoutIntent(acct.ID)
	if err != nil {
		return "", "", err
	}
	if ci == nil {
		return "", "checkout.expired", nil
	}
	switch ci.State {
	case intentCreating:
		return "", "checkout.uncertain", nil
	case intentOpen:
		if err := s.observeIntentLocked(h, ctx, acct, ci, now); err != nil {
			return "", "", err
		}
	}
	switch ci.State {
	case intentOpen:
		pnow, err := s.providerNow(ctx)
		if err != nil {
			return "", "checkout.failed", nil
		}
		if ci.URL != "" && ci.ExpiresAt.After(pnow.Add(continueMargin)) {
			return ci.URL, "", nil
		}
		return "", "checkout.expired", nil
	case intentCompleted:
		return "", "checkout.already", nil
	}
	return "", "checkout.expired", nil
}

// handleBillingDone is GET /a/{sqid}/billing/done?session=: the owner back
// from the payment page. The intent the session names is marked returned and
// observed (a completed session syncs its subscription), then the billing
// page. A completed, paid return carries the success marker (?done=checkout,
// which the page checks against the account's state again) and a flash
// naming the plan, which the success screen replaces.
func (s *Server) handleBillingDone(w http.ResponseWriter, r *http.Request) {
	_, _, acct, ok := s.billingOwner(w, r)
	if !ok {
		return
	}
	back := billingPagePath(acct.Sqid)
	if !s.billing.ready.Load() {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	ctx := s.billingClock(r.Context())
	now := time.Now()
	h, release, err := s.holdBilling(acct)
	if err != nil {
		s.holdRefused(w, r, acct, err)
		return
	}
	kind, text, err := s.doneLocked(h, ctx, acct, r.URL.Query().Get("session"), now)
	release()
	if err != nil {
		log.Printf("console: billing return %s: %v", acct.Sqid, err)
	}
	if text != "" {
		s.setFlash(w, kind, text)
	}
	if kind == "ok" {
		back += "?done=" + doneCheckout
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (s *Server) doneLocked(h billingHold, ctx context.Context, acct *Account, session string, now time.Time) (kind, text string, err error) {
	if session == "" {
		return "", "", nil
	}
	ci, err := s.store.CheckoutIntentBySession(session)
	if err != nil || ci == nil || ci.AccountID != acct.ID {
		return "", "", err
	}
	if ci.ReturnedAt.IsZero() {
		ci.ReturnedAt = now
		if err := s.store.PutCheckoutIntent(*ci); err != nil {
			return "", "", err
		}
	}
	switch {
	case !intentTerminal(ci):
		if err := s.observeIntentLocked(h, ctx, acct, ci, now); err != nil {
			return "", "", err
		}
	case ci.State == intentCompleted:
		// Completed earlier (a webhook, the pass, Continue): the sync that
		// followed may have failed, or the subscription moved since (a
		// pending one paid). The return reads the session again and syncs
		// its subscription; the intent stays completed.
		if err := s.resyncCompletedLocked(h, ctx, acct, ci, now); err != nil {
			return "", "", err
		}
	}
	if ci.State != intentCompleted {
		return "", "", nil
	}
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil || b == nil || b.State != billing.StatePaid {
		return "", "", err
	}
	row, err := s.store.AccountPlan(acct.ID)
	if err != nil || row == nil || row.Source != PlanSourceBilling {
		return "", "", err
	}
	return "ok", fmt.Sprintf(billingCopy["checkout.done"], planLabel(row.Plan)), nil
}

// resyncCompletedLocked reads a completed intent's session and syncs the
// subscription it made, recording nothing on the intent: a terminal intent
// is history, and only its subscription can still move.
func (s *Server) resyncCompletedLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, now time.Time) error {
	info, err := s.billing.cfg.Provider.Checkout(ctx, ci.Session)
	if err != nil {
		return fmt.Errorf("billing: reading session %s of completed intent %s: %w", ci.Session, ci.ID, err)
	}
	if info.State != billing.CheckoutComplete || info.Subscription == "" {
		return nil
	}
	return s.syncSubscriptionLocked(h, ctx, acct, info.Subscription, now)
}

// ---- the webhook -------------------------------------------------------------------

// observeCheckoutEvent is a Checkout event for a session an intent records:
// the intent is observed under its account's hold (a completed session
// syncs its subscription). It reports false when no non-terminal intent
// records the session, for the webhook's own path.
func (s *Server) observeCheckoutEvent(ctx context.Context, session string, now time.Time) (bool, error) {
	ci, err := s.store.CheckoutIntentBySession(session)
	if err != nil || ci == nil || intentTerminal(ci) {
		return false, err
	}
	acct, err := s.store.AccountByID(ci.AccountID)
	if err != nil || acct == nil {
		return false, err
	}
	h, release, err := s.holdBilling(acct)
	if err != nil {
		return true, nil // the exempt account: billing ignores it
	}
	defer release()
	cur, err := s.store.CheckoutIntent(acct.ID)
	if err != nil || cur == nil || cur.ID != ci.ID || intentTerminal(cur) {
		return false, err
	}
	return true, s.observeIntentLocked(h, ctx, acct, cur, now)
}
