package console

// Buying a domain at the account (spec §11.4; Plan 2a Task 9): three steps,
// Name, App and Details and pay, then Checkout and the purchase card. Step
// state travels in the query and in hidden fields; nothing is stored until
// the last step starts the purchase, which checks everything again (the
// quote included: a changed price comes back for confirmation). Owners
// only, CSRF on every POST, and every refusal of a member, a stranger or
// another account's purchase is the same 404.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registrar"
)

// accountBuyView is one step of the buy page.
type accountBuyView struct {
	Step    string // "name", "app" or "pay"
	Base    string // the buy page; its forms post to Base and Base/check
	Eyebrow string
	Chips   []buyStepChip
	Name    string // the domain (as typed, on step 1)
	App     string // the chosen app; "" with NotYet
	NotYet  bool
	Country string
	Alert   string // a refusal or a request to choose, shown on the step

	// Step 1: the country, asked only when nothing else sets the currency.
	AskCountry bool
	Countries  []countryOption

	// Steps 2 and 3: the quote.
	Quote   domainreg.Quote
	PerYear string
	Back    string

	// Step 2.
	Apps         []buyAppChoice
	NotYetPicked bool
	PointNote    string

	// Step 3.
	Tiles        []domainTile
	Pick         contactPicker
	PriceChanged bool
}

// contactPicker is Registered to: the account's saved contacts, the most
// recently used first, and a new contact's fields. The buy page's step 3
// and the transfer form draw it with the contact_pick template.
type contactPicker struct {
	Contacts  []buyContactChoice
	NewPicked bool
	NewFields []domainBuyField
	Filter    bool // a filter over a long contact list
}

// Copy is the picker's words, for the template.
func (contactPicker) Copy() any { return accountBuyCopy }

type buyStepChip struct {
	N             int
	Label         string
	Done, Current bool
}

type buyAppChoice struct {
	App     string
	Checked bool
}

type buyContactChoice struct {
	ID, Name, Detail string
	Checked          bool
}

// buyContactFilterAt is the contact count above which step 3 offers a
// filter over the list.
const buyContactFilterAt = 5

// countryOptions is every country by name, with selected chosen.
func countryOptions(selected string) []countryOption {
	out := make([]countryOption, 0, len(countryNames))
	for code, name := range countryNames {
		out = append(out, countryOption{Code: code, Name: name, Selected: code == selected})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// buyStepURL is a step of the buy page. Only the parameters that are set
// travel, in a fixed order.
func buyStepURL(acct *Account, step, name, app string, notYet bool, country string) string {
	u := domainsBase(acct) + "/domains/buy?step=" + url.QueryEscape(step) + "&name=" + url.QueryEscape(name)
	if app != "" {
		u += "&app=" + url.QueryEscape(app)
	}
	if notYet {
		u += "&notyet=1"
	}
	if country != "" {
		u += "&country=" + url.QueryEscape(country)
	}
	return u
}

// domainBuyAccountGate is every buy and purchase door's gate: a member's
// session, CSRF on a POST, then the owner with buying configured (anyone
// else, and every owner when it is not, gets the neutral 404), then the
// domains rate ceiling. Plan 1's app gate, without the app.
func (s *Server) domainBuyAccountGate(w http.ResponseWriter, r *http.Request) (string, string, *Account, bool) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return "", "", nil, false
	}
	if r.Method == http.MethodPost && !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, domainBuyCopy["refused"], domainBuyCopy["csrf"])
		return "", "", nil, false
	}
	if role != RoleOwner || !s.domainBuyReady() {
		http.NotFound(w, r)
		return "", "", nil, false
	}
	if !s.allowDomains(Principal{Kind: PrincipalUser, Address: addr}, time.Now()) {
		s.renderDoorRefusal(w, r, &doorRefusal{Status: http.StatusTooManyRequests, Msg: domainBuyCopy["rate"]})
		return "", "", nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return addr, raw, acct, true
}

