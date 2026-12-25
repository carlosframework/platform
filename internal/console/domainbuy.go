package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/zonehost"
)

func (s *Server) domainBuyReady() bool {
	return s.domainPurchaseReady() && s.cfg.DomainCatalog != nil && s.cfg.DomainCatalog.DailyCap > 0
}

// domainPurchaseReady is false on a host-claim console: no purchase path
// runs under the armed gate, so buying is off there (CARLOS_HOST_CLAIM is
// shelved and off on every deployment that sells domains).
func (s *Server) domainPurchaseReady() bool {
	return !s.cfg.HostClaim && s.cfg.Registrar != nil && s.cfg.ZoneHost != nil && s.cfg.Releases != nil && s.billing != nil && s.billing.ready.Load()
}

func domainBuyUnavailable() *doorRefusal {
	return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: domainBuyCopy["unavailable"]}
}

// admitDomainBuy is shared by every check and purchase door after owner/person
// authorization. An owner may resume their live purchase at its stored price.
// Other holders may only produce the neutral refusal:
// name-only refusals and the shared budget come first, then registrar availability,
// then the claim/live checks, and finally premium and price checks.
// Before all of them, a linked account is refused (platform accounts spec
// §8): buying creates a payment customer, and a linked account never gets
// one. Every caller has already answered 404 when buying is off.
func (s *Server) admitDomainBuy(ctx context.Context, acct *Account, name string, country ...string) (domainreg.Quote, *doorRefusal) {
	a, ref := s.admitDomainDoor(ctx, acct, name, PurchaseKindBuy, country...)
	if ref != nil {
		return domainreg.Quote{}, ref
	}
	if a.own != nil {
		return domainreg.Quote{Domain: a.own.Domain, Currency: a.own.Currency, Price: a.own.Amount, PublicWhois: a.own.PublicWhois}, nil
	}
	name, currency, suffix := a.name, a.currency, a.suffix
	if !a.offered {
		return domainreg.Quote{}, domainBuyErrorRefusal(domainreg.ErrTLDNotOffered)
	}
	if a.tld.Register[currency] <= 0 {
		return domainreg.Quote{}, domainBuyStateRefusal("currency", http.StatusUnprocessableEntity)
	}
	if !s.domainChecks.allow(acct.ID) {
		return domainreg.Quote{}, &doorRefusal{Status: http.StatusTooManyRequests, Msg: domainBuyCopy["rate"]}
	}
	av, err := s.cfg.Registrar.Check(ctx, name)
	if err != nil {
		return domainreg.Quote{}, s.domainBuyRegistrarRefusal(ctx, acct, name, err)
	}
	if !av.Available {
		return domainreg.Quote{}, claimRefusal(name, domains.ErrHostUnavailable)
	}
	if ref := s.domainHostsRefusal(ctx, acct, name, PurchaseKindBuy); ref != nil {
		return domainreg.Quote{}, ref
	}
	if ref := s.liveDomainPurchaseRefusal(ctx, name); ref != nil {
		return domainreg.Quote{}, ref
	}
	q, err := s.cfg.DomainCatalog.Quote(name, currency, av)
	if errors.Is(err, domainreg.ErrCostAboveCeiling) {
		s.purchaseRefusalAlert(ctx, acct, name, "cost:"+suffix, "registrar cost above ceiling")
	}
	if err != nil {
		return domainreg.Quote{}, domainBuyErrorRefusal(err)
	}
	return q, nil
}

// purchaseContactSelection is the registrant a purchase starts with: a saved
// contact of the account, or a new one the purchase saves. Exactly one is
// set.
type purchaseContactSelection struct {
	ID  string             // a saved contact of the account
	New *registrar.Contact // or a new one, saved by the purchase
}

// domainPurchaseBeforeInsert, when set, runs under the billing hold just
// before a start re-reads the account and inserts its purchase. A TEST SEAM.
var domainPurchaseBeforeInsert func(ctx context.Context, s *Server, acct *Account)

// purchaseContactFor reads the selected contact. ok is false when the
// selection names both or neither, or a saved contact that is missing or
// another account's; the caller answers that with the contact refusal.
func (s *Server) purchaseContactFor(ctx context.Context, acct *Account, sel purchaseContactSelection) (c registrar.Contact, saved *SavedContact, ok bool, err error) {
	if (sel.ID == "") == (sel.New == nil) {
		return registrar.Contact{}, nil, false, nil
	}
	if sel.New != nil {
		return *sel.New, nil, true, nil
	}
	saved, err = s.store.SavedContact(ctx, acct.ID, sel.ID)
	if err != nil || saved == nil {
		return registrar.Contact{}, nil, false, err
	}
	return saved.Contact, saved, true, nil
}

