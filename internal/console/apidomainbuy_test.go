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
	if status != 200 || len(result) != 7 || result["state"] != "done" || result["domain_state"] != StateChecking || result["pointed"] != true {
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
	}
	if status != 200 || json.Unmarshal([]byte(b), &listed) != nil || len(listed.Contacts) != 1 || listed.Contacts[0].ID != added.ID {
		t.Fatalf("list: %d %s", status, b)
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
