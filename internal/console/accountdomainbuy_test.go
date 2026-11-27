package console

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/svcrole"
)

// The account's three-step buy, its saved contacts, the account-scoped
// purchase card and the old app-scoped routes' redirects (Plan 2a Task 9).

func (f *purchaseFixture) acctURL(path string) string {
	return f.ts.URL + "/a/" + f.acct.Sqid + path
}

// contactForm is a contact as the browser forms post it.
func contactForm(c registrar.Contact) url.Values {
	return url.Values{
		"FirstName": {c.FirstName}, "LastName": {c.LastName}, "Company": {c.Company}, "Email": {c.Email},
		"PhoneCountryCode": {c.PhoneCountryCode}, "Phone": {c.Phone}, "Street": {c.Street}, "HouseNumber": {c.HouseNumber},
		"City": {c.City}, "State": {c.State}, "PostalCode": {c.PostalCode}, "Country": {c.Country},
	}
}

func withValues(base url.Values, kv ...string) url.Values {
	out := url.Values{}
	for k, v := range base {
		out[k] = append([]string(nil), v...)
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out.Set(kv[i], kv[i+1])
	}
	return out
}

// lastCheckout is the last Checkout request the provider fake was sent.
func (f *purchaseFixture) lastCheckout(t *testing.T) billing.PaymentCheckoutRequest {
	t.Helper()
	for i := len(f.fake.Sent) - 1; i >= 0; i-- {
		if f.fake.Sent[i].Kind != billing.PreparedPaymentCheckout {
			continue
		}
		var body struct {
			Request billing.PaymentCheckoutRequest
		}
		if err := json.Unmarshal(f.fake.Sent[i].Body, &body); err != nil {
			t.Fatal(err)
		}
		return body.Request
	}
	t.Fatal("no checkout sent")
	return billing.PaymentCheckoutRequest{}
}

