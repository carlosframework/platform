package console

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/registry"
)

func firstPurchaseAccount(t *testing.T, f *purchaseFixture) {
	t.Helper()
	f.acct = planAccount(t, f.consoleFixture, 503)
	sponsored := sponsorUnlimited()
	if _, err := f.st.SetAccountPlan(f.acct.ID, "free", nil, 0, PlanSourceSponsored, &sponsored, "test", "operator", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.CreateAppIn(f.acct.ID, "kass", "buyer@example.test", time.Now()); err != nil {
		t.Fatal(err)
	}
	tld := f.srv.cfg.DomainCatalog.TLDs["com"]
	tld.Register = map[string]int64{"usd": 1500, "eur": 1600, "gbp": 1700}
	f.srv.cfg.DomainCatalog.TLDs["com"] = tld
}

func TestPurchaseWithoutSubscription(t *testing.T) {
	for _, country := range []string{"IE", "GB", "US"} {
		t.Run(country, func(t *testing.T) {
			f := newPurchaseFixture(t)
			firstPurchaseAccount(t, f)
			c := purchaseContact()
			c.Country = country
			p, link, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", c, "buyer@example.test")
			if ref != nil || p == nil || link == "" {
				t.Fatalf("start: %+v %q %+v", p, link, ref)
			}
			currency, _ := f.srv.billing.cfg.Book.ChooseCurrency("", country)
			b, err := f.st.BillingAccount(f.acct.ID)
			if err != nil || b == nil || b.Customer == "" || b.Currency != currency || p.Currency != currency || b.Subscription != "" {
				t.Fatalf("billing/purchase currency: %+v %+v %v", b, p, err)
			}
			if p.Amount != f.srv.cfg.DomainCatalog.TLDs["com"].Register[currency] {
				t.Fatalf("wrong quote: %+v", p)
			}
			if f.sent(billing.PreparedCustomer) != 1 {
				t.Fatal("expected exactly one customer create")
			}
			for _, req := range f.fake.Sent {
				if req.Kind == billing.PreparedCustomer {
					var body map[string]any
					if err := json.Unmarshal(req.Body, &body); err != nil {
						t.Fatal(err)
					}
					details, _ := body["details"].(map[string]any)
					if details["Country"] != country || details["PostalCode"] != c.PostalCode || details["Email"] != "owner"+f.acct.Sqid+"@example.com" {
						t.Fatalf("customer details: %v", details)
					}
				}
			}
			if ref := f.srv.customDomainRefusal(f.acct, "shop.com"); ref != nil {
				t.Fatalf("sponsored attach refused: %+v", ref)
			}
		})
	}
}

func TestPurchaseConcurrentFirstCustomer(t *testing.T) {
	f := newPurchaseFixture(t)
	firstPurchaseAccount(t, f)
	f.reg.Available["second.com"] = registrar.Availability{Available: true, Cost: registrar.Money{Currency: "usd", Minor: 900}}
	var wg sync.WaitGroup
	errs := make(chan *doorRefusal, 2)
	for _, name := range []string{"shop.com", "second.com"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", name, purchaseContact(), "buyer@example.test")
			errs <- ref
		}()
	}
	wg.Wait()
	close(errs)
	for ref := range errs {
		if ref != nil {
			t.Fatalf("start: %+v", ref)
		}
	}
	if f.sent(billing.PreparedCustomer) != 1 {
		t.Fatalf("customer creates: %d", f.sent(billing.PreparedCustomer))
	}
}

func TestPurchaseOwnStateReasons(t *testing.T) {
	for _, reason := range []string{"billingSetup", "currency", "plan", "daily"} {
		t.Run(reason, func(t *testing.T) {
			f := newPurchaseFixture(t)
			switch reason {
			case "billingSetup":
				firstPurchaseAccount(t, f)
				f.fake.Err = billing.ErrRefused
			case "currency":
				tld := f.srv.cfg.DomainCatalog.TLDs["com"]
				tld.Register = map[string]int64{"eur": 1500}
				f.srv.cfg.DomainCatalog.TLDs["com"] = tld
			case "plan":
				if _, err := f.st.SetAccountPlan(f.acct.ID, "free", nil, 0, PlanSourceOperator, nil, "test", "operator", time.Now()); err != nil {
					t.Fatal(err)
				}
			case "daily":
				f.srv.cfg.DomainCatalog.DailyCap = 1
				f.start(t)
				f.reg.Available["second.com"] = registrar.Availability{Available: true, Cost: registrar.Money{Currency: "usd", Minor: 900}}
			}
			name := "shop.com"
			if reason == "daily" {
				name = "second.com"
			}
			_, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", name, purchaseContact(), "buyer@example.test")
			if ref == nil || ref.Msg == domainBuyCopy["unavailable"] || strings.TrimSpace(ref.Msg) == "" {
				t.Fatalf("%s: %+v", reason, ref)
			}
			if reason == "currency" && !strings.Contains(ref.Msg, "currency") {
				t.Fatalf("missing currency reason: %+v", ref)
			}
			if reason != "daily" && f.sent(billing.PreparedPaymentCheckout) != 0 {
				t.Fatal("refusal created checkout")
			}
		})
	}
}

