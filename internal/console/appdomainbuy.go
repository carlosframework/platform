package console

import (
	"context"
	"crypto/subtle"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registrar"
)

type domainBuyField struct {
	Name, Label, Value string
	Required           bool
}
type domainBuyView struct {
	Base, Back, PollURL string
	CheckoutURL         string
	Price               string
	PriceChanged        bool
	Quote               *domainreg.Quote
	Fields              []domainBuyField
	Purchase            *DomainPurchase
	DomainState         string
	Card                domainPurchaseCard
	Stages              map[PurchaseState]domainPurchaseStage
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

type domainPurchaseCard struct {
	Stage       domainPurchaseStage
	Title, Lede string
	Visit       string
	Status      string
	StepLabels  [4]string
}

func purchaseCard(p *DomainPurchase, domainState string) domainPurchaseCard {
	state := p.State
	if state == PurchaseDone && domainState == StateLive {
		state = "live"
	}
	stage := domainPurchaseStages[state]
	fill := strings.NewReplacer("{domain}", p.Domain, "{app}", p.App)
	card := domainPurchaseCard{
		Stage: stage, Title: fill.Replace(domainBuyCopy[stage.Kind+"Title"]),
		Lede: fill.Replace(domainBuyCopy[stage.Kind+"Lede"]), Visit: fill.Replace(domainBuyCopy["visit"]),
		StepLabels: [4]string{domainBuyCopy["stepPaid"], domainBuyCopy["stepRegister"], domainBuyCopy["stepDNS"], domainBuyCopy["stepHTTPS"]},
	}
	card.Status = card.Title
	if stage.Kind == "progress" {
		for i, step := range stage.Steps {
			if step == "active" {
				card.Status = card.StepLabels[i]
			}
		}
	}
	return card
}

func domainPurchaseURL(account, app, id string) string {
	return "/a/" + url.PathEscape(account) + "/apps/" + url.PathEscape(app) + "/domains/purchases/" + url.PathEscape(id)
}
func (s *Server) domainBuyBrowserGate(w http.ResponseWriter, r *http.Request) (string, string, *Account, string, bool) {
	addr, raw, acct, role, app, ok := s.accountApp(w, r)
	if !ok {
		return "", "", nil, "", false
	}
	if r.Method == http.MethodPost && subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, 403, domainBuyCopy["refused"], domainBuyCopy["csrf"])
		return "", "", nil, "", false
	}
	if role != RoleOwner || !s.domainBuyReady() {
		http.NotFound(w, r)
		return "", "", nil, "", false
	}
	if !s.allowDomains(Principal{Kind: PrincipalUser, Address: addr}, time.Now()) {
		s.renderDoorRefusal(w, r, &doorRefusal{Status: 429, Msg: domainBuyCopy["rate"]})
		return "", "", nil, "", false
	}
	w.Header().Set("Cache-Control", "no-store")
	return addr, raw, acct, app, true
}
func buyContactFields(c registrar.Contact) []domainBuyField {
	fields := []domainBuyField{
		{Name: "FirstName", Value: c.FirstName}, {Name: "LastName", Value: c.LastName}, {Name: "Company", Value: c.Company},
		{Name: "Email", Value: c.Email}, {Name: "PhoneCountryCode", Value: c.PhoneCountryCode}, {Name: "Phone", Value: c.Phone},
		{Name: "Street", Value: c.Street}, {Name: "HouseNumber", Value: c.HouseNumber}, {Name: "City", Value: c.City},
		{Name: "State", Value: c.State}, {Name: "PostalCode", Value: c.PostalCode}, {Name: "Country", Value: c.Country},
	}
	for i := range fields {
		fields[i].Label = domainBuyCopy[fields[i].Name]
		fields[i].Required = fields[i].Name != "Company" && fields[i].Name != "HouseNumber" && fields[i].Name != "State"
	}
	return fields
}
func (s *Server) renderDomainBuy(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, app string, v *domainBuyView) {
	p := s.accountPage(w, r, addr, raw, acct, RoleOwner)
	p.Title = domainBuyCopy["title"]
	v.Base = "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(app) + "/domains"
	v.Back = appSettingsURL(acct.Sqid, app, "domains")
	if v.Quote != nil {
		v.Price = plans.FormatMinor(v.Quote.Currency, v.Quote.Price)
	}
	if v.Purchase != nil {
		v.Card = purchaseCard(v.Purchase, v.DomainState)
		v.Stages = domainPurchaseStages
	}
	p.DomainBuy = v
	status := http.StatusOK
	if v.PriceChanged {
		status = http.StatusConflict
	}
	s.render(w, status, "domain_buy", p)
}
func (s *Server) handleAppDomainBuyForm(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, app, ok := s.domainBuyBrowserGate(w, r)
	if !ok {
		return
	}
	s.renderDomainBuy(w, r, addr, raw, acct, app, &domainBuyView{})
}
func (s *Server) handleAppDomainBuyCheck(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, app, ok := s.domainBuyBrowserGate(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	q, ref := s.checkDomainBuy(ctx, acct, r.FormValue("name"), r.FormValue("country"))
	if ref != nil {
		s.renderDoorRefusal(w, r, ref)
		return
	}
	c, _, err := s.store.DomainContact(acct.ID)
	if err != nil {
		s.renderDoorRefusal(w, r, domainBuyUnavailable())
		return
	}
	if country := r.FormValue("country"); country != "" {
		c.Country = country
	}
	s.renderDomainBuy(w, r, addr, raw, acct, app, &domainBuyView{Quote: &q, Fields: buyContactFields(c)})
}
func (s *Server) handleAppDomainBuy(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, app, ok := s.domainBuyBrowserGate(w, r)
	if !ok {
		return
	}
	if ref := s.customDomainRefusal(acct, r.FormValue("name")); ref != nil {
		s.renderDoorRefusal(w, r, ref)
		return
	}
	c := registrar.Contact{FirstName: r.FormValue("FirstName"), LastName: r.FormValue("LastName"), Company: r.FormValue("Company"),
		Email: r.FormValue("Email"), PhoneCountryCode: r.FormValue("PhoneCountryCode"), Phone: r.FormValue("Phone"), Street: r.FormValue("Street"), HouseNumber: r.FormValue("HouseNumber"),
		City: r.FormValue("City"), State: r.FormValue("State"), PostalCode: r.FormValue("PostalCode"), Country: r.FormValue("Country")}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	price, err := strconv.ParseInt(r.FormValue("price"), 10, 64)
	if err != nil {
		price = 0
	}
	p, checkout, changed, ref := s.startDomainPurchase(ctx, acct, app, r.FormValue("name"), c, addr, domainreg.Quote{Currency: r.FormValue("currency"), Price: price})
	if changed != nil {
		s.renderDomainBuy(w, r, addr, raw, acct, app, &domainBuyView{Quote: changed, Fields: buyContactFields(c), PriceChanged: true})
		return
	}
	if ref != nil {
		s.renderDoorRefusal(w, r, ref)
		return
	}
	if checkout == "" {
		checkout = domainPurchaseURL(acct.Sqid, p.App, p.ID)
	}
	http.Redirect(w, r, checkout, http.StatusSeeOther)
}
func (s *Server) handleAppDomainPurchase(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, app, ok := s.domainBuyBrowserGate(w, r)
	if !ok {
		return
	}
	p := s.purchaseForAccount(w, r, acct, app)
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
	if p.State == PurchaseDone {
		ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
		defer cancel()
		domainState = s.purchaseDomainState(ctx, acct, p)
	}
	s.renderDomainBuy(w, r, addr, raw, acct, app, &domainBuyView{Purchase: p, DomainState: domainState, CheckoutURL: checkout, PollURL: domainPurchaseURL(acct.Sqid, app, p.ID) + "/status"})
}
func (s *Server) handleAppDomainPurchaseStatus(w http.ResponseWriter, r *http.Request) {
	_, _, acct, app, ok := s.domainBuyBrowserGate(w, r)
	if !ok {
		return
	}
	p := s.purchaseForAccount(w, r, acct, app)
	if p == nil {
		return
	}
	s.writeDomainPurchaseStatus(w, r, acct, p)
}
