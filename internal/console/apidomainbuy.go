package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registrar"
)

// Account-scoped doors share the domains ceiling without requiring an app URL.
func (s *Server) domainBuyAPIGate(w http.ResponseWriter, r *http.Request) (string, *Account, bool) {
	if !s.apiPerson(w, r) {
		return "", nil, false
	}
	addr, acct, ok := s.apiAccount(w, r)
	if !ok {
		return "", nil, false
	}
	role, err := s.store.Role(acct.ID, addr)
	if err != nil || role != RoleOwner || !s.domainBuyReady() {
		http.NotFound(w, r)
		return "", nil, false
	}
	p, _ := principalFrom(r.Context())
	if !s.allowDomains(p, time.Now()) {
		jsonError(w, 429, domainBuyCopy["rate"])
		return "", nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return addr, acct, true
}

func (s *Server) checkDomainBuy(ctx context.Context, acct *Account, name, country string) (domainreg.Quote, *doorRefusal) {
	country, ref := s.quoteCountry(acct, country)
	if ref != nil {
		return domainreg.Quote{}, ref
	}
	return s.admitDomainBuy(ctx, acct, name, country)
}

// quoteCountry is the country a check prices for: the request's (two
// capital letters, else the contact refusal), or defaultQuoteCountry's.
func (s *Server) quoteCountry(acct *Account, country string) (string, *doorRefusal) {
	if country != "" && (len(country) != 2 || country[0] < 'A' || country[0] > 'Z' || country[1] < 'A' || country[1] > 'Z') {
		return "", &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainBuyCopy["contactError"]}
	}
	if country == "" {
		country = s.defaultQuoteCountry(acct)
	}
	return country, nil
}

// defaultQuoteCountry is the country a quote assumes when the request names
// none: the most recently used saved contact's, else "" (the catalog's
// default currency). A failed read is "" too: the quote is only a default,
// and the purchase confirms the price again under the billing hold.
func (s *Server) defaultQuoteCountry(acct *Account) string {
	contacts, err := s.store.SavedContacts(context.Background(), acct.ID)
	if err != nil {
		log.Printf("console: domain quote %s: saved contacts: %v", acct.Sqid, err)
		return ""
	}
	if len(contacts) == 0 {
		return ""
	}
	return contacts[0].Contact.Country
}

