package console

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/registrar/registrartest"
	"github.com/carlosframework/platform/internal/svcrole"
	"github.com/carlosframework/platform/internal/zonehost/zonehosttest"
)

func buyToken(t *testing.T, f *purchaseFixture) string {
	t.Helper()
	return cliToken(t, f.consoleFixture, "owner"+f.acct.Sqid+"@example.com", "buy-owner")
}
func buyAPIPath(f *purchaseFixture) string { return "/api/cli/accounts/" + f.acct.Sqid + "/domains" }
func buyRequest(t *testing.T, f *purchaseFixture, method, path, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, f.ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}
func buyBody() string {
	b, _ := json.Marshal(map[string]any{"name": "shop.com", "app": "kass", "contact": purchaseContact(), "currency": "usd", "price": 1500})
	return string(b)
}
func TestBuyDoorAbsentWhenNotConfigured(t *testing.T) {
	f := newPurchaseFixture(t)
	tok := buyToken(t, f)
	original, billingRuntime := f.srv.cfg, f.srv.billing
	for _, missing := range []string{"registrar", "zone", "catalog", "billing", "billing-not-ready", "bucket"} {
		f.srv.cfg, f.srv.billing = original, billingRuntime
		f.srv.billing.ready.Store(true)
		switch missing {
		case "registrar":
			f.srv.cfg.Registrar = nil
		case "zone":
			f.srv.cfg.ZoneHost = nil
		case "catalog":
			f.srv.cfg.DomainCatalog = nil
		case "billing":
			f.srv.billing = nil
		case "billing-not-ready":
			f.srv.billing.ready.Store(false)
		case "bucket":
			f.srv.cfg.Releases = nil
		}
		for _, r := range []struct{ method, path, body string }{{"POST", "/check", `{"name":"shop.com"}`}, {"POST", "/purchases", buyBody()}, {"GET", "/purchases/unknown", ""}} {
			status, b := buyRequest(t, f, r.method, buyAPIPath(f)+r.path, tok, r.body)
			if status != 404 {
				t.Fatalf("%s %s: %d %s", missing, r.path, status, b)
			}
		}
		if f.srv.domainCapability(context.Background(), f.acct.Sqid, "kass").Buy {
			t.Fatalf("buy advertised without %s", missing)
		}
	}
	f.srv.cfg, f.srv.billing = original, billingRuntime
	f.srv.billing.ready.Store(true)
	if !f.srv.domainCapability(context.Background(), f.acct.Sqid, "kass").Buy {
		t.Fatal("buy not advertised when ready")
	}
}
func TestBuyDoorOwnerOnly(t *testing.T) {
	f := newPurchaseFixture(t)
	if err := f.st.AddMember(f.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{cliToken(t, f.consoleFixture, "member@example.com", "buy-member"), serviceToken(t, f.st, f.acct.ID, "buy-service", "kass", svcrole.Publish)} {
		for _, r := range []struct{ method, path, body string }{{"POST", "/check", `{"name":"shop.com"}`}, {"POST", "/purchases", buyBody()}, {"GET", "/purchases/unknown", ""}} {
			status, b := buyRequest(t, f, r.method, buyAPIPath(f)+r.path, tok, r.body)
			if status != 404 && status != 403 && status != 401 {
				t.Fatalf("%s: %d %s", r.path, status, b)
			}
		}
	}
	if len(f.reg.Calls) != 0 {
		t.Fatalf("unauthorized provider calls: %v", f.reg.Calls)
	}
}
func TestBuyDoorConcurrentBuysResumeSamePurchase(t *testing.T) {
	f := newPurchaseFixture(t)
	tok := buyToken(t, f)
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	bodies := make([]string, 2)
	for i := range statuses {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			statuses[i], bodies[i] = buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", tok, buyBody())
		}(i)
	}
	wg.Wait()
	for i, status := range statuses {
		if status != 200 {
			t.Fatalf("unexpected %d %s", status, bodies[i])
		}
	}
	if bodies[0] != bodies[1] {
		t.Fatalf("concurrent resume differs: %v", bodies)
	}
	if f.sent(billing.PreparedPaymentCheckout) != 1 {
		t.Fatal("duplicate checkout")
	}
	if purchaseCalls(f.reg.Calls, "contact:") > 1 {
		t.Fatal("duplicate contact")
	}
}
func TestPurchaseStatusOtherAccount404(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	tok := buyToken(t, f)
	other := planAccount(t, f.consoleFixture, 502)
	otherTok := cliToken(t, f.consoleFixture, "owner"+other.Sqid+"@example.com", "buy-other")
	path := "/api/cli/accounts/" + other.Sqid + "/domains/purchases/"
	s1, b1 := buyRequest(t, f, "GET", path+p.ID, otherTok, "")
	s2, b2 := buyRequest(t, f, "GET", path+"unknown", otherTok, "")
	if s1 != 404 || s2 != 404 || b1 != b2 {
		t.Fatalf("foreign %d %q unknown %d %q", s1, b1, s2, b2)
	}
	before := f.read(t, p.ID).Revision
	status, b := buyRequest(t, f, "GET", buyAPIPath(f)+"/purchases/"+p.ID, tok, "")
	if status != 200 || !strings.Contains(b, `"state":"awaiting_payment"`) {
		t.Fatalf("status %d %s", status, b)
	}
	if f.read(t, p.ID).Revision != before {
		t.Fatal("poll mutated purchase")
	}
}
func TestCheckDoorRefusalsAreNeutral(t *testing.T) {
	f := newPurchaseFixture(t)
	tok := buyToken(t, f)
	if _, _, err := domains.AttachClaim(context.Background(), f.rel, domains.Claim{Schema: 1, Host: "held.com", Account: "foreign", App: "other", Route: "other.example.com"}); err != nil {
		t.Fatal(err)
	}
	p := f.start(t)
	other := planAccount(t, f.consoleFixture, 802)
	if err := f.st.AdvanceDomainPurchase(p.ID, p.State, p.State, func(p *DomainPurchase) { p.AccountID = other.ID }); err != nil {
		t.Fatal(err)
	}
	s1, b1 := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", tok, `{"name":"held.com"}`)
	s2, b2 := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", tok, `{"name":"shop.com"}`)
	if s1 != 409 || s2 != 409 || b1 != b2 {
		t.Fatalf("held %d %q live %d %q", s1, b1, s2, b2)
	}
}
func TestBrowserBuyRedirectsToCheckout(t *testing.T) {
	f := newPurchaseFixture(t)
	c := newBrowser(t)
	f.setUser("owner" + f.acct.Sqid + "@example.com")
	signUp(t, f.consoleFixture, c, "buy-browser")
	csrf := sessionToken(t, f.consoleFixture, c)
	base := f.ts.URL + "/a/" + f.acct.Sqid + "/apps/kass/domains"
	status, _, body := postForm(t, c, base+"/check", url.Values{"csrf": {csrf}, "name": {"shop.com"}})
	if status != 200 || !strings.Contains(body, "$15") || strings.Contains(body, "$15 usd") || !strings.Contains(body, "PhoneCountryCode") {
		t.Fatalf("quote status=%d, has price=%v, duplicate currency=%v, has phone=%v", status, strings.Contains(body, "$15"), strings.Contains(body, "$15 usd"), strings.Contains(body, "PhoneCountryCode"))
	}
	for _, want := range []string{
		"The domain is registered in your name, so it is yours to keep or move.",
		"Your domain usually works over HTTPS one to five minutes after payment.",
	} {
		if !strings.Contains(body, "<p>"+want+"</p>") {
			t.Errorf("missing visible copy %q", want)
		}
	}
	values := url.Values{"csrf": {csrf}, "name": {"shop.com"}, "currency": {"usd"}, "price": {"1500"}}
	for _, field := range buyContactFields(purchaseContact()) {
		values.Set(field.Name, field.Value)
	}
	status, loc, body := postForm(t, c, base+"/buy", values)
	if status != 303 || !strings.HasPrefix(loc, "https://") {
		t.Fatalf("checkout %d %q %s", status, loc, body)
	}
	ps, err := f.st.LiveDomainPurchases()
	if err != nil || len(ps) != 1 {
		t.Fatalf("purchases %v %v", ps, err)
	}
	status, _, body = get(t, c, base+"/purchases/"+ps[0].ID)
	if status != 200 || !strings.Contains(body, "fetch(") {
		t.Fatalf("purchase page %d %s", status, body)
	}
	card := purchaseText(purchaseElement(t, body, "purchase-card"))
	for _, want := range []string{
		"Almost yours",
		"Finish paying to claim shop.com. Your checkout stays open for an hour.",
		"It's registered in your name, so it's yours to keep or take elsewhere.",
	} {
		if !strings.Contains(card, want) {
			t.Errorf("missing visible copy %q", want)
		}
	}
}
func TestBrowserBuyCSRF(t *testing.T) {
	f := newPurchaseFixture(t)
	c := newBrowser(t)
	f.setUser("owner" + f.acct.Sqid + "@example.com")
	signUp(t, f.consoleFixture, c, "buy-csrf")
	for _, door := range []string{"check", "buy"} {
		status, _, body := postForm(t, c, f.ts.URL+"/a/"+f.acct.Sqid+"/apps/kass/domains/"+door, url.Values{"csrf": {"bad"}, "name": {"shop.com"}})
		if status != 403 {
			t.Fatalf("%s: %d %s", door, status, body)
		}
	}
	if len(f.reg.Calls) != 0 {
		t.Fatal("CSRF refusal reached registrar")
	}
}
func TestBuyDoorStoredContact(t *testing.T) {
	f := newPurchaseFixture(t)
	tok := buyToken(t, f)
	status, b := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", tok, `{"name":"shop.com","app":"kass","currency":"usd","price":1500}`)
	if status != 422 || !strings.Contains(b, `"code":"contact"`) {
		t.Fatalf("missing contact %d %s", status, b)
	}
	if err := f.st.SetDomainContact(f.acct.ID, purchaseContact(), ""); err != nil {
		t.Fatal(err)
	}
	status, b = buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", tok, `{"name":"shop.com","app":"kass","currency":"usd","price":1500}`)
	if status != 200 && status != 201 {
		t.Fatalf("stored contact %d %s", status, b)
	}
}

