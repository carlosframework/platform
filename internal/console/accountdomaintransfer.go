package console

// Moving a domain registered elsewhere here (spec §12.3; transfers in,
// Task 9): the transfer form and its start door. The form shows what the
// move costs and the nameservers it keeps (quoteTransfer, which checks
// everything a start would before any payment), and asks for the transfer
// code and who the domain is registered to. The start checks everything
// again (the quote included: a changed price comes back for confirmation)
// and sends the owner to Checkout; the purchase card follows the move.
//
// Owners only, CSRF on the post, and every refusal of a member, a stranger
// or a console with buying off is the buy door's neutral 404
// (domainBuyAccountGate). The transfer code is a secret: it is read only
// from the post's body, never from its URL, and a form shown again after a
// refusal never carries it back.

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registrar"
)

// accountTransferView is the transfer form, or the page that says why the
// domain cannot move (Refused).
type accountTransferView struct {
	Eyebrow, Title string
	Action, Back   string // the form posts to Action; Back is the domain's page
	Alert          string
	// Refused is a refusal before payment: the form is not drawn, only why.
	// Retry offers Check again, which asks again.
	Refused, Retry bool

	Quote       domainreg.Quote
	Tiles       []domainTile
	Nameservers []transferNS
	BeforeNote  string
	Pick        contactPicker
}

// transferNS is one nameserver the move keeps, with the words before it
// ("", ", " or " and ") so the template draws the list as a sentence.
type transferNS struct{ Before, Name string }

// domainTransferURL is the transfer form for domain.
func domainTransferURL(acct *Account, domain string) string {
	return domainsBase(acct) + "/domains/transfer/" + url.PathEscape(domain)
}

// transferNoRetry is the refusals asking again cannot change soon: the
// form offers Back only.
var transferNoRetry = map[string]bool{
	domainTransferCopy["notOffered"]:       true,
	domainTransferCopy["dnssec"]:           true,
	domainTransferNotNow["not_registered"]: true,
	domainBuyCopy["premium"]:               true,
}

func newAccountTransferView(acct *Account, name string) *accountTransferView {
	if n, err := domainreg.Normalize(name); err == nil {
		name = n
	}
	return &accountTransferView{
		Eyebrow: domainsFill(domainsPageCopy.PageEyebrow, "{account}", acct.Name),
		Title:   domainsFill(transferFormCopy.Title, "{domain}", name),
		Action:  domainTransferURL(acct, name), Back: domainPageURL(acct, name),
		BeforeNote: domainsFill(transferFormCopy.BeforeNote, "{domain}", name),
	}
}

func (s *Server) renderAccountTransfer(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, status int, v *accountTransferView) {
	p := s.accountPage(w, r, addr, raw, acct, RoleOwner)
	p.Title = v.Title
	p.ActiveNav = "domains"
	p.MobileParent = &navLink{Label: domainsPageCopy.Title, Href: p.Nav + "/domains"}
	p.AccountTransfer = v
	s.render(w, status, "account_domain_transfer", p)
}

// renderTransferRefusal is the form's page for a refusal before payment:
// the refusal's own line, Back, and Check again unless asking again cannot
// help. A 404 is the neutral 404.
func (s *Server) renderTransferRefusal(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, name string, ref *doorRefusal) {
	if ref.Status == http.StatusNotFound {
		http.NotFound(w, r)
		return
	}
	setNoCapacityRetryAfter(w, ref)
	v := newAccountTransferView(acct, name)
	v.Refused, v.Retry, v.Alert = true, !transferNoRetry[ref.Msg], ref.Msg
	s.renderAccountTransfer(w, r, addr, raw, acct, ref.Status, v)
}

// transferFormView is the form for tq. picked and entered are as for
// contactPicker.
func (s *Server) transferFormView(ctx context.Context, acct *Account, tq transferQuote, picked string, entered *registrar.Contact) (*accountTransferView, error) {
	q := tq.Quote
	v := newAccountTransferView(acct, q.Domain)
	v.Quote = q
	c := transferFormCopy
	v.Tiles = []domainTile{
		{Label: c.TilePrice, Value: plans.FormatMinor(q.Currency, q.Price), Detail: c.PriceDetail},
		{Label: c.TileTakes, Value: c.TakesValue, Detail: c.TakesDetail},
	}
	for i, ns := range tq.Nameservers {
		before := ", "
		switch {
		case i == 0:
			before = ""
		case i == len(tq.Nameservers)-1:
			before = c.And
		}
		v.Nameservers = append(v.Nameservers, transferNS{Before: before, Name: ns})
	}
	pick, err := s.contactPicker(ctx, acct, picked, "", "transfer-", entered)
	if err != nil {
		return nil, err
	}
	v.Pick = pick
	return v, nil
}

