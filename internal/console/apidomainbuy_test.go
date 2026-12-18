package console

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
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
	base := f.ts.URL + "/a/" + f.acct.Sqid + "/domains"
	status, body := f.browserQuote(t, c, url.Values{"csrf": {csrf}, "name": {"shop.com"}})
	if status != 200 || !strings.Contains(body, "$15") || strings.Contains(body, "$15 usd") || !strings.Contains(body, "PhoneCountryCode") {
		t.Fatalf("quote status=%d, has price=%v, duplicate currency=%v, has phone=%v", status, strings.Contains(body, "$15"), strings.Contains(body, "$15 usd"), strings.Contains(body, "PhoneCountryCode"))
	}
	for _, want := range []string{accountBuyCopy.RegisteredNote, accountBuyCopy.SavedForNext} {
		if !strings.Contains(body, `<p class="small">`+want+"</p>") {
			t.Errorf("missing visible copy %q", want)
		}
	}
	values := url.Values{"csrf": {csrf}, "name": {"shop.com"}, "currency": {"usd"}, "price": {"1500"}}
	for _, field := range buyContactFields(purchaseContact()) {
		values.Set(field.Name, field.Value)
	}
	status, loc, body := f.browserBuyDoor(t, c, "buy", values)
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
		status, _, body := f.browserBuyDoor(t, c, door, url.Values{"csrf": {"bad"}, "name": {"shop.com"}})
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
	if err := f.addContact(purchaseContact()); err != nil {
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

// TestBuyDoorsAbsentOnHostClaimConsole: no purchase path runs under the
// armed gate. The buy doors are not registered (so the claim census has no
// entry for them), and the purchase pass leaves a live purchase alone.
func TestBuyDoorsAbsentOnHostClaimConsole(t *testing.T) {
	cx := newClaimCase(t)
	for _, p := range claimFixtureCensus(cx.srv.claimEntries.snapshot(), claimFixtures) {
		t.Error(p)
	}
	setupClaimBuyDoors(t, cx)
	if cx.srv.domainBuyReady() {
		t.Fatal("buying is on with host claims on")
	}
	for _, path := range []string{
		"route POST /api/cli/accounts/{account}/domains/check",
		"route POST /api/cli/accounts/{account}/domains/purchases",
		"route POST /api/cli/accounts/{account}/domains/transfers/check",
		"route POST /api/cli/accounts/{account}/domains/transfers",
		"route GET /api/cli/accounts/{account}/domains/purchases/{id}",
		"route GET /api/cli/accounts/{account}/domains/contacts",
		"route POST /api/cli/accounts/{account}/domains/contacts",
		"route PUT /api/cli/accounts/{account}/domains/contacts/{id}",
		"route DELETE /api/cli/accounts/{account}/domains/contacts/{id}",
		"route GET /a/{sqid}/apps/{app}/domains/buy",
		"route POST /a/{sqid}/apps/{app}/domains/check",
		"route POST /a/{sqid}/apps/{app}/domains/buy",
		"route GET /a/{sqid}/apps/{app}/domains/purchases/{id}",
		"route GET /a/{sqid}/apps/{app}/domains/purchases/{id}/status",
		"route GET /a/{sqid}/domains/buy",
		"route POST /a/{sqid}/domains/buy/check",
		"route POST /a/{sqid}/domains/buy",
		"route GET /a/{sqid}/domains/purchases/{id}",
		"route GET /a/{sqid}/domains/purchases/{id}/status",
		"route POST /a/{sqid}/domains/contacts",
		"route POST /a/{sqid}/domains/contacts/{id}",
		"route POST /a/{sqid}/domains/contacts/{id}/remove",
	} {
		if _, ok := claimFixtures[path]; ok {
			t.Errorf("%s is in the host-claim census", path)
		}
	}
	if status := cx.api(t, http.MethodPost, "/api/cli/accounts/bab/domains/check", `{"name":"shop.com"}`); status != http.StatusNotFound {
		t.Fatalf("check door on a host-claim console: %d", status)
	}
	setupClaimPurchase(t, cx)
	before, err := cx.st.DomainPurchase("dp_claim_purchase")
	if err != nil || before == nil {
		t.Fatal(before, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cx.srv.RunClaimWorker(ctx, "StartDomainPurchasePass")
	if err := cx.srv.domainPurchasePass(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := cx.st.DomainPurchase("dp_claim_purchase")
	if err != nil || after.State != before.State || after.Revision != before.Revision {
		t.Fatalf("purchase moved on a host-claim console: %+v -> %+v %v", before, after, err)
	}
	if zone := cx.srv.cfg.ZoneHost.(*zonehosttest.Fake); len(zone.Calls) != 0 {
		t.Fatalf("zone effects: %v", zone.Calls)
	}
}

func TestBrowserBuyOwnerOnlyAndPurchaseIsolation(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	if err := f.st.AddMember(f.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	base := f.ts.URL + "/a/" + f.acct.Sqid + "/domains"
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
		for _, path := range []string{"/buy/check", "/buy"} {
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
		prefix := f.ts.URL + "/a/" + other.Sqid + "/domains/purchases/"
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
	if status != 200 || len(result) != 8 || result["kind"] != "buy" || result["state"] != "done" || result["domain_state"] != StateChecking || result["pointed"] != true {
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
	if err := f.addContact(contact); err != nil {
		t.Fatal(err)
	}
	saved, err := f.st.SavedContacts(context.Background(), f.acct.ID)
	if err != nil || len(saved) != 1 {
		t.Fatal(saved, err)
	}
	base := f.ts.URL + "/a/" + f.acct.Sqid + "/apps/kass"
	// Step 3 starts from the most recently used saved contact, chosen; a
	// new contact's fields start empty.
	status, body := f.browserQuote(t, c, url.Values{"csrf": {sessionToken(t, f.consoleFixture, c)}, "name": {"shop.com"}})
	if status != 200 || !strings.Contains(body, `name="contact" value="`+saved[0].ID+`" checked`) || !strings.Contains(body, "buyer@example.test · IE") ||
		strings.Contains(body, `value="42"`) || !strings.Contains(body, `name="HouseNumber" value=""`) {
		t.Fatalf("prefill %d %s", status, body)
	}
	status, _, body = get(t, c, base+"/settings/domains")
	if status != 200 || !strings.Contains(body, "/a/"+f.acct.Sqid+"/domains/buy?app=kass") {
		t.Fatalf("buy link %d %s", status, body)
	}
	f.srv.cfg.DomainCatalog = nil
	status, _, body = get(t, c, base+"/settings/domains")
	if status != 200 || strings.Contains(body, "/domains/buy") {
		t.Fatalf("unconfigured link %d %s", status, body)
	}
	status, _, body = get(t, c, f.acctURL("/domains/buy"))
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

// ---- Plan 2a Task 10: the account's domains, Not yet, saved contacts ----

type apiDomainsListReply struct {
	Domains []struct {
		Domain   string  `json:"domain"`
		Bought   bool    `json:"bought"`
		Expires  *string `json:"expires"`
		Purchase *struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"purchase"`
		Addresses []struct {
			Host    string `json:"host"`
			App     string `json:"app"`
			InTrash bool   `json:"in_trash"`
			State   string `json:"state"`
		} `json:"addresses"`
	} `json:"domains"`
}

func memberToken(t *testing.T, f *purchaseFixture) string {
	t.Helper()
	if err := f.st.AddMember(f.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	return cliToken(t, f.consoleFixture, "member@example.com", "list-member")
}

func readDomainsList(t *testing.T, f *purchaseFixture, tok string) apiDomainsListReply {
	t.Helper()
	status, b := buyRequest(t, f, "GET", buyAPIPath(f), tok, "")
	if status != 200 {
		t.Fatalf("list: %d %s", status, b)
	}
	var out apiDomainsListReply
	if err := json.Unmarshal([]byte(b), &out); err != nil {
		t.Fatalf("list: %v %s", err, b)
	}
	return out
}

// TestAPIDomainsListGroups: the account's domains as the Domains page
// groups them: one entry per registrable domain, bought here or not, its
// addresses with their app, Trash flag and state. Members read it; another
// account and service credentials do not.
func TestAPIDomainsListGroups(t *testing.T) {
	f := newPurchaseFixture(t)
	f.boughtUnpointed(t)
	adClaim(t, f.consoleFixture, f.acct, "kass", "shop.example")
	adClaim(t, f.consoleFixture, f.acct, "kass", "www.shop.example")
	for _, tok := range []string{buyToken(t, f), memberToken(t, f)} {
		got := readDomainsList(t, f, tok)
		if len(got.Domains) != 2 {
			t.Fatalf("domains: %+v", got)
		}
		bought, elsewhere := got.Domains[0], got.Domains[1]
		if bought.Domain != "shop.com" || !bought.Bought || bought.Expires == nil || len(bought.Addresses) != 0 || bought.Purchase != nil {
			t.Fatalf("bought: %+v", bought)
		}
		if _, err := time.Parse(time.RFC3339, *bought.Expires); err != nil {
			t.Fatalf("expires %q: %v", *bought.Expires, err)
		}
		if elsewhere.Domain != "shop.example" || elsewhere.Bought || elsewhere.Expires != nil || len(elsewhere.Addresses) != 2 {
			t.Fatalf("elsewhere: %+v", elsewhere)
		}
		for i, host := range []string{"shop.example", "www.shop.example"} {
			a := elsewhere.Addresses[i]
			if a.Host != host || a.App != "kass" || a.InTrash || a.State == "" {
				t.Fatalf("address %d: %+v", i, a)
			}
		}
	}
	other := planAccount(t, f.consoleFixture, 502)
	otherTok := cliToken(t, f.consoleFixture, "owner"+other.Sqid+"@example.com", "list-other")
	if status, b := buyRequest(t, f, "GET", buyAPIPath(f), otherTok, ""); status != 404 {
		t.Fatalf("stranger: %d %s", status, b)
	}
	// Another account's domain never appears on this account's list, and
	// this account's never on theirs (#2011).
	if _, err := f.st.CreateAppIn(other.ID, "theirs", "owner"+other.Sqid+"@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	adClaim(t, f.consoleFixture, other, "theirs", "theirs.example")
	if got := readDomainsList(t, f, buyToken(t, f)); len(got.Domains) != 2 || got.Domains[0].Domain != "shop.com" || got.Domains[1].Domain != "shop.example" {
		t.Fatalf("after another account's claim: %+v", got)
	}
	status, b := buyRequest(t, f, "GET", "/api/cli/accounts/"+other.Sqid+"/domains", otherTok, "")
	if status != 200 || !strings.Contains(b, `"domain":"theirs.example"`) || strings.Contains(b, "shop.") {
		t.Fatalf("other account's own list: %d %s", status, b)
	}
	svc := serviceToken(t, f.st, f.acct.ID, "list-service", "kass", svcrole.Publish)
	if status, b := buyRequest(t, f, "GET", buyAPIPath(f), svc, ""); status != 401 && status != 403 && status != 404 {
		t.Fatalf("service: %d %s", status, b)
	}
}

// TestAPIDomainsListShowsPurchase: a purchase in flight is on its domain's
// entry; its id only for the owner, who alone can open it.
func TestAPIDomainsListShowsPurchase(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	owner := readDomainsList(t, f, buyToken(t, f))
	if len(owner.Domains) != 1 || owner.Domains[0].Purchase == nil || owner.Domains[0].Purchase.ID != p.ID || owner.Domains[0].Purchase.State != string(PurchaseAwaitingPayment) {
		t.Fatalf("owner: %+v", owner)
	}
	member := readDomainsList(t, f, memberToken(t, f))
	if len(member.Domains) != 1 || member.Domains[0].Purchase == nil || member.Domains[0].Purchase.ID != "" || member.Domains[0].Purchase.State != string(PurchaseAwaitingPayment) {
		t.Fatalf("member: %+v", member)
	}
}

// TestAPIDomainsListWithoutBuyConfigured: the list is a member read, so it
// answers where buying is not configured.
func TestAPIDomainsListWithoutBuyConfigured(t *testing.T) {
	f := newPurchaseFixture(t)
	adClaim(t, f.consoleFixture, f.acct, "kass", "shop.example")
	f.srv.cfg.Registrar = nil
	if f.srv.domainBuyReady() {
		t.Fatal("buying still configured")
	}
	got := readDomainsList(t, f, memberToken(t, f))
	if len(got.Domains) != 1 || got.Domains[0].Domain != "shop.example" {
		t.Fatalf("list: %+v", got)
	}
}

// TestAPIContactsWorkWithBuyingOff: the saved-contact doors are the
// owner's personal data, like the browser's (Task 9), so they list, add,
// edit and remove while buying is not configured. Members still get 404.
func TestAPIContactsWorkWithBuyingOff(t *testing.T) {
	f := newPurchaseFixture(t)
	f.srv.cfg.Registrar = nil
	if f.srv.domainBuyReady() {
		t.Fatal("buying still configured")
	}
	tok := buyToken(t, f)
	path := buyAPIPath(f) + "/contacts"
	contact, _ := json.Marshal(purchaseContact())
	status, b := buyRequest(t, f, "POST", path, tok, string(contact))
	var added struct{ ID string }
	if status != 200 || json.Unmarshal([]byte(b), &added) != nil || added.ID == "" {
		t.Fatalf("add: %d %s", status, b)
	}
	if status, b := buyRequest(t, f, "GET", path, tok, ""); status != 200 || !strings.Contains(b, added.ID) {
		t.Fatalf("list: %d %s", status, b)
	}
	if status, b := buyRequest(t, f, "PUT", path+"/"+added.ID, tok, string(contact)); status != 200 {
		t.Fatalf("edit: %d %s", status, b)
	}
	member := memberToken(t, f)
	if status, b := buyRequest(t, f, "GET", path, member, ""); status != 404 {
		t.Fatalf("member: %d %s", status, b)
	}
	if status, b := buyRequest(t, f, "DELETE", path+"/"+added.ID, tok, ""); status != 200 {
		t.Fatalf("remove: %d %s", status, b)
	}
	// Buying itself stays off.
	if status, b := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", tok, `{"name":"shop.com"}`); status != 404 {
		t.Fatalf("check with buying off: %d %s", status, b)
	}
}

// TestAPIPurchaseNotYetExplicit: no app buys nothing unless the request
// says not_yet; an app and not_yet together are refused too. A Not yet
// purchase answers pointed false; an app's answers true. contact_id picks
// the saved contact the purchase freezes.
func TestAPIPurchaseNotYetExplicit(t *testing.T) {
	f := newPurchaseFixture(t)
	tok := buyToken(t, f)
	first := f.saveContact(t, purchaseContact())
	picked := purchaseContact()
	picked.FirstName = "Picked"
	second := f.saveContact(t, picked)
	if err := f.st.TouchSavedContact(context.Background(), f.acct.ID, first.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"name":"shop.com","app":"","currency":"usd","price":1500}`,
		`{"name":"shop.com","currency":"usd","price":1500}`,
		`{"name":"shop.com","app":"kass","not_yet":true,"currency":"usd","price":1500}`,
	} {
		status, b := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", tok, body)
		if status != 422 || !strings.Contains(b, `"code":"app"`) {
			t.Fatalf("%s: %d %s", body, status, b)
		}
	}
	f.assertStartedNothing(t)
	status, b := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", tok,
		`{"name":"shop.com","app":"","not_yet":true,"contact_id":"`+second.ID+`","currency":"usd","price":1500}`)
	if status != 200 {
		t.Fatalf("not yet: %d %s", status, b)
	}
	var started struct{ ID string }
	if err := json.Unmarshal([]byte(b), &started); err != nil || started.ID == "" {
		t.Fatalf("start answer %s: %v", b, err)
	}
	p := f.read(t, started.ID)
	if p.App != "" {
		t.Fatalf("app %q", p.App)
	}
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseDone)
	if got := f.registrant(t, "shop.com"); got.FirstName != "Picked" {
		t.Fatalf("registrant %+v, want the picked contact", got)
	}
	status, b = buyRequest(t, f, "GET", buyAPIPath(f)+"/purchases/"+p.ID, tok, "")
	if status != 200 || !strings.Contains(b, `"pointed":false`) || !strings.Contains(b, `"state":"done"`) {
		t.Fatalf("status %d %s", status, b)
	}
	q := newPurchaseFixture(t)
	qp := q.start(t)
	status, b = buyRequest(t, q, "GET", buyAPIPath(q)+"/purchases/"+qp.ID, buyToken(t, q), "")
	if status != 200 || !strings.Contains(b, `"pointed":true`) {
		t.Fatalf("app purchase status %d %s", status, b)
	}
}

// TestAPIContactsOwnerOnly: the saved-contact doors list, add, edit and
// remove for the owner. Members, service credentials and another account
// get 404s (or the credential refusal); another account's contact is the
// same 404 as an unknown one; an invalid contact is 422 code contact.
func TestAPIContactsOwnerOnly(t *testing.T) {
	f := newPurchaseFixture(t)
	tok := buyToken(t, f)
	path := buyAPIPath(f) + "/contacts"
	contact, _ := json.Marshal(purchaseContact())
	status, b := buyRequest(t, f, "POST", path, tok, string(contact))
	if status != 200 {
		t.Fatalf("add: %d %s", status, b)
	}
	var added struct {
		ID      string            `json:"id"`
		Contact registrar.Contact `json:"contact"`
	}
	if err := json.Unmarshal([]byte(b), &added); err != nil || added.ID == "" || added.Contact != purchaseContact() {
		t.Fatalf("add answer %s: %v", b, err)
	}
	status, b = buyRequest(t, f, "GET", path, tok, "")
	var listed struct {
		Contacts []struct {
			ID      string            `json:"id"`
			Contact registrar.Contact `json:"contact"`
		} `json:"contacts"`
		BillingCurrency *string `json:"billing_currency"`
	}
	if status != 200 || json.Unmarshal([]byte(b), &listed) != nil || len(listed.Contacts) != 1 || listed.Contacts[0].ID != added.ID {
		t.Fatalf("list: %d %s", status, b)
	}
	// billing_currency is the account's own billing currency, and "" while
	// none is set, never the book's default.
	for _, currency := range []string{"", "gbp"} {
		b0, err := f.st.BillingAccount(f.acct.ID)
		if err != nil {
			t.Fatal(err)
		}
		if b0 == nil {
			b0 = &billingAccount{AccountID: f.acct.ID, PaidPacks: map[string]int{}, Annual: -1}
		}
		b0.Currency = currency
		if err := f.st.PutBillingState(*b0); err != nil {
			t.Fatal(err)
		}
		status, b = buyRequest(t, f, "GET", path, tok, "")
		listed.BillingCurrency = nil
		if status != 200 || json.Unmarshal([]byte(b), &listed) != nil || listed.BillingCurrency == nil || *listed.BillingCurrency != currency {
			t.Fatalf("billing_currency with %q set: %d %s", currency, status, b)
		}
	}
	edited := purchaseContact()
	edited.City = "Cork"
	editBody, _ := json.Marshal(edited)
	if status, b := buyRequest(t, f, "PUT", path+"/"+added.ID, tok, string(editBody)); status != 200 {
		t.Fatalf("edit: %d %s", status, b)
	}
	if sc, err := f.st.SavedContact(context.Background(), f.acct.ID, added.ID); err != nil || sc == nil || sc.Contact.City != "Cork" || sc.Version != 2 {
		t.Fatalf("edited: %+v %v", sc, err)
	}
	if status, b := buyRequest(t, f, "POST", path, tok, `{"first_name":"Jane"}`); status != 422 || !strings.Contains(b, `"code":"contact"`) {
		t.Fatalf("invalid add: %d %s", status, b)
	}
	if status, b := buyRequest(t, f, "PUT", path+"/"+added.ID, tok, `{"first_name":"Jane"}`); status != 422 || !strings.Contains(b, `"code":"contact"`) {
		t.Fatalf("invalid edit: %d %s", status, b)
	}

	other := planAccount(t, f.consoleFixture, 502)
	theirs, err := f.st.AddSavedContact(context.Background(), other.ID, purchaseContact(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"PUT", "DELETE"} {
		s1, b1 := buyRequest(t, f, method, path+"/"+theirs.ID, tok, string(editBody))
		s2, b2 := buyRequest(t, f, method, path+"/dc_unknown", tok, string(editBody))
		if s1 != 404 || s2 != 404 || b1 != b2 {
			t.Fatalf("%s foreign %d %q unknown %d %q", method, s1, b1, s2, b2)
		}
	}

	member := memberToken(t, f)
	svc := serviceToken(t, f.st, f.acct.ID, "contacts-service", "kass", svcrole.Publish)
	otherTok := cliToken(t, f.consoleFixture, "owner"+other.Sqid+"@example.com", "contacts-other")
	for _, who := range []string{member, svc, otherTok} {
		for _, r := range []struct{ method, path, body string }{
			{"GET", path, ""}, {"POST", path, string(contact)},
			{"PUT", path + "/" + added.ID, string(editBody)}, {"DELETE", path + "/" + added.ID, ""},
		} {
			status, b := buyRequest(t, f, r.method, r.path, who, r.body)
			if status != 404 && status != 403 && status != 401 {
				t.Fatalf("%s %s: %d %s", r.method, r.path, status, b)
			}
		}
	}
	if sc, err := f.st.SavedContacts(context.Background(), f.acct.ID); err != nil || len(sc) != 1 {
		t.Fatalf("refused callers changed the contacts: %+v %v", sc, err)
	}

	if status, b := buyRequest(t, f, "DELETE", path+"/"+added.ID, tok, ""); status != 200 {
		t.Fatalf("remove: %d %s", status, b)
	}
	if status, b := buyRequest(t, f, "DELETE", path+"/"+added.ID, tok, ""); status != 404 {
		t.Fatalf("remove again: %d %s", status, b)
	}
}

// TestDomainsUnreadSplitsBrowserAndAPI: an unreadable claim fails the list
// with the browser's sentence on the Domains page and the lower-case door
// words for the CLI.
func TestDomainsUnreadSplitsBrowserAndAPI(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	adClaim(t, f.consoleFixture, f.acct, "kass", "shop.example")
	_, etag, err := f.rel.Get(ctx, domains.ClaimKey("shop.example"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.rel.Put(ctx, domains.ClaimKey("shop.example"), []byte(`{not json`), etag); err != nil {
		t.Fatal(err)
	}
	status, b := buyRequest(t, f, "GET", buyAPIPath(f), buyToken(t, f), "")
	if status != http.StatusServiceUnavailable || !strings.Contains(b, domainAPICopy.Unread) || strings.Contains(b, domainsPageCopy.Unread) {
		t.Fatalf("API: %d %s", status, b)
	}
	c, _ := f.ownerBrowser(t)
	status, _, body := get(t, c, f.acctURL("/domains"))
	if status != http.StatusServiceUnavailable || !strings.Contains(body, domainsPageCopy.Unread) {
		t.Fatalf("page: %d %s", status, body)
	}
}

// ---- transfers in, Task 10: the CLI's transfer doors ----

func transferAPIPath(f *purchaseFixture) string { return buyAPIPath(f) + "/transfers" }

// transferStartBody is a start as the CLI sends it, with a new contact.
func transferStartBody(t *testing.T, tf *transferFixture, edit func(map[string]any)) string {
	t.Helper()
	q := transferQuoteFor(tf.srv, tf.acct)
	in := map[string]any{"name": "shop.com", "auth_code": testAuthCode, "contact": purchaseContact(), "currency": q.Currency, "price": q.Price}
	if edit != nil {
		edit(in)
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestAPITransferCheckAndStart: the check prices the transfer and names the
// nameservers it keeps, writing nothing; the start answers the Checkout
// link, and its status is the purchase status door's, kind transfer. The
// CLI transfers by name: no address need be attached. A refusal comes with
// a code the CLI can put right (auth_code, contact, price_changed), another
// account's claim is the neutral claim refusal, and the transfer code is
// never in an answer or a log line.
func TestAPITransferCheckAndStart(t *testing.T) {
	logs := &lockedBuffer{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	tf := newTransferFixture(t)
	f := tf.purchaseFixture
	tok := buyToken(t, f)
	var bodies []string
	call := func(method, path, body string) (int, string) {
		t.Helper()
		status, b := buyRequest(t, f, method, path, tok, body)
		bodies = append(bodies, b)
		return status, b
	}

	status, b := call("POST", transferAPIPath(f)+"/check", `{"name":"SHOP.com"}`)
	var quote struct {
		Domain      string   `json:"domain"`
		Price       int64    `json:"price"`
		Currency    string   `json:"currency"`
		Nameservers []string `json:"nameservers"`
	}
	if err := json.Unmarshal([]byte(b), &quote); err != nil {
		t.Fatalf("check %d %s: %v", status, b, err)
	}
	if status != 200 || quote.Domain != "shop.com" || quote.Price != 1200 || quote.Currency != "usd" ||
		strings.Join(quote.Nameservers, " ") != "ns1.example-dns.test ns2.example-dns.test" {
		t.Fatalf("check %d %s", status, b)
	}
	if n := tf.purchaseCount(t); n != 0 {
		t.Fatalf("the check wrote %d purchase(s)", n)
	}
	// A refusal before payment, in plain words.
	tf.reg.TransferChecks["shop.com"] = registrar.TransferCheck{Reason: "locked"}
	if status, b := call("POST", transferAPIPath(f)+"/check", `{"name":"shop.com"}`); status != 422 || !strings.Contains(b, domainTransferNotNow["locked"]) {
		t.Fatalf("locked check %d %s", status, b)
	}
	tf.reg.TransferChecks["shop.com"] = registrar.TransferCheck{Transferable: true, Cost: registrar.Money{Currency: "usd", Minor: 800}}

	// Another account's claim is the same answer as a domain registered
	// here: the neutral claim refusal, before any payment.
	other := planAccount(t, tf.consoleFixture, 502)
	adApp(t, tf.consoleFixture, other, "theirs")
	adClaim(t, tf.consoleFixture, other, "theirs", "www.foreign.com")
	adBought(t, tf.consoleFixture, other, "bought.com", time.Now().AddDate(1, 0, 0))
	for _, name := range []string{"foreign.com", "bought.com"} {
		tf.reg.TransferChecks[name] = registrar.TransferCheck{Transferable: true, Cost: registrar.Money{Currency: "usd", Minor: 800}}
	}
	sf, bf := call("POST", transferAPIPath(f)+"/check", `{"name":"foreign.com"}`)
	sb, bb := call("POST", transferAPIPath(f)+"/check", `{"name":"bought.com"}`)
	if sf != 409 || sf != sb || bf != strings.ReplaceAll(bb, "bought.com", "foreign.com") {
		t.Fatalf("foreign %d %s, registered here %d %s: want the same neutral refusal", sf, bf, sb, bb)
	}

	// Refusals the CLI can put right, each with its code; none starts a
	// purchase.
	for _, tc := range []struct {
		label, code string
		edit        func(map[string]any)
	}{
		{"no code", "auth_code", func(in map[string]any) { delete(in, "auth_code") }},
		{"bad code", "auth_code", func(in map[string]any) { in["auth_code"] = "has space" }},
		{"bad contact", "contact", func(in map[string]any) { c := purchaseContact(); c.Phone = "not-digits"; in["contact"] = c }},
		{"both contacts", "contact", func(in map[string]any) { in["contact_id"] = "sc_x" }},
	} {
		status, b := call("POST", transferAPIPath(f), transferStartBody(t, tf, tc.edit))
		if status != 422 || !strings.Contains(b, `"code":"`+tc.code+`"`) {
			t.Fatalf("%s: %d %s", tc.label, status, b)
		}
	}
	status, b = call("POST", transferAPIPath(f), transferStartBody(t, tf, func(in map[string]any) { in["price"] = 999 }))
	var changed map[string]any
	if err := json.Unmarshal([]byte(b), &changed); err != nil {
		t.Fatal(err)
	}
	if status != 409 || changed["code"] != "price_changed" || changed["price"] != float64(1200) || changed["currency"] != "usd" || changed["domain"] != "shop.com" {
		t.Fatalf("price changed %d %s", status, b)
	}
	if n := tf.purchaseCount(t); n != 0 {
		t.Fatalf("refused starts wrote %d purchase(s)", n)
	}

	// The start: the Checkout link, and the record keeps the code and the
	// nameservers.
	status, b = call("POST", transferAPIPath(f), transferStartBody(t, tf, nil))
	var started struct {
		ID          string `json:"id"`
		CheckoutURL string `json:"checkout_url"`
		State       string `json:"state"`
	}
	if err := json.Unmarshal([]byte(b), &started); err != nil || status != 200 {
		t.Fatalf("start %d %s %v", status, b, err)
	}
	p, err := tf.st.DomainPurchase(started.ID)
	if err != nil || p == nil {
		t.Fatalf("purchase %s: %v", started.ID, err)
	}
	info, err := tf.fake.PaymentCheckout(context.Background(), p.CheckoutSession)
	if err != nil {
		t.Fatal(err)
	}
	if started.CheckoutURL != info.URL || started.State != "awaiting_payment" || p.Kind != PurchaseKindTransfer || p.AuthCode != testAuthCode ||
		strings.Join(p.Nameservers, " ") != "ns1.example-dns.test ns2.example-dns.test" || p.AccountID != tf.acct.ID {
		t.Fatalf("start %s, purchase %+v", b, p)
	}
	// Again: the same transfer resumes, its code not replaced.
	status, b = call("POST", transferAPIPath(f), transferStartBody(t, tf, func(in map[string]any) { in["auth_code"] = "Other-code-1" }))
	if status != 200 || !strings.Contains(b, `"id":"`+started.ID+`"`) {
		t.Fatalf("resume %d %s", status, b)
	}
	if p, _ := tf.st.DomainPurchase(started.ID); p.AuthCode != testAuthCode {
		t.Fatal("a resumed start replaced the code")
	}
	if n := tf.purchaseCount(t); n != 1 {
		t.Fatalf("%d purchases, want 1", n)
	}
	// Its status is the purchase status door's.
	status, b = call("GET", buyAPIPath(f)+"/purchases/"+started.ID, "")
	if status != 200 || !strings.Contains(b, `"kind":"transfer"`) || !strings.Contains(b, `"state":"awaiting_payment"`) || !strings.Contains(b, `"stage":"awaiting"`) {
		t.Fatalf("status %d %s", status, b)
	}
	for _, b := range bodies {
		if strings.Contains(b, testAuthCode) {
			t.Fatalf("an answer carries the transfer code: %s", b)
		}
	}
	if strings.Contains(logs.String(), testAuthCode) {
		t.Fatalf("transfer code logged:\n%s", logs.String())
	}
}

// TestAPITransferOwnerOnlyServiceClosed: the transfer doors are a person's
// and the owner's (a member and a service credential are refused before
// any check), closed to every service role, behind the buy door's gate
// (404 for the owner too with buying off) and not registered on a
// host-claim console.
func TestAPITransferOwnerOnlyServiceClosed(t *testing.T) {
	tf := newTransferFixture(t)
	f := tf.purchaseFixture
	if err := f.st.AddMember(f.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	doors := []struct{ path, body string }{
		{"/check", `{"name":"shop.com"}`},
		{"", transferStartBody(t, tf, nil)},
	}
	for _, tok := range []string{cliToken(t, f.consoleFixture, "member@example.com", "transfer-member"), serviceToken(t, f.st, f.acct.ID, "transfer-service", "kass", svcrole.Admin)} {
		for _, d := range doors {
			status, b := buyRequest(t, f, "POST", transferAPIPath(f)+d.path, tok, d.body)
			if status != 404 && status != 403 && status != 401 {
				t.Fatalf("%q: %d %s", d.path, status, b)
			}
		}
	}
	if len(f.reg.Calls) != 0 || tf.purchaseCount(t) != 0 {
		t.Fatalf("refused doors reached admission: registrar %v, %d purchase(s)", f.reg.Calls, tf.purchaseCount(t))
	}
	tok := buyToken(t, f)
	f.srv.cfg.DomainCatalog.DailyCap = 0
	for _, d := range doors {
		if status, b := buyRequest(t, f, "POST", transferAPIPath(f)+d.path, tok, d.body); status != 404 {
			t.Fatalf("buying off %q: %d %s", d.path, status, b)
		}
	}
	want := map[string]bool{
		"POST /api/cli/accounts/{account}/domains/transfers/check": true,
		"POST /api/cli/accounts/{account}/domains/transfers":       true,
	}
	for _, d := range routeDecls {
		if !want[d.Pattern] {
			continue
		}
		delete(want, d.Pattern)
		if d.Kind != kindCLI || d.Gate != gateNoHostClaim || !d.Allow.Empty() {
			t.Errorf("%s: want a CLI door, gateNoHostClaim, closed to every service role", d.Pattern)
		}
	}
	if len(want) != 0 {
		t.Fatalf("not declared: %v", want)
	}
}