func setupClaimBuyDoors(t *testing.T, cx *claimCase) {
	claimBillingWorld(t, cx)
	if err := cx.srv.syncSubscription(context.Background(), "sub_claim", time.Now()); err != nil {
		t.Fatal(err)
	}
	reg := registrartest.New()
	reg.BalanceMoney = registrar.Money{Currency: "usd", Minor: 100000}
	reg.Available["shop.com"] = registrar.Availability{Available: true, Cost: registrar.Money{Currency: "usd", Minor: 900}}
	cx.srv.cfg.Registrar = reg
	cx.srv.cfg.ZoneHost = zonehosttest.New("ns1.carloku.test")
	cx.srv.cfg.DomainCatalog = &domainreg.Catalog{DailyCap: 3, TLDs: map[string]domainreg.TLD{"com": {Register: map[string]int64{"usd": 1500}, MaxCost: registrar.Money{Currency: "usd", Minor: 1000}}}}
}
func claimBuyForm(t *testing.T, cx *claimCase) int {
	kv := []string{"name", "shop.com", "currency", "usd", "price", "1500"}
	for _, field := range buyContactFields(purchaseContact()) {
		kv = append(kv, field.Name, field.Value)
	}
	return cx.formReply(t, "/a/bab/apps/kass/domains/buy", kv...).Status
}
func claimBuyCheck(t *testing.T, cx *claimCase, open bool) string {
	ps, err := cx.st.LiveDomainPurchases()
	if err != nil {
		return err.Error()
	}
	if open {
		if len(ps) != 1 || ps[0].CheckoutSession == "" {
			return "purchase did not reach checkout"
		}
	} else if len(ps) != 0 {
		return "blocked purchase wrote a journal row"
	}
	return ""
}
func TestBuyDoorClaimBoundaries(t *testing.T) {
	keys := []string{
		"route POST /api/cli/accounts/{account}/domains/check",
		"route POST /api/cli/accounts/{account}/domains/purchases",
		"route GET /api/cli/accounts/{account}/domains/purchases/{id}",
		"route GET /a/{sqid}/apps/{app}/domains/buy",
		"route POST /a/{sqid}/apps/{app}/domains/check",
		"route POST /a/{sqid}/apps/{app}/domains/buy",
		"route GET /a/{sqid}/apps/{app}/domains/purchases/{id}",
		"route GET /a/{sqid}/apps/{app}/domains/purchases/{id}/status",
	}
	cx := newClaimCase(t)
	for _, p := range claimFixtureCensus(cx.srv.claimEntries.snapshot(), claimFixtures) {
		t.Error(p)
	}
	for _, p := range claimProbeCensus(claimFixtures, claimProbes) {
		t.Error(p)
	}
	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			f := claimFixtures[key]
			if f.door != nil {
				problems, writers := runClaimDoor(t, f.door)
				for _, p := range problems {
					t.Error(p)
				}
				found := false
				for _, w := range writers {
					if w == "sql/domain_purchases" {
						found = true
					}
				}
				if !found {
					t.Error("purchase writer not covered")
				}
			} else {
				for _, p := range runClaimProbe(t, newClaimCase(t), key, claimProbes[key]) {
					t.Error(p)
				}
			}
		})
	}
}

