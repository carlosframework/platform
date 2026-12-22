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

	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registrar"
	"golang.org/x/net/publicsuffix"
)

// What buying a domain and transferring one in share: admission, the
// kind-aware resume, the claim checks, the start under the billing hold,
// recording a registration, and the owner's email.

// purchaseKindOf is p's kind; a row written before kinds is a buy.
func purchaseKindOf(p *DomainPurchase) PurchaseKind {
	if p.Kind == "" {
		return PurchaseKindBuy
	}
	return p.Kind
}

// purchaseUnavailable is the kind's "unavailable right now" refusal.
func purchaseUnavailable(kind PurchaseKind) *doorRefusal {
	if kind == PurchaseKindTransfer {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: domainTransferCopy["unavailable"]}
	}
	return domainBuyUnavailable()
}

// domainAdmission is what admitDomainDoor established: the normalised name,
// the account's currency, and the name's TLD in the catalog (offered false
// when it is not there). own is the owner's live purchase of the name, of
// this kind, which the caller resumes at its stored price.
type domainAdmission struct {
	name, currency, suffix string
	tld                    domainreg.TLD
	offered                bool
	own                    *DomainPurchase
}

// admitDomainDoor is the start of every buy and transfer door after owner
// or person authorization, in this order: a linked account is refused
// (platform accounts spec §8: starting creates a payment customer, and a
// linked account never gets one); 404 when buying is off; the custom-domain
// entitlement; the name; the owner's live purchase of it (of another kind:
// the neutral refusal, never a resume); the currency; the TLD.
func (s *Server) admitDomainDoor(ctx context.Context, acct *Account, name string, kind PurchaseKind, country ...string) (domainAdmission, *doorRefusal) {
	if ref := s.linkedDomainBuyRefusal(ctx, acct); ref != nil {
		return domainAdmission{}, ref
	}
	if !s.domainBuyReady() {
		return domainAdmission{}, &doorRefusal{Status: http.StatusNotFound}
	}
	if ref := s.customDomainRefusal(acct, name); ref != nil {
		return domainAdmission{}, ref
	}
	name, err := domainreg.Normalize(name)
	if err != nil {
		return domainAdmission{}, domainBuyErrorRefusal(err)
	}
	own, ref := s.ownLivePurchaseOfKind(ctx, acct.ID, name, kind)
	if ref != nil {
		return domainAdmission{}, ref
	}
	if own != nil {
		return domainAdmission{name: name, own: own}, nil
	}
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		return domainAdmission{}, domainBuyStateRefusal("billingSetup", http.StatusServiceUnavailable)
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
			return domainAdmission{}, domainBuyStateRefusal("currency", http.StatusUnprocessableEntity)
		}
	}
	suffix, _ := publicsuffix.PublicSuffix(name)
	tld, offered := s.cfg.DomainCatalog.TLDs[suffix]
	return domainAdmission{name: name, currency: currency, suffix: suffix, tld: tld, offered: offered}, nil
}

// ownLivePurchaseOfKind is the account's live purchase of name when it is of
// kind. A live purchase of the other kind is the neutral refusal: a buy
// never resumes a transfer, nor a transfer a buy.
func (s *Server) ownLivePurchaseOfKind(ctx context.Context, account int64, name string, kind PurchaseKind) (*DomainPurchase, *doorRefusal) {
	own, err := s.ownLiveDomainPurchase(ctx, account, name)
	if err != nil {
		return nil, purchaseUnavailable(kind)
	}
	if own != nil && purchaseKindOf(own) != kind {
		log.Printf("console: domain purchase: domain=%s reason=a live purchase of another kind", name)
		return nil, claimRefusal(name, domains.ErrHostUnavailable)
	}
	return own, nil
}

