package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registrar"
)

func TestPurchaseCheckUsesSavedCountry(t *testing.T) {
	f := newPurchaseFixture(t)
	firstPurchaseAccount(t, f)
	if err := f.st.SetDomainContact(f.acct.ID, purchaseContact(), ""); err != nil {
		t.Fatal(err)
	}
	tok := buyToken(t, f)
	status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", tok, `{"name":"shop.com"}`)
	var q struct {
		Currency string
		Price    int64
	}
	if err := json.Unmarshal([]byte(body), &q); err != nil {
		t.Fatal(err)
	}
	if status != 200 || q.Currency != "eur" || q.Price != 1600 {
		t.Fatalf("check: %d %s", status, body)
	}
	status, body = buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", tok, `{"name":"shop.com","app":"kass","currency":"eur","price":1600}`)
	if status != 200 {
		t.Fatalf("purchase: %d %s", status, body)
	}
	var out struct{ ID string }
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	p := f.read(t, out.ID)
	if p.Currency != q.Currency || p.Amount != q.Price {
		t.Fatalf("charged %+v after quote %+v", p, q)
	}
	var checkout struct {
		Request billing.PaymentCheckoutRequest
	}
	if err := json.Unmarshal(p.CheckoutPrepared.Body, &checkout); err != nil {
		t.Fatal(err)
	}
	if checkout.Request.Currency != q.Currency || checkout.Request.Amount != q.Price {
		t.Fatalf("checkout differs from confirmation: %+v", checkout.Request)
	}
	b, err := f.st.BillingAccount(f.acct.ID)
	if err != nil || b.Currency != "eur" || f.sent(billing.PreparedCustomer) != 1 {
		t.Fatalf("billing: %+v %v", b, err)
	}
}

func TestPurchaseConfirmedPriceMismatch(t *testing.T) {
	for _, fields := range []string{`"currency":"usd","price":1500`, `"currency":"eur","price":1599`, `"currency":"usd","price":1600`, `"currency":"eur"`, `"price":1600`, `"currency":"eur","price":0`} {
		t.Run(fields, func(t *testing.T) {
			f := newPurchaseFixture(t)
			firstPurchaseAccount(t, f)
			f.reg.BalanceMoney.Minor = 0 // A changed price must refuse before balance alerts or billing.
			if err := f.st.SetDomainContact(f.acct.ID, purchaseContact(), ""); err != nil {
				t.Fatal(err)
			}
			status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", buyToken(t, f), `{"name":"shop.com","app":"kass",`+fields+`}`)
			var out struct {
				Code, Currency string
				Price          int64
			}
			if err := json.Unmarshal([]byte(body), &out); err != nil {
				t.Fatal(err)
			}
			if status != 409 || out.Code != "price_changed" || out.Currency != "eur" || out.Price != 1600 {
				t.Fatalf("refusal: %d %s", status, body)
			}
			assertNoPurchaseEffects(t, f)
		})
	}
}

func assertNoPurchaseEffects(t *testing.T, f *purchaseFixture) {
	t.Helper()
	b, err := f.st.BillingAccount(f.acct.ID)
	if err != nil || b != nil {
		t.Fatalf("wrote billing: %+v %v", b, err)
	}
	var count int
	if err := f.st.db.QueryRow(`SELECT count(*) FROM domain_purchases WHERE account_id=?`, f.acct.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("purchase count=%d err=%v", count, err)
	}
	if f.sent(billing.PreparedCustomer) != 0 || f.sent(billing.PreparedPaymentCheckout) != 0 || purchaseCalls(f.reg.Calls, "contact:") != 0 {
		t.Fatal("refusal made provider writes")
	}
}