func TestBrowserBuyOwnerOnlyAndPurchaseIsolation(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	if err := f.st.AddMember(f.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	base := f.ts.URL + "/a/" + f.acct.Sqid + "/apps/kass/domains"
	for _, addr := range []string{"member@example.com", "stranger@example.com"} {
		c := newBrowser(t)
		f.setUser(addr)
		signUp(t, f.consoleFixture, c, "browser-"+addr)
		for _, path := range []string{"/buy", "/purchases/" + p.ID, "/purchases/" + p.ID + "/status"} {
			status, _, body := get(t, c, base+path)
			if status != 404 || body != "404 page not found\n" {
				t.Fatalf("%s %s: %d %q", addr, path, status, body)
			}
		}
		for _, path := range []string{"/check", "/buy"} {
			status, _, body := postForm(t, c, base+path, url.Values{"csrf": {sessionToken(t, f.consoleFixture, c)}, "name": {"shop.com"}})
			if status != 404 || body != "404 page not found\n" {
				t.Fatalf("%s POST %s: %d %q", addr, path, status, body)
			}
		}
	}
	other := planAccount(t, f.consoleFixture, 502)
	if _, err := f.st.CreateAppIn(other.ID, "kass", "other@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	c := newBrowser(t)
	f.setUser("owner" + other.Sqid + "@example.com")
	signUp(t, f.consoleFixture, c, "browser-other")
	for _, suffix := range []string{"", "/status"} {
		prefix := f.ts.URL + "/a/" + other.Sqid + "/apps/kass/domains/purchases/"
		s1, _, b1 := get(t, c, prefix+p.ID+suffix)
		s2, _, b2 := get(t, c, prefix+"unknown"+suffix)
		if s1 != 404 || s2 != 404 || b1 != b2 {
			t.Fatalf("foreign purchase %d %q unknown %d %q", s1, b1, s2, b2)
		}
	}
}
func TestBuyDoorRateCeiling(t *testing.T) {
	f := newPurchaseFixture(t)
	tok := buyToken(t, f)
	p := Principal{Kind: PrincipalUser, Address: "owner" + f.acct.Sqid + "@example.com"}
	for i := 0; i < 1000 && f.srv.allowDomains(p, time.Now()); i++ {
	}
	status, b := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", tok, `{"name":"shop.com"}`)
	if status != 429 {
		t.Fatalf("rate %d %s", status, b)
	}
	if len(f.reg.Calls) != 0 {
		t.Fatal("rate refusal called registrar")
	}
}
func TestCheckDoorQuoteAndPurchaseStatusShape(t *testing.T) {
	f := newPurchaseFixture(t)
	tok := buyToken(t, f)
	status, b := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", tok, `{"name":"SHOP.com"}`)
	var quote map[string]any
	if err := json.Unmarshal([]byte(b), &quote); err != nil {
		t.Fatal(err)
	}
	if status != 200 || len(quote) != 4 || quote["domain"] != "shop.com" || quote["price"] != float64(1500) || quote["currency"] != "usd" || quote["available"] != true {
		t.Fatalf("quote %d %s", status, b)
	}
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseDone)
	status, b = buyRequest(t, f, "GET", buyAPIPath(f)+"/purchases/"+p.ID, tok, "")
	var result map[string]any
	if err := json.Unmarshal([]byte(b), &result); err != nil {
		t.Fatal(err)
	}
	if status != 200 || len(result) != 6 || result["state"] != "done" || result["domain_state"] != StateChecking {
		t.Fatalf("status %d %s", status, b)
	}
}
func TestBrowserBuyPrefillsContactAndHidesUnconfigured(t *testing.T) {
	f := newPurchaseFixture(t)
	c := newBrowser(t)
	f.setUser("owner" + f.acct.Sqid + "@example.com")
	signUp(t, f.consoleFixture, c, "prefill")
	contact := purchaseContact()
	contact.HouseNumber = "42"
	if err := f.st.SetDomainContact(f.acct.ID, contact, ""); err != nil {
		t.Fatal(err)
	}
	base := f.ts.URL + "/a/" + f.acct.Sqid + "/apps/kass"
	status, _, body := postForm(t, c, base+"/domains/check", url.Values{"csrf": {sessionToken(t, f.consoleFixture, c)}, "name": {"shop.com"}})
	if status != 200 || !strings.Contains(body, `name="HouseNumber" value="42"`) || !strings.Contains(body, `name="PhoneCountryCode" value="353"`) {
		t.Fatalf("prefill %d %s", status, body)
	}
	status, _, body = get(t, c, base+"/settings/domains")
	if status != 200 || !strings.Contains(body, base[len(f.ts.URL):]+"/domains/buy") {
		t.Fatalf("buy link %d %s", status, body)
	}
	f.srv.cfg.DomainCatalog = nil
	status, _, body = get(t, c, base+"/settings/domains")
	if status != 200 || strings.Contains(body, "/domains/buy") {
		t.Fatalf("unconfigured link %d %s", status, body)
	}
	status, _, body = get(t, c, base+"/domains/buy")
	if status != 404 {
		t.Fatalf("unconfigured browser %d %s", status, body)
	}
}

func TestBuyDoorLiveAndHeldRefusalsAreNeutral(t *testing.T) {
	f := newPurchaseFixture(t)
	tok := buyToken(t, f)
	p := f.start(t)
	other := planAccount(t, f.consoleFixture, 802)
	if err := f.st.AdvanceDomainPurchase(p.ID, p.State, p.State, func(p *DomainPurchase) { p.AccountID = other.ID }); err != nil {
		t.Fatal(err)
	}
	// A pending journal may already have registered the name at the provider.
	f.reg.Available["shop.com"] = registrar.Availability{Available: false}
	if _, _, err := domains.AttachClaim(context.Background(), f.rel, domains.Claim{Schema: 1, Host: "www.held.com", Account: "foreign", App: "other"}); err != nil {
		t.Fatal(err)
	}
	s1, b1 := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", tok, buyBody())
	s2, b2 := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", tok, strings.ReplaceAll(buyBody(), "shop.com", "held.com"))
	if s1 != 409 || s2 != 409 || b1 != b2 {
		t.Fatalf("live %d %q held %d %q", s1, b1, s2, b2)
	}
}