func TestPurchaseWithoutSubscriptionRefusalsHaveNoCustomer(t *testing.T) {
	for _, cause := range []string{"contact", "held", "currency", "balance"} {
		t.Run(cause, func(t *testing.T) {
			f := newPurchaseFixture(t)
			firstPurchaseAccount(t, f)
			c := purchaseContact()
			switch cause {
			case "contact":
				c.FirstName = ""
			case "held":
				holdBuyName(t, f, "shop.com")
			case "currency":
				tld := f.srv.cfg.DomainCatalog.TLDs["com"]
				tld.Register = map[string]int64{"gbp": 1500}
				f.srv.cfg.DomainCatalog.TLDs["com"] = tld
			case "balance":
				f.reg.BalanceMoney.Minor = 0
			}
			p, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", c, "buyer@example.test")
			if p != nil || ref == nil {
				t.Fatalf("expected refusal: %+v %+v", p, ref)
			}
			if b, err := f.st.BillingAccount(f.acct.ID); err != nil || b != nil {
				t.Fatalf("refusal wrote billing: %+v %v", b, err)
			}
			if f.sent(billing.PreparedCustomer) != 0 || f.sent(billing.PreparedPaymentCheckout) != 0 || purchaseCalls(f.reg.Calls, "contact:") != 0 {
				t.Fatal("refusal made side effects")
			}
		})
	}
}

func TestPurchaseKeepsFirstCurrency(t *testing.T) {
	f := newPurchaseFixture(t)
	firstPurchaseAccount(t, f)
	first := f.start(t)
	f.reg.Available["second.com"] = registrar.Availability{Available: true, Cost: registrar.Money{Currency: "usd", Minor: 900}}
	c := purchaseContact()
	c.Country = "GB"
	p, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "second.com", c, "buyer@example.test")
	if ref != nil || p == nil || p.Currency != first.Currency || p.Amount != first.Amount {
		t.Fatalf("currency moved: %+v %+v %+v", first, p, ref)
	}
	if f.sent(billing.PreparedCustomer) != 1 {
		t.Fatal("second customer created")
	}
}

func TestPurchaseAndCardShareCustomer(t *testing.T) {
	f := newPurchaseFixture(t)
	firstPurchaseAccount(t, f)
	var wg sync.WaitGroup
	wg.Add(2)
	errs := make(chan error, 1)
	refs := make(chan *doorRefusal, 1)
	go func() {
		defer wg.Done()
		_, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer@example.test")
		refs <- ref
	}()
	go func() {
		defer wg.Done()
		h, release, err := f.srv.holdBilling(f.acct)
		if err != nil {
			errs <- err
			return
		}
		defer release()
		_, err = f.srv.cardSetupLocked(h, f.srv.billingClock(context.Background()), f.acct)
		errs <- err
	}()
	wg.Wait()
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
	if ref := <-refs; ref != nil {
		t.Fatalf("purchase: %+v", ref)
	}
	if f.sent(billing.PreparedCustomer) != 1 {
		t.Fatalf("customer creates: %d", f.sent(billing.PreparedCustomer))
	}
}

func TestPurchaseSponsoredReachesAttached(t *testing.T) {
	f := newPurchaseFixture(t)
	firstPurchaseAccount(t, f)
	f.srv.cfg.Registry = attachRegistry(t, registry.Route{Host: "app.example.test", Account: f.acct.Sqid, App: "kass", Kind: "static", Status: "ready", Channel: "canary/live"})
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseDone)
	for _, host := range []string{p.Domain, "www." + p.Domain} {
		claim, err := domains.GetClaim(context.Background(), f.rel, host)
		if err != nil || claim.Account != f.acct.Sqid || claim.App != "kass" {
			t.Fatalf("sponsored attachment: %+v %v", claim, err)
		}
	}
	row, err := f.st.AccountPlan(f.acct.ID)
	if err != nil || row.Source != PlanSourceSponsored || row.Plan != "free" {
		t.Fatalf("plan changed: %+v %v", row, err)
	}
}

func TestPaymentCustomerRefusesConflictingSubscriptionCurrency(t *testing.T) {
	for _, state := range []string{intentOpen, intentCompleted} {
		t.Run(state, func(t *testing.T) {
			o := newCheckoutFixture(t, false)
			r := o.checkout(t, "plan", "personal", "currency", "usd")
			if r.Status != 303 || r.Flash != "" {
				t.Fatalf("checkout: %+v", r)
			}
			ci := o.intent(t)
			ci.State = state
			if err := o.st.PutCheckoutIntent(*ci); err != nil {
				t.Fatal(err)
			}
			sent := len(o.fake.Sent)
			h, release, err := o.srv.holdBilling(o.acct)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			_, err = o.srv.paymentCustomerLocked(h, o.srv.billingClock(context.Background()), o.acct, "IE", "D01 A123", true)
			if err != errCheckoutUncertain {
				t.Fatalf("conflicting subscription: %v", err)
			}
			b, err := o.st.BillingAccount(o.acct.ID)
			if err != nil || b.Currency != "" || len(o.fake.Sent) != sent {
				t.Fatalf("conflict wrote billing or sent requests: %+v %v", b, err)
			}
		})
	}
}
