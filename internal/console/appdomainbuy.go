package console

// The purchase card (Plan 1, account-scoped since Plan 2a Task 9) and the
// old app-scoped buy routes, which now only redirect to the account's.

import (
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/carlosframework/platform/internal/registrar"
)

type domainBuyField struct {
	ID, Name, Label, Value string
	Type, Autocomplete     string
	Required               bool
	Options                []countryOption // the country select; nil for a text input
	Choose                 string          // the select's empty option
}

// countryOption is one country in a select.
type countryOption struct {
	Code, Name string
	Selected   bool
}

// domainBuyView is the purchase card's page.
type domainBuyView struct {
	PollURL     string
	CheckoutURL string
	Back        string // the account's domains
	Point       string // the domain's page: where it points now, or Point while it points nowhere
	PointLabel  string
	Purchase    *DomainPurchase
	DomainState string
	Card        domainPurchaseCard
	// Stages and StagesNoApp are the card's script's maps; NoApp starts it
	// on the second, which it also moves to once the purchase reads no app.
	Stages, StagesNoApp map[PurchaseState]domainPurchaseStage
	NoApp               bool
	CardCopy            map[string]string
}

type domainPurchaseStage struct {
	Kind  string
	Steps [4]string
}

var domainPurchaseStages = map[PurchaseState]domainPurchaseStage{
	PurchaseAwaitingPayment: {Kind: "awaiting"},
	PurchaseAuthorised:      {Kind: "progress", Steps: [4]string{"done", "active", "pending", "pending"}},
	PurchaseZoneReady:       {Kind: "progress", Steps: [4]string{"done", "active", "pending", "pending"}},
	PurchaseRegistering:     {Kind: "progress", Steps: [4]string{"done", "active", "pending", "pending"}},
	PurchaseRegistered:      {Kind: "progress", Steps: [4]string{"done", "done", "active", "pending"}},
	PurchaseCaptured:        {Kind: "progress", Steps: [4]string{"done", "done", "active", "pending"}},
	PurchaseDone:            {Kind: "progress", Steps: [4]string{"done", "done", "done", "active"}},
	PurchaseFailed:          {Kind: "failed"},
	PurchaseExpired:         {Kind: "expired"},
	PurchaseUnpaid:          {Kind: "unpaid"},
	"live":                  {Kind: "live", Steps: [4]string{"done", "done", "done", "done"}},
}

// domainPurchaseStagesNoApp is the card for a purchase pointed at no app:
// "Not yet", or an app that went away before it was pointed (Unpointing).
// Two steps, then "ready to point at an app"; it never says it is
// connecting the domain to an app.
var domainPurchaseStagesNoApp = map[PurchaseState]domainPurchaseStage{
	PurchaseAwaitingPayment: {Kind: "awaiting"},
	PurchaseAuthorised:      {Kind: "progressNoApp", Steps: [4]string{"done", "active"}},
	PurchaseZoneReady:       {Kind: "progressNoApp", Steps: [4]string{"done", "active"}},
	PurchaseRegistering:     {Kind: "progressNoApp", Steps: [4]string{"done", "active"}},
	PurchaseRegistered:      {Kind: "readying", Steps: [4]string{"done", "done"}},
	PurchaseCaptured:        {Kind: "readying", Steps: [4]string{"done", "done"}},
	PurchaseDone:            {Kind: "ready"},
	PurchaseFailed:          {Kind: "failed"},
	PurchaseExpired:         {Kind: "expired"},
	PurchaseUnpaid:          {Kind: "unpaid"},
	"live":                  {Kind: "ready"},
}

// purchaseCardCopy is the card's words by kind: Plan 1's approved card
// copy and the no-app kinds' drafts (accountBuyCopy).
var purchaseCardCopy = func() map[string]string {
	m := make(map[string]string, len(domainBuyCopy)+6)
	for k, v := range domainBuyCopy {
		m[k] = v
	}
	m["progressNoAppTitle"] = domainBuyCopy["progressTitle"]
	m["progressNoAppLede"] = accountBuyCopy.NoAppProgressLede
	m["readyingTitle"] = domainBuyCopy["progressTitle"]
	m["readyingLede"] = accountBuyCopy.ReadyingLede
	m["readyTitle"] = accountBuyCopy.ReadyTitle
	m["readyLede"] = accountBuyCopy.ReadyLede
	return m
}()