// A non-nil third result supplies the replacement quote for confirmation.
// app "" is "Not yet" (§11.4): the purchase registers the domain and points
// it at nothing.
func (s *Server) startDomainPurchase(ctx context.Context, acct *Account, app, name string, contact purchaseContactSelection, principal string, confirmed domainreg.Quote) (*DomainPurchase, string, *domainreg.Quote, *doorRefusal) {
	// Serialize starts so a concurrent buyer resumes the winning checkout.
	defer s.planLock(acct)()
	c, saved, contactOK, err := s.purchaseContactFor(ctx, acct, contact)
	if err != nil {
		return nil, "", nil, domainBuyUnavailable()
	}
	q, ref := s.admitDomainBuy(ctx, acct, name, c.Country)
	if ref != nil {
		return nil, "", nil, ref
	}
	// Said before payment or not sold: a client that never showed the notice
	// did not confirm it. Before the resume below, which hands out a link
	// to pay.
	if q.PublicWhois && !confirmed.PublicWhois {
		return nil, "", nil, domainBuyStateRefusal("publicWhois", http.StatusUnprocessableEntity)
	}
	name = q.Domain
	own, ref := s.ownLivePurchaseOfKind(ctx, acct.ID, name, PurchaseKindBuy)
	if ref != nil {
		return nil, "", nil, ref
	}
	if own != nil {
		if confirmed.Currency != q.Currency || confirmed.Price != q.Price {
			return nil, "", &q, domainBuyStateRefusal("priceChanged", http.StatusConflict)
		}
		p, link, ref := s.resumeDomainPurchase(ctx, own)
		return p, link, nil, ref
	}

	if app != "" {
		exists, err := s.store.HasAppInContext(ctx, acct.ID, app)
		if err != nil {
			return nil, "", nil, domainBuyUnavailable()
		}
		if !exists {
			return nil, "", nil, &doorRefusal{Status: http.StatusNotFound}
		}
		// The app comes from the request body, so no route policy saw it: a
		// linked app takes no custom domain (LD-C12), refused before any
		// billing.
		if ref := s.linkedRefusalFor(ctx, acct, app, linkedRefuseDomains); ref != nil {
			return nil, "", nil, ref
		}
	}
	if !contactOK || c.Validate() != nil {
		return nil, "", nil, &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainBuyCopy["contactError"]}
	}
	tld := q.TLD
	return s.startPurchaseCheckout(ctx, acct, purchaseStart{Kind: PurchaseKindBuy, App: app, Principal: principal, Confirmed: confirmed,
		Contact: c, Saved: saved, Price: func(currency string) int64 { return s.cfg.DomainCatalog.TLDs[tld].Register[currency] },
		Details: purchaseDetails{PublicWhois: q.PublicWhois}}, q)
}