// transferDoorServes is the browser doors' visibility check, before any
// admission check: they serve only a domain on the account's Domains page
// that is registered elsewhere, attached to its apps, or one this account
// has started a transfer of before (live or ended). Anything else, another account's domain, one the account does
// not use or one registered here, is the neutral 404, the same bytes
// whatever the reason. (Transfer by name, with admission's own neutral
// refusal, is the CLI's.)
func (s *Server) transferDoorServes(ctx context.Context, w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, name string) bool {
	domain := domainRegistrable(name)
	if domain == "" {
		http.NotFound(w, r)
		return false
	}
	card, err := s.accountDomain(ctx, acct, domain)
	if err != nil {
		log.Printf("console: domain transfer %s/%s: %v", acct.Sqid, domain, err)
		s.renderTransferRefusal(w, r, addr, raw, acct, domain, purchaseUnavailable(PurchaseKindTransfer))
		return false
	}
	if card != nil && card.Registration != nil {
		http.NotFound(w, r)
		return false
	}
	if card != nil && len(card.Addresses) > 0 {
		return true
	}
	// No address attached here: this account's own transfer of the domain,
	// live or ended (one started from the CLI, or whose addresses were
	// detached since), still opens the form, so its card's Try again works.
	mine, err := s.store.AccountHasTransferOf(ctx, acct.ID, domain)
	if err != nil {
		log.Printf("console: domain transfer %s/%s: %v", acct.Sqid, domain, err)
		s.renderTransferRefusal(w, r, addr, raw, acct, domain, purchaseUnavailable(PurchaseKindTransfer))
		return false
	}
	if !mine {
		http.NotFound(w, r)
		return false
	}
	return true
}

// handleAccountDomainTransfer is the transfer form for the path's domain,
// priced and checked by quoteTransfer, or why it cannot move.
func (s *Server) handleAccountDomainTransfer(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.domainBuyAccountGate(w, r)
	if !ok {
		return
	}
	name := r.PathValue("domain")
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if !s.transferDoorServes(ctx, w, r, addr, raw, acct, name) {
		return
	}
	tq, ref := s.quoteTransfer(ctx, acct, name)
	if ref != nil {
		s.renderTransferRefusal(w, r, addr, raw, acct, name, ref)
		return
	}
	v, err := s.transferFormView(ctx, acct, tq, "", nil)
	if err != nil {
		s.renderTransferRefusal(w, r, addr, raw, acct, name, purchaseUnavailable(PurchaseKindTransfer))
		return
	}
	s.renderAccountTransfer(w, r, addr, raw, acct, http.StatusOK, v)
}

// handleAccountDomainTransferStart is the form's post: it starts the
// transfer (startDomainTransfer, every check again) and sends the owner to
// Checkout. A changed price (409), a refused code or contact (422) shows
// the form again; any other refusal shows why.
func (s *Server) handleAccountDomainTransferStart(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.domainBuyAccountGate(w, r)
	if !ok {
		return
	}
	name := r.PathValue("domain")
	visible, cancelVisible := context.WithTimeout(r.Context(), 20*time.Second)
	serves := s.transferDoorServes(visible, w, r, addr, raw, acct, name)
	cancelVisible()
	if !serves {
		return
	}
	picked := r.PostFormValue("contact")
	entered := contactFromForm(r)
	sel := purchaseContactSelection{ID: picked}
	if picked == "new" {
		sel = purchaseContactSelection{New: &entered}
	}
	price, err := strconv.ParseInt(r.PostFormValue("price"), 10, 64)
	if err != nil {
		price = 0
	}
	confirmed := domainreg.Quote{Currency: r.PostFormValue("currency"), Price: price}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	// PostFormValue: the body only. A code in the URL is no code.
	p, checkout, changed, ref := s.startDomainTransfer(ctx, acct, name, r.PostFormValue("auth_code"), sel, addr, confirmed)
	if changed != nil || transferFormRefusal(ref) {
		if ref == nil {
			ref = domainBuyStateRefusal("priceChanged", http.StatusConflict)
		}
		s.transferFormAgain(w, r, addr, raw, acct, name, changed, ref, picked, &entered)
		return
	}
	if ref != nil {
		s.renderTransferRefusal(w, r, addr, raw, acct, name, ref)
		return
	}
	if checkout == "" {
		checkout = domainPurchaseURL(acct.Sqid, p.ID)
	}
	http.Redirect(w, r, checkout, http.StatusSeeOther)
}

// transferFormRefusal is a refusal the form itself can put right: the
// transfer code or the contact.
func transferFormRefusal(ref *doorRefusal) bool {
	return ref != nil && ref.Status == http.StatusUnprocessableEntity &&
		(ref.Msg == domainTransferCopy["authCode"] || ref.Msg == domainBuyCopy["contactError"])
}

// transferFormAgain is the form again, as posted but for the transfer code,
// which is never drawn back: with the changed price to confirm, or the
// refusal to put right. It quotes again, for the nameservers.
func (s *Server) transferFormAgain(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, name string, changed *domainreg.Quote, ref *doorRefusal, picked string, entered *registrar.Contact) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	tq, qref := s.quoteTransfer(ctx, acct, name)
	if qref != nil {
		s.renderTransferRefusal(w, r, addr, raw, acct, name, qref)
		return
	}
	if changed != nil {
		tq.Quote.Currency, tq.Quote.Price = changed.Currency, changed.Price
	}
	if picked != "new" {
		entered = nil
	}
	v, err := s.transferFormView(ctx, acct, tq, picked, entered)
	if err != nil {
		s.renderTransferRefusal(w, r, addr, raw, acct, name, purchaseUnavailable(PurchaseKindTransfer))
		return
	}
	v.Alert = ref.Msg
	s.renderAccountTransfer(w, r, addr, raw, acct, ref.Status, v)
}
