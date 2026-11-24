package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registrar"
)

// transferQuote is what a transfer would cost and the nameservers it would
// keep, read from public DNS at check (registration only, R13: a transfer
// never changes them).
type transferQuote struct {
	Quote       domainreg.Quote
	Nameservers []string
}

// transferPrice is a TLD's transfer price in currency: its transfer price
// when set for the currency, else its renewal price (spec §12.4).
func transferPrice(tld domainreg.TLD, currency string) int64 {
	if price, ok := tld.Transfer[currency]; ok {
		return price
	}
	return tld.Renew[currency]
}

// quoteTransfer checks that the account may transfer name in now and
// prices it, for country when given (the contact's; else the account's
// currency or the catalog's default). Every refusal comes before any
// payment.
func (s *Server) quoteTransfer(ctx context.Context, acct *Account, name string, country ...string) (transferQuote, *doorRefusal) {
	return s.admitDomainTransfer(ctx, acct, name, country...)
}

// admitDomainTransfer is admitDomainDoor plus a transfer's own checks, in
// order: the TLD must be in the catalog, marked transferable and priced in
// the account's currency; the shared check budget; the domain must not be
// registered here already (by any account) nor claimed by another account,
// nor have a live purchase; the registrar's transfer check and the catalog's
// transfer quote; no DS record at the parent (fail closed on an error); and
// nameservers readable from public DNS.
func (s *Server) admitDomainTransfer(ctx context.Context, acct *Account, name string, country ...string) (transferQuote, *doorRefusal) {
	a, ref := s.admitDomainDoor(ctx, acct, name, PurchaseKindTransfer, country...)
	if ref != nil {
		return transferQuote{}, ref
	}
	if a.own != nil {
		return transferQuote{Quote: domainreg.Quote{Domain: a.own.Domain, Currency: a.own.Currency, Price: a.own.Amount}, Nameservers: a.own.Nameservers}, nil
	}
	name = a.name
	if !a.offered || !a.tld.Transferable {
		return transferQuote{}, &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainTransferCopy["notOffered"]}
	}
	if transferPrice(a.tld, a.currency) <= 0 {
		return transferQuote{}, domainBuyStateRefusal("currency", http.StatusUnprocessableEntity)
	}
	if !s.domainChecks.allow(acct.ID) {
		return transferQuote{}, &doorRefusal{Status: http.StatusTooManyRequests, Msg: domainBuyCopy["rate"]}
	}
	registered, err := s.domainRegisteredHere(ctx, name)
	if err != nil {
		return transferQuote{}, purchaseUnavailable(PurchaseKindTransfer)
	}
	if registered {
		log.Printf("console: domain transfer: account=%s domain=%s reason=already registered here", acct.Sqid, name)
		return transferQuote{}, claimRefusal(name, domains.ErrHostUnavailable)
	}
	if ref := s.domainHostsRefusal(ctx, acct, name, PurchaseKindTransfer); ref != nil {
		return transferQuote{}, ref
	}
	if ref := s.liveDomainPurchaseRefusal(ctx, name); ref != nil {
		return transferQuote{}, ref
	}
	check, err := s.cfg.Registrar.CheckTransfer(ctx, name)
	if err != nil {
		if errors.Is(err, registrar.ErrSetup) {
			s.purchaseRefusalAlert(ctx, acct, name, "registrar-setup", err.Error())
		}
		log.Printf("console: domain transfer check %s: %v", name, err)
		return transferQuote{}, purchaseUnavailable(PurchaseKindTransfer)
	}
	q, err := s.cfg.DomainCatalog.QuoteTransfer(name, a.currency, check)
	if err != nil {
		return transferQuote{}, s.transferQuoteRefusal(ctx, acct, name, a.suffix, check, err)
	}
	signed, err := s.lookupDomainDS(ctx, name)
	if err != nil {
		log.Printf("console: domain transfer %s: DS lookup: %v", name, err)
		return transferQuote{}, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: domainTransferCopy["dnsUnread"]}
	}
	if signed {
		return transferQuote{}, &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainTransferCopy["dnssec"]}
	}
	ns, err := s.lookupDomainNS(ctx, name)
	if err != nil || len(ns) == 0 {
		log.Printf("console: domain transfer %s: nameservers: %d read, error %v", name, len(ns), err)
		return transferQuote{}, &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainTransferCopy["nameservers"]}
	}
	return transferQuote{Quote: q, Nameservers: ns}, nil
}

// transferQuoteRefusal is the plain refusal for a QuoteTransfer error. Why
// a domain cannot move now comes from the check's reason, never from the
// error's text.
func (s *Server) transferQuoteRefusal(ctx context.Context, acct *Account, name, suffix string, check registrar.TransferCheck, err error) *doorRefusal {
	switch {
	case errors.Is(err, domainreg.ErrNotTransferable):
		return transferNotNowRefusal(check.Reason)
	case errors.Is(err, domainreg.ErrPremium):
		return &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainBuyCopy["premium"]}
	case errors.Is(err, domainreg.ErrTLDNotOffered):
		return &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainTransferCopy["notOffered"]}
	case errors.Is(err, domainreg.ErrCostAboveCeiling):
		s.purchaseRefusalAlert(ctx, acct, name, "transfer-cost:"+suffix, "registrar transfer cost above ceiling")
	}
	log.Printf("console: domain transfer quote %s: %v", name, err)
	return purchaseUnavailable(PurchaseKindTransfer)
}

// maxAuthCode bounds the transfer code a start accepts.
const maxAuthCode = 256

// validAuthCode: present, bounded, and printable without spaces.
func validAuthCode(code string) bool {
	if code == "" || len(code) > maxAuthCode {
		return false
	}
	for _, r := range code {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

// startDomainTransfer starts a transfer in: the checks of quoteTransfer, the
// auth code and contact, then the shared start under the billing hold. A
// non-nil third result supplies the replacement quote for confirmation. An
// owner's live transfer of the name resumes at its stored price (its auth
// code is not replaced); a live purchase of the name is refused.
//
// authCode is a secret: it goes only into the purchase record, which clears
// it when the transfer is submitted or ends before that.
func (s *Server) startDomainTransfer(ctx context.Context, acct *Account, name, authCode string, contact purchaseContactSelection, principal string, confirmed domainreg.Quote) (*DomainPurchase, string, *domainreg.Quote, *doorRefusal) {
	defer s.planLock(acct)()
	c, saved, contactOK, err := s.purchaseContactFor(ctx, acct, contact)
	if err != nil {
		return nil, "", nil, purchaseUnavailable(PurchaseKindTransfer)
	}
	tq, ref := s.admitDomainTransfer(ctx, acct, name, c.Country)
	if ref != nil {
		return nil, "", nil, ref
	}
	q := tq.Quote
	own, ref := s.ownLivePurchaseOfKind(ctx, acct.ID, q.Domain, PurchaseKindTransfer)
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
	code := strings.TrimSpace(authCode)
	if !validAuthCode(code) {
		return nil, "", nil, &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainTransferCopy["authCode"]}
	}
	if !contactOK || c.Validate() != nil {
		return nil, "", nil, &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainBuyCopy["contactError"]}
	}
	tld := q.TLD
	return s.startPurchaseCheckout(ctx, acct, purchaseStart{Kind: PurchaseKindTransfer, Principal: principal, Confirmed: confirmed,
		Contact: c, Saved: saved, Price: func(currency string) int64 { return transferPrice(s.cfg.DomainCatalog.TLDs[tld], currency) },
		Details: purchaseDetails{AuthCode: code, Nameservers: tq.Nameservers}}, q)
}