type domainPurchaseCard struct {
	Stage       domainPurchaseStage
	Title, Lede string
	Visit       string
	Status      string
	StepLabels  []string
}

// Stepped is a card that shows its steps: a purchase under way.
func (c domainPurchaseCard) Stepped() bool {
	return c.Stage.Kind == "progress" || c.Stage.Kind == "progressNoApp" || c.Stage.Kind == "readying"
}

// purchaseNoApp is a purchase the card draws without an app.
func purchaseNoApp(p *DomainPurchase) bool { return p.App == "" || p.Unpointing }

func purchaseCard(p *DomainPurchase, domainState string) domainPurchaseCard {
	state := p.State
	if state == PurchaseDone && domainState == StateLive {
		state = "live"
	}
	stages := domainPurchaseStages
	labels := []string{domainBuyCopy["stepPaid"], domainBuyCopy["stepRegister"], domainBuyCopy["stepDNS"], domainBuyCopy["stepHTTPS"]}
	if purchaseNoApp(p) {
		stages, labels = domainPurchaseStagesNoApp, labels[:2]
	}
	stage := stages[state]
	fill := strings.NewReplacer("{domain}", p.Domain, "{app}", p.App)
	card := domainPurchaseCard{
		Stage: stage, Title: fill.Replace(purchaseCardCopy[stage.Kind+"Title"]),
		Lede: fill.Replace(purchaseCardCopy[stage.Kind+"Lede"]), Visit: fill.Replace(domainBuyCopy["visit"]),
		StepLabels: labels,
	}
	card.Status = card.Title
	for i, step := range stage.Steps {
		if step == "active" {
			card.Status = card.StepLabels[i]
		}
	}
	return card
}

// domainPurchaseURL is a purchase's card, the page Checkout returns to.
// Checkouts prepared before Plan 2a return to the old app-scoped path,
// which redirects here (handleAppDomainPurchaseRedirect).
func domainPurchaseURL(account, id string) string {
	return "/a/" + url.PathEscape(account) + "/domains/purchases/" + url.PathEscape(id)
}

// buyContactFields is a contact's form fields. Required marks the fields
// the registrar needs; callers clear it where the fields may be hidden.
func buyContactFields(c registrar.Contact) []domainBuyField {
	fields := []domainBuyField{
		{Name: "FirstName", Value: c.FirstName, Autocomplete: "given-name"},
		{Name: "LastName", Value: c.LastName, Autocomplete: "family-name"},
		{Name: "Company", Value: c.Company, Autocomplete: "organization"},
		{Name: "Email", Value: c.Email, Type: "email", Autocomplete: "email"},
		{Name: "PhoneCountryCode", Value: c.PhoneCountryCode, Type: "tel", Autocomplete: "tel-country-code"},
		{Name: "Phone", Value: c.Phone, Type: "tel", Autocomplete: "tel-national"},
		{Name: "Street", Value: c.Street, Autocomplete: "address-line1"},
		{Name: "HouseNumber", Value: c.HouseNumber, Autocomplete: "address-line2"},
		{Name: "City", Value: c.City, Autocomplete: "address-level2"},
		{Name: "State", Value: c.State, Autocomplete: "address-level1"},
		{Name: "PostalCode", Value: c.PostalCode, Autocomplete: "postal-code"},
		{Name: "Country", Value: c.Country, Autocomplete: "country", Options: countryOptions(c.Country)},
	}
	for i := range fields {
		fields[i].Label = domainBuyCopy[fields[i].Name]
		if fields[i].Type == "" {
			fields[i].Type = "text"
		}
		fields[i].Required = fields[i].Name != "Company" && fields[i].Name != "HouseNumber" && fields[i].Name != "State"
	}
	fields[len(fields)-1].Label, fields[len(fields)-1].Choose = accountBuyCopy.Country, accountBuyCopy.Choose
	return fields
}