// insertDomainPurchaseLocked writes the purchase row under the account's
// billing hold, which account deletion holds from retireForDeletion through
// DeleteAccount: the account is re-read here, and a start for an account
// that is gone or being deleted writes nothing. So a purchase row either
// exists before deletion checks for one, or is never written.
//
// The purchase freezes its contact (R12): a new contact is saved first
// (unless an equal one is already saved, which is used instead) and the
// purchase takes that copy; a saved one is copied with its version and,
// when it has one, its registrar handle. Later steps read only the copy.
func (s *Server) insertDomainPurchaseLocked(ctx context.Context, acct *Account, ps purchaseStart, q domainreg.Quote) (*DomainPurchase, error) {
	app, c, saved := ps.App, ps.Contact, ps.Saved
	if domainPurchaseBeforeInsert != nil {
		domainPurchaseBeforeInsert(ctx, s, acct)
	}
	now := time.Now().UTC()
	fresh, err := s.store.AccountByID(acct.ID)
	if err != nil {
		return nil, err
	}
	if fresh == nil {
		return nil, errAccountGoneOrRetiring
	}
	retiring, err := s.store.BillingRetiring(acct.ID, now)
	if err != nil {
		return nil, err
	}
	if retiring {
		return nil, errAccountGoneOrRetiring
	}
	details := ps.Details
	details.Principal, details.Contact = ps.Principal, c
	added := false
	if saved == nil {
		// A new contact equal, field for field, to a saved one is that one:
		// the purchase freezes its version and handle instead of saving a
		// duplicate.
		contacts, err := s.store.SavedContacts(ctx, acct.ID)
		if err != nil {
			return nil, err
		}
		for i := range contacts {
			if contacts[i].Contact == c {
				saved = &contacts[i]
				break
			}
		}
	}
	if saved == nil {
		sc, err := s.store.AddSavedContact(ctx, acct.ID, c, now)
		if err != nil {
			return nil, err
		}
		saved, added = &sc, true
	}
	details.ContactID, details.ContactVersion, details.OwnerHandle = saved.ID, saved.Version, saved.RegistrarHandle
	p := DomainPurchase{ID: newDomainPurchaseID(), Kind: ps.Kind, AccountID: acct.ID, Domain: q.Domain, App: app, Currency: q.Currency, Amount: q.Price,
		State: PurchaseAwaitingPayment, CheckoutExpires: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now,
		purchaseDetails: details}
	err = s.store.withAutoAppSQL(ctx, acct.ID, app, "sql.CreateDomainPurchase", func(st *Store) error { return st.CreateDomainPurchase(p) })
	if err != nil && added {
		// The contact was saved for this purchase only; nothing refers to it.
		if rmErr := s.store.RemoveSavedContact(ctx, acct.ID, saved.ID); rmErr != nil {
			log.Printf("console: domain buy %s: removing an unused contact: %v", acct.Sqid, rmErr)
		}
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// errAccountGoneOrRetiring refuses a start whose account was deleted, or
// marked for deletion, before the start held the billing hold.
var errAccountGoneOrRetiring = errors.New("console: domain buy: the account is gone or being deleted")

// linkedDomainBuyRefusal is the 409 for a linked account, naming the
// platform that runs it (its sqid when this console has no live row for
// it), or nil for an account that is not linked.
func (s *Server) linkedDomainBuyRefusal(ctx context.Context, acct *Account) *doorRefusal {
	platform, err := s.linkedPlatform(ctx, acct)
	if err != nil {
		log.Printf("console: domain purchase: account=%s platform link: %v", acct.Sqid, err)
		return domainBuyUnavailable()
	}
	if platform == nil {
		return nil
	}
	name := platform.Name
	if name == "" {
		name = platform.Sqid
	}
	return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(domainBuyCopy["platform"], name)}
}

func (s *Server) ownLiveDomainPurchase(ctx context.Context, account int64, name string) (*DomainPurchase, error) {
	p, err := scanDomainPurchase(s.store.db.QueryRowContext(ctx, `SELECT `+domainPurchaseColumns+` FROM domain_purchases WHERE account_id=? AND domain=? AND `+liveDomainPurchaseSQL, account, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (s *Server) resumeDomainPurchase(ctx context.Context, p *DomainPurchase) (*DomainPurchase, string, *doorRefusal) {
	var checkout string
	var err error
	if p.State == PurchaseAwaitingPayment {
		checkout, err = s.purchaseCheckout(ctx, p)
	}
	if err != nil {
		log.Printf("console: purchase %s: checkout: %v", p.ID, err)
		if errors.Is(err, registrar.ErrSetup) {
			acct, readErr := s.store.AccountByID(p.AccountID)
			if readErr == nil && acct != nil {
				s.domainBuyRegistrarRefusal(ctx, acct, p.Domain, err)
			}
			return p, "", domainBuyUnavailable()
		}
		if p.State == PurchaseFailed && p.Reason == "payment_setup" {
			return p, "", domainBuyStateRefusal("billingSetup", http.StatusServiceUnavailable)
		}
		if p.State == PurchaseFailed && p.Reason == "contact" {
			return p, "", &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainBuyCopy["contactError"]}
		}
		return p, "", domainBuyUnavailable()
	}
	s.nudgePurchase(p.ID)
	return p, checkout, nil
}

func (s *Server) movePurchase(ctx context.Context, p *DomainPurchase, to PurchaseState, set func(*DomainPurchase)) error {
	if purchaseKindOf(p) == PurchaseKindTransfer && to != PurchaseAwaitingPayment && to != PurchaseAuthorised {
		// The auth code goes in the move that submits, and on every terminal
		// path before it, whoever makes the move.
		inner := set
		set = func(p *DomainPurchase) {
			if inner != nil {
				inner(p)
			}
			p.AuthCode = ""
		}
	}
	err := s.store.withAutoAppSQL(ctx, p.AccountID, p.App, "sql.AdvanceDomainPurchase", func(st *Store) error { return st.compareDomainPurchase(*p, to, set) })
	if err != nil {
		return err
	}
	// Retain our own winning snapshot; a re-read could pick up another worker's step.
	if set != nil {
		set(p)
	}
	p.State = to
	p.Revision++
	p.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	return nil
}

// purchaseNow is the clock a purchase's Checkout steps use: the transfer
// engine's for a transfer (its test seam), time.Now for a buy.
func (s *Server) purchaseNow(p *DomainPurchase) time.Time {
	if purchaseKindOf(p) == PurchaseKindTransfer {
		return s.transferNow()
	}
	return time.Now()
}

func (s *Server) purchaseCheckout(ctx context.Context, p *DomainPurchase) (string, error) {
	provider := s.billing.cfg.Provider
	now := s.purchaseNow(p)
	if p.CheckoutSession != "" {
		info, err := provider.PaymentCheckout(ctx, p.CheckoutSession)
		if err != nil || info.Status != "open" || !now.Before(p.CheckoutExpires) {
			return "", err
		}
		return info.URL, nil
	}
	if !now.Before(p.CheckoutExpires) && p.CheckoutPrepared != nil {
		if now.Before(p.CheckoutExpires.Add(time.Hour)) {
			return "", billing.ErrIndeterminate
		}
		b, err := s.store.BillingAccount(p.AccountID)
		if err != nil {
			return "", err
		}
		if b == nil {
			return "", sql.ErrNoRows
		}
		// The journal uses the console clock; it cannot bound provider creation times.
		sessions, err := provider.CustomerCheckouts(ctx, b.Customer, time.Unix(0, 0))
		if err != nil {
			return "", err
		}
		var session billing.CheckoutInfo
		for _, candidate := range sessions {
			if candidate.Customer == b.Customer && candidate.Reference == p.ID && candidate.ID != "" {
				session = candidate
				break
			}
		}
		err = s.purchaseMutation(ctx, p, func(ctx context.Context) error {
			if session.ID == "" {
				return s.movePurchase(ctx, p, PurchaseExpired, nil)
			}
			return s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.CheckoutSession = session.ID })
		})
		return session.URL, err
	}
	var checkout string
	err := s.purchaseMutation(ctx, p, func(ctx context.Context) error {
		var err error
		checkout, err = s.purchaseCheckoutStep(ctx, p)
		return err
	})
	return checkout, err
}

func (s *Server) purchaseCheckoutStep(ctx context.Context, p *DomainPurchase) (string, error) {
	provider := s.billing.cfg.Provider
	if !s.purchaseNow(p).Before(p.CheckoutExpires) {
		if p.CheckoutPrepared != nil {
			return "", billing.ErrIndeterminate
		}
		return "", s.movePurchase(ctx, p, PurchaseExpired, nil)
	}
	if p.OwnerHandle == "" {
		// The purchase's frozen copy gets a handle of its own (R12): no
		// stored handle, the saved contact's or the old account row's, is
		// ever passed to the registrar to be updated in place.
		handle, err := s.cfg.Registrar.EnsureContact(ctx, "", p.Contact)
		if err != nil {
			if errors.Is(err, registrar.ErrRefused) || errors.Is(err, registrar.ErrSetup) {
				return "", errors.Join(err, s.movePurchase(ctx, p, PurchaseFailed, func(p *DomainPurchase) { p.Reason = "contact" }))
			}
			return "", err
		}
		if handle == "" {
			return "", registrar.ErrIndeterminate
		}
		if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.OwnerHandle = handle }); err != nil {
			return "", err
		}
		if p.ContactID != "" {
			// Kept only while the saved contact is still the version this
			// purchase froze and has no handle; false means it was edited
			// (or removed) meanwhile, which is fine.
			if _, err := s.store.SetSavedContactHandle(ctx, p.AccountID, p.ContactID, p.ContactVersion, handle); err != nil {
				log.Printf("console: purchase %s: saving the contact handle: %v", p.ID, err)
				jobFailed(ctx, err)
			}
		}
	}
	if p.CheckoutPrepared == nil {
		acct, err := s.store.AccountByID(p.AccountID)
		if err != nil {
			return "", err
		}
		if acct == nil {
			return "", sql.ErrNoRows
		}
		b, err := s.store.BillingAccount(p.AccountID)
		if err != nil {
			return "", err
		}
		if b == nil {
			return "", sql.ErrNoRows
		}
		back := s.cfg.Origin + domainPurchaseURL(acct.Sqid, p.ID)
		prepared, err := provider.PreparePaymentCheckout(billing.PaymentCheckoutRequest{AccountSqid: acct.Sqid, Customer: b.Customer, Currency: p.Currency, Amount: p.Amount,
			Description: p.Domain, Reference: p.ID, SuccessURL: back, CancelURL: back, ExpiresAt: p.CheckoutExpires, Key: p.ID})
		if err != nil {
			if errors.Is(err, billing.ErrRefused) {
				return "", errors.Join(err, s.movePurchase(ctx, p, PurchaseFailed, func(p *DomainPurchase) { p.Reason = "payment_setup" }))
			}
			return "", err
		}
		if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.CheckoutPrepared = &prepared }); err != nil {
			return "", err
		}
	}
	result, err := provider.Send(ctx, *p.CheckoutPrepared)
	if err != nil {
		if errors.Is(err, billing.ErrRefused) {
			return "", errors.Join(err, s.movePurchase(ctx, p, PurchaseFailed, func(p *DomainPurchase) { p.Reason = "payment_setup" }))
		}
		return "", err
	}
	if result.Payment == nil || result.Payment.SessionID == "" {
		return "", billing.ErrIndeterminate
	}
	info := result.Payment
	if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.CheckoutSession = info.SessionID }); err != nil {
		return "", err
	}
	if p.ContactID != "" {
		if err := s.store.TouchSavedContact(ctx, p.AccountID, p.ContactID, time.Now()); err != nil {
			log.Printf("console: purchase %s: marking the contact used: %v", p.ID, err)
			jobFailed(ctx, err)
		}
	}
	return info.URL, nil
}