func TestBrowserBuyConfirmedPrice(t *testing.T) {
	f := newPurchaseFixture(t)
	firstPurchaseAccount(t, f)
	if err := f.st.SetDomainContact(f.acct.ID, purchaseContact(), ""); err != nil {
		t.Fatal(err)
	}
	c := newBrowser(t)
	f.setUser("owner" + f.acct.Sqid + "@example.com")
	signUp(t, f.consoleFixture, c, "price-browser")
	base := f.ts.URL + "/a/" + f.acct.Sqid + "/apps/kass/domains"
	values := url.Values{"csrf": {sessionToken(t, f.consoleFixture, c)}, "name": {"shop.com"}}
	status, _, body := postForm(t, c, base+"/check", values)
	if status != 200 || !strings.Contains(body, `name="currency" value="eur"`) || !strings.Contains(body, `name="price" value="1600"`) {
		t.Fatalf("confirm: %d %s", status, body)
	}
	contact := purchaseContact()
	contact.Country = "GB"
	for _, field := range buyContactFields(contact) {
		values.Set(field.Name, field.Value)
	}
	values.Set("currency", "eur")
	values.Set("price", "1600")
	status, _, body = postForm(t, c, base+"/buy", values)
	if status != 409 || !strings.Contains(body, `name="currency" value="gbp"`) || !strings.Contains(body, `name="price" value="1700"`) || !strings.Contains(body, `name="Country" value="GB"`) {
		t.Fatalf("new confirmation: %d %s", status, body)
	}
	assertNoPurchaseEffects(t, f)
	values.Set("currency", "gbp")
	values.Set("price", "1700")
	status, loc, _ := postForm(t, c, base+"/buy", values)
	if status != 303 || !strings.HasPrefix(loc, "https://checkout.example.test/") {
		t.Fatalf("confirmed: %d %s", status, loc)
	}
}