func (f *purchaseFixture) purchaseCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.st.db.QueryRow(`SELECT count(*) FROM domain_purchases WHERE account_id=?`, f.acct.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// assertStartedNothing: no purchase row, no registrar call, no Checkout.
func (f *purchaseFixture) assertStartedNothing(t *testing.T) {
	t.Helper()
	if n := f.purchaseCount(t); n != 0 {
		t.Fatalf("%d purchase(s) written", n)
	}
	if len(f.reg.Calls) != 0 {
		t.Fatalf("registrar calls: %v", f.reg.Calls)
	}
	if n := f.sent(billing.PreparedPaymentCheckout); n != 0 {
		t.Fatalf("%d checkout(s) sent", n)
	}
}

func TestAccountBuyThreeStepsToCheckout(t *testing.T) {
	for _, saved := range []bool{false, true} {
		t.Run(map[bool]string{false: "new contact", true: "saved contact"}[saved], func(t *testing.T) {
			f := newPurchaseFixture(t)
			if _, err := f.st.CreateAppIn(f.acct.ID, "blog", "buyer@example.test", time.Now()); err != nil {
				t.Fatal(err)
			}
			var savedID string
			if saved {
				sc, err := f.st.AddSavedContact(context.Background(), f.acct.ID, purchaseContact(), time.Now())
				if err != nil {
					t.Fatal(err)
				}
				savedID = sc.ID
			}
			c, csrf := f.ownerBrowser(t)
			base := "/a/" + f.acct.Sqid + "/domains/buy"

			// Step 1, preselected from an app's Settings.
			status, _, body := get(t, c, f.acctURL("/domains/buy?app=kass"))
			if status != 200 || !strings.Contains(body, `action="`+base+`/check"`) || !strings.Contains(body, `name="app" value="kass"`) {
				t.Fatalf("step 1: %d %s", status, body)
			}
			// Step 1 -> quote -> step 2.
			status, loc, body := postForm(t, c, f.acctURL("/domains/buy/check"), url.Values{"csrf": {csrf}, "name": {"SHOP.com"}, "app": {"kass"}})
			if status != http.StatusSeeOther || loc != base+"?step=app&name=shop.com&app=kass" {
				t.Fatalf("check: %d %q %s", status, loc, body)
			}
			if n := purchaseCalls(f.reg.Calls, "check:"); n != 1 {
				t.Fatalf("registrar checks %d, want 1", n)
			}
			status, _, body = get(t, c, f.ts.URL+loc)
			if status != 200 || !strings.Contains(body, "<code>shop.com</code>") || !strings.Contains(body, "$15") ||
				!strings.Contains(body, `value="app:kass" checked`) || !strings.Contains(body, `value="app:blog"`) || !strings.Contains(body, `value="notyet"`) {
				t.Fatalf("step 2: %d %s", status, body)
			}
			// The app stays changeable: choosing blog goes to step 3 for blog.
			status, loc, _ = get(t, c, f.acctURL("/domains/buy?step=pay&name=shop.com&choice=app:blog"))
			if status != http.StatusSeeOther || loc != base+"?step=pay&name=shop.com&app=blog" {
				t.Fatalf("choice: %d %q", status, loc)
			}
			status, _, body = get(t, c, f.ts.URL+loc)
			if status != 200 || !strings.Contains(body, `action="`+base+`"`) || !strings.Contains(body, `name="currency" value="usd"`) ||
				!strings.Contains(body, `name="price" value="1500"`) || !strings.Contains(body, `name="app" value="blog"`) || !strings.Contains(body, `value="new"`) {
				t.Fatalf("step 3: %d %s", status, body)
			}
			wantContactAutocomplete(t, body, 1)
			if saved && !strings.Contains(body, `value="`+savedID+`" checked`) {
				t.Fatal("step 3 does not preselect the most recently used saved contact")
			}
			if !saved && !strings.Contains(body, `name="contact" value="new"`) {
				t.Fatal("step 3 with no saved contact does not ask for a new one")
			}
			// Step 3 -> purchase -> Checkout.
			form := url.Values{"csrf": {csrf}, "name": {"shop.com"}, "app": {"blog"}, "currency": {"usd"}, "price": {"1500"}}
			if saved {
				form.Set("contact", savedID)
			} else {
				form = withValues(contactForm(purchaseContact()), "csrf", csrf, "name", "shop.com", "app", "blog", "currency", "usd", "price", "1500", "contact", "new")
			}
			status, loc, body = postForm(t, c, f.acctURL("/domains/buy"), form)
			p, err := f.srv.ownLiveDomainPurchase(context.Background(), f.acct.ID, "shop.com")
			if err != nil || p == nil {
				t.Fatalf("no purchase: %d %s %v", status, body, err)
			}
			info, err := f.fake.PaymentCheckout(context.Background(), p.CheckoutSession)
			if err != nil {
				t.Fatal(err)
			}
			if status != http.StatusSeeOther || loc != info.URL {
				t.Fatalf("buy: %d %q, want 303 to %q", status, loc, info.URL)
			}
			if p.App != "blog" || p.Contact.Email != purchaseContact().Email {
				t.Fatalf("purchase app %q contact %+v", p.App, p.Contact)
			}
			back := f.srv.cfg.Origin + "/a/" + f.acct.Sqid + "/domains/purchases/" + p.ID
			if r := f.lastCheckout(t); r.SuccessURL != back || r.CancelURL != back {
				t.Fatalf("checkout return %q / %q, want %q", r.SuccessURL, r.CancelURL, back)
			}
			if contacts, _ := f.st.SavedContacts(context.Background(), f.acct.ID); len(contacts) != 1 {
				t.Fatalf("saved contacts after the purchase: %d, want 1", len(contacts))
			}
		})
	}
}

func TestAccountBuyNotYetNeedsExplicitChoice(t *testing.T) {
	f := newPurchaseFixture(t)
	c, csrf := f.ownerBrowser(t)
	base := "/a/" + f.acct.Sqid + "/domains/buy"
	// No app and no notyet=1 is never a silent "Not yet": step 2 again.
	for _, q := range []string{"?step=pay&name=shop.com", "?step=pay&name=shop.com&app=", "?step=pay&name=shop.com&notyet=0", "?step=pay&name=shop.com&app=nosuch"} {
		status, _, body := get(t, c, f.acctURL("/domains/buy"+q))
		if status != 200 || !strings.Contains(body, `name="choice"`) || strings.Contains(body, `name="contact"`) {
			t.Fatalf("%s: %d %s", q, status, body)
		}
		if strings.Contains(body, `value="notyet" checked`) {
			t.Fatalf("%s: Not yet is preselected", q)
		}
	}
	status, loc, _ := get(t, c, f.acctURL("/domains/buy?step=pay&name=shop.com&choice=notyet"))
	if status != http.StatusSeeOther || loc != base+"?step=pay&name=shop.com&notyet=1" {
		t.Fatalf("choice notyet: %d %q", status, loc)
	}
	status, _, body := get(t, c, f.ts.URL+loc)
	if status != 200 || !strings.Contains(body, `name="notyet" value="1"`) || !strings.Contains(body, accountBuyCopy.NotYet) || strings.Contains(body, `name="app" value="kass"`) {
		t.Fatalf("step 3 not yet: %d %s", status, body)
	}
	// The purchase door refuses the same way: back to step 2, nothing started.
	form := withValues(contactForm(purchaseContact()), "csrf", csrf, "name", "shop.com", "currency", "usd", "price", "1500", "contact", "new")
	status, loc, _ = postForm(t, c, f.acctURL("/domains/buy"), form)
	if status != http.StatusSeeOther || loc != base+"?step=app&name=shop.com" {
		t.Fatalf("buy without a choice: %d %q", status, loc)
	}
	f.assertStartedNothing(t)
	// An explicit Not yet buys with no app.
	status, _, body = postForm(t, c, f.acctURL("/domains/buy"), withValues(form, "notyet", "1"))
	p, err := f.srv.ownLiveDomainPurchase(context.Background(), f.acct.ID, "shop.com")
	if status != http.StatusSeeOther || err != nil || p == nil || p.App != "" {
		t.Fatalf("not yet: %d %s %+v %v", status, body, p, err)
	}
}

func TestNotYetCheckoutReturnsToAccountPath(t *testing.T) {
	f := newPurchaseFixture(t)
	c, csrf := f.ownerBrowser(t)
	form := withValues(contactForm(purchaseContact()), "csrf", csrf, "name", "shop.com", "notyet", "1", "currency", "usd", "price", "1500", "contact", "new")
	if status, _, body := postForm(t, c, f.acctURL("/domains/buy"), form); status != http.StatusSeeOther {
		t.Fatalf("buy: %d %s", status, body)
	}
	p, err := f.srv.ownLiveDomainPurchase(context.Background(), f.acct.ID, "shop.com")
	if err != nil || p == nil {
		t.Fatal(p, err)
	}
	path := "/a/" + f.acct.Sqid + "/domains/purchases/" + p.ID
	if got := domainPurchaseURL(f.acct.Sqid, p.ID); got != path {
		t.Fatalf("domainPurchaseURL = %q, want %q", got, path)
	}
	if r := f.lastCheckout(t); r.SuccessURL != f.srv.cfg.Origin+path || r.CancelURL != f.srv.cfg.Origin+path {
		t.Fatalf("checkout return %q / %q", r.SuccessURL, r.CancelURL)
	}
	status, _, body := get(t, c, f.ts.URL+path)
	if status != 200 || purchaseAttr(purchaseElement(t, body, "purchase-continue"), "href") == "" {
		t.Fatalf("card: %d %s", status, body)
	}
	if status, _, body := get(t, c, f.ts.URL+path+"/status"); status != 200 || !strings.Contains(body, `"state":"awaiting_payment"`) {
		t.Fatalf("status: %d %s", status, body)
	}
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseDone)
	status, _, body = get(t, c, f.ts.URL+path)
	want := strings.NewReplacer("{domain}", "shop.com").Replace(accountBuyCopy.ReadyTitle)
	if status != 200 || purchaseText(purchaseElement(t, body, "purchase-title")) != want ||
		purchaseText(purchaseElement(t, body, "purchase-lede")) != accountBuyCopy.ReadyLede {
		t.Fatalf("done card: %d %s", status, body)
	}
	// The done card links to the domain's own page, which shows where the
	// domain points now and offers Point while it points nowhere.
	point := purchaseElement(t, body, "purchase-point")
	if purchaseHidden(point) || purchaseAttr(point, "href") != "/a/"+f.acct.Sqid+"/domains/shop.com" ||
		purchaseText(point) != domainsFill(purchaseReadyCopy.OpenDomain, "{domain}", "shop.com") {
		t.Fatalf("done card's link: %q %q, want the domain's page", purchaseAttr(point, "href"), purchaseText(point))
	}
	if purchaseAttr(purchaseElement(t, body, "purchase-back"), "href") != "/a/"+f.acct.Sqid+"/domains" {
		t.Fatal("the card does not go back to the account's domains")
	}
}