// domainHostsRefusal checks the apex and www against platform names and
// existing claims. Buying refuses every existing claim. A transfer refuses
// only another account's: this account's own claims (its apps', live, in
// Trash or purged) are expected on a domain registered elsewhere, and the
// transfer leaves them alone (spec §12.3, builder check T4).
func (s *Server) domainHostsRefusal(ctx context.Context, acct *Account, name string, kind PurchaseKind) *doorRefusal {
	for _, host := range []string{name, "www." + name} {
		if s.domainHostDenied(host, acct.Sqid) {
			return claimRefusal(host, domains.ErrHostUnavailable)
		}
		if kind == PurchaseKindTransfer {
			c, err := domains.GetClaim(ctx, s.cfg.Releases, host)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return purchaseUnavailable(kind)
			}
			if err == nil && c != nil && c.Account == acct.Sqid {
				continue
			}
			if ref := s.heldElsewhere(ctx, host, acct.Sqid, ""); ref != nil {
				return ref
			}
			if err == nil {
				log.Printf("console: domain transfer: account=%s domain=%s reason=claim held elsewhere", acct.Sqid, name)
				return claimRefusal(host, domains.ErrHostUnavailable)
			}
			continue
		}
		if ref := s.heldElsewhere(ctx, host, acct.Sqid, ""); ref != nil {
			if ref.Status == http.StatusConflict {
				log.Printf("console: domain purchase: account=%s domain=%s reason=claim held elsewhere", acct.Sqid, name)
			}
			return ref
		}
		_, err := domains.GetClaim(ctx, s.cfg.Releases, host)
		if err == nil {
			log.Printf("console: domain purchase: account=%s domain=%s reason=claim held elsewhere", acct.Sqid, name)
			return claimRefusal(host, domains.ErrHostUnavailable)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return domainBuyUnavailable()
		}
	}
	return nil
}

// purchaseStart is a start that passed admission and its own checks.
type purchaseStart struct {
	Kind           PurchaseKind
	App, Principal string
	Confirmed      domainreg.Quote
	Contact        registrar.Contact
	Saved          *SavedContact
	Price          func(currency string) int64 // the catalog's price for this kind
	Details        purchaseDetails             // kind-specific details; the contact fields are set on insert
}

// startPurchaseCheckout is the start's second half: under the billing hold
// it confirms the currency and price, applies the daily cap and the
// registrar balance, creates the payment customer, writes the purchase and
// opens its Checkout. A concurrent start of the same name resumes the
// winner's purchase when it is of this kind.
func (s *Server) startPurchaseCheckout(ctx context.Context, acct *Account, ps purchaseStart, q domainreg.Quote) (*DomainPurchase, string, *domainreg.Quote, *doorRefusal) {
	name := q.Domain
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
	q.Price = ps.Price(q.Currency)
	if q.Price <= 0 {
		release()
		return nil, "", nil, domainBuyStateRefusal("currency", http.StatusUnprocessableEntity)
	}
	if ps.Confirmed.Currency != q.Currency || ps.Confirmed.Price != q.Price {
		release()
		return nil, "", &q, domainBuyStateRefusal("priceChanged", http.StatusConflict)
	}
	count, err := s.store.PurchasesToday(acct.ID, time.Now())
	if err != nil {
		release()
		return nil, "", nil, purchaseUnavailable(ps.Kind)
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
		return nil, "", nil, purchaseUnavailable(ps.Kind)
	}
	_, err = s.paymentCustomerLocked(h, s.billingClock(ctx), acct, ps.Contact.Country, ps.Contact.PostalCode, true)
	if err != nil {
		release()
		log.Printf("console: domain buy billing %s: %v", acct.Sqid, err)
		return nil, "", nil, domainBuyStateRefusal("billingSetup", http.StatusServiceUnavailable)
	}
	p, err := s.insertDomainPurchaseLocked(ctx, acct, ps, q)
	release()
	if errors.Is(err, ErrDomainPurchaseLive) {
		own, ref := s.ownLivePurchaseOfKind(ctx, acct.ID, name, ps.Kind)
		if ref != nil {
			return nil, "", nil, ref
		}
		if own != nil {
			if ps.Confirmed.Currency != own.Currency || ps.Confirmed.Price != own.Amount {
				changed := domainreg.Quote{Domain: own.Domain, Currency: own.Currency, Price: own.Amount, PublicWhois: own.PublicWhois}
				return nil, "", &changed, domainBuyStateRefusal("priceChanged", http.StatusConflict)
			}
			if own.PublicWhois && !ps.Confirmed.PublicWhois {
				return nil, "", nil, domainBuyStateRefusal("publicWhois", http.StatusUnprocessableEntity)
			}
			p, link, ref := s.resumeDomainPurchase(ctx, own)
			return p, link, nil, ref
		}
		return nil, "", nil, claimRefusal(name, domains.ErrHostUnavailable)
	}
	if err != nil {
		return nil, "", nil, purchaseUnavailable(ps.Kind)
	}
	purchase, link, ref := s.resumeDomainPurchase(ctx, p)
	return purchase, link, nil, ref
}

