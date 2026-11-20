package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/zonehost"
	"golang.org/x/net/publicsuffix"
)

func (s *Server) domainBuyReady() bool {
	return s.domainPurchaseReady() && s.cfg.DomainCatalog != nil && s.cfg.DomainCatalog.DailyCap > 0
}

func (s *Server) domainPurchaseReady() bool {
	return s.cfg.Registrar != nil && s.cfg.ZoneHost != nil && s.cfg.Releases != nil && s.billing != nil && s.billing.ready.Load()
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
	if ref := s.linkedDomainBuyRefusal(ctx, acct); ref != nil {
		return domainreg.Quote{}, ref
	}
	if !s.domainBuyReady() {
		return domainreg.Quote{}, &doorRefusal{Status: http.StatusNotFound}
	}
	if ref := s.customDomainRefusal(acct, name); ref != nil {
		if ref.Status == http.StatusConflict {
			return domainreg.Quote{}, domainBuyStateRefusal("plan", http.StatusConflict)
		}
		return domainreg.Quote{}, ref
	}
	name, err := domainreg.Normalize(name)
	if err != nil {
		return domainreg.Quote{}, domainBuyErrorRefusal(err)
	}
	own, err := s.ownLiveDomainPurchase(ctx, acct.ID, name)
	if err != nil {
		return domainreg.Quote{}, domainBuyUnavailable()
	}
	if own != nil {
		return domainreg.Quote{Domain: own.Domain, Currency: own.Currency, Price: own.Amount}, nil
	}
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return domainreg.Quote{}, domainBuyStateRefusal("billingSetup", http.StatusServiceUnavailable)
	}
	currency := ""
	if b != nil {
		currency = b.Currency
	}
	if currency == "" {
		location := ""
		if len(country) > 0 {
			location = country[0]
		}
		currency, err = s.billing.cfg.Book.ChooseCurrency("", location)
		if err != nil {
			return domainreg.Quote{}, domainBuyStateRefusal("currency", http.StatusUnprocessableEntity)
		}
	}
	suffix, _ := publicsuffix.PublicSuffix(name)
	tld, offered := s.cfg.DomainCatalog.TLDs[suffix]
	if !offered {
		return domainreg.Quote{}, domainBuyErrorRefusal(domainreg.ErrTLDNotOffered)
	}
	if tld.Register[currency] <= 0 {
		return domainreg.Quote{}, domainBuyStateRefusal("currency", http.StatusUnprocessableEntity)
	}
	if !s.domainChecks.allow(acct.ID) {
		return domainreg.Quote{}, &doorRefusal{Status: http.StatusTooManyRequests, Msg: domainBuyCopy["rate"]}
	}
	a, err := s.cfg.Registrar.Check(ctx, name)
	if err != nil {
		return domainreg.Quote{}, s.domainBuyRegistrarRefusal(ctx, acct, name, err)
	}
	if !a.Available {
		return domainreg.Quote{}, claimRefusal(name, domains.ErrHostUnavailable)
	}
	for _, host := range []string{name, "www." + name} {
		if s.domainHostDenied(host, acct.Sqid) {
			return domainreg.Quote{}, claimRefusal(host, domains.ErrHostUnavailable)
		}
		if ref := s.heldElsewhere(ctx, host, acct.Sqid, ""); ref != nil {
			if ref.Status == http.StatusConflict {
				log.Printf("console: domain purchase: account=%s domain=%s reason=claim held elsewhere", acct.Sqid, name)
			}
			return domainreg.Quote{}, ref
		}
		_, err := domains.GetClaim(ctx, s.cfg.Releases, host)
		if err == nil {
			log.Printf("console: domain purchase: account=%s domain=%s reason=claim held elsewhere", acct.Sqid, name)
			return domainreg.Quote{}, claimRefusal(host, domains.ErrHostUnavailable)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return domainreg.Quote{}, domainBuyUnavailable()
		}
	}
	if ref := s.liveDomainPurchaseRefusal(ctx, name); ref != nil {
		return domainreg.Quote{}, ref
	}
	q, err := s.cfg.DomainCatalog.Quote(name, currency, a)
	if errors.Is(err, domainreg.ErrCostAboveCeiling) {
		s.purchaseRefusalAlert(ctx, acct, name, "cost:"+suffix, "registrar cost above ceiling")
	}
	if err != nil {
		return domainreg.Quote{}, domainBuyErrorRefusal(err)
	}
	return q, nil
}