// TestPurchaseCardNoAppReadyLede: a purchase with no app, or one whose app
// went away (Unpointing), never says it is connecting to an app. Between
// registration and the purchase finishing it cannot be pointed yet, so it
// says the readying words; only a finished one says it is ready to point.
func TestPurchaseCardNoAppReadyLede(t *testing.T) {
	for _, p := range []*DomainPurchase{
		{Domain: "shop.com", App: "kass", State: PurchaseCaptured, purchaseDetails: purchaseDetails{Unpointing: true}},
		{Domain: "shop.com", App: "", State: PurchaseCaptured},
		{Domain: "shop.com", App: "", State: PurchaseRegistered},
	} {
		card := purchaseCard(p, "")
		if card.Lede != accountBuyCopy.ReadyingLede || strings.Contains(card.Lede, "kass") {
			t.Errorf("%+v: lede %q", p, card.Lede)
		}
		if purchaseCardCopy[card.Stage.Kind+"Lede"] != accountBuyCopy.ReadyingLede {
			t.Errorf("%+v: the card's script would say %q", p, purchaseCardCopy[card.Stage.Kind+"Lede"])
		}
	}
	for _, domainState := range []string{"", StateLive} {
		card := purchaseCard(&DomainPurchase{Domain: "shop.com", State: PurchaseDone}, domainState)
		if card.Stage.Kind != "ready" || card.Lede != accountBuyCopy.ReadyLede {
			t.Errorf("done (domain %q): %+v", domainState, card)
		}
	}
	card := purchaseCard(&DomainPurchase{Domain: "shop.com", State: PurchaseRegistering}, "")
	if card.Lede != accountBuyCopy.NoAppProgressLede || card.Stage.Steps != [4]string{"done", "active", "", ""} {
		t.Errorf("registering with no app: %+v", card)
	}
}