func TestPurchaseSponsoredLimitsStillGate(t *testing.T) {
	f := newPurchaseFixture(t)
	firstPurchaseAccount(t, f)
	partial := plans.Limits{RunningThings: 40}
	if _, err := f.st.SetAccountPlan(f.acct.ID, "free", nil, 0, PlanSourceSponsored, &partial, "test", "operator", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.checkCustomDomains(f.acct); !isPlanCap(err) {
		t.Fatalf("partial sponsorship allowed domains: %v", err)
	}
}

func TestPaymentCustomerFailureDoesNotFixCurrency(t *testing.T) {
	f := newPurchaseFixture(t)
	firstPurchaseAccount(t, f)
	f.fake.Err = billing.ErrRefused
	h, release, err := f.srv.holdBilling(f.acct)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := f.srv.paymentCustomerLocked(h, f.srv.billingClock(context.Background()), f.acct, "IE", "D01 A123", true); err == nil {
		t.Fatal("expected customer failure")
	}
	b, err := f.st.BillingAccount(f.acct.ID)
	if err != nil || (b != nil && (b.Currency != "" || b.Customer != "")) {
		t.Fatalf("failed customer fixed currency: %+v %v", b, err)
	}
}

func TestPaymentCustomerCurrencyBoundAtomically(t *testing.T) {
	f := newPurchaseFixture(t)
	firstPurchaseAccount(t, f)
	// A persisted currency with no customer is forbidden, even between writes.
	for _, event := range []string{"INSERT", "UPDATE"} {
		_, err := f.st.db.Exec(fmt.Sprintf(`CREATE TRIGGER test_currency_%s BEFORE %s ON billing_accounts WHEN NEW.currency != '' AND NEW.customer = '' BEGIN SELECT RAISE(ABORT, 'currency before customer'); END`, event, event))
		if err != nil {
			t.Fatal(err)
		}
	}
	h, release, err := f.srv.holdBilling(f.acct)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	b, err := f.srv.paymentCustomerLocked(h, f.srv.billingClock(context.Background()), f.acct, "IE", "D01 A123", true)
	if err != nil || b.Customer == "" || b.Currency != "eur" {
		t.Fatalf("customer/currency: %+v %v", b, err)
	}
}

func TestBillingAddCardRequiresDomainBuying(t *testing.T) {
	for _, mode := range []string{"enabled", "disabled", "free", "partial"} {
		t.Run(mode, func(t *testing.T) {
			f := newPurchaseFixture(t)
			firstPurchaseAccount(t, f)
			switch mode {
			case "disabled":
				f.srv.cfg.DomainCatalog = nil
			case "free":
				if _, err := f.st.SetAccountPlan(f.acct.ID, "free", nil, 0, PlanSourceOperator, nil, "test", "operator", time.Now()); err != nil {
					t.Fatal(err)
				}
			case "partial":
				partial := plans.Limits{RunningThings: 40}
				if _, err := f.st.SetAccountPlan(f.acct.ID, "free", nil, 0, PlanSourceSponsored, &partial, "test", "operator", time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			c := newBrowser(t)
			f.setUser("owner" + f.acct.Sqid + "@example.com")
			signUp(t, f.consoleFixture, c, "card-visibility")
			status, _, body := get(t, c, f.ts.URL+billingPagePath(f.acct.Sqid))
			want := mode == "enabled"
			if status != 200 || strings.Contains(body, "/billing/card") != want || strings.Contains(body, billingCopy["card.hint"]) != want {
				t.Fatalf("mode=%s status=%d card=%t", mode, status, strings.Contains(body, "/billing/card"))
			}
		})
	}
}

// Run a competing billing action between admission and the purchase's hold.
type currencyChangeRegistrar struct {
	registrar.Registrar
	change func()
}

func (r currencyChangeRegistrar) Check(ctx context.Context, name string) (registrar.Availability, error) {
	r.change()
	return r.Registrar.Check(ctx, name)
}
func TestPurchaseConfirmsCurrencyUnderBillingHold(t *testing.T) {
	f := newPurchaseFixture(t)
	firstPurchaseAccount(t, f)
	if err := f.st.SetDomainContact(f.acct.ID, purchaseContact(), ""); err != nil {
		t.Fatal(err)
	}
	f.srv.cfg.Registrar = currencyChangeRegistrar{f.reg, func() {
		h, release, err := f.srv.holdBilling(f.acct)
		if err != nil {
			t.Error(err)
			return
		}
		defer release()
		_, err = f.srv.paymentCustomerLocked(h, f.srv.billingClock(context.Background()), f.acct, "US", "10001", true)
		if err != nil {
			t.Error(err)
		}
	}}
	status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", buyToken(t, f), `{"name":"shop.com","app":"kass","currency":"eur","price":1600}`)
	if status != 409 || !strings.Contains(body, `"currency":"usd"`) || !strings.Contains(body, `"price":1500`) {
		t.Fatalf("race: %d %s", status, body)
	}
	if f.sent(billing.PreparedCustomer) != 1 || f.sent(billing.PreparedPaymentCheckout) != 0 {
		t.Fatal("purchase did provider writes after concurrent customer creation")
	}
	b, err := f.st.BillingAccount(f.acct.ID)
	if err != nil || b.Currency != "usd" {
		t.Fatalf("changed concurrent currency: %+v %v", b, err)
	}
}

func TestPurchaseCheckDefaultAndFixedCurrency(t *testing.T) {
	for _, fixed := range []bool{false, true} {
		t.Run(fmt.Sprint(fixed), func(t *testing.T) {
			f := newPurchaseFixture(t)
			firstPurchaseAccount(t, f)
			if fixed {
				if err := f.st.SetBillingCustomer(f.acct.ID, "cus_fixed", time.Now(), "usd"); err != nil {
					t.Fatal(err)
				}
				if err := f.st.SetDomainContact(f.acct.ID, purchaseContact(), ""); err != nil {
					t.Fatal(err)
				}
			}
			status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", buyToken(t, f), `{"name":"shop.com"}`)
			if status != 200 || !strings.Contains(body, `"currency":"usd"`) || !strings.Contains(body, `"price":1500`) {
				t.Fatalf("check: %d %s", status, body)
			}
		})
	}
}