// A non-nil third result supplies the replacement quote for confirmation.
func (s *Server) startDomainPurchase(ctx context.Context, acct *Account, app, name string, c registrar.Contact, principal string, confirmed domainreg.Quote) (*DomainPurchase, string, *domainreg.Quote, *doorRefusal) {
	// Serialize starts so a concurrent buyer resumes the winning checkout.
	defer s.planLock(acct)()
	q, ref := s.admitDomainBuy(ctx, acct, name, c.Country)
	if ref != nil {
		return nil, "", nil, ref
	}
	name = q.Domain
	own, err := s.ownLiveDomainPurchase(ctx, acct.ID, name)
	if err != nil {
		return nil, "", nil, domainBuyUnavailable()
	}
	if own != nil {
		if confirmed.Currency != q.Currency || confirmed.Price != q.Price {
			return nil, "", &q, domainBuyStateRefusal("priceChanged", http.StatusConflict)
		}
		p, link, ref := s.resumeDomainPurchase(ctx, own)
		return p, link, nil, ref
	}

	exists, err := s.store.HasAppIn(acct.ID, app)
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
	if err := c.Validate(); err != nil {
		return nil, "", nil, &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainBuyCopy["contactError"]}
	}
	h, release, err := s.holdBilling(acct)
	if err != nil {
		return nil, "", nil, domainBuyStateRefusal("billingSetup", http.StatusServiceUnavailable)
	}
	// Choose and confirm under the same hold that creates the customer. A
	// subscription may have fixed currency since admission read the account.
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		release()
		return nil, "", nil, domainBuyStateRefusal("billingSetup", http.StatusServiceUnavailable)
	}
	if b != nil && b.Currency != "" {
		q.Currency = b.Currency
	}
	q.Price = s.cfg.DomainCatalog.TLDs[q.TLD].Register[q.Currency]
	if q.Price <= 0 {
		release()
		return nil, "", nil, domainBuyStateRefusal("currency", http.StatusUnprocessableEntity)
	}
	if confirmed.Currency != q.Currency || confirmed.Price != q.Price {
		release()
		return nil, "", &q, domainBuyStateRefusal("priceChanged", http.StatusConflict)
	}
	count, err := s.store.PurchasesToday(acct.ID, time.Now())
	if err != nil {
		release()
		return nil, "", nil, domainBuyUnavailable()
	}
	if count >= s.cfg.DomainCatalog.DailyCap {
		release()
		return nil, "", nil, &doorRefusal{Status: http.StatusTooManyRequests, Msg: domainPurchaseCopy.DailyCap}
	}
	balance, err := s.cfg.Registrar.Balance(ctx)
	if err != nil {
		release()
		return nil, "", nil, s.domainBuyRegistrarRefusal(ctx, acct, name, err)
	}
	if balance.Currency != q.Cost.Currency || balance.Minor < q.Cost.Minor {
		s.purchaseRefusalAlert(ctx, acct, name, "balance", "registrar balance")
		release()
		return nil, "", nil, domainBuyUnavailable()
	}
	_, err = s.paymentCustomerLocked(h, s.billingClock(ctx), acct, c.Country, c.PostalCode, true)
	release()
	if err != nil {
		log.Printf("console: domain buy billing %s: %v", acct.Sqid, err)
		return nil, "", nil, domainBuyStateRefusal("billingSetup", http.StatusServiceUnavailable)
	}
	now := time.Now().UTC()
	p := DomainPurchase{ID: newDomainPurchaseID(), AccountID: acct.ID, Domain: q.Domain, App: app, Currency: q.Currency, Amount: q.Price,
		State: PurchaseAwaitingPayment, CheckoutExpires: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now,
		purchaseDetails: purchaseDetails{Principal: principal, Contact: c}}
	err = s.store.withAutoAppSQL(ctx, acct.ID, app, "sql.CreateDomainPurchase", func(st *Store) error { return st.CreateDomainPurchase(p) })
	if errors.Is(err, ErrDomainPurchaseLive) {
		own, readErr := s.ownLiveDomainPurchase(ctx, acct.ID, name)
		if readErr != nil {
			return nil, "", nil, domainBuyUnavailable()
		}
		if own != nil {
			if confirmed.Currency != own.Currency || confirmed.Price != own.Amount {
				changed := domainreg.Quote{Domain: own.Domain, Currency: own.Currency, Price: own.Amount}
				return nil, "", &changed, domainBuyStateRefusal("priceChanged", http.StatusConflict)
			}
			p, link, ref := s.resumeDomainPurchase(ctx, own)
			return p, link, nil, ref
		}
		return nil, "", nil, claimRefusal(name, domains.ErrHostUnavailable)
	}
	if err != nil {
		return nil, "", nil, domainBuyUnavailable()
	}
	purchase, link, ref := s.resumeDomainPurchase(ctx, &p)
	return purchase, link, nil, ref
}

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

