package console

import (
	"encoding/json"
	"html"
	"net/url"
	"strings"
	"testing"
)

// publicWhois makes com an ending whose registry allows no WHOIS privacy.
func (f *purchaseFixture) publicWhois(private bool) {
	tld := f.srv.cfg.DomainCatalog.TLDs["com"]
	tld.WhoisPrivacy = &private
	f.srv.cfg.DomainCatalog.TLDs["com"] = tld
}

func TestPublicWhoisOrderFrozenAtStart(t *testing.T) {
	for _, public := range []bool{false, true} {
		f := newPurchaseFixture(t)
		f.publicWhois(!public)
		p := f.start(t)
		f.publicWhois(public) // The catalog changes after the customer confirmed.
		f.authorise(t, p)
		f.until(t, p.ID, PurchaseRegistered)
		if got := f.reg.LastRegister.PublicWhois; f.reg.LastRegister.Domain != "shop.com" || got != public {
			t.Fatalf("order=%+v; want PublicWhois %v", f.reg.LastRegister, public)
		}
	}
}

func TestPublicWhoisAPINeedsConfirmation(t *testing.T) {
	f := newPurchaseFixture(t)
	firstPurchaseAccount(t, f)
	f.publicWhois(false)
	if err := f.addContact(purchaseContact()); err != nil {
		t.Fatal(err)
	}
	status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", buyToken(t, f), `{"name":"shop.com"}`)
	var check struct {
		PublicWhois bool `json:"public_whois"`
	}
	if err := json.Unmarshal([]byte(body), &check); err != nil || status != 200 || !check.PublicWhois {
		t.Fatalf("check: %d %s %v", status, body, err)
	}
	const order = `{"name":"shop.com","app":"kass","currency":"eur","price":1600`
	status, body = buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", buyToken(t, f), order+`}`)
	if status != 422 || !strings.Contains(body, domainBuyCopy["publicWhois"]) {
		t.Fatalf("unconfirmed: %d %s", status, body)
	}
	assertNoPurchaseEffects(t, f)
	status, body = buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", buyToken(t, f), order+`,"public_whois":true}`)
	if status != 200 {
		t.Fatalf("confirmed: %d %s", status, body)
	}
}

func TestPublicWhoisBrowserNotice(t *testing.T) {
	for _, public := range []bool{false, true} {
		f := newPurchaseFixture(t)
		firstPurchaseAccount(t, f)
		f.publicWhois(!public)
		if err := f.addContact(purchaseContact()); err != nil {
			t.Fatal(err)
		}
		c := newBrowser(t)
		f.setUser("owner" + f.acct.Sqid + "@example.com")
		signUp(t, f.consoleFixture, c, "whois-browser")
		values := url.Values{"csrf": {sessionToken(t, f.consoleFixture, c)}, "name": {"shop.com"}}
		status, body := f.browserQuote(t, c, values)
		notice := strings.Contains(html.UnescapeString(body), "<p>"+domainBuyCopy["publicWhois"]+"</p>")
		if status != 200 || notice != public || strings.Contains(body, `name="public_whois" value="1"`) != public {
			t.Fatalf("public=%v: %d notice=%v %s", public, status, notice, body)
		}
		if !public {
			continue
		}
		for _, field := range buyContactFields(purchaseContact()) {
			values.Set(field.Name, field.Value)
		}
		values.Set("currency", "eur")
		values.Set("price", "1600")
		if status, _, body = f.browserBuyDoor(t, c, "buy", values); status != 422 {
			t.Fatalf("unconfirmed: %d %s", status, body)
		}
		assertNoPurchaseEffects(t, f)
		values.Set("public_whois", "1")
		if status, loc, body := f.browserBuyDoor(t, c, "buy", values); status != 303 || !strings.HasPrefix(loc, "https://checkout.example.test/") {
			t.Fatalf("confirmed: %d %s %s", status, loc, body)
		}
	}
}

// A link to pay is never handed out without the notice: not to a client
// resuming someone else's unpaid purchase, nor on the purchase's own page.
func TestPublicWhoisResumeNeedsNotice(t *testing.T) {
	for _, public := range []bool{false, true} {
		f := newPurchaseFixture(t)
		f.publicWhois(!public)
		p := f.start(t)
		f.publicWhois(true) // The purchase's own flag decides, not the catalog's.
		const order = `{"name":"shop.com","app":"kass","currency":"usd","price":1500`
		status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", buyToken(t, f), order+`}`)
		if want := map[bool]int{false: 200, true: 422}[public]; status != want || strings.Contains(body, "checkout_url\":\"http") == public {
			t.Fatalf("public=%v unconfirmed resume: %d %s", public, status, body)
		}
		status, body = buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", buyToken(t, f), order+`,"public_whois":true}`)
		if status != 200 || !strings.Contains(body, p.ID) {
			t.Fatalf("public=%v confirmed resume: %d %s", public, status, body)
		}
		c := newBrowser(t)
		f.setUser("owner" + f.acct.Sqid + "@example.com")
		signUp(t, f.consoleFixture, c, "whois-resume")
		status, _, body = get(t, c, f.ts.URL+domainPurchaseURL(f.acct.Sqid, p.ID))
		if status != 200 || !strings.Contains(body, ">Continue to payment</a>") || strings.Contains(html.UnescapeString(body), "<p>"+domainBuyCopy["publicWhois"]+"</p>") != public {
			t.Fatalf("public=%v card: status %d, or its notice is wrong", public, status)
		}
	}
}