// purchaseMutation re-reads the purchase and runs call only when its state
// and revision are still the snapshot's. A purchase for an app runs it
// inside the app's mutation; one with no app has no app to hold.
func (s *Server) purchaseMutation(ctx context.Context, p *DomainPurchase, call func(context.Context) error) error {
	var stepErr error
	step := func(ctx context.Context) error {
		fresh, err := s.store.DomainPurchase(p.ID)
		if err != nil {
			return err
		}
		if fresh == nil || fresh.State != p.State || fresh.Revision != p.Revision {
			return ErrPurchaseStateMoved
		}
		*p = *fresh
		// The journal owns retries after provider errors, including lost responses.
		stepErr = call(ctx)
		return nil
	}
	if p.App == "" {
		err := step(ctx)
		return errors.Join(err, stepErr)
	}
	acct, err := s.store.AccountByID(p.AccountID)
	if err != nil {
		return err
	}
	if acct == nil {
		return sql.ErrNoRows
	}
	err = s.claimAppMutation(ctx, acct, p.App, "domain-purchase", step)
	return errors.Join(err, stepErr)
}

func (s *Server) advancePurchase(ctx context.Context, id string) error {
	if !s.domainPurchaseReady() {
		return nil
	}
	p, err := s.store.DomainPurchase(id)
	if err != nil || p == nil {
		return err
	}
	switch p.State {
	case PurchaseDone, PurchaseFailed, PurchaseExpired, PurchaseUnpaid:
		return nil
	}
	acct, err := s.store.AccountByID(p.AccountID)
	if err != nil {
		return err
	}
	if acct == nil {
		return sql.ErrNoRows
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stepErr := s.advancePurchaseStep(ctx, acct, p)
	if errors.Is(stepErr, ErrPurchaseStateMoved) {
		return nil
	}
	return stepErr
}

func (s *Server) advancePurchaseStep(ctx context.Context, acct *Account, p *DomainPurchase) error {
	if purchaseKindOf(p) == PurchaseKindTransfer {
		// A transfer never reaches a buy step: no zone, no registration.
		return s.advanceTransferStep(ctx, acct, p)
	}
	provider := s.billing.cfg.Provider
	switch p.State {
	case PurchaseAwaitingPayment:
		if p.CheckoutSession == "" {
			_, err := s.purchaseCheckout(ctx, p)
			return err
		}
		info, err := provider.PaymentCheckout(ctx, p.CheckoutSession)
		if err != nil {
			return err
		}
		if info.Authorised {
			if info.PaymentIntent == "" || info.Currency != p.Currency || info.Amount != p.Amount {
				return billing.ErrIndeterminate
			}
			return s.purchaseMutation(ctx, p, func(ctx context.Context) error {
				return s.movePurchase(ctx, p, PurchaseAuthorised, func(p *DomainPurchase) { p.PaymentIntent = info.PaymentIntent; p.SetupStartedAt = time.Now().UTC() })
			})
		}
		if info.Status == "expired" || (info.Status == "open" && !time.Now().Before(p.CheckoutExpires)) {
			return s.purchaseMutation(ctx, p, func(ctx context.Context) error { return s.movePurchase(ctx, p, PurchaseExpired, nil) })
		}
		return nil
	case PurchaseRegistering:
		return s.reconcileRegisteringPurchase(ctx, acct, p)
	case PurchaseCaptured:
		// Attach owns its lifecycle admission and exclusive operation.
		return s.advancePurchaseEffects(ctx, acct, p)
	default:
		return s.purchaseMutation(ctx, p, func(ctx context.Context) error { return s.advancePurchaseEffects(ctx, acct, p) })
	}
}

func (s *Server) advancePurchaseEffects(ctx context.Context, acct *Account, p *DomainPurchase) error {
	provider := s.billing.cfg.Provider
	if p.State == PurchaseAuthorised || p.State == PurchaseZoneReady {
		stop, err := s.purchaseSetupDeadline(ctx, acct, p)
		if stop || err != nil {
			return err
		}
	}
	switch p.State {
	case PurchaseAuthorised:
		z, err := s.cfg.ZoneHost.CreateZone(ctx, p.Domain, p.ID)
		// A branding failure can still return a created zone that cleanup must own.
		if z.ID != "" && z.ID != p.ZoneID {
			if saveErr := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.ZoneID = z.ID }); saveErr != nil {
				return errors.Join(err, saveErr)
			}
		}
		if err != nil {
			return err
		}

		m, err := s.purchaseManagedSet(ctx, p)
		if err != nil {
			return err
		}
		if err := s.cfg.ZoneHost.SetManaged(ctx, z, m); err != nil {
			return err
		}
		return s.movePurchase(ctx, p, PurchaseZoneReady, func(p *DomainPurchase) { p.ZoneID = z.ID })
	case PurchaseZoneReady:
		return s.registerPurchase(ctx, p)
	case PurchaseRegistered:
		prepared, err := provider.PrepareCapture(p.PaymentIntent, p.ID+":capture")
		if err != nil {
			return err
		}
		result, sendErr := provider.Send(ctx, prepared)
		if sendErr == nil && result.Payment != nil && result.Payment.IntentStatus == "succeeded" {
			return s.movePurchase(ctx, p, PurchaseCaptured, func(p *DomainPurchase) { p.Attempts = 0 })
		}
		// The capture may already have landed, including before the key expired.
		info, err := provider.PaymentCheckout(ctx, p.CheckoutSession)
		if err != nil {
			return errors.Join(sendErr, err)
		}
		if info.PaymentIntent != p.PaymentIntent {
			return billing.ErrIndeterminate
		}
		if info.IntentStatus == "succeeded" {
			return s.movePurchase(ctx, p, PurchaseCaptured, func(p *DomainPurchase) { p.Attempts = 0 })
		}
		if info.IntentStatus == "canceled" || info.IntentStatus == "requires_payment_method" ||
			((errors.Is(sendErr, billing.ErrRefused) || errors.Is(sendErr, billing.ErrPaymentFailed)) && info.IntentStatus == "requires_capture") {
			if _, err := s.store.db.Exec(`UPDATE domain_registrations SET auto_renew=0 WHERE domain=? AND account_id=? AND registrar_id=?`, p.Domain, p.AccountID, p.RegistrarID); err != nil {
				return err
			}
			if err := s.movePurchase(ctx, p, PurchaseUnpaid, nil); err != nil {
				return err
			}
			s.purchaseAlert(ctx, acct, p.Domain, p.ID, "unpaid")
			s.purchaseOwnerNotice(ctx, acct, p)
			return nil
		}
		if sendErr != nil {
			return sendErr
		}
		return billing.ErrIndeterminate
	case PurchaseCaptured:
		return s.capturedPurchase(ctx, acct, p)
	}
	return nil
}