// recordPurchaseRegistration records r as p's registration, idempotently:
// when an earlier attempt already wrote the same registration (same
// account, registrar ID and zone), that row stands, given the frozen
// registrant if it predates registrants. zoneID is "" for a transferred
// domain, which has no hosted zone. The registrant is the purchase's frozen
// contact, never the saved one.
func (s *Server) recordPurchaseRegistration(ctx context.Context, p *DomainPurchase, r registrar.Registered, zoneID string, autoRenew bool) error {
	if r.Domain != p.Domain || r.RegistrarID == "" {
		return registrar.ErrIndeterminate
	}
	err := s.store.AddDomainRegistration(DomainRegistration{Domain: p.Domain, AccountID: p.AccountID, RegistrarID: r.RegistrarID, ZoneID: zoneID, Expires: r.Expires, AutoRenew: autoRenew, Registrant: p.Contact})
	if err == nil {
		return nil
	}
	var account int64
	var registrarID, storedZone string
	readErr := s.store.db.QueryRowContext(ctx, `SELECT account_id,registrar_id,zone_id FROM domain_registrations WHERE domain=?`, p.Domain).Scan(&account, &registrarID, &storedZone)
	if readErr != nil || account != p.AccountID || registrarID != r.RegistrarID || storedZone != zoneID {
		return err
	}
	// The row an earlier attempt wrote may predate registrants.
	registrant, jsonErr := registrantJSON(p.Contact)
	if jsonErr != nil {
		return jsonErr
	}
	if _, err := s.store.db.ExecContext(ctx, `UPDATE domain_registrations SET registrant=? WHERE domain=? AND account_id=? AND registrant='{}'`, registrant, p.Domain, p.AccountID); err != nil {
		return err
	}
	return nil
}

// domainRegisteredHere reports whether any account holds a registration
// for domain.
func (s *Server) domainRegisteredHere(ctx context.Context, domain string) (bool, error) {
	var n int
	err := s.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM domain_registrations WHERE domain=?`, domain).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return n > 0, err
}

// ownerNotice emails every owner of acct, best effort: a failure is logged
// and fails the job.
func (s *Server) ownerNotice(ctx context.Context, acct *Account, id, subject, body string) {
	if err := s.ownerNoticeErr(ctx, acct, id, subject, body); err != nil {
		log.Printf("console: purchase %s: owner notice: %v", id, err)
		jobFailed(ctx, err)
	}
}

// ownerNoticeErr emails every owner of acct and says whether every email
// was delivered (the caller logs what was not).
func (s *Server) ownerNoticeErr(ctx context.Context, acct *Account, id, subject, body string) error {
	members, err := s.store.Members(acct.ID)
	if err != nil {
		return fmt.Errorf("owners: %w", err)
	}
	var errs []error
	for _, member := range members {
		if member.Role != RoleOwner {
			continue
		}
		if _, err := s.deliver(ctx, member.Name, subject, body, 8*time.Second); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
