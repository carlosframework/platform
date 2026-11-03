package console

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/registrar/registrartest"
	"github.com/carlosframework/platform/internal/zonehost/zonehosttest"
)

func TestBillingAddCardWithoutCustomer(t *testing.T) {
	o := newCheckoutFixture(t, false)
	o.srv.cfg.Registrar = registrartest.New()
	o.srv.cfg.ZoneHost = zonehosttest.New("ns1.example.test")
	o.srv.cfg.DomainCatalog = &domainreg.Catalog{DailyCap: 3}
	sponsored := sponsorUnlimited()
	if _, err := o.st.SetAccountPlan(o.acct.ID, "free", nil, 0, PlanSourceSponsored, &sponsored, "test", "operator", time.Now()); err != nil {
		t.Fatal(err)
	}
	page := o.request(t, http.MethodGet, o.billingBase(), nil)
	if page.Status != 200 || !strings.Contains(page.Body, "Add a card") || strings.Contains(page.Body, "/billing/portal") {
		t.Fatal("missing add card action or unexpected portal")
	}
	if !strings.Contains(page.Body, billingCopy["card.hint"]) {
		t.Fatal("missing add card hint")
	}
	o.stepUp(t)
	for i := 0; i < 2; i++ {
		r := o.request(t, http.MethodPost, o.billingBase()+"/card", nil)
		if r.Status != 303 || !strings.HasPrefix(r.Loc, "https://checkout.example.test/") {
			t.Fatalf("setup: %+v", r)
		}
	}
	b, err := o.st.BillingAccount(o.acct.ID)
	if err != nil || b == nil || b.Customer == "" || b.Subscription != "" || b.Currency != "" {
		t.Fatalf("billing: %+v %v", b, err)
	}
	customers, setups := 0, 0
	for _, p := range o.fake.Sent {
		if p.Kind == billing.PreparedCustomer {
			customers++
		}
		if p.Kind == "setup_checkout" {
			setups++
			var req struct{ Customer, SuccessURL, CancelURL string }
			if err := json.Unmarshal(p.Body, &req); err != nil {
				t.Fatal(err)
			}
			if req.Customer != b.Customer || req.SuccessURL != o.srv.cfg.Origin+o.billingBase() || req.CancelURL != req.SuccessURL {
				t.Fatalf("setup request: %+v", req)
			}
		}
	}
	if customers != 1 || setups != 2 {
		t.Fatalf("customers=%d setups=%d", customers, setups)
	}
	page = o.request(t, http.MethodGet, o.billingBase(), nil)
	if strings.Contains(page.Body, "/billing/card") || !strings.Contains(page.Body, "/billing/portal") {
		t.Fatal("bound customer needs portal only")
	}
	if strings.Contains(page.Body, billingCopy["card.hint"]) {
		t.Fatal("add card hint shown without the add card action")
	}
}

func TestBillingAddCardGates(t *testing.T) {
	o := newCheckoutFixture(t, false)
	enableCardBuying(t, o)
	if err := o.st.AddMember(o.acct.ID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	kim := newBrowser(t)
	o.setUser("kim@keymail.dev")
	signUp(t, o.consoleFixture, kim, "card-member")
	if status, _, _ := postForm(t, kim, o.ts.URL+o.billingBase()+"/card", url.Values{"csrf": {sessionToken(t, o.consoleFixture, kim)}}); status != 404 {
		t.Fatalf("member status=%d", status)
	}
	if status := httpPostNoCSRF(t, o, o.billingBase()+"/card", url.Values{}); status != 403 {
		t.Fatalf("csrf status=%d", status)
	}
	if r := o.request(t, http.MethodPost, o.billingBase()+"/card", nil); r.Status != 303 || !strings.Contains(r.Loc, "/oauth/authorize") {
		t.Fatalf("stepup: %+v", r)
	}
	if b, err := o.st.BillingAccount(o.acct.ID); err != nil || b != nil {
		t.Fatalf("gate wrote billing: %+v %v", b, err)
	}
	if len(o.fake.Sent) != 0 {
		t.Fatal("gate sent provider writes")
	}
}

func TestBillingAddCardNoProviderTimeSendsNothing(t *testing.T) {
	o := newCheckoutFixture(t, true)
	enableCardBuying(t, o)
	o.stepUp(t)
	o.reset()
	o.fake.ProbeErr = billing.ErrNoResponse
	r := o.request(t, http.MethodPost, o.billingBase()+"/card", nil)
	if r.Status != 303 || r.Loc != o.billingBase() || r.FlashMsg != billingCopy["card.failed"] {
		t.Fatalf("clock refusal: %+v", r)
	}
	if len(o.fake.Sent) != 0 {
		t.Fatal("setup sent without provider time")
	}
}

func enableCardBuying(t *testing.T, o *opsFixture) {
	t.Helper()
	o.srv.cfg.Registrar = registrartest.New()
	o.srv.cfg.ZoneHost = zonehosttest.New("ns1.example.test")
	o.srv.cfg.DomainCatalog = &domainreg.Catalog{DailyCap: 3}
	sponsored := sponsorUnlimited()
	if _, err := o.st.SetAccountPlan(o.acct.ID, "free", nil, 0, PlanSourceSponsored, &sponsored, "test", "operator", time.Now()); err != nil {
		t.Fatal(err)
	}
}