// purchaseManagedSet is the zone's managed records for the purchase: none
// for a purchase with no app (an unpointed zone), otherwise the canonical
// pointed set, with the apex and www proofs when DomainProof is on. A
// failed apex read is an error, never the empty set.
func (s *Server) purchaseManagedSet(ctx context.Context, p *DomainPurchase) (zonehost.ManagedSet, error) {
	if p.App == "" {
		return zonehost.ManagedSet{}, nil
	}
	sqid := ""
	if s.cfg.DomainProof {
		acct, err := s.store.AccountByID(p.AccountID)
		if err != nil {
			return zonehost.ManagedSet{}, err
		}
		if acct == nil {
			return zonehost.ManagedSet{}, sql.ErrNoRows
		}
		sqid = acct.Sqid
	}
	return s.pointedManagedSet(ctx, p.Domain, sqid)
}

// pointedManagedSet is the canonical pointed set for domain: the apex
// targets (the steering source, or the edge addresses without one), www,
// and, when DomainProof is on, the apex and www proofs for the account
// sqid. Shared by the purchase engine and the point door (domainpoint.go).
func (s *Server) pointedManagedSet(ctx context.Context, domain, sqid string) (zonehost.ManagedSet, error) {
	source := s.cfg.DomainApex
	if source == nil {
		source = zonehost.StaticApex(s.dnsTargets(ctx).EdgeIPs)
	}
	apex, err := source.ApexTargets(ctx)
	if err != nil {
		return zonehost.ManagedSet{}, err
	}
	var proof func(host string) zonehost.TXT
	if s.cfg.DomainProof {
		proof = func(host string) zonehost.TXT {
			txt := s.domainChallenge(host, sqid)
			return zonehost.TXT{Name: txt.Name, Value: txt.Value}
		}
	}
	return zonehost.ManagedFor(domain, apex, proof), nil
}