// buyStepQuote is the price steps 2 and 3 show and step 3 confirms: the
// catalog's, in the currency the purchase would choose (the account's,
// else the country's, else the most recently used contact's). It asks the
// registrar nothing; the purchase checks availability and the price again.
// An owner's purchase of the name already under way keeps its price.
func (s *Server) buyStepQuote(ctx context.Context, acct *Account, name, country string) (domainreg.Quote, *doorRefusal) {
	name, err := domainreg.Normalize(name)
	if err != nil {
		return domainreg.Quote{}, domainBuyErrorRefusal(err)
	}
	own, ref := s.ownLivePurchaseOfKind(ctx, acct.ID, name, PurchaseKindBuy)
	if ref != nil {
		return domainreg.Quote{}, ref
	}
	if own != nil {
		return domainreg.Quote{Domain: own.Domain, Currency: own.Currency, Price: own.Amount, PublicWhois: own.PublicWhois}, nil
	}
	suffix, _ := publicsuffix.PublicSuffix(name)
	tld, offered := s.cfg.DomainCatalog.TLDs[suffix]
	if !offered {
		return domainreg.Quote{}, domainBuyErrorRefusal(domainreg.ErrTLDNotOffered)
	}
	currency := s.domainCurrency(acct)
	if currency == "" {
		if country == "" {
			country = s.defaultQuoteCountry(acct)
		}
		if currency, err = s.billing.cfg.Book.ChooseCurrency("", country); err != nil {
			return domainreg.Quote{}, domainBuyStateRefusal("currency", http.StatusUnprocessableEntity)
		}
	}
	price := tld.Register[currency]
	if price <= 0 {
		return domainreg.Quote{}, domainBuyStateRefusal("currency", http.StatusUnprocessableEntity)
	}
	return domainreg.Quote{Domain: name, TLD: suffix, Currency: currency, Price: price, PublicWhois: tld.PublicWhois()}, nil
}

// newAccountBuyView is a step's view, its chips drawn.
func newAccountBuyView(acct *Account, step string) *accountBuyView {
	v := &accountBuyView{Step: step, Base: domainsBase(acct) + "/domains/buy",
		Eyebrow: domainsFill(domainsPageCopy.PageEyebrow, "{account}", acct.Name)}
	current := map[string]int{"name": 1, "app": 2, "pay": 3}[step]
	for i, label := range []string{accountBuyCopy.StepName, accountBuyCopy.StepApp, accountBuyCopy.StepPay} {
		v.Chips = append(v.Chips, buyStepChip{N: i + 1, Label: label, Done: i+1 < current, Current: i+1 == current})
	}
	return v
}

func (s *Server) renderAccountBuy(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, status int, v *accountBuyView) {
	p := s.accountPage(w, r, addr, raw, acct, RoleOwner)
	p.Title = domainBuyCopy["title"]
	p.ActiveNav = "domains"
	p.MobileParent = &navLink{Label: domainsPageCopy.Title, Href: p.Nav + "/domains"}
	p.AccountBuy = v
	s.render(w, status, "account_domain_buy", p)
}

