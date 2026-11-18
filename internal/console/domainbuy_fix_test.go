package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/release"
)

func holdBuyName(t *testing.T, f *purchaseFixture, host string) {
	t.Helper()
	if _, _, err := domains.AttachClaim(context.Background(), f.rel, domains.Claim{Schema: 1, Host: host, Account: "foreign", App: "other"}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckDoorPlanGateFirst(t *testing.T) {
	f := newPurchaseFixture(t)
	f.start(t)
	holdBuyName(t, f, "held.com")
	holdBuyName(t, f, "www.wwwheld.com")
	if _, err := f.st.SetAccountPlan(f.acct.ID, "free", nil, PlanSourceOperator, nil, "test", "operator", time.Now()); err != nil {
		t.Fatal(err)
	}
	tok := buyToken(t, f)
	before := len(f.reg.Calls)
	wantStatus, wantBody := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", tok, `{"name":"free.com"}`)
	ref := f.srv.customDomainRefusal(f.acct, "free.com")
	if ref == nil || wantStatus != ref.Status || !strings.Contains(wantBody, ref.Msg) {
		t.Fatalf("plan refusal: %d %s", wantStatus, wantBody)
	}
	for _, door := range []string{"check", "purchases"} {
		for _, name := range []string{"held.com", "wwwheld.com", "shop.com", "free.com"} {
			body := strings.ReplaceAll(buyBody(), "shop.com", name)
			if door == "check" {
				body = fmt.Sprintf(`{"name":%q}`, name)
			}
			status, got := buyRequest(t, f, "POST", buyAPIPath(f)+"/"+door, tok, body)
			if status != wantStatus || got != wantBody {
				t.Errorf("%s %s: %d %q, want %d %q", door, name, status, got, wantStatus, wantBody)
			}
		}
	}
	if len(f.reg.Calls) != before {
		t.Fatal("plan refusal reached registrar")
	}
}

func TestCheckAndBuyNeutralAcrossClaimLivePurchaseAndTaken(t *testing.T) {
	f := newPurchaseFixture(t)
	tok := buyToken(t, f)
	p := f.start(t)
	other := planAccount(t, f.consoleFixture, 802)
	if err := f.st.AdvanceDomainPurchase(p.ID, p.State, p.State, func(p *DomainPurchase) { p.AccountID = other.ID }); err != nil {
		t.Fatal(err)
	}
	holdBuyName(t, f, "held.com")
	holdBuyName(t, f, "www.wwwheld.com")
	wantStatus, wantBody := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", tok, `{"name":"held.com"}`)
	if wantStatus != 409 {
		t.Fatalf("held: %d %s", wantStatus, wantBody)
	}
	for _, door := range []string{"check", "purchases"} {
		for _, name := range []string{"held.com", "wwwheld.com", "shop.com", "taken.com"} {
			body := strings.ReplaceAll(buyBody(), "shop.com", name)
			if door == "check" {
				body = fmt.Sprintf(`{"name":%q}`, name)
			}
			status, got := buyRequest(t, f, "POST", buyAPIPath(f)+"/"+door, tok, body)
			if status != wantStatus || got != wantBody {
				t.Errorf("%s %s: %d %q, want %d %q", door, name, status, got, wantStatus, wantBody)
			}
		}
	}
}

func TestCapabilityBuyIsOwnFieldFeaturesUntouched(t *testing.T) {
	for _, content := range []string{`{"schema":1,"app":"kass","features":{},"set_at":"2026-11-01T00:00:00Z"}`, `{"schema":1,"app":"kass","features":{"buy":"shop-setting","other":"on"},"set_at":"2026-11-01T00:00:00Z"}`, `{"schema":9}`} {
		f := newPurchaseFixture(t)
		if _, err := f.rel.Put(context.Background(), release.FeaturesKey(f.acct.Sqid, "kass"), []byte(content), ""); err != nil {
			t.Fatal(err)
		}
		for _, ready := range []bool{true, false} {
			f.srv.billing.ready.Store(ready)
			want, stamp := f.srv.appFeatures(context.Background(), f.acct.Sqid, "kass")
			got := f.srv.domainCapability(context.Background(), f.acct.Sqid, "kass")
			if !reflect.DeepEqual(got.Features, want) || got.FeaturesSetAt != stamp {
				t.Errorf("features changed: %+v want %v at %s", got, want, stamp)
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if ready && string(wire["buy"]) != "true" {
				t.Errorf("missing own buy field: %s", raw)
			}
			if !ready && wire["buy"] != nil {
				t.Errorf("false buy must be omitted: %s", raw)
			}
		}
	}
}

type checkErrorRegistrar struct {
	registrar.Registrar
	err error
}

func (r checkErrorRegistrar) Check(context.Context, string) (registrar.Availability, error) {
	return registrar.Availability{}, r.err
}

func TestCatalogErrorsNeverReachCustomers(t *testing.T) {
	for _, tc := range []struct {
		name, domain, key string
		status            int
		err               error
	}{
		{"missing-currency", "shop.com", "currency", 422, nil},
		{"not-registrable", "www.shop.com", "nameError", 422, nil},
		{"wrapped-catalog", "shop.com", "notOffered", 422, fmt.Errorf("private: %w", domainreg.ErrTLDNotOffered)},
		{"wrapped-name", "shop.com", "nameError", 422, fmt.Errorf("private: %w", domainreg.ErrNotRegistrable)},
		{"catalog-taken", "shop.com", "neutral", 409, fmt.Errorf("private: %w", domainreg.ErrNotAvailable)},
		{"registrar-taken", "shop.com", "neutral", 409, fmt.Errorf("private: %w", registrar.ErrUnavailable)},
		{"indeterminate", "shop.com", "unavailable", 503, fmt.Errorf("private: %w", registrar.ErrIndeterminate)},
		{"premium", "shop.com", "premium", 422, fmt.Errorf("private: %w", domainreg.ErrPremium)},
		{"cost", "shop.com", "unavailable", 503, fmt.Errorf("private: %w", domainreg.ErrCostAboveCeiling)},
		{"refused", "shop.com", "unavailable", 503, fmt.Errorf("private: %w", registrar.ErrRefused)},
		{"unknown", "shop.com", "unavailable", 503, errors.New("private provider failure")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPurchaseFixture(t)
			if tc.name == "missing-currency" {
				tld := f.srv.cfg.DomainCatalog.TLDs["com"]
				tld.Register = map[string]int64{"eur": 1500}
				f.srv.cfg.DomainCatalog.TLDs["com"] = tld
			}
			if tc.err != nil {
				f.srv.cfg.Registrar = checkErrorRegistrar{f.reg, tc.err}
			}
			tok := buyToken(t, f)
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(old)
			for _, door := range []string{"check", "purchases"} {
				body := strings.ReplaceAll(buyBody(), "shop.com", tc.domain)
				if door == "check" {
					body = fmt.Sprintf(`{"name":%q}`, tc.domain)
				}
				status, got := buyRequest(t, f, "POST", buyAPIPath(f)+"/"+door, tok, body)
				var reply map[string]string
				if err := json.Unmarshal([]byte(got), &reply); err != nil {
					t.Fatal(err)
				}
				want := domainBuyCopy[tc.key]
				if tc.key == "neutral" {
					want = hostUnavailableMsg
				}
				if status != tc.status || reply["error"] != want {
					t.Errorf("%s: %d %s", door, status, got)
				}
			}
			if tc.name == "unknown" && !strings.Contains(logs.String(), "private provider failure") {
				t.Error("unknown error not logged")
			}
		})
	}
}

func TestCheckLimiterPerAccountAndDeployment(t *testing.T) {
	f := newPurchaseFixture(t)
	now := time.Now()
	f.srv.domainChecks.now = func() time.Time { return now }
	tok := buyToken(t, f)
	if err := f.st.AddMember(f.acct.ID, "second-owner@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	second := cliToken(t, f.consoleFixture, "second-owner@example.com", "second")
	for i := 0; i < 20; i++ {
		token := tok
		if i%2 != 0 {
			token = second
		}
		status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", token, `{"name":"shop.com"}`)
		if status != 200 {
			t.Fatalf("check %d: %d %s", i, status, body)
		}
	}
	status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", second, `{"name":"shop.com"}`)
	if status != 429 || !strings.Contains(body, domainBuyCopy["rate"]) {
		t.Errorf("account budget: %d %s", status, body)
	}
	if n := purchaseCalls(f.reg.Calls, "check:"); n != 20 {
		t.Errorf("registrar checks %d want 20", n)
	}
	// Browser checks spend the same account budget.
	browser := newBrowser(t)
	f.setUser("owner" + f.acct.Sqid + "@example.com")
	signUp(t, f.consoleFixture, browser, "limited")
	status, _, body = postForm(t, browser, f.ts.URL+"/a/"+f.acct.Sqid+"/apps/kass/domains/check", map[string][]string{"csrf": {sessionToken(t, f.consoleFixture, browser)}, "name": {"shop.com"}})
	if status != 429 || !strings.Contains(body, domainBuyCopy["rate"]) {
		t.Errorf("browser budget: %d %s", status, body)
	}
	// Six independent paid accounts can spend at most 120 deployment tokens.
	for i := 0; i < 6; i++ {
		acct := planAccount(t, f.consoleFixture, int64(700+i))
		if _, err := f.st.SetAccountPlan(acct.ID, "personal", nil, PlanSourceOperator, nil, "test", "operator", time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := f.st.SetBillingCustomer(acct.ID, fmt.Sprintf("cus_limit_%d", i), time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := f.st.PutBillingState(billingAccount{AccountID: acct.ID, Currency: "usd"}); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 20; j++ {
			_, ref := f.srv.checkDomainBuy(context.Background(), acct, "shop.com", "")
			if i < 5 && ref != nil {
				t.Fatalf("deployment %d/%d: %+v", i, j, ref)
			}
			if i == 5 && (ref == nil || ref.Status != 429 || ref.Msg != domainBuyCopy["rate"]) {
				t.Fatalf("deployment budget: %+v", ref)
			}
		}
	}
	if n := purchaseCalls(f.reg.Calls, "check:"); n != 120 {
		t.Errorf("deployment registrar checks %d want 120", n)
	}
}

func TestHeldElsewhereLogsNoAlert(t *testing.T) {
	f := newPurchaseFixture(t)
	holdBuyName(t, f, "shop.com")
	pages := 0
	pageDomainPurchase = func(context.Context, string, string, string) error { pages++; return nil }
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	_, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer")
	if ref == nil || ref.Status != 409 {
		t.Fatalf("refusal: %+v", ref)
	}
	if pages != 0 {
		t.Errorf("held claim paged %d times", pages)
	}
	if !strings.Contains(logs.String(), "claim held elsewhere") {
		t.Error("held claim not logged")
	}
}

func TestCheckLimiterRefillAndConcurrentAdmission(t *testing.T) {
	now := time.Now()
	l := domainCheckLimiter{now: func() time.Time { return now }}
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.allow(1) {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := accepted.Load(); got != 20 {
		t.Fatalf("concurrent account accepts %d", got)
	}
	now = now.Add(2999 * time.Millisecond)
	if l.allow(1) {
		t.Fatal("account refilled before three seconds")
	}
	now = now.Add(time.Millisecond)
	if !l.allow(1) || l.allow(1) {
		t.Fatal("account did not refill exactly one token")
	}
	now = now.Add(time.Minute)
	for i := 0; i < 20; i++ {
		if !l.allow(1) {
			t.Fatalf("idle account check %d refused", i)
		}
	}
	if l.allow(1) {
		t.Fatal("idle account exceeded burst")
	}

	l = domainCheckLimiter{now: func() time.Time { return now }}
	accepted.Store(0)
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			if l.allow(id) {
				accepted.Add(1)
			}
		}(int64(i))
	}
	wg.Wait()
	if got := accepted.Load(); got != 120 {
		t.Fatalf("concurrent deployment accepts %d", got)
	}
	now = now.Add(499 * time.Millisecond)
	if l.allow(300) {
		t.Fatal("deployment refilled before half a second")
	}
	now = now.Add(time.Millisecond)
	if !l.allow(300) || l.allow(301) {
		t.Fatal("deployment did not refill exactly one token")
	}
}