// capturedPurchase finishes a paid purchase. With no app it is done. With
// an app it attaches the apex and www to it; when the app has been purged
// or put in Trash since, it marks the purchase Unpointing and finishes
// unpointed instead, on this pass or a later one.
func (s *Server) capturedPurchase(ctx context.Context, acct *Account, p *DomainPurchase) error {
	// The sign-in shape lock, shared, first (spec §4.3): the attach below
	// refuses a protected app under it.
	h, unhold := s.holdSigninShape()
	defer unhold()
	if p.App == "" {
		return s.movePurchase(ctx, p, PurchaseDone, func(p *DomainPurchase) { p.Reason = "" })
	}
	// Reserve this revision before any attach or release; capacity refusals do not count as attempts.
	if err := s.movePurchase(ctx, p, p.State, nil); err != nil {
		return err
	}
	if p.Unpointing {
		return s.finishPurchaseUnpointed(ctx, h, acct, p)
	}
	present, err := s.store.HasAppInContext(ctx, acct.ID, p.App)
	if err != nil {
		return err
	}
	if !present {
		// Durable before the first release: a pass that stops midway (a
		// lost DNS answer, a crash) is finished by the next, whatever the
		// app has done meanwhile.
		if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.Unpointing = true }); err != nil {
			return err
		}
		return s.finishPurchaseUnpointed(ctx, h, acct, p)
	}
	for _, host := range []string{p.Domain, "www." + p.Domain} {
		_, ref := s.attachDomain(ctx, h, acct, p.App, host, "", "", p.Principal)
		if ref != nil {
			capacityRefused := ref.haCapacityRetryAfter > 0
			if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) {
				p.Reason = ref.Msg
				if !capacityRefused {
					p.Attempts++
				}
			}); err != nil {
				return err
			}
			if !capacityRefused && p.Attempts == 10 {
				s.purchaseAlert(ctx, acct, p.Domain, p.ID, p.Reason)
			}
			return nil
		}
	}
	// Paid for before the account or the app was stopped, perhaps.
	if err := s.store.recheckActions(ctx, acct.ID); err != nil {
		return err
	}
	return s.movePurchase(ctx, p, PurchaseDone, func(p *DomainPurchase) { p.Reason = ""; p.Attempts++ })
}

// finishPurchaseUnpointed finishes a paid purchase whose app is gone
// (purged, or in Trash: attaching to it would serve nothing). It first
// releases whatever an earlier pass attached to the app, the apex and www
// claims and any first-route record behind them, through detach's own
// removal, which never touches another holder's claim. Then it unpoints the
// zone and finishes with no app. Any failure leaves the purchase captured
// for the next pass; a failed release counts as an attempt, as a failed
// attach does, and the tenth pages the operator. Buying is off under host
// claims, so this never runs against an armed gate.
func (s *Server) finishPurchaseUnpointed(ctx context.Context, h signinHold, acct *Account, p *DomainPurchase) error {
	for _, host := range []string{p.Domain, "www." + p.Domain} {
		ref := s.releaseDomainHost(ctx, h, acct, p.App, host, p.Principal)
		if ref == nil || ref.Status == http.StatusNotFound {
			continue
		}
		failed := fmt.Errorf("console: purchase %s: releasing %s from %s: %d %s", p.ID, host, p.App, ref.Status, ref.Msg)
		if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) {
			p.Reason = "release_failed"
			p.Attempts++
		}); err != nil {
			return errors.Join(failed, err)
		}
		if p.Attempts == 10 {
			s.purchaseAlert(ctx, acct, p.Domain, p.ID, "release of "+host+" from "+p.App+" failed: "+ref.Msg)
		}
		return failed
	}
	if err := s.cfg.ZoneHost.SetManaged(ctx, zonehost.Zone{ID: p.ZoneID, Domain: p.Domain}, zonehost.ManagedSet{}); err != nil {
		return err
	}
	return s.movePurchase(ctx, p, PurchaseDone, func(p *DomainPurchase) { p.App = ""; p.Reason = "app_gone" })
}