func (s *Server) liveDomainPurchaseRefusal(ctx context.Context, name string) *doorRefusal {
	var live bool
	if err := s.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM domain_purchases WHERE domain=? AND `+liveDomainPurchaseSQL+`)`, name).Scan(&live); err != nil {
		return domainBuyUnavailable()
	}
	if live {
		return claimRefusal(name, domains.ErrHostUnavailable)
	}
	return nil
}

func (s *Server) handleAPIDomainCheck(w http.ResponseWriter, r *http.Request) {
	_, acct, ok := s.domainBuyAPIGate(w, r)
	if !ok {
		return
	}
	var in struct {
		Name    string `json:"name"`
		Country string `json:"country"`
	}
	if !readJSONStrictLimit(w, r, &in, 8<<10) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	q, ref := s.checkDomainBuy(ctx, acct, in.Name, in.Country)
	if ref != nil {
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	writeJSON(w, 200, buyQuoteJSON(q))
}

func (s *Server) handleAPIDomainPurchase(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.domainBuyAPIGate(w, r)
	if !ok {
		return
	}
	var in struct {
		Name      string             `json:"name"`
		App       string             `json:"app"`
		NotYet    bool               `json:"not_yet"`
		Contact   *registrar.Contact `json:"contact"`
		ContactID string             `json:"contact_id"`
		Currency  string             `json:"currency"`
		Price     int64              `json:"price"`
		// PublicWhois confirms the check's public_whois was shown.
		PublicWhois bool `json:"public_whois"`
	}
	if !readJSONStrictLimit(w, r, &in, 16<<10) {
		return
	}
	// An unpointed domain is never a silent default (§11.4): no app needs
	// not_yet, and not_yet takes no app. Refused before anything is read.
	if (in.App == "") != in.NotYet {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": domainAPICopy.ChooseApp, "code": "app"})
		return
	}
	if s.refuseSuspended(w, r, acct, in.App) {
		return
	}
	if ref := s.customDomainRefusal(acct, in.Name); ref != nil {
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	sel, ref := s.apiContactSelection(ctx, acct, in.ContactID, in.Contact, PurchaseKindBuy)
	if ref != nil {
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	p, checkout, changed, ref := s.startDomainPurchase(ctx, acct, in.App, in.Name, sel, addr, domainreg.Quote{Currency: in.Currency, Price: in.Price, PublicWhois: in.PublicWhois})
	if changed != nil {
		out := buyQuoteJSON(*changed)
		out["error"], out["code"] = ref.Msg, "price_changed"
		writeJSON(w, http.StatusConflict, out)
		return
	}
	if ref != nil {
		if ref.Status == 422 && ref.Msg == domainBuyCopy["contactError"] {
			writeJSON(w, 422, map[string]string{"error": ref.Msg, "code": "contact"})
			return
		}
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	writeJSON(w, 200, map[string]any{"id": p.ID, "checkout_url": checkout, "state": p.State})
}

// apiContactSelection is who an API start registers the domain to. A
// request names a saved contact (contact_id), a new one, or neither: then
// the most recently used saved contact, and with none saved the contact
// refusal asks for one. Both is the contact refusal.
func (s *Server) apiContactSelection(ctx context.Context, acct *Account, id string, contact *registrar.Contact, kind PurchaseKind) (purchaseContactSelection, *doorRefusal) {
	sel := purchaseContactSelection{ID: id, New: contact}
	if contact != nil || id != "" {
		return sel, nil
	}
	contacts, err := s.store.SavedContacts(ctx, acct.ID)
	if err != nil {
		return sel, purchaseUnavailable(kind)
	}
	if len(contacts) > 0 {
		sel.ID = contacts[0].ID
	}
	return sel, nil
}

// handleAPIDomainTransferCheck is POST .../domains/transfers/check
// {"name","country"}: what moving the domain here would cost and the
// nameservers it keeps (quoteTransfer), or why it cannot move. country is
// optional, as the buy check's: it prices for the contact the CLI will
// use. It writes nothing.
func (s *Server) handleAPIDomainTransferCheck(w http.ResponseWriter, r *http.Request) {
	_, acct, ok := s.domainBuyAPIGate(w, r)
	if !ok {
		return
	}
	var in struct {
		Name    string `json:"name"`
		Country string `json:"country"`
	}
	if !readJSONStrictLimit(w, r, &in, 8<<10) {
		return
	}
	country, ref := s.quoteCountry(acct, in.Country)
	if ref != nil {
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	tq, ref := s.quoteTransfer(ctx, acct, in.Name, country)
	if ref != nil {
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	writeJSON(w, 200, map[string]any{"domain": tq.Quote.Domain, "price": tq.Quote.Price, "currency": tq.Quote.Currency, "nameservers": tq.Nameservers})
}

// handleAPIDomainTransferStart is POST .../domains/transfers: it starts a
// transfer in by name (startDomainTransfer, every check again; unlike the
// browser's door no address need be attached) and answers its Checkout
// link. The transfer code travels only in this body and is never in an
// answer or a log line. A refusal the CLI can put right carries a code:
// auth_code, contact, or price_changed with the price to confirm.
func (s *Server) handleAPIDomainTransferStart(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.domainBuyAPIGate(w, r)
	if !ok {
		return
	}
	var in struct {
		Name      string             `json:"name"`
		AuthCode  string             `json:"auth_code"`
		Contact   *registrar.Contact `json:"contact"`
		ContactID string             `json:"contact_id"`
		Currency  string             `json:"currency"`
		Price     int64              `json:"price"`
	}
	if !readJSONStrictLimit(w, r, &in, 16<<10) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	sel, ref := s.apiContactSelection(ctx, acct, in.ContactID, in.Contact, PurchaseKindTransfer)
	if ref != nil {
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	p, checkout, changed, ref := s.startDomainTransfer(ctx, acct, in.Name, in.AuthCode, sel, addr, domainreg.Quote{Currency: in.Currency, Price: in.Price})
	if changed != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": domainBuyStateRefusal("priceChanged", http.StatusConflict).Msg, "code": "price_changed", "domain": changed.Domain, "currency": changed.Currency, "price": changed.Price})
		return
	}
	if ref != nil {
		code := ""
		if ref.Status == http.StatusUnprocessableEntity {
			switch ref.Msg {
			case domainBuyCopy["contactError"]:
				code = "contact"
			case domainTransferCopy["authCode"]:
				code = "auth_code"
			}
		}
		if code != "" {
			writeJSON(w, ref.Status, map[string]string{"error": ref.Msg, "code": code})
			return
		}
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	writeJSON(w, 200, map[string]any{"id": p.ID, "checkout_url": checkout, "state": p.State})
}

type domainPurchaseReply struct {
	ID string `json:"id"`
	// Kind is "buy" or "transfer": a transfer's card draws its own stages.
	Kind PurchaseKind `json:"kind"`
	// Stage is a transfer's card stage (transferStageKey): what it has
	// recorded, which can change within one state. Absent for a purchase.
	Stage string `json:"stage,omitempty"`
	// Money is a failed transfer's transferMoneyKey: not_charged, refunded
	// or refunded_outside. Absent otherwise.
	Money string `json:"money,omitempty"`
	// Refund is, beside Money refunded or refunded_outside, what the refund
	// returned in minor units of Currency: the captured total, tax
	// included. Absent otherwise.
	Refund      int64         `json:"refund,omitempty"`
	Currency    string        `json:"currency,omitempty"`
	Domain      string        `json:"domain"`
	App         string        `json:"app"`
	State       PurchaseState `json:"state"`
	Reason      string        `json:"reason"`
	DomainState string        `json:"domain_state"`
	// Pointed is false for a purchase with no app: bought with Not yet, or
	// one whose app went away (Unpointing, then Reason "app_gone"). Its
	// domain_state stays empty, so a waiting caller ends at done.
	Pointed bool `json:"pointed"`
}

func (s *Server) purchaseForAccount(w http.ResponseWriter, r *http.Request, acct *Account, app string) *DomainPurchase {
	p, err := s.store.DomainPurchase(r.PathValue("id"))
	if err != nil {
		writeDoorRefusalJSON(w, r, domainBuyUnavailable())
		return nil
	}
	if p == nil || p.AccountID != acct.ID || (app != "" && p.App != app) {
		http.NotFound(w, r)
		return nil
	}
	return p
}
func (s *Server) writeDomainPurchaseStatus(w http.ResponseWriter, r *http.Request, acct *Account, p *DomainPurchase) {
	s.nudgePurchase(p.ID)
	out := domainPurchaseReply{ID: p.ID, Kind: purchaseKindOf(p), Domain: p.Domain, App: p.App, State: p.State, Reason: p.Reason, Pointed: !purchaseNoApp(p)}
	if out.Kind == PurchaseKindTransfer {
		out.Stage = transferStageKey(p)
		if p.State == PurchaseFailed {
			out.Money = transferMoneyKey(p)
			if out.Money == "refunded" || out.Money == "refunded_outside" {
				out.Refund, out.Currency = transferRefundAmount(p), p.Currency
			}
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	out.DomainState = s.purchaseDomainState(ctx, acct, p)
	writeJSON(w, 200, out)
}

func (s *Server) purchaseDomainState(ctx context.Context, acct *Account, p *DomainPurchase) string {
	c, err := domains.GetClaim(ctx, s.cfg.Releases, p.Domain)
	if err == nil && c.Account == acct.Sqid && c.App == p.App {
		now := time.Now()
		return s.domainItem(ctx, *c, aliasReadings(ctx, s.cfg.Releases, now), warmRecord(ctx, s.cfg.Releases, c.Host), s.dnsTargets(ctx), now, c.Wildcard && s.delegationZone != "").State
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return StateUnknown
	}
	return ""
}
func (s *Server) handleAPIDomainPurchaseStatus(w http.ResponseWriter, r *http.Request) {
	_, acct, ok := s.domainBuyAPIGate(w, r)
	if !ok {
		return
	}
	p := s.purchaseForAccount(w, r, acct, "")
	if p == nil {
		return
	}
	s.writeDomainPurchaseStatus(w, r, acct, p)
}

// domainListAPIGate is the account list's gate (Plan 2a): a person who is
// any member of the account, under the domains rate ceiling. It does not
// need domainBuyReady: a domain registered elsewhere needs nothing bought.
func (s *Server) domainListAPIGate(w http.ResponseWriter, r *http.Request) (string, *Account, bool) {
	if !s.apiPerson(w, r) {
		return "", nil, false
	}
	addr, acct, ok := s.apiAccount(w, r)
	if !ok {
		return "", nil, false
	}
	role, err := s.store.RoleContext(r.Context(), acct.ID, addr)
	if err != nil || role == "" {
		http.NotFound(w, r)
		return "", nil, false
	}
	p, _ := principalFrom(r.Context())
	if !s.allowDomains(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, domainBuyCopy["rate"])
		return "", nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return role, acct, true
}

type apiDomainAddress struct {
	Host    string `json:"host"`
	App     string `json:"app"`
	InTrash bool   `json:"in_trash"`
	State   string `json:"state"`
}

type apiDomainPurchaseRef struct {
	ID    string        `json:"id,omitempty"` // owners only: the status door is theirs
	State PurchaseState `json:"state"`
	// Kind is "buy" or "transfer" (a transfer in under way).
	Kind PurchaseKind `json:"kind"`
}

type apiAccountDomain struct {
	Domain  string     `json:"domain"`
	Bought  bool       `json:"bought"`
	Expires *time.Time `json:"expires,omitempty"`
	// DNSElsewhere: registered here with no zone here (moved in by a
	// transfer), so there is nothing to point; its addresses are attached
	// to apps instead.
	DNSElsewhere bool                  `json:"dns_elsewhere,omitempty"`
	Purchase     *apiDomainPurchaseRef `json:"purchase,omitempty"`
	Addresses    []apiDomainAddress    `json:"addresses"`
}

// handleAPIAccountDomains is GET /api/cli/accounts/{account}/domains: the
// Domains page's cards (accountDomains) for `carlos domains list`.
func (s *Server) handleAPIAccountDomains(w http.ResponseWriter, r *http.Request) {
	role, acct, ok := s.domainListAPIGate(w, r)
	if !ok {
		return
	}
	cards, err := s.accountDomains(r.Context(), acct)
	if err != nil {
		log.Printf("console: api domains %s: %v", acct.Sqid, err)
		jsonError(w, http.StatusServiceUnavailable, domainAPICopy.Unread)
		return
	}
	out := make([]apiAccountDomain, 0, len(cards))
	for _, c := range cards {
		d := apiAccountDomain{Domain: c.Domain, Addresses: make([]apiDomainAddress, 0, len(c.Addresses))}
		if c.Registration != nil {
			d.Bought = true
			expires := c.Registration.Expires.UTC()
			d.Expires = &expires
			d.DNSElsewhere = c.Registration.ZoneID == ""
		}
		if c.Purchase != nil {
			d.Purchase = &apiDomainPurchaseRef{State: c.Purchase.State, Kind: purchaseKindOf(c.Purchase)}
			if role == RoleOwner {
				d.Purchase.ID = c.Purchase.ID
			}
		}
		for _, a := range c.Addresses {
			d.Addresses = append(d.Addresses, apiDomainAddress{Host: a.Host, App: a.App, InTrash: a.AppInTrash, State: a.State})
		}
		out = append(out, d)
	}
	writeJSON(w, http.StatusOK, map[string]any{"domains": out})
}

// ---- saved contacts (Plan 2a): the owner's ----

// domainContactsAPIGate is the saved-contact doors' gate, the API twin of
// the browser's contactsGate: a person (the bearer credential stands in
// for the browser's CSRF check), the owner (anyone else gets the neutral
// 404) and the domains rate ceiling. Saved contacts are personal data, so
// it does not need domainBuyReady: they stay listable and removable while
// buying is off. The routes keep gateNoHostClaim, as the browser's do.
func (s *Server) domainContactsAPIGate(w http.ResponseWriter, r *http.Request) (*Account, bool) {
	if !s.apiPerson(w, r) {
		return nil, false
	}
	addr, acct, ok := s.apiAccount(w, r)
	if !ok {
		return nil, false
	}
	role, err := s.store.RoleContext(r.Context(), acct.ID, addr)
	if err != nil || role != RoleOwner {
		http.NotFound(w, r)
		return nil, false
	}
	p, _ := principalFrom(r.Context())
	if !s.allowDomains(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, domainBuyCopy["rate"])
		return nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return acct, true
}

type apiSavedContact struct {
	ID       string            `json:"id"`
	Contact  registrar.Contact `json:"contact"`
	LastUsed *time.Time        `json:"last_used,omitempty"`
}

func apiSavedContactOf(c SavedContact) apiSavedContact {
	out := apiSavedContact{ID: c.ID, Contact: c.Contact}
	if !c.LastUsed.IsZero() {
		lu := c.LastUsed.UTC()
		out.LastUsed = &lu
	}
	return out
}

func writeContactRefusal(w http.ResponseWriter) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": domainBuyCopy["contactError"], "code": "contact"})
}

// handleAPIDomainContacts is GET .../domains/contacts: most recently used
// first, the order a purchase with no contact picks from. billing_currency
// is the account's own billing currency, "" while none is set (a quote then
// prices in the book's default): the CLI's contact form infers a default
// country from it only when one is set.
func (s *Server) handleAPIDomainContacts(w http.ResponseWriter, r *http.Request) {
	acct, ok := s.domainContactsAPIGate(w, r)
	if !ok {
		return
	}
	contacts, err := s.store.SavedContacts(r.Context(), acct.ID)
	if err != nil {
		log.Printf("console: api saved contacts %s: %v", acct.Sqid, err)
		writeDoorRefusalJSON(w, r, domainBuyUnavailable())
		return
	}
	out := make([]apiSavedContact, 0, len(contacts))
	for _, c := range contacts {
		out = append(out, apiSavedContactOf(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"contacts": out, "billing_currency": s.domainCurrency(acct)})
}

func (s *Server) handleAPIDomainContactAdd(w http.ResponseWriter, r *http.Request) {
	acct, ok := s.domainContactsAPIGate(w, r)
	if !ok {
		return
	}
	var c registrar.Contact
	if !readJSONStrictLimit(w, r, &c, 16<<10) {
		return
	}
	if c.Validate() != nil {
		writeContactRefusal(w)
		return
	}
	sc, err := s.store.AddSavedContact(r.Context(), acct.ID, c, time.Now())
	if err != nil {
		log.Printf("console: api add saved contact %s: %v", acct.Sqid, err)
		writeDoorRefusalJSON(w, r, domainBuyUnavailable())
		return
	}
	writeJSON(w, http.StatusOK, apiSavedContactOf(sc))
}

// handleAPIDomainContactEdit is PUT .../domains/contacts/{id}. The store
// bumps the version and clears the registrar handle; purchases already
// started keep their frozen copy.
func (s *Server) handleAPIDomainContactEdit(w http.ResponseWriter, r *http.Request) {
	acct, ok := s.domainContactsAPIGate(w, r)
	if !ok {
		return
	}
	var c registrar.Contact
	if !readJSONStrictLimit(w, r, &c, 16<<10) {
		return
	}
	if c.Validate() != nil {
		writeContactRefusal(w)
		return
	}
	id := r.PathValue("id")
	err := s.store.EditSavedContact(r.Context(), acct.ID, id, c)
	switch {
	case errors.Is(err, ErrSavedContactNotFound):
		http.NotFound(w, r)
	case err != nil:
		log.Printf("console: api edit saved contact %s: %v", acct.Sqid, err)
		writeDoorRefusalJSON(w, r, domainBuyUnavailable())
	default:
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "contact": c})
	}
}

func (s *Server) handleAPIDomainContactRemove(w http.ResponseWriter, r *http.Request) {
	acct, ok := s.domainContactsAPIGate(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	err := s.store.RemoveSavedContact(r.Context(), acct.ID, id)
	switch {
	case errors.Is(err, ErrSavedContactNotFound):
		http.NotFound(w, r)
	case err != nil:
		log.Printf("console: api remove saved contact %s: %v", acct.Sqid, err)
		writeDoorRefusalJSON(w, r, domainBuyUnavailable())
	default:
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "removed": true})
	}
}

// buyQuoteJSON is a buy quote's answer. public_whois is present only when
// the ending has no WHOIS privacy.
func buyQuoteJSON(q domainreg.Quote) map[string]any {
	out := map[string]any{"domain": q.Domain, "price": q.Price, "currency": q.Currency, "available": true}
	if q.PublicWhois {
		out["public_whois"] = true
	}
	return out
}