func (s *Server) purchaseCheckout(ctx context.Context, p *DomainPurchase) (string, error) {
	provider := s.billing.cfg.Provider
	if p.CheckoutSession != "" {
		info, err := provider.PaymentCheckout(ctx, p.CheckoutSession)
		if err != nil || info.Status != "open" || !time.Now().Before(p.CheckoutExpires) {
			return "", err
		}
		return info.URL, nil
	}
	if !time.Now().Before(p.CheckoutExpires) && p.CheckoutPrepared != nil {
		if time.Now().Before(p.CheckoutExpires.Add(time.Hour)) {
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
	if !time.Now().Before(p.CheckoutExpires) {
		if p.CheckoutPrepared != nil {
			return "", billing.ErrIndeterminate
		}
		return "", s.movePurchase(ctx, p, PurchaseExpired, nil)
	}
	if p.OwnerHandle == "" {
		_, existing, err := s.store.DomainContact(p.AccountID)
		if err != nil {
			return "", err
		}
		handle, err := s.cfg.Registrar.EnsureContact(ctx, existing, p.Contact)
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
	}
	if p.CheckoutPrepared == nil {
		if err := s.store.SetDomainContact(p.AccountID, p.Contact, p.OwnerHandle); err != nil {
			return "", err
		}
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
		back := s.cfg.Origin + domainPurchaseURL(acct.Sqid, p.App, p.ID)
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
	return info.URL, nil
}

func (s *Server) purchaseMutation(ctx context.Context, p *DomainPurchase, call func(context.Context) error) error {
	acct, err := s.store.AccountByID(p.AccountID)
	if err != nil {
		return err
	}
	if acct == nil {
		return sql.ErrNoRows
	}
	var stepErr error
	err = s.claimAppMutation(ctx, acct, p.App, "domain-purchase", func(ctx context.Context) error {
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
	})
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

		source := s.cfg.DomainApex
		if source == nil {
			source = zonehost.StaticApex(s.dnsTargets(ctx).EdgeIPs)
		}
		apex, err := source.ApexTargets(ctx)
		if err != nil {
			return err
		}
		m := zonehost.ManagedSet{Apex: apex, WWW: true}
		if s.cfg.DomainProof {
			for _, host := range []string{p.Domain, "www." + p.Domain} {
				txt := s.domainChallenge(host, acct.Sqid)
				m.TXT = append(m.TXT, zonehost.TXT{Name: txt.Name, Value: txt.Value})
			}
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
		// Reserve this revision before either attach; capacity refusals do not count as attempts.
		if err := s.movePurchase(ctx, p, p.State, nil); err != nil {
			return err
		}
		for _, host := range []string{p.Domain, "www." + p.Domain} {
			_, ref := s.attachDomain(ctx, acct, p.App, host, "", "", p.Principal)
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
		return s.movePurchase(ctx, p, PurchaseDone, func(p *DomainPurchase) { p.Reason = ""; p.Attempts++ })
	}
	return nil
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

	r, err := s.cfg.Registrar.Register(ctx, registrar.Registration{Domain: p.Domain, Years: 1, Nameservers: s.cfg.ZoneHost.Nameservers(), OwnerHandle: p.OwnerHandle, Key: p.ID})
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
	if r.Domain != p.Domain || r.RegistrarID == "" {
		return registrar.ErrIndeterminate
	}
	// Insert before advancing; after a crash the matching row is the same registration.
	err := s.store.AddDomainRegistration(DomainRegistration{Domain: p.Domain, AccountID: p.AccountID, RegistrarID: r.RegistrarID, ZoneID: p.ZoneID, Expires: r.Expires, AutoRenew: true})
	if err != nil {
		var account int64
		var registrarID, zoneID string
		readErr := s.store.db.QueryRow(`SELECT account_id,registrar_id,zone_id FROM domain_registrations WHERE domain=?`, p.Domain).Scan(&account, &registrarID, &zoneID)
		if readErr != nil || account != p.AccountID || registrarID != r.RegistrarID || zoneID != p.ZoneID {
			return err
		}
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
	if s.cfg.Registrar == nil || s.cfg.ZoneHost == nil || s.billing == nil {
		return
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		_ = s.jobs.Run(ctx, "StartDomainPurchasePass", s.domainPurchasePass)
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
	return errors.Join(errs...)
}

var pageDomainPurchase = alerting.Page

func (s *Server) purchaseAlert(ctx context.Context, acct *Account, domain, id, reason string) {
	log.Printf("console: domain purchase: account=%s domain=%s purchase=%s reason=%s", acct.Sqid, domain, id, reason)
	body := fmt.Sprintf(domainPurchaseCopy.OperatorBody, domain, id, acct.Sqid, reason)
	if err := pageDomainPurchase(ctx, alerting.LevelWarning, domainPurchaseCopy.OperatorSubject, body); err != nil {
		log.Printf("console: purchase %s: operator alert: %v", id, err)
		jobFailed(ctx, err)
	}
}

func (s *Server) purchaseOwnerNotice(ctx context.Context, acct *Account, p *DomainPurchase) {
	members, err := s.store.Members(acct.ID)
	if err != nil {
		log.Printf("console: purchase %s: owners: %v", p.ID, err)
		jobFailed(ctx, err)
		return
	}
	subject := fmt.Sprintf(domainPurchaseCopy.UnpaidSubject, p.Domain)
	body := domainPurchaseCopy.UnpaidBody
	for _, member := range members {
		if member.Role != RoleOwner {
			continue
		}
		if _, err := s.deliver(ctx, member.Name, subject, body, 8*time.Second); err != nil {
			log.Printf("console: purchase %s: owner notice: %v", p.ID, err)
			jobFailed(ctx, err)
		}
	}
}

func (s *Server) purchaseRefusalAlert(ctx context.Context, acct *Account, name, key, reason string) {
	if s.purchaseAlerts.allow(key) {
		s.purchaseAlert(ctx, acct, name, "", reason)
	}
}