func TestAccountBuyMemberAndServiceTokenRefused(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	sc, err := f.st.AddSavedContact(context.Background(), f.acct.ID, purchaseContact(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.AddMember(f.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	gets := []string{"/domains/buy", "/domains/buy?step=app&name=shop.com", "/domains/buy?step=pay&name=shop.com&app=kass",
		"/domains/purchases/" + p.ID, "/domains/purchases/" + p.ID + "/status"}
	posts := []string{"/domains/buy/check", "/domains/buy", "/domains/contacts", "/domains/contacts/" + sc.ID, "/domains/contacts/" + sc.ID + "/remove"}
	form := withValues(contactForm(purchaseContact()), "name", "shop.com", "app", "kass", "currency", "usd", "price", "1500", "contact", sc.ID)
	for _, addr := range []string{"member@example.com", "stranger@example.com"} {
		c := newBrowser(t)
		f.setUser(addr)
		signUp(t, f.consoleFixture, c, "acct-buy-"+addr)
		for _, path := range gets {
			if status, _, body := get(t, c, f.acctURL(path)); status != 404 || body != "404 page not found\n" {
				t.Fatalf("%s GET %s: %d %q", addr, path, status, body)
			}
		}
		for _, path := range posts {
			a := rawPost(t, c, f.acctURL(path), withValues(form, "csrf", sessionToken(t, f.consoleFixture, c)), "")
			if a.Status != 404 || a.Body != "404 page not found\n" {
				t.Fatalf("%s POST %s: %+v", addr, path, a)
			}
		}
	}
	// A service credential is not a session: every door sends it to sign in.
	service := serviceToken(t, f.st, f.acct.ID, "pub", "kass", svcrole.Publish)
	anon := newBrowser(t)
	for _, path := range posts {
		if a := rawPost(t, anon, f.acctURL(path), form, service); a.Status != http.StatusFound || a.Location != "/" {
			t.Fatalf("service POST %s: %+v", path, a)
		}
	}
	for _, path := range gets {
		req, _ := http.NewRequest(http.MethodGet, f.acctURL(path), nil)
		req.Header.Set("Authorization", "Bearer "+service)
		res, err := anon.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/" {
			t.Fatalf("service GET %s: %d %q", path, res.StatusCode, res.Header.Get("Location"))
		}
	}
	if n := f.purchaseCount(t); n != 1 {
		t.Fatalf("purchases %d, want the one started", n)
	}
	if got, _ := f.st.SavedContact(context.Background(), f.acct.ID, sc.ID); got == nil || got.Version != 1 {
		t.Fatalf("saved contact changed: %+v", got)
	}
}

func TestAccountBuyCSRFRequired(t *testing.T) {
	f := newPurchaseFixture(t)
	sc, err := f.st.AddSavedContact(context.Background(), f.acct.ID, purchaseContact(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c, _ := f.ownerBrowser(t)
	form := withValues(contactForm(purchaseContact()), "name", "shop.com", "app", "kass", "currency", "usd", "price", "1500", "contact", sc.ID)
	for _, path := range []string{"/domains/buy/check", "/domains/buy", "/domains/contacts", "/domains/contacts/" + sc.ID, "/domains/contacts/" + sc.ID + "/remove",
		"/apps/kass/domains/check", "/apps/kass/domains/buy"} {
		for _, token := range []string{"", "forged"} {
			a := rawPost(t, c, f.acctURL(path), withValues(form, "csrf", token), "")
			if a.Status != http.StatusForbidden || !strings.Contains(a.Body, domainBuyCopy["csrf"]) {
				t.Fatalf("POST %s csrf=%q: %+v", path, token, a)
			}
		}
	}
	f.assertStartedNothing(t)
	contacts, err := f.st.SavedContacts(context.Background(), f.acct.ID)
	if err != nil || len(contacts) != 1 || contacts[0].Version != 1 {
		t.Fatalf("saved contacts changed: %+v %v", contacts, err)
	}
}

func TestOldPurchaseURLsRedirect(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	c, _ := f.ownerBrowser(t)
	sqid := f.acct.Sqid
	check := func(t *testing.T) {
		t.Helper()
		for old, want := range map[string]string{
			"/apps/kass/domains/buy":                               "/a/" + sqid + "/domains/buy?app=kass",
			"/apps/kass/domains/purchases/" + p.ID:                 "/a/" + sqid + "/domains/purchases/" + p.ID,
			"/apps/kass/domains/purchases/" + p.ID + "/status":     "/a/" + sqid + "/domains/purchases/" + p.ID + "/status",
			"/apps/gone-app/domains/purchases/" + p.ID:             "/a/" + sqid + "/domains/purchases/" + p.ID,
			"/apps/gone-app/domains/purchases/" + p.ID + "/status": "/a/" + sqid + "/domains/purchases/" + p.ID + "/status",
		} {
			if status, loc, _ := get(t, c, f.acctURL(old)); status != http.StatusSeeOther || loc != want {
				t.Errorf("GET %s: %d %q, want 303 %q", old, status, loc, want)
			}
		}
		for _, old := range []string{"/apps/kass/domains/purchases/dp_unknown", "/apps/kass/domains/purchases/dp_unknown/status"} {
			if status, _, body := get(t, c, f.acctURL(old)); status != 404 || body != "404 page not found\n" {
				t.Errorf("GET %s: %d %q", old, status, body)
			}
		}
	}
	check(t)
	// A Checkout return after the app was purged still lands.
	if err := f.st.TrashAppRow(f.acct.ID, "kass", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.st.PurgeAppRow(f.acct.ID, "kass"); err != nil {
		t.Fatal(err)
	}
	check(t)
	if status, _, _ := get(t, c, f.acctURL("/domains/purchases/"+p.ID)); status != 200 {
		t.Fatalf("the account card after the purge: %d", status)
	}
	// The legacy URLs never read the app's state: they land the same once
	// the purged app's name belongs to a linked app.
	t.Run("linked app", func(t *testing.T) {
		if _, err := f.st.CreateLinkedApp(f.acct.ID, "kass", "link:0123456789ab", "0123456789ab", time.Now()); err != nil {
			t.Fatal(err)
		}
		check(t)
	})
}

func TestOldBuyPostsRedirectAndStartNothing(t *testing.T) {
	f := newPurchaseFixture(t)
	c, csrf := f.ownerBrowser(t)
	form := withValues(contactForm(purchaseContact()), "csrf", csrf, "name", "shop.com", "currency", "usd", "price", "1500")
	for _, path := range []string{"/apps/kass/domains/check", "/apps/kass/domains/buy"} {
		status, loc, body := postForm(t, c, f.acctURL(path), form)
		if status != http.StatusSeeOther || loc != "/a/"+f.acct.Sqid+"/domains/buy?app=kass" {
			t.Fatalf("POST %s: %d %q %s", path, status, loc, body)
		}
	}
	// A linked app's stale form lands the same way and starts nothing.
	if _, err := f.st.CreateLinkedApp(f.acct.ID, "blog", "link:0123456789ab", "0123456789ab", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/apps/blog/domains/check", "/apps/blog/domains/buy"} {
		status, loc, body := postForm(t, c, f.acctURL(path), form)
		if status != http.StatusSeeOther || loc != "/a/"+f.acct.Sqid+"/domains/buy?app=blog" {
			t.Fatalf("linked POST %s: %d %q %s", path, status, loc, body)
		}
	}
	f.assertStartedNothing(t)
	if contacts, _ := f.st.SavedContacts(context.Background(), f.acct.ID); len(contacts) != 0 {
		t.Fatalf("a stale form saved a contact: %+v", contacts)
	}
}

func TestPurchaseCardOtherAccount404(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	other := planAccount(t, f.consoleFixture, 502)
	if _, err := f.st.CreateAppIn(other.ID, "kass", "other@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	c := newBrowser(t)
	f.setUser("owner" + other.Sqid + "@example.com")
	signUp(t, f.consoleFixture, c, "card-other")
	for _, prefix := range []string{"/a/" + other.Sqid + "/domains/purchases/", "/a/" + other.Sqid + "/apps/kass/domains/purchases/"} {
		for _, suffix := range []string{"", "/status"} {
			s1, _, b1 := get(t, c, f.ts.URL+prefix+p.ID+suffix)
			s2, _, b2 := get(t, c, f.ts.URL+prefix+"dp_unknown"+suffix)
			if s1 != 404 || s2 != 404 || b1 != b2 {
				t.Fatalf("%s%s: foreign %d %q, unknown %d %q", prefix, suffix, s1, b1, s2, b2)
			}
		}
	}
}

func TestContactsEditRemoveOwnerOnly(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	sc, err := f.st.AddSavedContact(ctx, f.acct.ID, purchaseContact(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.db.Exec(`UPDATE domain_saved_contacts SET handle='H-1' WHERE id=?`, sc.ID); err != nil {
		t.Fatal(err)
	}
	other := planAccount(t, f.consoleFixture, 502)
	foreign, err := f.st.AddSavedContact(ctx, other.ID, purchaseContact(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.AddMember(f.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	edited := purchaseContact()
	edited.FirstName, edited.City = "Janet", "Cork"
	member := newBrowser(t)
	f.setUser("member@example.com")
	signUp(t, f.consoleFixture, member, "contacts-member")
	memberCSRF := sessionToken(t, f.consoleFixture, member)
	for _, path := range []string{"/domains/contacts", "/domains/contacts/" + sc.ID, "/domains/contacts/" + sc.ID + "/remove"} {
		if a := rawPost(t, member, f.acctURL(path), withValues(contactForm(edited), "csrf", memberCSRF), ""); a.Status != 404 {
			t.Fatalf("member POST %s: %+v", path, a)
		}
	}
	c, csrf := f.ownerBrowser(t)
	// Another account's contact is the same 404 as an unknown one.
	for _, id := range []string{foreign.ID, "dc_000000000000"} {
		for _, suffix := range []string{"", "/remove"} {
			if a := rawPost(t, c, f.acctURL("/domains/contacts/"+id+suffix), withValues(contactForm(edited), "csrf", csrf), ""); a.Status != 404 || a.Body != "404 page not found\n" {
				t.Fatalf("POST contact %s%s: %+v", id, suffix, a)
			}
		}
	}
	if got, _ := f.st.SavedContact(ctx, other.ID, foreign.ID); got == nil || got.Version != 1 {
		t.Fatalf("foreign contact changed: %+v", got)
	}
	back := "/a/" + f.acct.Sqid + "/domains#contacts"
	// An invalid edit changes nothing.
	bad := edited
	bad.Country = "Ireland"
	if a := rawPost(t, c, f.acctURL("/domains/contacts/"+sc.ID), withValues(contactForm(bad), "csrf", csrf), ""); a.Status != http.StatusSeeOther || a.Location != back {
		t.Fatalf("invalid edit: %+v", a)
	}
	if got, _ := f.st.SavedContact(ctx, f.acct.ID, sc.ID); got.Version != 1 || got.Contact.FirstName != "Jane" {
		t.Fatalf("invalid edit changed the contact: %+v", got)
	}
	// Edit: new details, the version bumped and the handle cleared.
	if a := rawPost(t, c, f.acctURL("/domains/contacts/"+sc.ID), withValues(contactForm(edited), "csrf", csrf), ""); a.Status != http.StatusSeeOther || a.Location != back {
		t.Fatalf("edit: %+v", a)
	}
	got, _ := f.st.SavedContact(ctx, f.acct.ID, sc.ID)
	if got == nil || got.Contact != edited || got.Version != 2 || got.RegistrarHandle != "" {
		t.Fatalf("edited: %+v", got)
	}
	// Add.
	added := purchaseContact()
	added.FirstName, added.Email = "Sam", "sam@example.test"
	if a := rawPost(t, c, f.acctURL("/domains/contacts"), withValues(contactForm(added), "csrf", csrf), ""); a.Status != http.StatusSeeOther || a.Location != back {
		t.Fatalf("add: %+v", a)
	}
	contacts, _ := f.st.SavedContacts(ctx, f.acct.ID)
	if len(contacts) != 2 {
		t.Fatalf("contacts after add: %+v", contacts)
	}
	// The Domains page lists both with their edit forms.
	status, _, body := get(t, c, f.acctURL("/domains"))
	if status != 200 || !strings.Contains(body, `action="/a/`+f.acct.Sqid+`/domains/contacts/`+sc.ID+`"`) ||
		!strings.Contains(body, `formaction="/a/`+f.acct.Sqid+`/domains/contacts/`+sc.ID+`/remove"`) || !strings.Contains(body, `action="/a/`+f.acct.Sqid+`/domains/contacts"`) {
		t.Fatalf("domains page contacts: %d %s", status, body)
	}
	// Remove.
	if a := rawPost(t, c, f.acctURL("/domains/contacts/"+sc.ID+"/remove"), url.Values{"csrf": {csrf}}, ""); a.Status != http.StatusSeeOther || a.Location != back {
		t.Fatalf("remove: %+v", a)
	}
	if got, _ := f.st.SavedContact(ctx, f.acct.ID, sc.ID); got != nil {
		t.Fatalf("removed contact still there: %+v", got)
	}
}

// browserBuyDoor posts to the account's buy doors as Plan 1's browser
// forms did: door "check" is step 1's search; "buy" is step 3's purchase,
// for kass with a new contact from the form's fields unless the form
// names its own.
func (f *purchaseFixture) browserBuyDoor(t *testing.T, c *http.Client, door string, values url.Values) (int, string, string) {
	t.Helper()
	if door == "check" {
		return postForm(t, c, f.acctURL("/domains/buy/check"), values)
	}
	v := withValues(values)
	if v.Get("app") == "" && v.Get("notyet") == "" {
		v.Set("app", "kass")
	}
	if v.Get("contact") == "" {
		v.Set("contact", "new")
	}
	return postForm(t, c, f.acctURL("/domains/buy"), v)
}

// browserQuote is step 1's search followed on to step 3 for kass: the page
// that shows the quote and confirms it. A refused search is its own answer.
func (f *purchaseFixture) browserQuote(t *testing.T, c *http.Client, values url.Values) (int, string) {
	t.Helper()
	status, loc, body := f.browserBuyDoor(t, c, "check", values)
	if status != http.StatusSeeOther {
		return status, body
	}
	loc = strings.Replace(loc, "step=app", "step=pay", 1)
	if !strings.Contains(loc, "&app=") {
		loc += "&app=kass"
	}
	status, _, body = get(t, c, f.ts.URL+loc)
	return status, body
}

// TestBuyPayAgainShowsQuoteRefusal: when step 3 comes back with a contact
// to correct but the name can no longer be quoted, the page shows the
// quote's refusal, not the contact error it was asked to show.
func TestBuyPayAgainShowsQuoteRefusal(t *testing.T) {
	f := newPurchaseFixture(t)
	contactRef := &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainBuyCopy["contactError"]}
	r := httptest.NewRequest(http.MethodPost, "/a/"+f.acct.Sqid+"/domains/buy", strings.NewReader(url.Values{"name": {"shop.zzz"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	f.srv.buyPayAgain(w, r, pointOwner(f), "", f.acct, nil, contactRef, "kass", "", "new", &registrar.Contact{})
	body := w.Body.String()
	if !strings.Contains(body, html.EscapeString(domainBuyCopy["notOffered"])) || strings.Contains(body, html.EscapeString(domainBuyCopy["contactError"])) {
		t.Fatalf("status %d, want the quote's refusal %q:\n%s", w.Code, domainBuyCopy["notOffered"], body)
	}
}
