package console

import (
	"context"
	"errors"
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
	if country != "" && (len(country) != 2 || country[0] < 'A' || country[0] > 'Z' || country[1] < 'A' || country[1] > 'Z') {
		return domainreg.Quote{}, &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainBuyCopy["contactError"]}
	}
	if country == "" {
		c, _, err := s.store.DomainContact(acct.ID)
		if err != nil {
			return domainreg.Quote{}, domainBuyUnavailable()
		}
		country = c.Country
	}
	return s.admitDomainBuy(ctx, acct, name, country)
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
	writeJSON(w, 200, map[string]any{"domain": q.Domain, "price": q.Price, "currency": q.Currency, "available": true})
}

func (s *Server) handleAPIDomainPurchase(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.domainBuyAPIGate(w, r)
	if !ok {
		return
	}
	var in struct {
		Name     string             `json:"name"`
		App      string             `json:"app"`
		Contact  *registrar.Contact `json:"contact"`
		Currency string             `json:"currency"`
		Price    int64              `json:"price"`
	}
	if !readJSONStrictLimit(w, r, &in, 16<<10) {
		return
	}
	if ref := s.customDomainRefusal(acct, in.Name); ref != nil {
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	var c registrar.Contact
	if in.Contact != nil {
		c = *in.Contact
	} else {
		var err error
		c, _, err = s.store.DomainContact(acct.ID)
		if err != nil {
			writeDoorRefusalJSON(w, r, domainBuyUnavailable())
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	p, checkout, changed, ref := s.startDomainPurchase(ctx, acct, in.App, in.Name, c, addr, domainreg.Quote{Currency: in.Currency, Price: in.Price})
	if changed != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": ref.Msg, "code": "price_changed", "domain": changed.Domain, "currency": changed.Currency, "price": changed.Price, "available": true})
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

type domainPurchaseReply struct {
	ID          string        `json:"id"`
	Domain      string        `json:"domain"`
	App         string        `json:"app"`
	State       PurchaseState `json:"state"`
	Reason      string        `json:"reason"`
	DomainState string        `json:"domain_state"`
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
	out := domainPurchaseReply{ID: p.ID, Domain: p.Domain, App: p.App, State: p.State, Reason: p.Reason}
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