func (s *Server) reconcileRegisteringPurchase(ctx context.Context, acct *Account, p *DomainPurchase) error {
	if p.Reason == "payment_hold_lost" {
		return s.purchaseMutation(ctx, p, func(ctx context.Context) error { return s.finishPurchaseWithoutHold(ctx, p) })
	}

	if p.Reason == "taken" || p.Reason == "refused" || p.Reason == "unconfirmed" {
		return s.purchaseMutation(ctx, p, func(ctx context.Context) error { return s.failPurchase(ctx, p) })
	}
	now := time.Now().UTC()
	started := p.RegisterStartedAt
	if started.IsZero() {
		// Legacy journals have no first-attempt clock; do not extend their hold.
		started = p.CreatedAt
	}
	deadline := started.Add(24 * time.Hour)
	alert := !p.RegisterAlerted && !now.Before(started.Add(time.Hour))
	due := !now.Before(deadline) || !now.Before(p.RegisterNextAt)
	var registered registrar.Registered
	var found bool
	var lookupErr error
	if due {
		registered, found, lookupErr = s.cfg.Registrar.Lookup(ctx, p.Domain)
	}
	if !alert && (!due || lookupErr != nil) {
		return lookupErr
	}
	return s.purchaseMutation(ctx, p, func(ctx context.Context) error {
		if alert {
			if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.RegisterAlerted = true }); err != nil {
				return errors.Join(lookupErr, err)
			}
			s.purchaseAlert(ctx, acct, p.Domain, p.ID, "registering")
		}
		if lookupErr != nil || !due {
			return lookupErr
		}
		if found {
			return s.registeredPurchase(ctx, p, registered)
		}
		if !now.Before(deadline) {
			if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.Reason = "unconfirmed" }); err != nil {
				return err
			}
			s.purchaseAlert(ctx, acct, p.Domain, p.ID, "unconfirmed")
			return s.failPurchase(ctx, p)
		}
		if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) {
			p.RegisterStartedAt = started
			if p.Attempts < 1 {
				p.Attempts = 1
			}
			p.Attempts++
			delay := 10 * time.Minute
			for attempt := 1; attempt < p.Attempts && delay < time.Hour; attempt++ {
				delay *= 2
			}
			if delay > time.Hour {
				delay = time.Hour
			}
			p.RegisterNextAt = now.Add(delay)
		}); err != nil {
			return err
		}
		return s.registerPurchase(ctx, p)
	})
}

func (s *Server) registerPurchase(ctx context.Context, p *DomainPurchase) error {
	info, err := s.billing.cfg.Provider.PaymentCheckout(ctx, p.CheckoutSession)
	if err != nil {
		return err
	}
	if info.PaymentIntent != p.PaymentIntent {
		return billing.ErrIndeterminate
	}
	if info.IntentStatus != "requires_capture" {
		if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.Reason = "payment_hold_lost" }); err != nil {
			return err
		}
		return s.finishPurchaseWithoutHold(ctx, p)
	}
	if p.State == PurchaseZoneReady {
		if err := s.movePurchase(ctx, p, PurchaseRegistering, func(p *DomainPurchase) {
			p.Attempts = 1
			p.RegisterStartedAt = time.Now().UTC()
			p.RegisterNextAt = p.RegisterStartedAt.Add(10 * time.Minute)
		}); err != nil {
			return err
		}
	}

	r, err := s.cfg.Registrar.Register(ctx, registrar.Registration{Domain: p.Domain, Years: 1, Nameservers: s.cfg.ZoneHost.Nameservers(), OwnerHandle: p.OwnerHandle, Key: p.ID, PublicWhois: p.PublicWhois})
	if err == nil {
		return s.registeredPurchase(ctx, p, r)
	}
	if errors.Is(err, registrar.ErrSetup) {
		acct, readErr := s.store.AccountByID(p.AccountID)
		if readErr == nil && acct != nil {
			s.domainBuyRegistrarRefusal(ctx, acct, p.Domain, err)
		}
	}
	if p.Attempts > 1 {
		// Any earlier attempt may have registered it. Even a definite refusal of this request cannot disprove that.
		r, found, readErr := s.cfg.Registrar.Lookup(ctx, p.Domain)
		if readErr != nil {
			return errors.Join(err, readErr)
		}
		if found {
			return s.registeredPurchase(ctx, p, r)
		}
		return err
	}
	reason := ""
	if errors.Is(err, registrar.ErrUnavailable) {
		reason = "taken"
	} else if errors.Is(err, registrar.ErrRefused) || errors.Is(err, registrar.ErrSetup) {
		reason = "refused"
	}
	if reason == "" {
		return err
	}
	if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.Reason = reason }); err != nil {
		return err
	}
	return errors.Join(err, s.failPurchase(ctx, p))
}

