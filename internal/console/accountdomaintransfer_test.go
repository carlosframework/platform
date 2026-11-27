package console

import (
	"context"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/svcrole"
)

// The transfer form, its start door and the transfer card (transfers in,
// Task 9): owners only, CSRF on the post, the auth code only in a POST
// body and never shown back.

// newTransferFormFixture is newTransferFixture with shop.com on the
// account's Domains page: registered elsewhere, www.shop.com attached to
// kass. The browser doors serve only such a domain.
func newTransferFormFixture(t *testing.T) *transferFixture {
	t.Helper()
	tf := newTransferFixture(t)
	adClaim(t, tf.consoleFixture, tf.acct, "kass", "www.shop.com")
	return tf
}

// transferPath is the transfer form's path for name on the fixture's
// account.
func (tf *transferFixture) transferPath(name string) string {
	return "/domains/transfer/" + name
}

// transferForm is a start form as the page posts it, with a new contact.
func (tf *transferFixture) transferForm(csrf string) url.Values {
	q := transferQuoteFor(tf.srv, tf.acct)
	return withValues(contactForm(purchaseContact()), "csrf", csrf, "auth_code", testAuthCode, "contact", "new",
		"currency", q.Currency, "price", fmt.Sprint(q.Price))
}

func TestTransferFormShowsNameserversAndPrice(t *testing.T) {
	tf := newTransferFormFixture(t)
	sc, err := tf.st.AddSavedContact(context.Background(), tf.acct.ID, purchaseContact(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c, _ := tf.ownerBrowser(t)
	path := "/a/" + tf.acct.Sqid + tf.transferPath("shop.com")
	status, _, body := get(t, c, tf.acctURL(tf.transferPath("SHOP.com")))
	if status != http.StatusOK {
		t.Fatalf("GET form: %d %s", status, body)
	}
	main := mainOf(t, body)
	for _, want := range []string{
		html.EscapeString(domainsFill(transferFormCopy.Title, "{domain}", "shop.com")),
		// The nameservers it keeps, read from public DNS at check, in order.
		"<code>ns1.example-dns.test</code>" + transferFormCopy.And + "<code>ns2.example-dns.test</code>",
		"$12",
		`<form method="post" action="` + path + `">`,
		`<input type="password" id="auth-code" name="auth_code" autocomplete="off"`,
		`name="currency" value="usd"`, `name="price" value="1200"`,
		`value="` + sc.ID + `" checked`, `value="new"`,
		html.EscapeString(transferFormCopy.Unlock), html.EscapeString(transferFormCopy.GetCode),
		html.EscapeString(transferFormCopy.MoneyBack), html.EscapeString(accountBuyCopy.Pay),
		`href="/a/` + tf.acct.Sqid + `/domains/shop.com"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("form lacks %q:\n%s", want, main)
		}
	}
	wantContactAutocomplete(t, main, 1)
	if strings.Contains(main, "?auth_code") || strings.Contains(main, `method="get"`) {
		t.Errorf("the form could send the code in a URL:\n%s", main)
	}
	if n := purchaseCalls(tf.reg.Calls, "check-transfer:"); n != 1 {
		t.Fatalf("registrar transfer checks %d, want 1", n)
	}
	if n := tf.purchaseCount(t); n != 0 {
		t.Fatalf("the form wrote %d purchase(s)", n)
	}
	// The field style the shared CSS carries for the code and the contact's
	// phone fields, on this form and the buy page's step 3.
	baseRule := "input[type=number], input[type=password], input[type=tel] {"
	if !strings.Contains(body, baseRule) || !strings.Contains(body, ".fields.transfer-code") {
		t.Error("the console's shared CSS lacks the password and phone field rule")
	}
	_, _, buy := get(t, c, tf.acctURL("/domains/buy?step=pay&name=shop.com&app=kass"))
	for label, page := range map[string]string{"transfer form": body, "buy page": buy} {
		if !strings.Contains(page, `<input type="tel"`) || !strings.Contains(page, baseRule) {
			t.Errorf("%s: phone fields not under the shared field rule", label)
		}
	}

	// A refusal before payment: one line says why, the form is not shown,
	// and Check again asks again.
	tf.reg.TransferChecks["shop.com"] = registrar.TransferCheck{Reason: "locked"}
	status, _, body = get(t, c, tf.acctURL(tf.transferPath("shop.com")))
	main = mainOf(t, body)
	if status != http.StatusUnprocessableEntity || !strings.Contains(main, html.EscapeString(domainTransferNotNow["locked"])) ||
		strings.Contains(main, `name="auth_code"`) || !strings.Contains(main, `<form method="get" action="`+path+`"`) ||
		!strings.Contains(main, transferFormCopy.CheckAgain) {
		t.Fatalf("locked: %d\n%s", status, main)
	}
	// A refusal with nothing to retry: no Check again.
	tf.reg.TransferChecks["shop.com"] = registrar.TransferCheck{Transferable: true, Cost: registrar.Money{Currency: "usd", Minor: 800}}
	tf.ds = true
	status, _, body = get(t, c, tf.acctURL(tf.transferPath("shop.com")))
	main = mainOf(t, body)
	if status != http.StatusUnprocessableEntity || !strings.Contains(main, html.EscapeString(domainTransferCopy["dnssec"])) ||
		strings.Contains(main, transferFormCopy.CheckAgain) || strings.Contains(main, `name="auth_code"`) {
		t.Fatalf("dnssec: %d\n%s", status, main)
	}
}

func TestTransferPostRedirectsToCheckout(t *testing.T) {
	tf := newTransferFormFixture(t)
	c, csrf := tf.ownerBrowser(t)
	status, loc, body := postForm(t, c, tf.acctURL(tf.transferPath("shop.com")), tf.transferForm(csrf))
	p, err := tf.srv.ownLiveDomainPurchase(context.Background(), tf.acct.ID, "shop.com")
	if err != nil || p == nil {
		t.Fatalf("no purchase: %d %s %v", status, body, err)
	}
	info, err := tf.fake.PaymentCheckout(context.Background(), p.CheckoutSession)
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusSeeOther || loc != info.URL {
		t.Fatalf("start: %d %q, want 303 to %q", status, loc, info.URL)
	}
	if p.Kind != PurchaseKindTransfer || p.AuthCode != testAuthCode || p.Amount != 1200 || p.Currency != "usd" ||
		strings.Join(p.Nameservers, " ") != "ns1.example-dns.test ns2.example-dns.test" {
		t.Fatalf("purchase %+v", p)
	}
	back := tf.srv.cfg.Origin + domainPurchaseURL(tf.acct.Sqid, p.ID)
	if r := tf.lastCheckout(t); r.SuccessURL != back || r.CancelURL != back {
		t.Fatalf("checkout return %q / %q, want %q", r.SuccessURL, r.CancelURL, back)
	}
}

// TestTransferPostReadsTheCodeOnlyFromTheBody: a code in the query string
// is not a code; the post is refused for the missing one and starts
// nothing.
func TestTransferPostReadsTheCodeOnlyFromTheBody(t *testing.T) {
	tf := newTransferFormFixture(t)
	c, csrf := tf.ownerBrowser(t)
	form := tf.transferForm(csrf)
	form.Del("auth_code")
	status, _, body := postForm(t, c, tf.acctURL(tf.transferPath("shop.com")+"?auth_code="+url.QueryEscape(testAuthCode)), form)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, html.EscapeString(domainTransferCopy["authCode"])) {
		t.Fatalf("code in the query: %d %s", status, body)
	}
	if n := tf.purchaseCount(t); n != 0 {
		t.Fatalf("%d purchase(s) started", n)
	}
}

func TestTransferFormNeverEchoesAuthCode(t *testing.T) {
	logs := &lockedBuffer{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	tf := newTransferFormFixture(t)
	c, csrf := tf.ownerBrowser(t)
	door := tf.acctURL(tf.transferPath("shop.com"))
	noCode := func(label string, status, want int, body string) {
		t.Helper()
		if status != want {
			t.Fatalf("%s: %d, want %d:\n%s", label, status, want, body)
		}
		if strings.Contains(body, testAuthCode) {
			t.Fatalf("%s: the page echoes the auth code:\n%s", label, body)
		}
	}
	// The contact is refused: the form comes back with what was entered,
	// except the code.
	bad := withValues(tf.transferForm(csrf), "Phone", "not-digits")
	status, _, body := postForm(t, c, door, bad)
	noCode("contact refused", status, http.StatusUnprocessableEntity, body)
	if !strings.Contains(body, html.EscapeString(domainBuyCopy["contactError"])) || !strings.Contains(body, `value="not-digits"`) ||
		!strings.Contains(body, `name="auth_code"`) {
		t.Fatalf("contact refused: the form is not shown again as posted:\n%s", body)
	}
	// The price changed: the form comes back with the new price to confirm.
	status, _, body = postForm(t, c, door, withValues(tf.transferForm(csrf), "price", "999"))
	noCode("price changed", status, http.StatusConflict, body)
	if !strings.Contains(body, `name="price" value="1200"`) || !strings.Contains(body, html.EscapeString(domainBuyStateRefusal("priceChanged", 0).Msg)) {
		t.Fatalf("price changed: no new price to confirm:\n%s", body)
	}
	// A refusal page (the domain is signed): no form, no code.
	tf.ds = true
	status, _, body = postForm(t, c, door, tf.transferForm(csrf))
	noCode("refused", status, http.StatusUnprocessableEntity, body)
	if n := tf.purchaseCount(t); n != 0 {
		t.Fatalf("%d purchase(s) started", n)
	}
	// The code is not logged either.
	tf.ds = false
	if status, _, body = postForm(t, c, door, tf.transferForm(csrf)); status != http.StatusSeeOther {
		t.Fatalf("start: %d %s", status, body)
	}
	if strings.Contains(logs.String(), testAuthCode) {
		t.Fatalf("auth code logged:\n%s", logs.String())
	}
}

func TestTransferDoorsOwnerOnlyCSRFAndBuyDoorOff(t *testing.T) {
	tf := newTransferFormFixture(t)
	path := tf.transferPath("shop.com")
	if err := tf.st.AddMember(tf.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	form := tf.transferForm("")
	for _, addr := range []string{"member@example.com", "stranger@example.com"} {
		c := newBrowser(t)
		tf.setUser(addr)
		signUp(t, tf.consoleFixture, c, "transfer-"+addr)
		if status, _, body := get(t, c, tf.acctURL(path)); status != 404 || body != "404 page not found\n" {
			t.Fatalf("%s GET: %d %q", addr, status, body)
		}
		a := rawPost(t, c, tf.acctURL(path), withValues(form, "csrf", sessionToken(t, tf.consoleFixture, c)), "")
		if a.Status != 404 || a.Body != "404 page not found\n" {
			t.Fatalf("%s POST: %+v", addr, a)
		}
	}
	// A service credential is not a session.
	service := serviceToken(t, tf.st, tf.acct.ID, "pub", "kass", svcrole.Publish)
	if a := rawPost(t, newBrowser(t), tf.acctURL(path), form, service); a.Status != http.StatusFound || a.Location != "/" {
		t.Fatalf("service POST: %+v", a)
	}
	// CSRF on the post.
	c, _ := tf.ownerBrowser(t)
	for _, token := range []string{"", "forged"} {
		a := rawPost(t, c, tf.acctURL(path), withValues(form, "csrf", token), "")
		if a.Status != http.StatusForbidden || !strings.Contains(a.Body, domainBuyCopy["csrf"]) || strings.Contains(a.Body, testAuthCode) {
			t.Fatalf("POST csrf=%q: %+v", token, a)
		}
	}
	if n := tf.purchaseCount(t); n != 0 || purchaseCalls(tf.reg.Calls, "check-transfer:") != 0 {
		t.Fatalf("refused doors started %d purchase(s), registrar %v", n, tf.reg.Calls)
	}
	if n := tf.sent(billing.PreparedPaymentCheckout); n != 0 {
		t.Fatalf("%d checkout(s) sent", n)
	}
	// Buying off: the same 404 for the owner.
	tf.srv.cfg.DomainCatalog.DailyCap = 0
	if status, _, body := get(t, c, tf.acctURL(path)); status != 404 || body != "404 page not found\n" {
		t.Fatalf("buy door off GET: %d %q", status, body)
	}
	if a := rawPost(t, c, tf.acctURL(path), withValues(form, "csrf", sessionToken(t, tf.consoleFixture, c)), ""); a.Status != 404 {
		t.Fatalf("buy door off POST: %+v", a)
	}
	// Not registered on a host-claim console.
	found := 0
	for _, d := range routeDecls {
		if d.Pattern == "GET /a/{sqid}/domains/transfer/{domain}" || d.Pattern == "POST /a/{sqid}/domains/transfer/{domain}" {
			found++
			if d.Gate != gateNoHostClaim {
				t.Errorf("%s is registered on a host-claim console", d.Pattern)
			}
		}
	}
	if found != 2 {
		t.Fatalf("transfer doors declared %d times, want 2", found)
	}
}

// TestTransferDoorsServeOnlyTheAccountsDomains: the browser form and its
// post serve only a domain on the account's Domains page, registered
// elsewhere. Another account's domain, a domain the account does not use
// and one registered here are all the same 404, before any admission check.
func TestTransferDoorsServeOnlyTheAccountsDomains(t *testing.T) {
	tf := newTransferFormFixture(t)
	other := planAccount(t, tf.consoleFixture, 502)
	adApp(t, tf.consoleFixture, other, "theirs")
	adClaim(t, tf.consoleFixture, other, "theirs", "www.foreign.com")
	adBought(t, tf.consoleFixture, tf.acct, "bought.com", time.Now().AddDate(1, 0, 0))
	adClaim(t, tf.consoleFixture, tf.acct, "kass", "www.bought.com")
	for _, name := range []string{"foreign.com", "unknown.com", "bought.com"} {
		tf.reg.TransferChecks[name] = registrar.TransferCheck{Transferable: true, Cost: registrar.Money{Currency: "usd", Minor: 800}}
	}
	c, csrf := tf.ownerBrowser(t)
	form := tf.transferForm(csrf)
	answers := map[string]string{}
	for _, name := range []string{"foreign.com", "unknown.com", "bought.com", "www.shop.com"} {
		status, _, get := get(t, c, tf.acctURL(tf.transferPath(name)))
		post := rawPost(t, c, tf.acctURL(tf.transferPath(name)), form, "")
		if status != 404 || get != "404 page not found\n" || post.Status != 404 || post.Body != get {
			t.Fatalf("%s: GET %d %q, POST %+v; want the neutral 404", name, status, get, post)
		}
		answers[name] = get + "|" + post.Body
	}
	if answers["foreign.com"] != answers["unknown.com"] {
		t.Fatalf("a foreign domain answers differently from an unknown one: %q vs %q", answers["foreign.com"], answers["unknown.com"])
	}
	if n := purchaseCalls(tf.reg.Calls, "check-transfer:"); n != 0 || tf.purchaseCount(t) != 0 {
		t.Fatalf("refused doors reached admission: registrar %v, %d purchase(s)", tf.reg.Calls, tf.purchaseCount(t))
	}
	// The account's own domain registered elsewhere is served.
	if status, _, body := get(t, c, tf.acctURL(tf.transferPath("shop.com"))); status != http.StatusOK {
		t.Fatalf("own domain: %d %s", status, body)
	}
}

// TestTransferTryAgainWorksForCLIStartedTransfer: a transfer started from
// the CLI (no address attached here) comes back to the browser card after
// Checkout; its Try again opens the form. That widens the doors for this
// account's own transfer history only: another account's domain and an
// unknown one are still the same 404, and so is another account's ended
// transfer.
func TestTransferTryAgainWorksForCLIStartedTransfer(t *testing.T) {
	tf := newTransferFixture(t)
	tf.reg.TransferChecks["cli.com"] = registrar.TransferCheck{Transferable: true, Cost: registrar.Money{Currency: "usd", Minor: 800}}
	p := transferCardPurchase(t, tf, PurchaseExpired, func(p *DomainPurchase) { p.Domain = "cli.com" })
	other := planAccount(t, tf.consoleFixture, 502)
	adApp(t, tf.consoleFixture, other, "theirs")
	adClaim(t, tf.consoleFixture, other, "theirs", "www.foreign.com")
	theirs := transferCardPurchase(t, tf, PurchaseExpired, func(q *DomainPurchase) { q.Domain, q.AccountID = "theirs.com", other.ID })
	c, csrf := tf.ownerBrowser(t)

	_, _, card := get(t, c, tf.ts.URL+domainPurchaseURL(tf.acct.Sqid, p.ID))
	tryAgain := purchaseAttr(purchaseElement(t, card, "purchase-primary"), "href")
	if tryAgain != "/a/"+tf.acct.Sqid+"/domains/transfer/cli.com" {
		t.Fatalf("Try again %q", tryAgain)
	}
	if status, _, body := get(t, c, tf.ts.URL+tryAgain); status != http.StatusOK || !strings.Contains(body, `name="auth_code"`) {
		t.Fatalf("Try again on a CLI-started transfer: %d %s", status, body)
	}
	if status, loc, body := postForm(t, c, tf.ts.URL+tryAgain, tf.transferForm(csrf)); status != http.StatusSeeOther || loc == "" {
		t.Fatalf("starting again: %d %q %s", status, loc, body)
	}
	var unknown string
	for _, name := range []string{"unknown.com", "foreign.com", theirs.Domain} {
		status, _, body := get(t, c, tf.acctURL(tf.transferPath(name)))
		post := rawPost(t, c, tf.acctURL(tf.transferPath(name)), tf.transferForm(csrf), "")
		if status != 404 || body != "404 page not found\n" || post.Status != 404 || post.Body != body {
			t.Fatalf("%s: GET %d %q, POST %+v; want the neutral 404", name, status, body, post)
		}
		if unknown == "" {
			unknown = body
		} else if body != unknown {
			t.Fatalf("%s answers differently from an unknown domain", name)
		}
	}
}

// transferCardPurchase is a transfer of shop.com in state, written straight
// to the store.
func transferCardPurchase(t *testing.T, tf *transferFixture, state PurchaseState, edit func(*DomainPurchase)) *DomainPurchase {
	t.Helper()
	now := time.Now()
	p := DomainPurchase{ID: newDomainPurchaseID(), Kind: PurchaseKindTransfer, AccountID: tf.acct.ID, Domain: "shop.com", Currency: "usd",
		Amount: 1200, State: state, CheckoutExpires: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now}
	if edit != nil {
		edit(&p)
	}
	if err := tf.st.CreateDomainPurchase(p); err != nil {
		t.Fatal(err)
	}
	return &p
}

func TestTransferCardStages(t *testing.T) {
	tf := newTransferFixture(t)
	c, _ := tf.ownerBrowser(t)
	form := "/a/" + tf.acct.Sqid + "/domains/transfer/shop.com"
	page := "/a/" + tf.acct.Sqid + "/domains/shop.com"
	cc := transferCardCopy
	type want struct {
		title, lede, note, status string
		steps                     []string // state:label per step; nil when the card has none
		chips                     []string // class:label
		primary                   string   // the main button's href
		poll                      bool
	}
	fill := func(s string) string { return domainsFill(s, "{domain}", "shop.com") }
	steps := func(states ...string) []string {
		labels := []string{cc.StepPaid, cc.StepSending, cc.StepWaiting, cc.StepRegistered}
		if states[1] == "done" {
			labels[1] = cc.StepSent
		}
		out := make([]string, 4)
		for i := range out {
			out[i] = states[i] + ":" + labels[i]
		}
		return out
	}
	expires := time.Date(2027, 12, 2, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		state PurchaseState
		edit  func(*DomainPurchase)
		want  want
	}{
		{"sending", PurchaseAuthorised, nil, want{title: fill(cc.MovingTitle), lede: fill(cc.SendingLede), status: cc.StepSending,
			steps: steps("done", "active", "pending", "pending"), poll: true}},
		{"pending", PurchaseTransferPending, func(p *DomainPurchase) { p.Facts.SubmittedAt = time.Now().Add(-time.Hour) },
			want{title: fill(cc.MovingTitle), lede: fill(cc.WaitingLede), note: cc.WaitingNote, status: cc.StepWaiting,
				steps: steps("done", "done", "active", "pending"), poll: true}},
		{"unknown outcome, slow", PurchaseTransferSubmitting, func(p *DomainPurchase) {
			p.Facts.SubmittedAt = time.Now().Add(-8 * 24 * time.Hour)
			p.Facts.Registrar = rUnknown
		}, want{title: fill(cc.MovingTitle), lede: fill(cc.SlowLede), note: cc.SlowNote, status: cc.StepWaiting,
			steps: steps("done", "done", "active", "pending"), poll: true}},
		{"done", PurchaseDone, func(p *DomainPurchase) {
			p.Facts.Registrar, p.Facts.Payment = rCompleted, pCaptured
			p.Facts.Completed = &registrar.Registered{Domain: "shop.com", Expires: expires}
		}, want{title: fill(cc.DoneTitle), lede: domainsFill(cc.DoneLede, "{date}", "2 Dec 2027"), status: fill(cc.DoneTitle), primary: page}},
		{"failed, not charged", PurchaseFailed, func(p *DomainPurchase) {
			p.Reason, p.Facts.Registrar, p.Facts.RegistrarReason, p.Facts.Payment = "auth_code", rFailed, "auth_code", pCancelled
		}, want{title: fill(cc.FailedTitle), lede: transferFailureWords("auth_code"), note: cc.NotChargedNote, status: fill(cc.FailedTitle),
			chips: []string{"chip-expired:" + cc.ChipFailed, "chip-env:" + cc.ChipNotCharged}, primary: form}},
		{"failed, refunded", PurchaseFailed, func(p *DomainPurchase) {
			p.Reason, p.Facts.Registrar, p.Facts.RegistrarReason, p.Facts.Payment, p.Facts.Refund = "rejected", rFailed, "rejected", pCaptured, fSucceeded
		}, want{title: fill(cc.FailedTitle), lede: transferFailureWords("rejected"), note: domainsFill(cc.RefundedNote, "{amount}", "$12"),
			status: fill(cc.FailedTitle), chips: []string{"chip-expired:" + cc.ChipFailed, "chip-env:" + cc.ChipRefunded}, primary: form}},
		{"failed, unknown reason", PurchaseFailed, func(p *DomainPurchase) {
			p.Reason, p.Facts.Registrar, p.Facts.RegistrarReason, p.Facts.Payment = "something new", rFailed, "something new", pCancelled
		}, want{title: fill(cc.FailedTitle), lede: transferFailureReason[""], note: cc.NotChargedNote, status: fill(cc.FailedTitle),
			chips: []string{"chip-expired:" + cc.ChipFailed, "chip-env:" + cc.ChipNotCharged}, primary: form}},
		{"refunding", PurchaseTransferRefunding, func(p *DomainPurchase) {
			p.Facts.Registrar, p.Facts.RegistrarReason, p.Facts.Payment = rFailed, "timeout", pCaptured
		}, want{title: fill(cc.FailedTitle), lede: transferFailureWords("timeout"), note: domainsFill(cc.RefundingNote, "{amount}", "$12"),
			status: cc.StatusRefunding, chips: []string{"chip-expired:" + cc.ChipFailed, "chip-env:" + cc.ChipRefunding}, poll: true}},
		{"expired", PurchaseExpired, nil, want{title: fill(cc.ExpiredTitle), lede: fill(cc.ExpiredLede), status: fill(cc.ExpiredTitle),
			chips: []string{"chip-env:" + cc.ChipNotCharged}, primary: form}},
		{"unpaid", PurchaseUnpaid, nil, want{title: fill(cc.UnpaidTitle), lede: cc.UnpaidLede, status: fill(cc.UnpaidTitle), primary: page}},
		{"awaiting payment", PurchaseAwaitingPayment, nil, want{title: fill(cc.AwaitingTitle), lede: fill(cc.AwaitingLede), status: cc.StatusAwaiting, poll: true}},
		// A state this build does not draw for a transfer reads as waiting.
		{"a state with no stage", PurchaseZoneReady, nil, want{title: fill(cc.MovingTitle), lede: fill(cc.WaitingLede), note: cc.WaitingNote,
			status: cc.StepWaiting, steps: steps("done", "done", "active", "pending"), poll: true}},
		// The card follows the recorded facts, not the state alone: refused
		// at submit while the hold is still being released.
		{"refused at submit, releasing the hold", PurchaseTransferSubmitting, func(p *DomainPurchase) {
			p.Facts.SubmittedAt = time.Now().Add(-time.Hour)
			p.Facts.Registrar, p.Facts.RegistrarReason, p.Facts.Payment = rFailed, "auth_code", pAuthorised
		}, want{title: fill(cc.FailedTitle), lede: transferFailureWords("auth_code"), note: cc.ReleasingNote, status: cc.StatusReleasing,
			chips: []string{"chip-expired:" + cc.ChipFailed, "chip-env:" + cc.ChipNotCharged}, poll: true}},
		{"resolved failed by the operator, releasing", PurchaseTransferSubmitting, func(p *DomainPurchase) {
			p.Facts.Registrar, p.Facts.Resolution, p.Facts.Payment = rUnknown, transferResolvedFailed, pAuthorised
		}, want{title: fill(cc.FailedTitle), lede: transferFailureReason[""], note: cc.ReleasingNote, status: cc.StatusReleasing,
			chips: []string{"chip-expired:" + cc.ChipFailed, "chip-env:" + cc.ChipNotCharged}, poll: true}},
		{"arrived, taking payment", PurchaseTransferPending, func(p *DomainPurchase) {
			p.Facts.SubmittedAt = time.Now().Add(-time.Hour)
			p.Facts.Registrar, p.Facts.Payment = rCompleted, pAuthorised
		}, want{title: fill(cc.MovingTitle), lede: fill(cc.ArrivedLede), status: cc.StepRegistered,
			steps: steps("done", "done", "done", "active"), poll: true}},
		// Refunded another way (a bank transfer): the card says refunded,
		// never where to.
		{"failed, refunded outside", PurchaseFailed, func(p *DomainPurchase) {
			p.Reason, p.Facts.Registrar, p.Facts.RegistrarReason, p.Facts.Payment = "rejected", rFailed, "rejected", pCaptured
			p.Facts.Refund, p.Facts.RefundedOutside = fFailed, true
		}, want{title: fill(cc.FailedTitle), lede: transferFailureWords("rejected"), note: domainsFill(cc.RefundedOutsideNote, "{amount}", "$12"),
			status: fill(cc.FailedTitle), chips: []string{"chip-expired:" + cc.ChipFailed, "chip-env:" + cc.ChipRefunded}, primary: form}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := transferCardPurchase(t, tf, tc.state, tc.edit)
			t.Cleanup(func() {
				if _, err := tf.st.db.Exec(`DELETE FROM domain_purchases WHERE id=?`, p.ID); err != nil {
					t.Fatal(err)
				}
			})
			status, _, body := get(t, c, tf.ts.URL+domainPurchaseURL(tf.acct.Sqid, p.ID))
			if status != http.StatusOK {
				t.Fatalf("card: %d %s", status, body)
			}
			w := tc.want
			if got := purchaseText(purchaseElement(t, body, "purchase-title")); got != w.title {
				t.Errorf("title %q, want %q", got, w.title)
			}
			if got := purchaseText(purchaseElement(t, body, "purchase-lede")); got != w.lede {
				t.Errorf("lede %q, want %q", got, w.lede)
			}
			note := purchaseElement(t, body, "purchase-note")
			if got := purchaseText(note); got != w.note || purchaseHidden(note) != (w.note == "") {
				t.Errorf("note %q (hidden %v), want %q", got, purchaseHidden(note), w.note)
			}
			if got := purchaseText(purchaseElement(t, body, "purchase-status")); got != w.status {
				t.Errorf("status %q, want %q", got, w.status)
			}
			if got := transferCardSteps(t, body); strings.Join(got, "|") != strings.Join(w.steps, "|") {
				t.Errorf("steps %q, want %q", got, w.steps)
			}
			if got := transferCardChips(t, body); strings.Join(got, "|") != strings.Join(w.chips, "|") {
				t.Errorf("chips %q, want %q", got, w.chips)
			}
			primary := ""
			if strings.Contains(body, `id="purchase-primary"`) {
				primary = purchaseAttr(purchaseElement(t, body, "purchase-primary"), "href")
			}
			if primary != w.primary {
				t.Errorf("primary %q, want %q", primary, w.primary)
			}
			if polls := strings.Contains(body, "fetch(endpoint"); polls != w.poll {
				t.Errorf("polls %v, want %v", polls, w.poll)
			}
			if purchaseAttr(purchaseElement(t, body, "purchase-back"), "href") != "/a/"+tf.acct.Sqid+"/domains" {
				t.Error("the card does not go back to the account's domains")
			}
			// The buy card's words never appear on a transfer's.
			for _, b := range []string{domainBuyCopy["progressTitle"], domainBuyCopy["stepRegister"], "Buy a domain"} {
				if strings.Contains(mainOf(t, body), html.EscapeString(fill(b))) {
					t.Errorf("transfer card shows the buy card's %q", b)
				}
			}
			// One source: a live transfer's line on its domain is the card's.
			if purchaseLive(tc.state) && transferStatusLine(p) != w.status {
				t.Errorf("domain status line %q is not the card's %q", transferStatusLine(p), w.status)
			}
			// The poll answers the stage the card is drawn at, so a change
			// of facts within one state still reaches the card.
			stage := purchaseAttr(purchaseElement(t, body, "purchase-card"), "data-stage")
			if _, _, js := get(t, c, tf.ts.URL+domainPurchaseURL(tf.acct.Sqid, p.ID)+"/status"); stage == "" || !strings.Contains(js, `"stage":"`+stage+`"`) {
				t.Errorf("card stage %q, status %s", stage, js)
			}
		})
	}
	// The domain's page during a live move: Moving here, the card's status
	// line, and no Move to Carloku.
	p := transferCardPurchase(t, tf, PurchaseTransferPending, func(p *DomainPurchase) { p.Domain = "moving.com" })
	status, _, body := get(t, c, tf.acctURL("/domains/moving.com"))
	main := mainOf(t, body)
	if status != http.StatusOK || !strings.Contains(main, domainMoveCopy.Moving) || !strings.Contains(main, cc.StepWaiting) ||
		!strings.Contains(main, domainPurchaseURL(tf.acct.Sqid, p.ID)) || strings.Contains(main, domainMoveCopy.Move) ||
		strings.Contains(main, "/domains/transfer/") {
		t.Fatalf("domain page during a move: %d\n%s", status, main)
	}
}

// TestTransferCardSentDay: the done Sent step says which day, by UTC
// calendar day, with its date in the time element.
func TestTransferCardSentDay(t *testing.T) {
	now := time.Date(2026, 11, 22, 0, 30, 0, 0, time.UTC)
	for sent, want := range map[time.Time]string{
		now.Add(-20 * time.Minute):   transferCardCopy.SentToday,
		now.Add(-40 * time.Minute):   transferCardCopy.SentYesterday,
		now.Add(-8 * 24 * time.Hour): strings.ReplaceAll(transferCardCopy.SentDaysAgo, "{n}", "8"),
	} {
		if got := transferSentWhen(sent, now); got != want {
			t.Errorf("sent %v: %q, want %q", sent, got, want)
		}
	}
	p := &DomainPurchase{Kind: PurchaseKindTransfer, Domain: "shop.com", State: PurchaseTransferPending, Currency: "usd", Amount: 1200}
	p.Facts.SubmittedAt = now.Add(-8 * 24 * time.Hour)
	card := transferCard(&Account{Sqid: "abc", Name: "shop"}, p, now)
	if s := card.Steps[1]; s.State != "done" || s.Label != transferCardCopy.StepSent || s.WhenISO != "2026-11-14" || s.When != strings.ReplaceAll(transferCardCopy.SentDaysAgo, "{n}", "8") {
		t.Fatalf("sent step %+v", s)
	}
	if card.Steps[0].When != "" || card.Steps[2].When != "" {
		t.Fatalf("only the Sent step has a day: %+v", card.Steps)
	}
}

// transferCardSteps is the card's steps as state:label, nil when hidden.
func transferCardSteps(t *testing.T, body string) []string {
	t.Helper()
	ol := purchaseElement(t, body, "purchase-steps")
	if purchaseHidden(ol) {
		return nil
	}
	var out []string
	for li := ol.FirstChild; li != nil; li = li.NextSibling {
		if li.Data != "li" {
			continue
		}
		label := ""
		for n := li.FirstChild; n != nil; n = n.NextSibling {
			if purchaseAttr(n, "class") == "purchase-step-label" {
				label = purchaseText(n)
			}
		}
		out = append(out, purchaseAttr(li, "data-state")+":"+label)
	}
	return out
}

// transferCardChips is the card's chips as class:label.
func transferCardChips(t *testing.T, body string) []string {
	t.Helper()
	if !strings.Contains(body, `id="purchase-chips"`) {
		return nil
	}
	var out []string
	for n := purchaseElement(t, body, "purchase-chips").FirstChild; n != nil; n = n.NextSibling {
		if n.Data != "span" {
			continue
		}
		out = append(out, strings.TrimPrefix(purchaseAttr(n, "class"), "chip ")+":"+purchaseText(n))
	}
	return out
}

func TestPurchaseStatusJSONHasKind(t *testing.T) {
	tf := newTransferFixture(t)
	c, _ := tf.ownerBrowser(t)
	buy := tf.purchaseFixture.start(t)
	tr := transferCardPurchase(t, tf, PurchaseTransferPending, func(p *DomainPurchase) { p.Domain = "moving.com" })
	for p, kind := range map[*DomainPurchase]string{buy: "buy", tr: "transfer"} {
		status, _, body := get(t, c, tf.ts.URL+domainPurchaseURL(tf.acct.Sqid, p.ID)+"/status")
		if status != http.StatusOK || !strings.Contains(body, `"kind":"`+kind+`"`) || !strings.Contains(body, `"state":"`+string(p.State)+`"`) {
			t.Fatalf("%s status: %d %s", kind, status, body)
		}
		if strings.Contains(body, `"stage"`) != (kind == "transfer") {
			t.Fatalf("%s status: a stage only for a transfer: %s", kind, body)
		}
	}
	// A refusal recorded within transfer_submitting changes the stage the
	// poll answers, while the state stays.
	refused := transferCardPurchase(t, tf, PurchaseTransferSubmitting, func(p *DomainPurchase) {
		p.Domain = "refused.com"
		p.Facts.Registrar, p.Facts.RegistrarReason, p.Facts.Payment = rFailed, "auth_code", pAuthorised
	})
	if _, _, body := get(t, c, tf.ts.URL+domainPurchaseURL(tf.acct.Sqid, refused.ID)+"/status"); !strings.Contains(body, `"state":"transfer_submitting"`) ||
		!strings.Contains(body, `"stage":"releasing"`) {
		t.Fatalf("refused at submit: %s", body)
	}
}

// TestPurchaseStatusSaysWhatHappenedToTheMoney: a failed transfer's status
// says what happened to the money, the way its card words it: the hold
// released (not charged), refunded to the card, or refunded another way.
// Only a failed transfer carries it.
func TestPurchaseStatusSaysWhatHappenedToTheMoney(t *testing.T) {
	tf := newTransferFixture(t)
	c, _ := tf.ownerBrowser(t)
	// First: the rows below count towards the day's purchase cap.
	buy := tf.purchaseFixture.start(t)
	for _, tc := range []struct {
		domain, want string
		state        PurchaseState
		edit         func(*DomainPurchase)
	}{
		{"held.com", "not_charged", PurchaseFailed, func(p *DomainPurchase) { p.Facts.Payment = pAuthorised }},
		{"refunded.com", "refunded", PurchaseFailed, func(p *DomainPurchase) { p.Facts.Payment = pCaptured }},
		{"outside.com", "refunded_outside", PurchaseFailed, func(p *DomainPurchase) { p.Facts.Payment, p.Facts.RefundedOutside = pCaptured, true }},
		{"moving.com", "", PurchaseTransferPending, nil},
	} {
		p := transferCardPurchase(t, tf, tc.state, func(p *DomainPurchase) {
			p.Domain = tc.domain
			if tc.edit != nil {
				tc.edit(p)
			}
		})
		_, _, body := get(t, c, tf.ts.URL+domainPurchaseURL(tf.acct.Sqid, p.ID)+"/status")
		has := strings.Contains(body, `"money":`)
		if (tc.want == "") == has || (tc.want != "" && !strings.Contains(body, `"money":"`+tc.want+`"`)) {
			t.Fatalf("%s: %s, want money %q", tc.domain, body, tc.want)
		}
		if tc.state == PurchaseFailed && transferMoneyKey(p) != tc.want {
			t.Fatalf("%s: the card's key %q, the reply's %q", tc.domain, transferMoneyKey(p), tc.want)
		}
	}
	if _, _, body := get(t, c, tf.ts.URL+domainPurchaseURL(tf.acct.Sqid, buy.ID)+"/status"); strings.Contains(body, `"money"`) {
		t.Fatalf("a purchase carries money: %s", body)
	}
}