// contactFromForm is the contact a form posted, in buyContactFields' names.
func contactFromForm(r *http.Request) registrar.Contact {
	return registrar.Contact{FirstName: r.FormValue("FirstName"), LastName: r.FormValue("LastName"), Company: r.FormValue("Company"),
		Email: r.FormValue("Email"), PhoneCountryCode: r.FormValue("PhoneCountryCode"), Phone: r.FormValue("Phone"), Street: r.FormValue("Street"), HouseNumber: r.FormValue("HouseNumber"),
		City: r.FormValue("City"), State: r.FormValue("State"), PostalCode: r.FormValue("PostalCode"), Country: r.FormValue("Country")}
}

// renderPurchaseCard draws a purchase's card on the account's buy page.
func (s *Server) renderPurchaseCard(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, v *domainBuyView) {
	p := s.accountPage(w, r, addr, raw, acct, RoleOwner)
	p.Title = domainBuyCopy["title"]
	p.ActiveNav = "domains"
	v.Back = domainsBase(acct) + "/domains"
	v.Point = domainPageURL(acct, v.Purchase.Domain)
	v.PointLabel = domainsFill(purchaseReadyCopy.OpenDomain, "{domain}", v.Purchase.Domain)
	v.Card = purchaseCard(v.Purchase, v.DomainState)
	v.Stages, v.StagesNoApp = domainPurchaseStages, domainPurchaseStagesNoApp
	v.NoApp = purchaseNoApp(v.Purchase)
	v.CardCopy = purchaseCardCopy
	p.DomainBuy = v
	s.render(w, http.StatusOK, "domain_buy", p)
}

// ---- the old app-scoped routes ----------------------------------------------
//
// Plan 1 bought from an app's Settings at /a/{sqid}/apps/{app}/domains/...;
// buying is the account's now. The old routes stay for open pages, stale
// forms and Checkouts prepared before the move, and only redirect. They
// check account membership (and a purchase's account), never that {app}
// still exists, so a Checkout return lands after its app was purged, or
// once its name belongs to a linked app (linkedpolicy.go: linkedAllow).

// appBuyRedirectGate is the redirects' gate: membership and CSRF on a
// POST. Nothing about the app is read.
func (s *Server) appBuyRedirectGate(w http.ResponseWriter, r *http.Request) (*Account, string, bool) {
	_, raw, acct, _, ok := s.account(w, r)
	if !ok {
		return nil, "", false
	}
	if r.Method == http.MethodPost && !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, domainBuyCopy["refused"], domainBuyCopy["csrf"])
		return nil, "", false
	}
	return acct, r.PathValue("app"), true
}

// handleAppDomainBuyRedirect answers the old buy page and its two stale
// form posts (check, buy) with the account's buy page, the app chosen.
// A post starts nothing.
func (s *Server) handleAppDomainBuyRedirect(w http.ResponseWriter, r *http.Request) {
	acct, app, ok := s.appBuyRedirectGate(w, r)
	if !ok {
		return
	}
	http.Redirect(w, r, domainBuyURL(acct.Sqid, app), http.StatusSeeOther)
}

// handleAppDomainPurchaseRedirect answers an old purchase card or status
// URL with the account's. A purchase that is not the account's is the
// same 404 as an unknown one.
func (s *Server) handleAppDomainPurchaseRedirect(w http.ResponseWriter, r *http.Request) {
	acct, _, ok := s.appBuyRedirectGate(w, r)
	if !ok {
		return
	}
	p, err := s.store.DomainPurchase(r.PathValue("id"))
	if err != nil {
		log.Printf("console: purchase redirect %s: %v", acct.Sqid, err)
		s.renderDoorRefusal(w, r, domainBuyUnavailable())
		return
	}
	if p == nil || p.AccountID != acct.ID {
		http.NotFound(w, r)
		return
	}
	to := domainPurchaseURL(acct.Sqid, p.ID)
	if strings.HasSuffix(r.Pattern, "/status") {
		to += "/status"
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, to, http.StatusSeeOther)
}