func (s *Server) registeredPurchase(ctx context.Context, p *DomainPurchase, r registrar.Registered) error {
	// Insert before advancing; after a crash the matching row is the same registration.
	if err := s.recordPurchaseRegistration(ctx, p, r, p.ZoneID, true); err != nil {
		return err
	}
	return s.movePurchase(ctx, p, PurchaseRegistered, func(p *DomainPurchase) { p.RegistrarID = r.RegistrarID; p.Reason = "" })
}

func (s *Server) purchaseSetupDeadline(ctx context.Context, acct *Account, p *DomainPurchase) (bool, error) {
	if p.Reason == "payment_hold_lost" {
		return true, s.finishPurchaseWithoutHold(ctx, p)
	}
	if p.Reason == "setup_timeout" {
		return true, s.failPurchase(ctx, p)
	}
	started := p.SetupStartedAt
	if started.IsZero() {
		// Older journals have no authorisation clock. Their creation bounds the hold.
		started = p.CreatedAt
	}
	now := time.Now().UTC()
	if !p.SetupAlerted && !now.Before(started.Add(30*time.Minute)) {
		if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.SetupAlerted = true }); err != nil {
			return true, err
		}
		s.purchaseAlert(ctx, acct, p.Domain, p.ID, "setup")
	}
	if now.Before(started.Add(24 * time.Hour)) {
		return false, nil
	}
	if err := s.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.Reason = "setup_timeout" }); err != nil {
		return true, err
	}
	return true, s.failPurchase(ctx, p)
}

func (s *Server) finishPurchaseWithoutHold(ctx context.Context, p *DomainPurchase) error {
	if p.ZoneID != "" {
		if err := s.cfg.ZoneHost.DeleteZone(ctx, zonehost.Zone{ID: p.ZoneID, Domain: p.Domain}); err != nil {
			return err
		}
	}
	return s.movePurchase(ctx, p, PurchaseFailed, nil)
}

func (s *Server) failPurchase(ctx context.Context, p *DomainPurchase) error {
	provider := s.billing.cfg.Provider
	prepared, err := provider.PrepareCancelPayment(p.PaymentIntent, p.ID+":cancel")
	if err != nil {
		return err
	}
	result, err := provider.Send(ctx, prepared)
	if err != nil || result.Payment == nil || result.Payment.IntentStatus != "canceled" {
		info, readErr := provider.PaymentCheckout(ctx, p.CheckoutSession)
		if readErr != nil {
			return errors.Join(err, readErr)
		}
		if info.PaymentIntent != p.PaymentIntent || info.IntentStatus != "canceled" {
			return errors.Join(err, billing.ErrIndeterminate)
		}
	}
	return s.finishPurchaseWithoutHold(ctx, p)
}

func (s *Server) nudgePurchase(id string) {
	select {
	case s.purchaseWake <- struct{}{}:
	default:
	}
}

func (s *Server) StartDomainPurchasePass(ctx context.Context) {
	if s.cfg.HostClaim {
		log.Printf("console: domain purchase pass: off on a host-claim console, where buying domains is off")
		return
	}
	// Without purchase configuration nothing is bought, but registrations
	// already held still get their expiry alerts (console.db only).
	purchases := s.cfg.Registrar != nil && s.cfg.ZoneHost != nil && s.billing != nil
	if !purchases {
		log.Printf("console: domain purchase pass: no registrar, DNS host or billing configured; only expiry alerts run")
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	var expiry domainExpiryDaily
	for {
		if ctx.Err() != nil {
			return
		}
		_ = s.jobs.Run(ctx, "StartDomainPurchasePass", func(ctx context.Context) error {
			var err error
			if purchases {
				err = s.domainPurchasePass(ctx)
			}
			return errors.Join(err, expiry.pass(ctx, s))
		})
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.purchaseWake:
		}
	}
}

func (s *Server) domainPurchasePass(ctx context.Context) error {
	purchases, err := s.store.LiveDomainPurchases()
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range purchases {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.advancePurchase(ctx, p.ID); err != nil {
			log.Printf("console: purchase %s: %v", p.ID, err)
			jobFailed(ctx, err)
			errs = append(errs, fmt.Errorf("purchase %s: %w", p.ID, err))
		}
	}
	if s.domainPurchaseReady() {
		// Ended transfers that still owe an alert or an owner email.
		if err := s.transferNoticesPass(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Server) purchaseOwnerNotice(ctx context.Context, acct *Account, p *DomainPurchase) {
	s.ownerNotice(ctx, acct, p.ID, fmt.Sprintf(domainPurchaseCopy.UnpaidSubject, p.Domain), domainPurchaseCopy.UnpaidBody)
}

func (s *Server) purchaseRefusalAlert(ctx context.Context, acct *Account, name, key, reason string) {
	if s.purchaseAlerts.allow(key) {
		s.purchaseAlert(ctx, acct, name, "", reason)
	}
}
