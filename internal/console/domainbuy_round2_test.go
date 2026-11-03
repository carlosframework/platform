package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

func TestPurchaseCheckCountry(t *testing.T) {
	for _, browser := range []bool{false, true} {
		for _, tc := range []struct {
			name, country, saved, fixed, currency string
			price                                 int64
		}{
			{"first IE", "IE", "", "", "eur", 1600},
			{"first GB", "GB", "", "", "gbp", 1700},
			{"overrides saved", "GB", "IE", "", "gbp", 1700},
			{"fixed currency wins", "IE", "GB", "usd", "usd", 1500},
			{"saved fallback", "", "IE", "", "eur", 1600},
			{"default fallback", "", "", "", "usd", 1500},
		} {
			t.Run(fmt.Sprintf("browser=%t/%s", browser, tc.name), func(t *testing.T) {
				f := newPurchaseFixture(t)
				firstPurchaseAccount(t, f)
				if tc.saved != "" {
					c := purchaseContact()
					c.Country = tc.saved
					if err := f.st.SetDomainContact(f.acct.ID, c, ""); err != nil {
						t.Fatal(err)
					}
				}
				if tc.fixed != "" {
					if err := f.st.SetBillingCustomer(f.acct.ID, "cus_fixed", time.Now(), tc.fixed); err != nil {
						t.Fatal(err)
					}
				}
				if browser {
					c := newBrowser(t)
					f.setUser("owner" + f.acct.Sqid + "@example.com")
					signUp(t, f.consoleFixture, c, "country-browser")
					status, _, body := postForm(t, c, f.ts.URL+"/a/"+f.acct.Sqid+"/apps/kass/domains/check", url.Values{"csrf": {sessionToken(t, f.consoleFixture, c)}, "name": {"shop.com"}, "country": {tc.country}})
					if status != 200 || !strings.Contains(body, `name="currency" value="`+tc.currency+`"`) || !strings.Contains(body, fmt.Sprintf(`name="price" value="%d"`, tc.price)) {
						t.Fatalf("check: %d %s", status, body)
					}
					if tc.country != "" && !strings.Contains(body, `name="Country" value="`+tc.country+`"`) {
						t.Fatal("confirmation contact lost requested country")
					}
				} else {
					status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", buyToken(t, f), fmt.Sprintf(`{"name":"shop.com","country":%q}`, tc.country))
					var q struct {
						Currency string
						Price    int64
					}
					if err := json.Unmarshal([]byte(body), &q); err != nil {
						t.Fatal(err)
					}
					if status != 200 || q.Currency != tc.currency || q.Price != tc.price {
						t.Fatalf("check: %d %s", status, body)
					}
				}
				if tc.fixed == "" {
					assertNoPurchaseEffects(t, f)
				}
			})
		}
	}
}

func TestPurchaseCheckCountryValidation(t *testing.T) {
	for _, country := range []string{"ie", "I", "IRL", "I1", " IE", "ÉI"} {
		t.Run(country, func(t *testing.T) {
			f := newPurchaseFixture(t)
			firstPurchaseAccount(t, f)
			status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", buyToken(t, f), fmt.Sprintf(`{"name":"shop.com","country":%q}`, country))
			if status != 422 || !strings.Contains(body, domainBuyCopy["contactError"]) {
				t.Fatalf("API: %d %s", status, body)
			}
			c := newBrowser(t)
			f.setUser("owner" + f.acct.Sqid + "@example.com")
			signUp(t, f.consoleFixture, c, "invalid-country")
			status, _, body = postForm(t, c, f.ts.URL+"/a/"+f.acct.Sqid+"/apps/kass/domains/check", url.Values{"csrf": {sessionToken(t, f.consoleFixture, c)}, "name": {"shop.com"}, "country": {country}})
			if status != 422 || !strings.Contains(body, domainBuyCopy["contactError"]) {
				t.Fatalf("browser: %d %s", status, body)
			}
			assertNoPurchaseEffects(t, f)
			if len(f.reg.Calls) != 0 {
				t.Fatalf("invalid country reached registrar: %v", f.reg.Calls)
			}
		})
	}
}

func TestPurchaseCheckCountryChargedEUR(t *testing.T) {
	f := newPurchaseFixture(t)
	firstPurchaseAccount(t, f)
	tok := buyToken(t, f)
	status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", tok, `{"name":"shop.com","country":"IE"}`)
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
	request, _ := json.Marshal(map[string]any{"name": "shop.com", "app": "kass", "contact": purchaseContact(), "currency": q.Currency, "price": q.Price})
	status, body = buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", tok, string(request))
	if status != 200 {
		t.Fatalf("first purchase: %d %s", status, body)
	}
	var out struct{ ID string }
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	p := f.read(t, out.ID)
	f.authorise(t, p)
	p = f.until(t, p.ID, PurchaseCaptured)
	payment, err := f.fake.PaymentCheckout(context.Background(), p.CheckoutSession)
	if err != nil || payment.IntentStatus != "succeeded" || p.Currency != "eur" || p.Amount != 1600 || f.sent(billing.PreparedCapture) != 1 {
		t.Fatalf("capture: %+v %+v %v", p, payment, err)
	}
	var prepared struct {
		Request billing.PaymentCheckoutRequest
	}
	if err := json.Unmarshal(p.CheckoutPrepared.Body, &prepared); err != nil {
		t.Fatal(err)
	}
	if prepared.Request.Currency != "eur" || prepared.Request.Amount != 1600 {
		t.Fatalf("charged: %+v", prepared.Request)
	}
}

func TestBillingAddCardUnavailableAction(t *testing.T) {
	for _, reason := range []string{"not configured", "plan disallows", "exempt"} {
		t.Run(reason, func(t *testing.T) {
			o := newCheckoutFixture(t, false)
			if reason != "not configured" {
				f := newPurchaseFixture(t)
				o.srv.cfg.Registrar, o.srv.cfg.ZoneHost, o.srv.cfg.DomainCatalog = f.reg, f.zone, f.srv.cfg.DomainCatalog
			}
			if reason == "exempt" {
				o.st.planExemptID = o.acct.ID
			}
			o.stepUp(t)
			o.reset()
			in, err := o.srv.billingPageInputFor(o.acct, RoleOwner, time.Now())
			if err != nil || in.CanBuyDomains {
				t.Fatalf("fixture: %+v %v", in, err)
			}
			r := o.request(t, http.MethodPost, o.billingBase()+"/card", nil)
			key := "card.failed"
			if reason == "exempt" {
				key = errBillingExempt.Key
			}
			o.wantRefused(t, r, billingCopy[key])
			if b, err := o.st.BillingAccount(o.acct.ID); err != nil || b != nil {
				t.Fatalf("gate wrote billing: %+v %v", b, err)
			}
			if len(o.fake.Sent) != 0 {
				t.Fatal("gate sent provider writes")
			}
		})
	}
}