// handleAccountDomainBuy is the buy page: step 1 by default, ?step=app or
// ?step=pay with the name. app= (from an app's Settings) preselects step 2
// and stays changeable; "Not yet" is notyet=1 with no app, and step 3 with
// neither is step 2 again, so no choice is ever made by default.
func (s *Server) handleAccountDomainBuy(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.domainBuyAccountGate(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	name, app, country := q.Get("name"), q.Get("app"), q.Get("country")
	notYet := q.Get("notyet") == "1"
	// Step 2's radios post one "choice": an app, or Not yet. It becomes
	// the step's own parameters.
	if choice := q.Get("choice"); choice != "" {
		app, notYet = "", choice == "notyet"
		if a, ok := strings.CutPrefix(choice, "app:"); ok {
			app = a
		}
		step := q.Get("step")
		if step != "app" {
			step = "pay"
		}
		http.Redirect(w, r, buyStepURL(acct, step, name, app, notYet, country), http.StatusSeeOther)
		return
	}
	step := q.Get("step")
	if step != "app" && step != "pay" {
		s.renderAccountBuy(w, r, addr, raw, acct, http.StatusOK, s.buyNameStep(r.Context(), acct, name, app, country))
		return
	}
	quote, ref := s.buyStepQuote(r.Context(), acct, name, country)
	if ref != nil {
		v := s.buyNameStep(r.Context(), acct, name, app, country)
		v.Alert = ref.Msg
		s.renderAccountBuy(w, r, addr, raw, acct, ref.Status, v)
		return
	}
	apps := s.domainActionApps(r.Context(), acct)
	chosen := notYet != (app != "") && (notYet || containsString(apps, app))
	if step == "app" || !chosen {
		v := s.buyAppStep(acct, quote, apps, app, notYet, country)
		if step == "pay" {
			v.Alert = accountBuyCopy.ChooseApp
		}
		s.renderAccountBuy(w, r, addr, raw, acct, http.StatusOK, v)
		return
	}
	v, err := s.buyPayStep(r.Context(), acct, quote, app, country, "", nil)
	if err != nil {
		s.renderDoorRefusal(w, r, domainBuyUnavailable())
		return
	}
	s.renderAccountBuy(w, r, addr, raw, acct, http.StatusOK, v)
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// buyNameStep is step 1. The country is asked only when neither the
// account's currency nor a saved contact sets the price's currency.
func (s *Server) buyNameStep(ctx context.Context, acct *Account, name, app, country string) *accountBuyView {
	v := newAccountBuyView(acct, "name")
	v.Name, v.App, v.Country = name, app, country
	if s.domainCurrency(acct) == "" {
		contacts, err := s.store.SavedContacts(ctx, acct.ID)
		if err != nil {
			log.Printf("console: domain buy %s: saved contacts: %v", acct.Sqid, err)
		}
		if err == nil && len(contacts) == 0 {
			v.AskCountry, v.Countries = true, countryOptions(country)
		}
	}
	return v
}

func quoteView(v *accountBuyView, q domainreg.Quote) {
	v.Quote, v.Name = q, q.Domain
	v.PerYear = domainsFill(accountBuyCopy.PerYear, "{price}", plans.FormatMinor(q.Currency, q.Price))
}

// buyAppStep is step 2: the account's apps that can take a domain, and Not
// yet. Nothing is picked unless app= named one of them or notyet=1.
func (s *Server) buyAppStep(acct *Account, q domainreg.Quote, apps []string, app string, notYet bool, country string) *accountBuyView {
	v := newAccountBuyView(acct, "app")
	quoteView(v, q)
	v.Country = country
	for _, a := range apps {
		v.Apps = append(v.Apps, buyAppChoice{App: a, Checked: !notYet && a == app})
	}
	v.NotYetPicked = notYet && app == ""
	v.PointNote = domainsFill(domainsPageCopy.PointNote, "{domain}", q.Domain)
	v.Back = domainsBase(acct) + "/domains/buy?name=" + url.QueryEscape(q.Domain)
	if app != "" {
		v.Back += "&app=" + url.QueryEscape(app)
	}
	if country != "" {
		v.Back += "&country=" + url.QueryEscape(country)
	}
	return v
}

// buyPayStep is step 3: the order and who the domain is registered to.
// picked is the contact chosen ("" for the most recently used, "new" for a
// new one), entered the new contact's fields as posted.
func (s *Server) buyPayStep(ctx context.Context, acct *Account, q domainreg.Quote, app, country, picked string, entered *registrar.Contact) (*accountBuyView, error) {
	v := newAccountBuyView(acct, "pay")
	quoteView(v, q)
	v.App, v.NotYet, v.Country = app, app == "", country
	v.Back = buyStepURL(acct, "app", q.Domain, app, app == "", country)
	price := domainTile{Label: accountBuyCopy.TilePrice, Value: plans.FormatMinor(q.Currency, q.Price),
		Detail: domainsFill(accountBuyCopy.PriceDetail, "{domain}", q.Domain)}
	points := domainTile{Label: accountBuyCopy.TilePointsAt, Value: app, Detail: domainsFill(accountBuyCopy.PointsAtDetail, "{domain}", q.Domain)}
	if app == "" {
		points.Value, points.Detail = accountBuyCopy.NotYet, accountBuyCopy.NotYetDetail
	}
	v.Tiles = []domainTile{price, points}
	pick, err := s.contactPicker(ctx, acct, picked, country, "buy-", entered)
	if err != nil {
		return nil, err
	}
	v.Pick = pick
	return v, nil
}

// contactPicker is the account's Registered to picker. picked is the
// contact chosen ("" for the most recently used, "new" for a new one),
// entered the new contact's fields as posted (nil for none, which starts
// them at country). Field IDs start with idPrefix.
func (s *Server) contactPicker(ctx context.Context, acct *Account, picked, country, idPrefix string, entered *registrar.Contact) (contactPicker, error) {
	contacts, err := s.store.SavedContacts(ctx, acct.ID)
	if err != nil {
		return contactPicker{}, err
	}
	var v contactPicker
	known := false
	for i, c := range contacts {
		checked := c.ID == picked || (picked == "" && i == 0)
		known = known || checked
		v.Contacts = append(v.Contacts, buyContactChoice{ID: c.ID, Checked: checked,
			Name: strings.TrimSpace(c.Contact.FirstName + " " + c.Contact.LastName), Detail: c.Contact.Email + " · " + c.Contact.Country})
	}
	v.NewPicked = !known
	v.Filter = len(contacts) > buyContactFilterAt
	contact := registrar.Contact{Country: country}
	if entered != nil {
		contact = *entered
	}
	fields := buyContactFields(contact)
	for i := range fields {
		fields[i].ID = idPrefix + fields[i].Name
		// Hidden behind a saved contact, the fields cannot be required in
		// HTML; the purchase checks a new contact itself.
		fields[i].Required = fields[i].Required && len(contacts) == 0
	}
	v.NewFields = fields
	return v, nil
}

// handleAccountDomainBuyCheck is step 1's search: it checks the name with
// the registrar (Plan 1's check, its refusals unchanged) and goes on to
// step 2.
func (s *Server) handleAccountDomainBuyCheck(w http.ResponseWriter, r *http.Request) {
	_, _, acct, ok := s.domainBuyAccountGate(w, r)
	if !ok {
		return
	}
	// The app only travels on to step 2's preselection; nothing here acts
	// on it.
	app, country := r.FormValue("app"), r.FormValue("country")
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	q, ref := s.checkDomainBuy(ctx, acct, r.FormValue("name"), country)
	if ref != nil {
		s.renderDoorRefusal(w, r, ref)
		return
	}
	http.Redirect(w, r, buyStepURL(acct, "app", q.Domain, app, false, country), http.StatusSeeOther)
}

// handleAccountDomainBuyPay is step 3's form: it starts the purchase
// (Plan 1's startDomainPurchase, every check again) and sends the owner to
// Checkout. A form with neither an app nor notyet=1 (or both) goes back to
// step 2 and starts nothing.
func (s *Server) handleAccountDomainBuyPay(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.domainBuyAccountGate(w, r)
	if !ok {
		return
	}
	name, app, country := r.FormValue("name"), r.FormValue("app"), r.FormValue("country")
	if notYet := r.FormValue("notyet") == "1"; notYet == (app != "") {
		http.Redirect(w, r, buyStepURL(acct, "app", name, app, false, country), http.StatusSeeOther)
		return
	}
	if s.refuseSuspended(w, r, acct, app) {
		return
	}
	if ref := s.customDomainRefusal(acct, name); ref != nil {
		s.renderDoorRefusal(w, r, ref)
		return
	}
	picked := r.FormValue("contact")
	entered := contactFromForm(r)
	sel := purchaseContactSelection{ID: picked}
	if picked == "new" {
		sel = purchaseContactSelection{New: &entered}
	}
	price, err := strconv.ParseInt(r.FormValue("price"), 10, 64)
	if err != nil {
		price = 0
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	p, checkout, changed, ref := s.startDomainPurchase(ctx, acct, app, name, sel, addr, domainreg.Quote{Currency: r.FormValue("currency"), Price: price, PublicWhois: r.FormValue("public_whois") == "1"})
	if changed != nil || (ref != nil && ref.Status == http.StatusUnprocessableEntity && ref.Msg == domainBuyCopy["contactError"]) {
		s.buyPayAgain(w, r, addr, raw, acct, changed, ref, app, country, picked, &entered)
		return
	}
	if ref != nil {
		s.renderDoorRefusal(w, r, ref)
		return
	}
	if checkout == "" {
		checkout = domainPurchaseURL(acct.Sqid, p.ID)
	}
	http.Redirect(w, r, checkout, http.StatusSeeOther)
}

// buyPayAgain is step 3 again, as posted: with the changed price to
// confirm (409), or the contact to correct (422).
func (s *Server) buyPayAgain(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, changed *domainreg.Quote, ref *doorRefusal, app, country, picked string, entered *registrar.Contact) {
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	var q domainreg.Quote
	if changed != nil {
		q = *changed
	} else {
		var qref *doorRefusal
		if q, qref = s.buyStepQuote(ctx, acct, r.FormValue("name"), country); qref != nil {
			s.renderDoorRefusal(w, r, qref)
			return
		}
	}
	if picked != "new" {
		entered = nil
	}
	v, err := s.buyPayStep(ctx, acct, q, app, country, picked, entered)
	if err != nil {
		s.renderDoorRefusal(w, r, domainBuyUnavailable())
		return
	}
	v.Alert, v.PriceChanged = ref.Msg, changed != nil
	s.renderAccountBuy(w, r, addr, raw, acct, ref.Status, v)
}

// ---- the purchase card --------------------------------------------------------

// accountPurchase reads the path's purchase for the gate's account: an
// unknown one and another account's are the same 404.
func (s *Server) accountPurchase(w http.ResponseWriter, r *http.Request, acct *Account) *DomainPurchase {
	return s.purchaseForAccount(w, r, acct, "")
}

// handleAccountDomainPurchase is a purchase's card: Plan 1's, at the
// account, the page Checkout returns to.
func (s *Server) handleAccountDomainPurchase(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.domainBuyAccountGate(w, r)
	if !ok {
		return
	}
	p := s.accountPurchase(w, r, acct)
	if p == nil {
		return
	}
	var checkout string
	if p.State == PurchaseAwaitingPayment && p.CheckoutSession != "" && time.Now().Before(p.CheckoutExpires) {
		ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
		defer cancel()
		info, err := s.billing.cfg.Provider.PaymentCheckout(ctx, p.CheckoutSession)
		if err == nil && info.Status == "open" {
			checkout = info.URL
		}
	}
	var domainState string
	// A transfer's card never says whether the domain is live: it points
	// at no app, and its DNS is hosted elsewhere.
	if p.State == PurchaseDone && purchaseKindOf(p) == PurchaseKindBuy {
		ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
		defer cancel()
		domainState = s.purchaseDomainState(ctx, acct, p)
	}
	s.renderPurchaseCard(w, r, addr, raw, acct, &domainBuyView{Purchase: p, DomainState: domainState, CheckoutURL: checkout,
		PollURL: domainPurchaseURL(acct.Sqid, p.ID) + "/status"})
}

// handleAccountDomainPurchaseStatus is the card's poll. A purchase whose
// app went away reads as having none from the moment it knows, so the
// card stops saying it is connecting the domain to that app.
func (s *Server) handleAccountDomainPurchaseStatus(w http.ResponseWriter, r *http.Request) {
	_, _, acct, ok := s.domainBuyAccountGate(w, r)
	if !ok {
		return
	}
	p := s.accountPurchase(w, r, acct)
	if p == nil {
		return
	}
	if p.Unpointing {
		cp := *p
		cp.App = ""
		p = &cp
	}
	s.writeDomainPurchaseStatus(w, r, acct, p)
}

// ---- saved contacts -------------------------------------------------------------

// contactsGate is the saved-contact doors' gate: a member's session, CSRF,
// then the owner (anyone else gets the neutral 404). Saved contacts are
// personal data, so they stay editable and removable even while buying is
// not configured.
func (s *Server) contactsGate(w http.ResponseWriter, r *http.Request) (*Account, bool) {
	_, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return nil, false
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, domainBuyCopy["refused"], domainBuyCopy["csrf"])
		return nil, false
	}
	if role != RoleOwner {
		http.NotFound(w, r)
		return nil, false
	}
	return acct, true
}

func contactsBack(acct *Account) string { return domainsBase(acct) + "/domains#contacts" }

// savedContactOf is the path's saved contact of acct, or nil after the
// neutral 404 (an unknown contact and another account's are the same).
func (s *Server) savedContactOf(w http.ResponseWriter, r *http.Request, acct *Account) *SavedContact {
	c, err := s.store.SavedContact(r.Context(), acct.ID, r.PathValue("id"))
	if err != nil {
		log.Printf("console: saved contact %s: %v", acct.Sqid, err)
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Error", accountBuyCopy.ContactFailed)
		return nil
	}
	if c == nil {
		http.NotFound(w, r)
	}
	return c
}

func (s *Server) handleDomainContactAdd(w http.ResponseWriter, r *http.Request) {
	acct, ok := s.contactsGate(w, r)
	if !ok {
		return
	}
	c := contactFromForm(r)
	switch {
	case c.Validate() != nil:
		s.setFlash(w, "err", domainBuyCopy["contactError"])
	default:
		if _, err := s.store.AddSavedContact(r.Context(), acct.ID, c, time.Now()); err != nil {
			log.Printf("console: add saved contact %s: %v", acct.Sqid, err)
			s.setFlash(w, "err", accountBuyCopy.ContactFailed)
		} else {
			s.setFlash(w, "ok", accountBuyCopy.ContactAdded)
		}
	}
	http.Redirect(w, r, contactsBack(acct), http.StatusSeeOther)
}

// handleDomainContactEdit saves a contact's new details. The store bumps
// its version and clears its registrar handle, so purchases started from
// now on use the new details; purchases already started keep their copy.
func (s *Server) handleDomainContactEdit(w http.ResponseWriter, r *http.Request) {
	acct, ok := s.contactsGate(w, r)
	if !ok {
		return
	}
	saved := s.savedContactOf(w, r, acct)
	if saved == nil {
		return
	}
	c := contactFromForm(r)
	if c.Validate() != nil {
		s.setFlash(w, "err", domainBuyCopy["contactError"])
		http.Redirect(w, r, contactsBack(acct), http.StatusSeeOther)
		return
	}
	err := s.store.EditSavedContact(r.Context(), acct.ID, saved.ID, c)
	switch {
	case errors.Is(err, ErrSavedContactNotFound):
		http.NotFound(w, r)
		return
	case err != nil:
		log.Printf("console: edit saved contact %s: %v", acct.Sqid, err)
		s.setFlash(w, "err", accountBuyCopy.ContactFailed)
	default:
		s.setFlash(w, "ok", accountBuyCopy.ContactSaved)
	}
	http.Redirect(w, r, contactsBack(acct), http.StatusSeeOther)
}

func (s *Server) handleDomainContactRemove(w http.ResponseWriter, r *http.Request) {
	acct, ok := s.contactsGate(w, r)
	if !ok {
		return
	}
	err := s.store.RemoveSavedContact(r.Context(), acct.ID, r.PathValue("id"))
	switch {
	case errors.Is(err, ErrSavedContactNotFound):
		http.NotFound(w, r)
		return
	case err != nil:
		log.Printf("console: remove saved contact %s: %v", acct.Sqid, err)
		s.setFlash(w, "err", accountBuyCopy.ContactFailed)
	default:
		s.setFlash(w, "ok", accountBuyCopy.ContactRemoved)
	}
	http.Redirect(w, r, contactsBack(acct), http.StatusSeeOther)
}
