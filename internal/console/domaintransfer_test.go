package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billing/billingtest"
	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/svcrole"
)

const testAuthCode = "Xy7-secret-CODE-9"

// transferFixture is newPurchaseFixture with transfers on: .com marked
// transferable, shop.com transferable at the registrar, public DNS faked,
// a controlled transfer clock and a recording alert sink.
type transferFixture struct {
	*purchaseFixture
	now   time.Time
	ns    []*net.NS
	nsErr error
	ds    bool
	dsErr error

	mu      sync.Mutex
	pages   []string
	pageErr error
}

func newTransferFixture(t *testing.T) *transferFixture {
	t.Helper()
	f := newPurchaseFixture(t)
	tf := &transferFixture{purchaseFixture: f, now: f.fake.ConsoleNow(),
		ns: []*net.NS{{Host: "NS2.Example-DNS.test."}, {Host: "ns1.example-dns.test"}}}
	f.fake.SetProviderClock(tf.now)
	cat := f.srv.cfg.DomainCatalog
	com := cat.TLDs["com"]
	com.Renew, com.Transferable = map[string]int64{"usd": 1300, "eur": 1350, "gbp": 1150}, true
	com.Transfer = map[string]int64{"usd": 1200, "eur": 1250}
	cat.TLDs["com"] = com
	cat.TLDs["net"] = domainreg.TLD{Register: map[string]int64{"usd": 1500}, Renew: map[string]int64{"usd": 1300}, MaxCost: registrar.Money{Currency: "usd", Minor: 1000}}
	f.reg.TransferChecks["shop.com"] = registrar.TransferCheck{Transferable: true, Cost: registrar.Money{Currency: "usd", Minor: 800}}
	f.srv.cfg.LookupNS = func(context.Context, string) ([]*net.NS, error) { return tf.ns, tf.nsErr }
	f.srv.cfg.LookupDS = func(context.Context, string) (bool, error) { return tf.ds, tf.dsErr }
	f.srv.transferClock = func() time.Time { return tf.now }
	f.reg.Now = func() time.Time { return tf.now }
	pageDomainPurchase = func(_ context.Context, _, _, body string) error {
		tf.mu.Lock()
		defer tf.mu.Unlock()
		if tf.pageErr != nil {
			return tf.pageErr
		}
		tf.pages = append(tf.pages, body)
		return nil
	}
	return tf
}

// tick moves the transfer clock and the provider's together.
func (tf *transferFixture) tick(d time.Duration) {
	tf.now = tf.now.Add(d)
	tf.fake.AdvanceProvider(d)
}

// restart is a fresh Server over the same store and configuration.
func (tf *transferFixture) restart(t *testing.T) {
	t.Helper()
	srv, err := NewServer(tf.srv.cfg, tf.st)
	if err != nil {
		t.Fatal(err)
	}
	srv.billing.ready.Store(true)
	srv.consoleMail = tf.srv.consoleMail
	srv.sendFederated = nil
	srv.transferClock = func() time.Time { return tf.now }
	tf.srv = srv
}

func (tf *transferFixture) alerts(kind string) int {
	tf.mu.Lock()
	defer tf.mu.Unlock()
	n := 0
	for _, b := range tf.pages {
		if strings.Contains(b, "Alert: "+kind+"\n") {
			n++
		}
	}
	return n
}

// transferQuoteFor is the quote the account would be shown for the test
// contact's country.
func transferQuoteFor(s *Server, acct *Account) domainreg.Quote {
	currency, _ := s.billing.cfg.Book.ChooseCurrency("", purchaseContact().Country)
	if b, _ := s.store.BillingAccount(acct.ID); b != nil && b.Currency != "" {
		currency = b.Currency
	}
	return domainreg.Quote{Currency: currency, Price: transferPrice(s.cfg.DomainCatalog.TLDs["com"], currency)}
}

func (tf *transferFixture) startTransfer(t *testing.T, acct *Account, name string) (*DomainPurchase, *doorRefusal) {
	t.Helper()
	c := purchaseContact()
	p, link, _, ref := tf.srv.startDomainTransfer(context.Background(), acct, name, testAuthCode, purchaseContactSelection{New: &c}, "buyer@example.test", transferQuoteFor(tf.srv, acct))
	if ref == nil && (p == nil || (link == "" && p.State == PurchaseAwaitingPayment)) {
		t.Fatalf("start: %+v %q", p, link)
	}
	return p, ref
}

func (tf *transferFixture) start(t *testing.T) *DomainPurchase {
	t.Helper()
	p, ref := tf.startTransfer(t, tf.acct, "shop.com")
	if ref != nil {
		t.Fatalf("start refused: %+v", ref)
	}
	return p
}

// pass runs the purchase pass's step for id; a provider error is expected
// in some tests and only logged.
func (tf *transferFixture) pass(t *testing.T, id string) *DomainPurchase {
	t.Helper()
	if err := tf.srv.advancePurchase(context.Background(), id); err != nil {
		t.Logf("pass %s: %v", id, err)
	}
	return tf.read(t, id)
}

func (tf *transferFixture) authorise(t *testing.T, p *DomainPurchase) {
	t.Helper()
	if _, err := tf.fake.CompletePaymentCheckout(tf.read(t, p.ID).CheckoutSession); err != nil {
		t.Fatal(err)
	}
}

func (tf *transferFixture) intentStatus(t *testing.T, p *DomainPurchase) string {
	t.Helper()
	info, err := tf.fake.PaymentCheckout(context.Background(), tf.read(t, p.ID).CheckoutSession)
	if err != nil {
		t.Fatal(err)
	}
	return info.IntentStatus
}

// submitted drives a fresh transfer to its submit.
func (tf *transferFixture) submitted(t *testing.T) *DomainPurchase {
	t.Helper()
	p := tf.start(t)
	tf.authorise(t, p)
	p = tf.pass(t, p.ID)
	if p.State != PurchaseTransferSubmitting || purchaseCalls(tf.reg.Calls, "request-transfer:") != 1 {
		t.Fatalf("not submitted: %+v %v", p, tf.reg.Calls)
	}
	return p
}

func TestTransferHappyPathRecordsRegistrationWithoutZone(t *testing.T) {
	tf := newTransferFixture(t)
	ctx := context.Background()
	for _, host := range []string{"shop.com", "www.shop.com"} {
		if _, _, err := domains.AttachClaim(ctx, tf.rel, domains.Claim{Schema: 1, Host: host, Account: tf.acct.Sqid, App: "kass"}); err != nil {
			t.Fatal(err)
		}
	}
	before := map[string]*domains.Claim{}
	for _, host := range []string{"shop.com", "www.shop.com"} {
		before[host], _ = domains.GetClaim(ctx, tf.rel, host)
	}
	p := tf.start(t)
	if p.Kind != PurchaseKindTransfer || p.Amount != 1200 || p.AuthCode != testAuthCode || !slices.Equal(p.Nameservers, []string{"ns1.example-dns.test", "ns2.example-dns.test"}) {
		t.Fatalf("started: %+v", p)
	}
	// An edit to the saved contact after start changes nothing the transfer sends or records.
	edited := purchaseContact()
	edited.City = "Cork"
	if err := tf.st.EditSavedContact(ctx, tf.acct.ID, p.ContactID, edited); err != nil {
		t.Fatal(err)
	}
	tf.authorise(t, p)
	p = tf.pass(t, p.ID)
	sent := tf.reg.LastTransfer
	if p.State != PurchaseTransferSubmitting || sent.AuthCode != testAuthCode || sent.OwnerHandle != p.OwnerHandle || sent.Key != p.ID ||
		!slices.Equal(sent.Nameservers, []string{"ns1.example-dns.test", "ns2.example-dns.test"}) {
		t.Fatalf("submit: %+v sent %v", p, sent)
	}
	p = tf.pass(t, p.ID) // reads pending: capture
	if p.Facts.Registrar != rPending || !p.Facts.Accepted || tf.sent(billing.PreparedCapture) != 1 {
		t.Fatalf("after acceptance: %+v %v", p.Facts, tf.fake.Sent)
	}
	expires := tf.now.AddDate(2, 0, 0).Truncate(time.Second)
	tf.reg.Advance("shop.com", registrar.TransferStatus{State: registrar.TransferCompleted, Registered: registrar.Registered{Domain: "shop.com", RegistrarID: "reg-shop", Expires: expires}})
	tf.tick(transferStatusEvery)
	for i := 0; i < 3 && p.State != PurchaseDone; i++ {
		p = tf.pass(t, p.ID)
	}
	if p.State != PurchaseDone || p.AuthCode != "" || p.RegistrarID != "reg-shop" {
		t.Fatalf("not done: %+v", p)
	}
	r, err := tf.st.DomainRegistrationFor(ctx, tf.acct.ID, "shop.com")
	if err != nil || r == nil || r.ZoneID != "" || !r.Expires.Equal(expires) || r.Registrant != purchaseContact() || !r.AutoRenew {
		t.Fatalf("registration: %+v %v", r, err)
	}
	if tf.sent(billing.PreparedCapture) != 1 || tf.intentStatus(t, p) != "succeeded" || len(tf.zone.Zones) != 0 ||
		purchaseCalls(tf.reg.Calls, "register:") != 0 || purchaseCalls(tf.reg.Calls, "request-transfer:") != 1 {
		t.Fatalf("money or resources: capture=%d zones=%v calls=%v", tf.sent(billing.PreparedCapture), tf.zone.Zones, tf.reg.Calls)
	}
	for host, c := range before {
		after, err := domains.GetClaim(ctx, tf.rel, host)
		if err != nil || !reflect.DeepEqual(after, c) {
			t.Fatalf("claim %s touched: %+v -> %+v (%v)", host, c, after, err)
		}
	}
	mail := tf.srv.consoleMail.(*fakeConsoleMail)
	mail.mu.Lock()
	defer mail.mu.Unlock()
	if len(mail.sent) == 0 || !strings.Contains(strings.Join(mail.sent, "\n"), transferOwnerCopy.DoneBody) {
		t.Fatalf("owner not told: %v", mail.sent)
	}
}

// sponsoredTransferAccount is a second account entitled to custom domains
// without a subscription.
func sponsoredTransferAccount(t *testing.T, tf *transferFixture, id int64) *Account {
	t.Helper()
	acct := planAccount(t, tf.consoleFixture, id)
	sponsored := sponsorUnlimited()
	if _, err := tf.st.SetAccountPlan(acct.ID, "free", nil, PlanSourceSponsored, &sponsored, "test", "operator", time.Now()); err != nil {
		t.Fatal(err)
	}
	return acct
}

func TestTransferStartRefusals(t *testing.T) {
	type tcase struct {
		name   string
		domain string
		setup  func(t *testing.T, tf *transferFixture)
		acct   func(t *testing.T, tf *transferFixture) *Account
		status int // 0: allowed
		msg    string
	}
	neutral := claimRefusal("shop.com", domains.ErrHostUnavailable)
	cases := []tcase{
		{name: "not registrable", domain: "localhost", status: 422, msg: domainBuyCopy["nameError"]},
		{name: "TLD not marked transferable", domain: "shop.net", status: 422, msg: domainTransferCopy["notOffered"]},
		{name: "TLD not in the catalog", domain: "shop.org", status: 422, msg: domainTransferCopy["notOffered"]},
		{name: "premium", setup: func(t *testing.T, tf *transferFixture) {
			tf.reg.TransferChecks["shop.com"] = registrar.TransferCheck{Transferable: true, Premium: true, Cost: registrar.Money{Currency: "usd", Minor: 800}}
		}, status: 422, msg: domainBuyCopy["premium"]},
		{name: "already registered here", setup: func(t *testing.T, tf *transferFixture) {
			other := planAccount(t, tf.consoleFixture, 802)
			if err := tf.st.AddDomainRegistration(DomainRegistration{Domain: "shop.com", AccountID: other.ID, RegistrarID: "r", ZoneID: "z"}); err != nil {
				t.Fatal(err)
			}
		}, status: neutral.Status, msg: neutral.Msg},
		{name: "another account's apex claim", setup: func(t *testing.T, tf *transferFixture) { holdBuyName(t, tf.purchaseFixture, "shop.com") },
			status: neutral.Status, msg: neutral.Msg},
		{name: "another account's www claim", setup: func(t *testing.T, tf *transferFixture) { holdBuyName(t, tf.purchaseFixture, "www.shop.com") },
			status: neutral.Status, msg: neutral.Msg},
		{name: "own apps' claims allowed", setup: func(t *testing.T, tf *transferFixture) {
			for _, host := range []string{"shop.com", "www.shop.com"} {
				if _, _, err := domains.AttachClaim(context.Background(), tf.rel, domains.Claim{Schema: 1, Host: host, Account: tf.acct.Sqid, App: "kass"}); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{name: "DS present", setup: func(t *testing.T, tf *transferFixture) { tf.ds = true }, status: 422, msg: domainTransferCopy["dnssec"]},
		{name: "DS lookup error", setup: func(t *testing.T, tf *transferFixture) { tf.dsErr = errors.New("servfail") }, status: 503, msg: domainTransferCopy["dnsUnread"]},
		{name: "NS unreadable", setup: func(t *testing.T, tf *transferFixture) { tf.nsErr = errors.New("timeout") }, status: 422, msg: domainTransferCopy["nameservers"]},
		{name: "empty NS", setup: func(t *testing.T, tf *transferFixture) { tf.ns = nil }, status: 422, msg: domainTransferCopy["nameservers"]},
		{name: "check says locked", setup: func(t *testing.T, tf *transferFixture) {
			tf.reg.TransferChecks["shop.com"] = registrar.TransferCheck{Reason: "locked"}
		}, status: 422, msg: domainTransferNotNow["locked"]},
		{name: "check says no with an unknown reason", setup: func(t *testing.T, tf *transferFixture) {
			tf.reg.TransferChecks["shop.com"] = registrar.TransferCheck{Reason: "something-new"}
		}, status: 422, msg: domainTransferNotNow[""]},
		{name: "daily cap", setup: func(t *testing.T, tf *transferFixture) {
			tf.srv.cfg.DomainCatalog.DailyCap = 1
			if err := tf.st.CreateDomainPurchase(DomainPurchase{AccountID: tf.acct.ID, Domain: "earlier.com", State: PurchaseDone}); err != nil {
				t.Fatal(err)
			}
		}, status: 429, msg: domainPurchaseCopy.DailyCap},
		{name: "registrar balance short", setup: func(t *testing.T, tf *transferFixture) {
			tf.reg.BalanceMoney = registrar.Money{Currency: "usd", Minor: 100}
		},
			status: 503, msg: domainTransferCopy["unavailable"]},
		{name: "sponsored account without a subscription allowed", acct: func(t *testing.T, tf *transferFixture) *Account {
			return sponsoredTransferAccount(t, tf, 503)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tf := newTransferFixture(t)
			if c.setup != nil {
				c.setup(t, tf)
			}
			acct := tf.acct
			if c.acct != nil {
				acct = c.acct(t, tf)
			}
			domain := c.domain
			if domain == "" {
				domain = "shop.com"
			}
			p, ref := tf.startTransfer(t, acct, domain)
			if c.status == 0 {
				if ref != nil || p == nil || p.Kind != PurchaseKindTransfer {
					t.Fatalf("refused: %+v %+v", ref, p)
				}
				return
			}
			if ref == nil || ref.Status != c.status || ref.Msg != c.msg {
				t.Fatalf("refusal = %+v, want %d %q", ref, c.status, c.msg)
			}
			if n, _ := tf.st.PurchasesToday(acct.ID, time.Now()); n > 0 && c.name != "daily cap" {
				t.Fatalf("a refused start wrote a purchase")
			}
			if tf.sent(billing.PreparedPaymentCheckout) != 0 {
				t.Fatal("a refused start opened a Checkout")
			}
		})
	}
	// An auth code is required.
	tf := newTransferFixture(t)
	c := purchaseContact()
	_, _, _, ref := tf.srv.startDomainTransfer(context.Background(), tf.acct, "shop.com", "  ", purchaseContactSelection{New: &c}, "buyer@example.test", transferQuoteFor(tf.srv, tf.acct))
	if ref == nil || ref.Msg != domainTransferCopy["authCode"] {
		t.Fatalf("empty auth code: %+v", ref)
	}
}

func TestTransferUnknownStaysLiveBlocksDeletionAndSecondStart(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.start(t)
	tf.authorise(t, p)
	tf.reg.RequestErr = registrar.ErrIndeterminate // lost on the way: the registrar never shows it
	p = tf.pass(t, p.ID)
	for i := 0; i < 60; i++ {
		tf.tick(6 * time.Hour)
		p = tf.pass(t, p.ID)
		if !purchaseLive(p.State) || p.Facts.Registrar != rUnknown {
			t.Fatalf("pass %d: unknown transfer settled: %+v", i, p)
		}
	}
	if tf.sent(billing.PreparedCapture) != 0 || tf.sent(billing.PreparedCancelPayment) != 0 || purchaseCalls(tf.reg.Calls, "request-transfer:") != 1 {
		t.Fatalf("money moved or resent: %v %v", tf.fake.Sent, tf.reg.Calls)
	}
	if tf.alerts(alertUnknown24h) != 1 || tf.alerts(alertLapse) != 1 || tf.alerts(alertUnknownWeekly) < 1 {
		t.Fatalf("alerts: %v", tf.pages)
	}
	doms, err := tf.st.DomainObligations(context.Background(), tf.acct.ID)
	if err != nil || !slices.Contains(doms, "shop.com") {
		t.Fatalf("deletion not blocked: %v %v", doms, err)
	}
	// The same account's transfer resumes the same purchase; its buy, and
	// another account's transfer, are refused neutrally.
	again, ref := tf.startTransfer(t, tf.acct, "shop.com")
	if ref == nil && (again == nil || again.ID != p.ID) {
		t.Fatalf("second transfer start: %+v %+v", again, ref)
	}
	if _, _, buyRef := startQuotedPurchase(tf.srv, context.Background(), tf.acct, "", "shop.com", purchaseContact(), "buyer@example.test"); buyRef == nil || buyRef.Status != http.StatusConflict {
		t.Fatalf("buy over a live transfer: %+v", buyRef)
	}
	other := sponsoredTransferAccount(t, tf, 803)
	if _, ref := tf.startTransfer(t, other, "shop.com"); ref == nil || ref.Status != http.StatusConflict {
		t.Fatalf("another account's transfer: %+v", ref)
	}
	if purchaseCalls(tf.reg.Calls, "request-transfer:") != 1 {
		t.Fatal("a second start sent a request")
	}
}

func TestTransferOperatorResolveOnlyForUnknownAndAudited(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.start(t)
	tf.authorise(t, p)
	tf.reg.RequestErr = registrar.ErrIndeterminate
	p = tf.submittedOrPass(t, p)
	tf.srv.cfg.StoreOperators = []string{"operator@example.com"}
	listed := cliToken(t, tf.consoleFixture, "operator@example.com", "resolve-listed")
	opsOwner := cliToken(t, tf.consoleFixture, "opsowner@example.com", "resolve-ops")
	if err := tf.st.AddMember(OpsAccountID, "opsowner@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	owner := buyToken(t, tf.purchaseFixture)
	svc := serviceToken(t, tf.st, tf.acct.ID, "resolve-admin", "kass", svcrole.Admin)
	path := "/api/cli/system/domains/purchases/" + p.ID + "/resolve"
	body := `{"outcome":"failed","note":"registrar says no such transfer"}`
	for name, token := range map[string]string{"ops-account owner off the list": opsOwner, "account owner": owner, "service principal": svc} {
		status, b := buyRequest(t, tf.purchaseFixture, "POST", path, token, body)
		if status == http.StatusOK {
			t.Fatalf("%s resolved: %s", name, b)
		}
		if got := tf.read(t, p.ID); got.Facts.Resolution != "" {
			t.Fatalf("%s recorded a resolution", name)
		}
	}
	if status, b := buyRequest(t, tf.purchaseFixture, "POST", path, listed, `{"outcome":"maybe"}`); status != 422 {
		t.Fatalf("bad outcome: %d %s", status, b)
	}
	// "completed" needs the registrar to show the domain in our account.
	if status, b := buyRequest(t, tf.purchaseFixture, "POST", path, listed, `{"outcome":"completed"}`); status != http.StatusConflict {
		t.Fatalf("completed while not ours: %d %s", status, b)
	}
	if status, b := buyRequest(t, tf.purchaseFixture, "POST", path, listed, body); status != http.StatusOK {
		t.Fatalf("listed operator: %d %s", status, b)
	}
	got := tf.read(t, p.ID)
	if got.Facts.Resolution != transferResolvedFailed || got.ResolvedBy != "operator@example.com" {
		t.Fatalf("resolution: %+v", got)
	}
	events, err := tf.st.Events(OpsAccountID, "platform", 10)
	if err != nil || len(events) == 0 || events[0].Action != "domain.transfer.resolve" || events[0].Address != "operator@example.com" || !strings.Contains(events[0].Detail, p.ID) {
		t.Fatalf("audit: %+v %v", events, err)
	}
	// Resolved once; the authorisation is cancelled and the purchase fails, nothing taken.
	if status, _ := buyRequest(t, tf.purchaseFixture, "POST", path, listed, body); status != http.StatusConflict {
		t.Fatalf("resolved twice: %d", status)
	}
	for i := 0; i < 3 && purchaseLive(got.State); i++ {
		got = tf.pass(t, p.ID)
	}
	if got.State != PurchaseFailed || tf.intentStatus(t, p) != "canceled" {
		t.Fatalf("after resolution: %+v %s", got, tf.intentStatus(t, p))
	}

	// A pending transfer cannot be resolved.
	tf2 := newTransferFixture(t)
	tf2.srv.cfg.StoreOperators = []string{"operator@example.com"}
	p2 := tf2.submitted(t)
	tf2.pass(t, p2.ID)
	listed2 := cliToken(t, tf2.consoleFixture, "operator@example.com", "resolve-listed")
	if status, b := buyRequest(t, tf2.purchaseFixture, "POST", "/api/cli/system/domains/purchases/"+p2.ID+"/resolve", listed2, body); status != http.StatusConflict {
		t.Fatalf("pending resolved: %d %s", status, b)
	}

	// Completed: the registrar's registration is recorded.
	tf3 := newTransferFixture(t)
	tf3.srv.cfg.StoreOperators = []string{"operator@example.com"}
	p3 := tf3.start(t)
	tf3.authorise(t, p3)
	tf3.reg.RequestErr = registrar.ErrIndeterminate
	p3 = tf3.submittedOrPass(t, p3)
	// The registrar now shows the domain's active record (seen by the
	// operator, not yet by a pass).
	tf3.reg.Advance("shop.com", registrar.TransferStatus{State: registrar.TransferCompleted, Registered: registrar.Registered{Domain: "shop.com", RegistrarID: "reg-op", Expires: tf3.now.AddDate(1, 0, 0).Truncate(time.Second)}})
	listed3 := cliToken(t, tf3.consoleFixture, "operator@example.com", "resolve-listed")
	if status, b := buyRequest(t, tf3.purchaseFixture, "POST", "/api/cli/system/domains/purchases/"+p3.ID+"/resolve", listed3, `{"outcome":"completed"}`); status != http.StatusOK {
		t.Fatalf("completed: %d %s", status, b)
	}
	for i := 0; i < 4 && purchaseLive(p3.State); i++ {
		p3 = tf3.pass(t, p3.ID)
	}
	// It was never accepted, so nothing was captured before: captured now, then done.
	if p3.State != PurchaseDone || tf3.intentStatus(t, p3) != "succeeded" {
		t.Fatalf("resolved completed: %+v", p3)
	}
}

// lockedBuffer is a log sink safe for concurrent writers.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// submittedOrPass runs the submit pass for an authorised transfer.
func (tf *transferFixture) submittedOrPass(t *testing.T, p *DomainPurchase) *DomainPurchase {
	t.Helper()
	p = tf.pass(t, p.ID)
	if p.State != PurchaseTransferSubmitting {
		t.Fatalf("not submitted: %+v", p)
	}
	return p
}

func TestTransferSubmitRefusalIsStickyAgainstLaterNone(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.start(t)
	tf.authorise(t, p)
	tf.reg.Transfers["shop.com"] = registrar.TransferStatus{State: registrar.TransferFailed, Reason: "auth_code"}
	p = tf.pass(t, p.ID)
	if p.Facts.Registrar != rFailed || p.Facts.RegistrarReason != "auth_code" {
		t.Fatalf("refusal not recorded: %+v", p.Facts)
	}
	// The registrar now reads "none"; a restart and many passes later the
	// refusal stands and the authorisation is cancelled, never captured.
	tf.restart(t)
	for i := 0; i < 5 && purchaseLive(p.State); i++ {
		tf.tick(time.Hour)
		p = tf.pass(t, p.ID)
		if p.Facts.Registrar != rFailed {
			t.Fatalf("refusal replaced: %+v", p.Facts)
		}
	}
	if p.State != PurchaseFailed || p.Reason != "auth_code" || tf.intentStatus(t, p) != "canceled" || tf.sent(billing.PreparedCapture) != 0 {
		t.Fatalf("end: %+v %s", p, tf.intentStatus(t, p))
	}
	if purchaseCalls(tf.reg.Calls, "transfer-status:") != 0 {
		t.Fatalf("a definite refusal was read again: %v", tf.reg.Calls)
	}
}

// failAfterCapture drives a transfer to accepted and captured, then fails it
// at the registrar.
func (tf *transferFixture) failAfterCapture(t *testing.T, reason string) *DomainPurchase {
	t.Helper()
	p := tf.submitted(t)
	p = tf.pass(t, p.ID) // pending: capture
	p = tf.pass(t, p.ID) // captured observed
	if tf.intentStatus(t, p) != "succeeded" {
		t.Fatalf("not captured: %+v", p)
	}
	tf.reg.Advance("shop.com", registrar.TransferStatus{State: registrar.TransferFailed, Reason: reason})
	tf.tick(transferStatusEvery)
	return p
}

func (tf *transferFixture) refunds(t *testing.T, p *DomainPurchase) []billing.RefundInfo {
	t.Helper()
	list, err := tf.fake.Refunds(context.Background(), tf.read(t, p.ID).PaymentIntent)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestTransferReplacementRefundSurvivesCrashPastKeyRetention(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.failAfterCapture(t, "")
	tf.fake.NextRefundStatus = billing.RefundPending
	p = tf.pass(t, p.ID) // reads failed: refund attempt 1
	r0 := tf.refunds(t, p)
	if len(r0) != 1 || r0[0].Attempt != 1 || p.Facts.RefundAttempt != 1 {
		t.Fatalf("attempt 1: %+v %+v", r0, p.Facts)
	}
	if err := tf.fake.SettleRefund(r0[0].ID, billing.RefundFailed); err != nil {
		t.Fatal(err)
	}
	// Attempt 2 succeeds at the provider, but its answer is lost.
	tf.fake.LoseNextResponse = true
	p = tf.pass(t, p.ID)
	if p.Facts.RefundAttempt != 2 || p.Facts.RefundID != "" {
		t.Fatalf("attempt 2 recorded: %+v", p.Facts)
	}
	// Past the key's retention, and on a fresh server: attempt 2 is
	// adopted from the list (attempt 1, failed, still listed, is ignored).
	tf.tick(48 * time.Hour)
	tf.fake.PruneKeysOlderThan(24 * time.Hour)
	tf.restart(t)
	for i := 0; i < 4 && purchaseLive(p.State); i++ {
		p = tf.pass(t, p.ID)
	}
	list := tf.refunds(t, p)
	if p.State != PurchaseFailed || len(list) != 2 || tf.sent(billing.PreparedRefund) != 2 {
		t.Fatalf("end: %+v refunds=%+v sends=%d", p, list, tf.sent(billing.PreparedRefund))
	}
	if p.Facts.RefundID != list[1].ID || list[1].Status != billing.RefundSucceeded {
		t.Fatalf("adopted: %+v %+v", p.Facts, list)
	}
	if tf.alerts(refundFailedAlert(1)) != 1 {
		t.Fatalf("failed attempt not alerted once: %v", tf.pages)
	}
}

func TestTransferRefundIgnoresFailedEarlierAttemptInList(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.failAfterCapture(t, "rejected")
	tf.fake.NextRefundStatus = billing.RefundPending
	p = tf.pass(t, p.ID)
	first := tf.refunds(t, p)[0]
	if err := tf.fake.SettleRefund(first.ID, billing.RefundFailed); err != nil {
		t.Fatal(err)
	}
	// Attempt 2's create crashes after it reached the provider; it is
	// pending there. The list holds attempt 1 (failed) and attempt 2.
	tf.fake.NextRefundStatus = billing.RefundPending
	tf.fake.CrashAfterSend = true
	p = tf.pass(t, p.ID)
	if p.Facts.RefundAttempt != 2 || p.Facts.RefundID != "" {
		t.Fatalf("attempt 2: %+v", p.Facts)
	}
	p = tf.pass(t, p.ID)
	list := tf.refunds(t, p)
	if len(list) != 2 || p.Facts.RefundID != list[1].ID || p.Facts.Refund != fPending || p.Facts.RefundAttempt != 2 {
		t.Fatalf("listed failed attempt 1 chosen: %+v %+v", p.Facts, list)
	}
	if err := tf.fake.SettleRefund(list[1].ID, billing.RefundSucceeded); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3 && purchaseLive(p.State); i++ {
		p = tf.pass(t, p.ID)
	}
	if p.State != PurchaseFailed || tf.sent(billing.PreparedRefund) != 2 || len(tf.refunds(t, p)) != 2 {
		t.Fatalf("end: %+v %d", p, tf.sent(billing.PreparedRefund))
	}
}

func TestTransferDeclinedCardThenRetriedInSameCheckout(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.start(t)
	// A declined card: the session stays open; its PaymentIntent needs a
	// new payment method.
	if err := tf.fake.DeclinePaymentCheckout(p.CheckoutSession); err != nil {
		t.Fatal(err)
	}
	p = tf.pass(t, p.ID)
	if p.State != PurchaseAwaitingPayment || p.Facts.Payment != pAwaiting || p.PaymentIntent != "" {
		t.Fatalf("decline settled: %+v", p)
	}
	tf.restart(t)
	tf.tick(10 * time.Minute)
	p = tf.pass(t, p.ID)
	if p.State != PurchaseAwaitingPayment {
		t.Fatalf("after restart: %+v", p)
	}
	tf.authorise(t, p)
	p = tf.pass(t, p.ID)
	if p.State != PurchaseTransferSubmitting || purchaseCalls(tf.reg.Calls, "request-transfer:") != 1 {
		t.Fatalf("retried card did not submit: %+v", p)
	}
}

func TestTransferCaptureBeforeDrivesLapseAlert(t *testing.T) {
	for _, window := range []time.Duration{72 * time.Hour, -1} {
		t.Run(fmt.Sprint(window), func(t *testing.T) {
			tf := newTransferFixture(t)
			tf.fake.CaptureWindow = window
			p := tf.start(t)
			created := tf.read(t, p.ID).CreatedAt
			tf.authorise(t, p)
			authorisedAt := tf.now
			// Seen late: two days pass before the first pass reads it.
			tf.tick(48 * time.Hour)
			tf.reg.RequestErr = registrar.ErrIndeterminate
			p = tf.pass(t, p.ID)
			deadline := authorisedAt.Add(window)
			if window < 0 {
				deadline = created.Add(transferCaptureFallback)
			}
			if !p.Facts.CaptureBefore.Equal(deadline) {
				t.Fatalf("capture before = %s, want %s", p.Facts.CaptureBefore, deadline)
			}
			var alertedAt time.Time
			for i := 0; i < 400 && alertedAt.IsZero(); i++ {
				tf.tick(30 * time.Minute)
				p = tf.pass(t, p.ID)
				if at := p.Facts.Alerts[alertLapse]; !at.IsZero() {
					alertedAt = at
				}
			}
			if alertedAt.Before(deadline.Add(-transferLapseAlertBefore)) || alertedAt.After(deadline.Add(-transferLapseAlertBefore+30*time.Minute)) {
				t.Fatalf("lapse alert at %s, want a day before %s", alertedAt, deadline)
			}
			if tf.alerts(alertLapse) != 1 {
				t.Fatalf("lapse alerts: %v", tf.pages)
			}
		})
	}
}

func TestTransferAuthCodeClearedAtSubmitAndNeverLogged(t *testing.T) {
	logs := &lockedBuffer{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	tf := newTransferFixture(t)
	p := tf.start(t)
	started := *p
	tf.authorise(t, p)
	var atSubmit *DomainPurchase
	transferStepHook = func(step string) error {
		if step == "submit:recorded" {
			atSubmit, _ = tf.st.DomainPurchase(p.ID)
		}
		return nil
	}
	t.Cleanup(func() { transferStepHook = nil })
	tf.reg.RequestErr = fmt.Errorf("%w: lost", registrar.ErrIndeterminate)
	p = tf.pass(t, p.ID)
	if atSubmit == nil || atSubmit.AuthCode != "" || atSubmit.State != PurchaseTransferSubmitting || tf.reg.LastTransfer.AuthCode != testAuthCode {
		t.Fatalf("auth code at the submit move: %+v (sent %q)", atSubmit, tf.reg.LastTransfer.AuthCode)
	}
	var raw string
	if err := tf.st.db.QueryRow(`SELECT details FROM domain_purchases WHERE id=?`, p.ID).Scan(&raw); err != nil || strings.Contains(raw, testAuthCode) {
		t.Fatalf("stored details hold the code: %v", err)
	}
	for i := 0; i < 10; i++ {
		tf.tick(6 * time.Hour)
		tf.pass(t, p.ID)
	}
	if started.AuthCode != testAuthCode {
		t.Fatal("the start did not keep the code: the format check proves nothing")
	}
	for _, s := range []string{fmt.Sprintf("%v %+v %#v %s %v", started, started, started, started.purchaseDetails, &started), fmt.Sprint(tf.reg.LastTransfer), logs.String(), strings.Join(tf.pages, "\n")} {
		if strings.Contains(s, testAuthCode) {
			t.Fatalf("auth code leaked: %q", s)
		}
	}
	if !strings.Contains(logs.String(), p.ID) {
		t.Fatal("captured no log output: the check proves nothing")
	}
}

func TestTransferAuthCodeClearedOnEveryPreSubmitTerminal(t *testing.T) {
	type path struct {
		name string
		end  func(t *testing.T, tf *transferFixture, p *DomainPurchase)
	}
	for _, c := range []path{
		{"checkout expired", func(t *testing.T, tf *transferFixture, p *DomainPurchase) { tf.tick(2 * time.Hour) }},
		{"authorisation lapsed before it was seen", func(t *testing.T, tf *transferFixture, p *DomainPurchase) {
			tf.fake.LapseAuthorisations, tf.fake.CaptureWindow = true, time.Hour
			tf.authorise(t, p)
			tf.tick(2 * time.Hour)
		}},
		{"payment setup refused", func(t *testing.T, tf *transferFixture, p *DomainPurchase) {
			// As if the start stopped before its Checkout; the provider then
			// refuses to create one.
			if err := tf.st.AdvanceDomainPurchase(p.ID, p.State, p.State, func(q *DomainPurchase) { q.CheckoutSession, q.CheckoutPrepared = "", nil }); err != nil {
				t.Fatal(err)
			}
			tf.fake.BeforeSend = func(billing.Prepared) error { return billing.ErrRefused }
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tf := newTransferFixture(t)
			p := tf.start(t)
			c.end(t, tf, p)
			p = tf.read(t, p.ID)
			for i := 0; i < 4 && purchaseLive(p.State); i++ {
				p = tf.pass(t, p.ID)
			}
			if purchaseLive(p.State) || p.AuthCode != "" || purchaseCalls(tf.reg.Calls, "request-transfer:") != 0 || tf.sent(billing.PreparedCapture) != 0 {
				t.Fatalf("end: %+v", p)
			}
		})
	}
}

func TestTransferCompletionReplayAfterCrashBetweenInsertAndMove(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.submitted(t)
	p = tf.pass(t, p.ID) // capture
	tf.reg.Advance("shop.com", registrar.TransferStatus{State: registrar.TransferCompleted, Registered: registrar.Registered{Domain: "shop.com", RegistrarID: "reg-shop", Expires: tf.now.AddDate(1, 0, 0).Truncate(time.Second)}})
	tf.tick(transferStatusEvery)
	crashed := false
	transferStepHook = func(step string) error {
		if step == "complete:recorded" && !crashed {
			crashed = true
			return errors.New("crash")
		}
		return nil
	}
	t.Cleanup(func() { transferStepHook = nil })
	for i := 0; i < 3 && !crashed; i++ {
		p = tf.pass(t, p.ID)
	}
	if !crashed || !purchaseLive(p.State) {
		t.Fatalf("no crash between insert and move: %+v", p)
	}
	tf.restart(t)
	p = tf.pass(t, p.ID)
	var n int
	if err := tf.st.db.QueryRow(`SELECT COUNT(*) FROM domain_registrations WHERE domain='shop.com'`).Scan(&n); err != nil || n != 1 || p.State != PurchaseDone {
		t.Fatalf("replay: %+v registrations=%d %v", p, n, err)
	}
}

func TestBuyAndTransferResumeOnlyTheirOwnKind(t *testing.T) {
	// A live buy: a transfer start refuses neutrally; the buy resumes.
	tf := newTransferFixture(t)
	buy := tf.purchaseFixture.start(t)
	if _, ref := tf.startTransfer(t, tf.acct, "shop.com"); ref == nil || ref.Status != http.StatusConflict {
		t.Fatalf("transfer over a live buy: %+v", ref)
	}
	if q, ref := tf.srv.quoteTransfer(context.Background(), tf.acct, "shop.com"); ref == nil || q.Quote.Price != 0 {
		t.Fatalf("transfer quote over a live buy: %+v %+v", q, ref)
	}
	if again, _, ref := startQuotedPurchase(tf.srv, context.Background(), tf.acct, "kass", "shop.com", purchaseContact(), "buyer@example.test"); ref != nil || again.ID != buy.ID {
		t.Fatalf("buy resume: %+v %+v", again, ref)
	}
	// A live transfer: a buy (start, check, step quote) refuses neutrally;
	// the transfer resumes.
	tf2 := newTransferFixture(t)
	tr := tf2.start(t)
	if _, _, ref := startQuotedPurchase(tf2.srv, context.Background(), tf2.acct, "kass", "shop.com", purchaseContact(), "buyer@example.test"); ref == nil || ref.Status != http.StatusConflict {
		t.Fatalf("buy over a live transfer: %+v", ref)
	}
	if _, ref := tf2.srv.checkDomainBuy(context.Background(), tf2.acct, "shop.com", ""); ref == nil || ref.Status != http.StatusConflict {
		t.Fatalf("buy check over a live transfer: %+v", ref)
	}
	if _, ref := tf2.srv.buyStepQuote(context.Background(), tf2.acct, "shop.com", ""); ref == nil || ref.Status != http.StatusConflict {
		t.Fatalf("buy step quote over a live transfer: %+v", ref)
	}
	if again, ref := tf2.startTransfer(t, tf2.acct, "shop.com"); ref != nil || again.ID != tr.ID {
		t.Fatalf("transfer resume: %+v %+v", again, ref)
	}
	// A transfer row never reaches a buy step, even in a state the kinds
	// share, nor through the billing webhook's nudge.
	tf2.authorise(t, tr)
	if err := tf2.srv.domainPurchasePass(context.Background()); err != nil {
		t.Log(err)
	}
	if len(tf2.zone.Zones) != 0 || purchaseCalls(tf2.reg.Calls, "register:") != 0 {
		t.Fatalf("a transfer reached a buy step: zones %v calls %v", tf2.zone.Zones, tf2.reg.Calls)
	}
	if err := tf2.st.AdvanceDomainPurchase(tr.ID, PurchaseTransferSubmitting, PurchaseAuthorised, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		tf2.pass(t, tr.ID)
	}
	if len(tf2.zone.Zones) != 0 || purchaseCalls(tf2.reg.Calls, "register:") != 0 || purchaseCalls(tf2.reg.Calls, "request-transfer:") != 1 {
		t.Fatalf("a transfer in a shared state reached a buy step: zones %v calls %v", tf2.zone.Zones, tf2.reg.Calls)
	}
}

func TestTransferStatusCadence(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.submitted(t)
	submitted := p.Facts.SubmittedAt
	reads := func() int { return purchaseCalls(tf.reg.Calls, "transfer-status:") }
	p = tf.pass(t, p.ID) // the first read follows the submit
	if reads() != 1 || !p.NextStatusAt.Equal(tf.now.Add(transferStatusEvery)) {
		t.Fatalf("first read: %d next %s", reads(), p.NextStatusAt)
	}
	tf.tick(29 * time.Minute)
	tf.pass(t, p.ID)
	if reads() != 1 {
		t.Fatal("read before NextStatusAt")
	}
	tf.tick(time.Minute)
	p = tf.pass(t, p.ID)
	if reads() != 2 {
		t.Fatal("no read at NextStatusAt")
	}
	for tf.now.Before(submitted.Add(transferStatusFastFor)) {
		tf.tick(30 * time.Minute)
		p = tf.pass(t, p.ID)
	}
	fast := reads()
	if fast < 7*48-2 || fast > 7*48+2 {
		t.Fatalf("reads in the first week = %d, want about %d", fast, 7*48)
	}
	if !p.NextStatusAt.Equal(tf.now.Add(transferStatusSlowEvery)) {
		t.Fatalf("after a week: next %s, want %s", p.NextStatusAt, tf.now.Add(transferStatusSlowEvery))
	}
	for i := 0; i < 48; i++ {
		tf.tick(time.Hour)
		tf.pass(t, p.ID)
	}
	if got := reads() - fast; got != 2 {
		t.Fatalf("reads over two later days = %d, want 2", got)
	}
}

func TestAlertOperatorReportsDeliveryFailure(t *testing.T) {
	tf := newTransferFixture(t)
	if err := tf.srv.alertOperator(context.Background(), "subject", "body"); err != nil {
		t.Fatal(err)
	}
	tf.pageErr = errors.New("sns down")
	if err := tf.srv.alertOperator(context.Background(), "subject", "body"); err == nil || !strings.Contains(err.Error(), "sns down") {
		t.Fatalf("undelivered alert: %v", err)
	}
	// An undelivered transfer alert is not recorded as delivered; it is
	// sent again once the notice backoff (an hour after the first failure)
	// is over, and not before.
	p := tf.start(t)
	tf.authorise(t, p)
	tf.reg.RequestErr = registrar.ErrIndeterminate
	p = tf.pass(t, p.ID)
	tf.tick(25 * time.Hour)
	p = tf.pass(t, p.ID)
	if !p.Facts.Alerts[alertUnknown24h].IsZero() || p.Facts.Delivery[alertUnknown24h].Failures != 1 {
		t.Fatalf("an undelivered alert was recorded, or its failure not: %+v %+v", p.Facts.Alerts, p.Facts.Delivery)
	}
	tf.pageErr = nil
	tf.tick(59 * time.Minute)
	p = tf.pass(t, p.ID)
	if tf.alerts(alertUnknown24h) != 0 {
		t.Fatalf("sent again inside the backoff: %v", tf.pages)
	}
	tf.tick(time.Minute)
	p = tf.pass(t, p.ID)
	if p.Facts.Alerts[alertUnknown24h].IsZero() || tf.alerts(alertUnknown24h) != 1 {
		t.Fatalf("alert not delivered once: %+v %v", p.Facts.Alerts, tf.pages)
	}
}

// A transferred domain has no zone, so the point door refuses it (its DNS
// is hosted elsewhere; TestPointRefusesDomainWithoutZone has the door's
// whole answer): nothing is written to a zone with no ID.
func TestPointRefusesTransferredDomain(t *testing.T) {
	tf := newTransferFixture(t)
	if err := tf.st.AddDomainRegistration(DomainRegistration{Domain: "shop.com", AccountID: tf.acct.ID, RegistrarID: "reg-shop", ZoneID: ""}); err != nil {
		t.Fatal(err)
	}
	if _, ref := tf.srv.pointBoughtDomain(context.Background(), testSigninHold(tf.srv), tf.acct, "kass", "shop.com", "buyer@example.test"); ref == nil || ref.Status != http.StatusUnprocessableEntity {
		t.Fatalf("point of a transferred domain: %+v", ref)
	}
	if len(tf.zone.Zones) != 0 {
		t.Fatalf("zones touched: %v", tf.zone.Zones)
	}
}

// TestTransferIgnoresEarlierFailedRecordOfSameDomain: the domain's first
// transfer failed (wrong code) and left its record; the retry must never be
// settled by it. With the request's answer lost (no ref), the old record is
// outside the window before the submit and is no candidate; once the retry's own record
// shows, it is followed by its ref. With the answer kept, reads name the
// new record from the start.
func TestTransferIgnoresEarlierFailedRecordOfSameDomain(t *testing.T) {
	for _, lost := range []bool{true, false} {
		t.Run(fmt.Sprint("answer lost=", lost), func(t *testing.T) {
			tf := newTransferFixture(t)
			// Older than the 3 h window: with no ref, never a candidate.
			tf.reg.Earlier = map[string][]registrar.TransferStatus{"shop.com": {{State: registrar.TransferFailed, Reason: "auth_code", Ref: "old-1", Created: tf.now.Add(-4 * time.Hour)}}}
			p := tf.start(t)
			tf.authorise(t, p)
			if lost {
				tf.reg.RequestErr = registrar.ErrIndeterminate // lost on the way: the new record shows later
			}
			p = tf.pass(t, p.ID)
			if p.State != PurchaseTransferSubmitting || p.Facts.TransferRef != map[bool]string{true: "", false: "transfer-1"}[lost] {
				t.Fatalf("after submit: %+v", p.Facts)
			}
			for i := 0; i < 6; i++ {
				tf.tick(transferStatusEvery)
				p = tf.pass(t, p.ID)
				if p.Facts.Registrar == rFailed || !purchaseLive(p.State) {
					t.Fatalf("pass %d: settled by the earlier record: %+v", i, p.Facts)
				}
			}
			if lost {
				if p.Facts.Registrar != rUnknown {
					t.Fatalf("no record of its own yet: %+v", p.Facts)
				}
				tf.reg.Advance("shop.com", registrar.TransferStatus{State: registrar.TransferPending})
			}
			tf.tick(transferStatusEvery)
			p = tf.pass(t, p.ID)
			if p.Facts.Registrar != rPending || p.Facts.TransferRef == "" || p.Facts.TransferRef == "old-1" {
				t.Fatalf("its own record: %+v", p.Facts)
			}
			tf.reg.Advance("shop.com", registrar.TransferStatus{State: registrar.TransferCompleted, Registered: registrar.Registered{Domain: "shop.com", RegistrarID: "reg-shop", Expires: tf.now.AddDate(1, 0, 0).Truncate(time.Second)}})
			for i := 0; i < 4 && purchaseLive(p.State); i++ {
				tf.tick(transferStatusEvery)
				p = tf.pass(t, p.ID)
			}
			if p.State != PurchaseDone || tf.intentStatus(t, p) != "succeeded" {
				t.Fatalf("end: %+v", p)
			}
		})
	}
	// A record of another transfer under the ref's name is never ours.
	tf := newTransferFixture(t)
	p := tf.submitted(t)
	tf.reg.Transfers["shop.com"] = registrar.TransferStatus{State: registrar.TransferFailed, Ref: "someone-else", Created: tf.now.Add(time.Minute)}
	for i := 0; i < 3; i++ {
		tf.tick(transferStatusEvery)
		p = tf.pass(t, p.ID)
	}
	if p.Facts.Registrar != rUnknown {
		t.Fatalf("a record not named by the ref settled it: %+v", p.Facts)
	}
}

// TestTransferRefundRefusedBacksOffAndAlerts: the provider refuses the
// refund create outright. The refusal is recorded on the attempt; the next
// attempt waits 1 h, then 6 h, then 24 h between attempts; the operator is
// alerted at the first refusal and daily while it lasts; once the provider
// takes it, the refund completes and the purchase fails, refunded.
func TestTransferRefundRefusedBacksOffAndAlerts(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.failAfterCapture(t, "rejected")
	refusing := true
	tf.fake.BeforeSend = func(pr billing.Prepared) error {
		if refusing && pr.Kind == billing.PreparedRefund {
			return fmt.Errorf("%w: charge disputed", billing.ErrRefused)
		}
		return nil
	}
	start := tf.now
	p = tf.pass(t, p.ID)
	if p.Facts.RefundAttempt != 1 || p.Facts.Refund != fFailed || p.Facts.RefundReason != refundRefused || p.Facts.RefundRefusals != 1 {
		t.Fatalf("refusal not recorded: %+v", p.Facts)
	}
	sendTimes := []time.Duration{0}
	sends := tf.sent(billing.PreparedRefund)
	for tf.now.Before(start.Add(50 * time.Hour)) {
		tf.tick(10 * time.Minute)
		p = tf.pass(t, p.ID)
		if n := tf.sent(billing.PreparedRefund); n != sends {
			sends = n
			sendTimes = append(sendTimes, tf.now.Sub(start))
		}
	}
	want := []time.Duration{0, time.Hour, 7 * time.Hour, 31 * time.Hour}
	if fmt.Sprint(sendTimes) != fmt.Sprint(want) {
		t.Fatalf("refund sends at %v, want %v", sendTimes, want)
	}
	if got := tf.alerts(alertRefundRefused); got != 3 {
		t.Fatalf("refused alerts = %d over 50 h, want 3 (at once, then daily): %v", got, tf.pages)
	}
	for n := 1; n <= 4; n++ {
		if tf.alerts(refundFailedAlert(n)) != 0 {
			t.Fatalf("a refused attempt also alerted as a failed refund: %v", tf.pages)
		}
	}
	if p.State != PurchaseTransferRefunding || len(tf.refunds(t, p)) != 0 {
		t.Fatalf("while refused: %+v", p)
	}
	refusing = false
	for i := 0; i < 40 && purchaseLive(p.State); i++ {
		tf.tick(time.Hour)
		p = tf.pass(t, p.ID)
	}
	list := tf.refunds(t, p)
	if p.State != PurchaseFailed || len(list) != 1 || list[0].Status != billing.RefundSucceeded || p.Facts.RefundRefusals != 0 {
		t.Fatalf("end: %+v %+v", p, list)
	}
}

// TestTransferNoRefAmbiguousRecentRecordsStayUnknown: with no ref (the
// request's answer lost), a record is this transfer's only when it is the
// single one created since 3 h before the submit, and created at or after
// the submit. Times are the registrar's, in a zone it does not state, so a
// recent earlier record makes the read ambiguous: unknown, for the
// operator, never failed or pending.
func TestTransferNoRefAmbiguousRecentRecordsStayUnknown(t *testing.T) {
	type tcase struct {
		name    string
		earlier time.Duration // how long before the submit the earlier failed record was made
		applies bool          // the lost request still made its record
		want    registrarOutcome
	}
	for _, c := range []tcase{
		{"recent earlier record and its own", time.Hour, true, rUnknown},
		{"recent earlier record only", time.Hour, false, rUnknown},
		{"earlier record just inside the window", 3*time.Hour - time.Minute, true, rUnknown},
		{"earlier record outside the window", 3*time.Hour + time.Minute, true, rPending},
		// The earlier record reported 2 h late (an unstated zone) while this
		// transfer's own record has not shown: one candidate, after the
		// submit, but failed: never believed without a ref.
		{"earlier failed record reported late, own record not shown", -time.Hour, false, rUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			tf := newTransferFixture(t)
			p := tf.start(t)
			tf.authorise(t, p)
			tf.reg.Earlier = map[string][]registrar.TransferStatus{"shop.com": {{State: registrar.TransferFailed, Reason: "auth_code", Ref: "old-1", Created: tf.now.Add(-c.earlier)}}}
			tf.reg.RequestErr, tf.reg.RequestApplies = registrar.ErrIndeterminate, c.applies
			p = tf.pass(t, p.ID)
			if p.Facts.TransferRef != "" {
				t.Fatalf("a lost answer left a ref: %+v", p.Facts)
			}
			for i := 0; i < 4; i++ {
				tf.tick(transferStatusEvery)
				p = tf.pass(t, p.ID)
				if p.Facts.Registrar == rFailed || !purchaseLive(p.State) {
					t.Fatalf("pass %d: settled: %+v", i, p.Facts)
				}
			}
			if p.Facts.Registrar != c.want {
				t.Fatalf("registrar = %v, want %v: %+v", p.Facts.Registrar, c.want, p.Facts)
			}
			if c.want == rUnknown && (p.Facts.Accepted || tf.sent(billing.PreparedCapture) != 0) {
				t.Fatalf("an ambiguous read moved money: %+v", p.Facts)
			}
		})
	}
}

// TestTransferOperatorCompletedWithOldFailedRecordPresent: the operator
// resolves an unknown transfer as completed while the domain also has an
// earlier failed record. The resolution is confirmed by the one active
// record of the domain (not by Lookup, whose single-record rule refuses
// such a name) and records that record's expiry.
func TestTransferOperatorCompletedWithOldFailedRecordPresent(t *testing.T) {
	tf := newTransferFixture(t)
	tf.srv.cfg.StoreOperators = []string{"operator@example.com"}
	p := tf.start(t)
	tf.authorise(t, p)
	tf.reg.Earlier = map[string][]registrar.TransferStatus{"shop.com": {{State: registrar.TransferFailed, Reason: "auth_code", Ref: "old-1", Created: tf.now.Add(-time.Hour)}}}
	tf.reg.RequestErr, tf.reg.RequestApplies = registrar.ErrIndeterminate, true
	p = tf.pass(t, p.ID)
	expires := tf.now.AddDate(1, 2, 0).Truncate(time.Second)
	tf.reg.Advance("shop.com", registrar.TransferStatus{State: registrar.TransferCompleted, Registered: registrar.Registered{Domain: "shop.com", RegistrarID: "reg-new", Expires: expires}})
	// Lookup's single-record rule: the name has two records, so it would
	// not answer. The fake's Lookup is made to agree.
	delete(tf.reg.Domains, "shop.com")
	tf.tick(transferStatusEvery)
	p = tf.pass(t, p.ID)
	if p.Facts.Registrar != rUnknown {
		t.Fatalf("not ambiguous: %+v", p.Facts)
	}
	listed := cliToken(t, tf.consoleFixture, "operator@example.com", "resolve-listed")
	path := "/api/cli/system/domains/purchases/" + p.ID + "/resolve"
	if status, b := buyRequest(t, tf.purchaseFixture, "POST", path, listed, `{"outcome":"completed"}`); status != http.StatusOK {
		t.Fatalf("completed: %d %s", status, b)
	}
	got := tf.read(t, p.ID)
	if got.Facts.Completed == nil || got.Facts.Completed.RegistrarID != "reg-new" || !got.Facts.Completed.Expires.Equal(expires) {
		t.Fatalf("resolution: %+v", got.Facts)
	}
	if purchaseCalls(tf.reg.Calls, "lookup:") != 0 {
		t.Fatalf("resolved through Lookup: %v", tf.reg.Calls)
	}
	for i := 0; i < 4 && purchaseLive(got.State); i++ {
		got = tf.pass(t, p.ID)
	}
	r, _ := tf.st.DomainRegistrationFor(context.Background(), tf.acct.ID, "shop.com")
	if got.State != PurchaseDone || r == nil || r.RegistrarID != "reg-new" || !r.Expires.Equal(expires) {
		t.Fatalf("end: %+v %+v", got, r)
	}

	// With no active record (only the old failure), "completed" is refused.
	tf2 := newTransferFixture(t)
	tf2.srv.cfg.StoreOperators = []string{"operator@example.com"}
	p2 := tf2.start(t)
	tf2.authorise(t, p2)
	tf2.reg.Earlier = map[string][]registrar.TransferStatus{"shop.com": {{State: registrar.TransferFailed, Ref: "old-1", Created: tf2.now.Add(-time.Hour)}}}
	tf2.reg.Domains["shop.com"] = registrar.Registered{Domain: "shop.com", RegistrarID: "stale", Expires: tf2.now}
	tf2.reg.RequestErr = registrar.ErrIndeterminate
	p2 = tf2.pass(t, p2.ID)
	listed2 := cliToken(t, tf2.consoleFixture, "operator@example.com", "resolve-listed")
	if status, b := buyRequest(t, tf2.purchaseFixture, "POST", "/api/cli/system/domains/purchases/"+p2.ID+"/resolve", listed2, `{"outcome":"completed"}`); status != http.StatusConflict {
		t.Fatalf("completed with no active record: %d %s", status, b)
	}
}

// mails counts the owner emails holding body.
func (tf *transferFixture) mails(body string) int {
	mail := tf.srv.consoleMail.(*fakeConsoleMail)
	n := 0
	for _, m := range mail.sentCopy() {
		if strings.Contains(m, body) {
			n++
		}
	}
	return n
}

func (tf *transferFixture) mailFails(err error) {
	mail := tf.srv.consoleMail.(*fakeConsoleMail)
	mail.mu.Lock()
	mail.err = err
	mail.mu.Unlock()
}

// unpaid drives a transfer to accepted with its hold lapsed before any
// capture landed, then completes it at the registrar.
func (tf *transferFixture) completeUnpaid(t *testing.T) *DomainPurchase {
	t.Helper()
	tf.fake.LapseAuthorisations, tf.fake.CaptureWindow = true, 2*time.Hour
	p := tf.start(t)
	tf.authorise(t, p)
	tf.fake.BeforeSend = func(pr billing.Prepared) error {
		if pr.Kind == billing.PreparedCapture {
			return fmt.Errorf("%w: capture lost", billing.ErrNoResponse)
		}
		return nil
	}
	p = tf.pass(t, p.ID) // submit
	p = tf.pass(t, p.ID) // pending: capture, lost
	tf.tick(3 * time.Hour)
	tf.reg.Advance("shop.com", registrar.TransferStatus{State: registrar.TransferCompleted, Registered: registrar.Registered{Domain: "shop.com", RegistrarID: "reg-shop", Expires: tf.now.AddDate(1, 0, 0).Truncate(time.Second)}})
	return p
}

// TestTransferUnpaidTurnsRenewalOffAlertsAndTellsOwner: a transfer that
// completes with nothing captured ends unpaid: its registration is recorded
// with renewal off, the operator is paged and the owner emailed. Both are
// owed in the terminal move itself, so a failed delivery, or a crash right
// after the move, leaves them to a later pass, which delivers each once.
func TestTransferUnpaidTurnsRenewalOffAlertsAndTellsOwner(t *testing.T) {
	for _, mode := range []string{"delivered at once", "page and email fail first", "crash after the terminal move"} {
		t.Run(mode, func(t *testing.T) {
			tf := newTransferFixture(t)
			p := tf.completeUnpaid(t)
			switch mode {
			case "page and email fail first":
				tf.pageErr = errors.New("sns down")
				tf.mailFails(errors.New("mail down"))
			case "crash after the terminal move":
				transferStepHook = func(step string) error {
					if step == "complete:moved" {
						transferStepHook = nil
						return errors.New("crash")
					}
					return nil
				}
				t.Cleanup(func() { transferStepHook = nil })
			}
			for i := 0; i < 3 && purchaseLive(p.State); i++ {
				tf.tick(transferStatusEvery)
				p = tf.pass(t, p.ID)
			}
			if p.State != PurchaseUnpaid || tf.intentStatus(t, p) == "succeeded" {
				t.Fatalf("not unpaid: %+v", p)
			}
			r, _ := tf.st.DomainRegistrationFor(context.Background(), tf.acct.ID, "shop.com")
			if r == nil || r.AutoRenew || r.ZoneID != "" {
				t.Fatalf("registration: %+v", r)
			}
			if mode != "delivered at once" {
				if tf.alerts(alertUnpaid) != 0 {
					t.Fatalf("delivered despite the failure: %v", tf.pages)
				}
				tf.restart(t)
				tf.pageErr = nil
				tf.mailFails(nil)
				// The notice backoff after one failed try is an hour.
				tf.tick(time.Hour)
				// Ended: only the purchase pass's notice step reaches it.
				if err := tf.srv.domainPurchasePass(context.Background()); err != nil {
					t.Log(err)
				}
			}
			if tf.alerts(alertUnpaid) != 1 || tf.mails(transferOwnerCopy.UnpaidBody) != 1 {
				t.Fatalf("unpaid page %d, owner email %d: %v", tf.alerts(alertUnpaid), tf.mails(transferOwnerCopy.UnpaidBody), tf.pages)
			}
			if err := tf.srv.domainPurchasePass(context.Background()); err != nil {
				t.Log(err)
			}
			end := tf.read(t, p.ID)
			if tf.alerts(alertUnpaid) != 1 || tf.mails(transferOwnerCopy.UnpaidBody) != 1 || len(outstandingNotices(end.Facts)) != 0 {
				t.Fatalf("sent again, or still owed: %+v", end.Facts)
			}
			if owing, _ := tf.st.TransfersOwingNotices(context.Background()); len(owing) != 0 {
				t.Fatalf("still listed as owing: %d", len(owing))
			}
		})
	}
}

// TestTransferNoticesSurviveTheTerminalMove: the done owner email and the
// failed one are owed by the terminal move; undelivered, they go out from
// the ended purchase later, once each.
func TestTransferNoticesSurviveTheTerminalMove(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.submitted(t)
	p = tf.pass(t, p.ID) // capture
	tf.reg.Advance("shop.com", registrar.TransferStatus{State: registrar.TransferCompleted, Registered: registrar.Registered{Domain: "shop.com", RegistrarID: "reg-shop", Expires: tf.now.AddDate(1, 0, 0).Truncate(time.Second)}})
	tf.tick(transferStatusEvery)
	tf.mailFails(errors.New("mail down"))
	for i := 0; i < 3 && purchaseLive(p.State); i++ {
		p = tf.pass(t, p.ID)
	}
	if p.State != PurchaseDone || tf.mails(transferOwnerCopy.DoneBody) != 0 || p.Facts.Owed[noticeOwnerDone].IsZero() {
		t.Fatalf("done: %+v", p.Facts)
	}
	tf.mailFails(nil)
	for i := 0; i < 2; i++ {
		tf.tick(6 * time.Hour) // past the notice backoff
		if err := tf.srv.domainPurchasePass(context.Background()); err != nil {
			t.Log(err)
		}
	}
	if tf.mails(transferOwnerCopy.DoneBody) != 1 {
		t.Fatalf("done email sent %d times", tf.mails(transferOwnerCopy.DoneBody))
	}

	// Failed after submit, refunded: the owner hears it was refunded.
	tf2 := newTransferFixture(t)
	p2 := tf2.failAfterCapture(t, "rejected")
	for i := 0; i < 4 && purchaseLive(p2.State); i++ {
		p2 = tf2.pass(t, p2.ID)
	}
	if p2.State != PurchaseFailed || tf2.mails(transferOwnerCopy.FailedRefunded) != 1 {
		t.Fatalf("failed: %+v, emails %d", p2, tf2.mails(transferOwnerCopy.FailedRefunded))
	}
}

// TestTransferCaptureFailuresAlertWhileRetrying: an accepted transfer whose
// capture send keeps failing (the hold still in place) is retried on the
// send backoff (1 min, 5 min, 30 min, 1 h, then 6 h), never inside it, and
// the next-send time survives a restart. Each 500 moves the capture's key
// on, since the provider replays a stored 500 under its key. The alerts
// flow meanwhile: capture-failing after the third failure in a row, then
// daily; the lapse alert a day before the hold lapses.
func TestTransferCaptureFailuresAlertWhileRetrying(t *testing.T) {
	tf := newTransferFixture(t)
	tf.fake.CaptureWindow = 4 * 24 * time.Hour
	var keys []string
	tf.fake.BeforeSend = func(pr billing.Prepared) error {
		if pr.Kind == billing.PreparedCapture {
			keys = append(keys, pr.Key)
			return fmt.Errorf("%w: 500", billing.ErrIndeterminate)
		}
		return nil
	}
	p := tf.submitted(t)
	p = tf.pass(t, p.ID) // pending: the first capture fails
	for step, wait := range transferSendSchedule[:4] {
		if p.Facts.CaptureFailures != step+1 || !p.Facts.CaptureNextAt.Equal(tf.now.Add(wait)) {
			t.Fatalf("after failure %d: next send at %s, want %s from now: %+v", step+1, p.Facts.CaptureNextAt.Sub(tf.now), wait, p.Facts)
		}
		sent := tf.sent(billing.PreparedCapture)
		tf.tick(wait - time.Second)
		if step == 1 {
			tf.restart(t) // the next-send time is a stored fact
		}
		p = tf.pass(t, p.ID)
		if tf.sent(billing.PreparedCapture) != sent {
			t.Fatalf("capture sent %s inside its backoff of %s", wait-time.Second, wait)
		}
		tf.tick(time.Second)
		p = tf.pass(t, p.ID)
		if tf.sent(billing.PreparedCapture) != sent+1 {
			t.Fatalf("capture not resent once its backoff of %s was over", wait)
		}
	}
	if p.Facts.CaptureError != "indeterminate" || p.Facts.Payment != pAuthorised || !p.Facts.CaptureNextAt.Equal(tf.now.Add(6*time.Hour)) {
		t.Fatalf("failures not counted apart from the payment, or the backoff not 6 h: %+v", p.Facts)
	}
	want := []string{p.ID + ":capture", p.ID + ":capture:1", p.ID + ":capture:2", p.ID + ":capture:3", p.ID + ":capture:4"}
	if !slices.Equal(keys, want) {
		t.Fatalf("capture keys %v, want %v", keys, want)
	}
	if tf.alerts(alertCaptureFailing) != 1 {
		t.Fatalf("capture-failing alerts = %d after five failures", tf.alerts(alertCaptureFailing))
	}
	// Waiting out the 6 h backoff writes nothing and reads on.
	rev, reads := p.Revision, tf.fake.CallsBy["PaymentCheckout"]
	for i := 0; i < 5; i++ {
		tf.tick(time.Minute)
		p = tf.pass(t, p.ID)
	}
	if p.Revision != rev || tf.fake.CallsBy["PaymentCheckout"] != reads+5 {
		t.Fatalf("a waiting capture wrote (revision %d -> %d) or stopped reading", rev, p.Revision)
	}
	captures := tf.sent(billing.PreparedCapture)
	for i := 0; i < 4*24*2 && purchaseLive(p.State) && p.Facts.Payment == pAuthorised; i++ {
		tf.tick(30 * time.Minute)
		p = tf.pass(t, p.ID)
	}
	// Four days at 6 h, with the last day at 30 min: about 12 + 48 sends,
	// not one every pass.
	if n := tf.sent(billing.PreparedCapture) - captures; n < 10 || n > 70 {
		t.Fatalf("capture sent %d times over four days", n)
	}
	if tf.alerts(alertLapse) != 1 || tf.alerts(alertCaptureFailing) < 3 || tf.alerts(alertCaptureFailing) > 5 {
		t.Fatalf("lapse %d, capture-failing %d over four days", tf.alerts(alertLapse), tf.alerts(alertCaptureFailing))
	}
}

// TestTransferUnknownCountsFromWhenItBecameUnknown: a pending transfer days
// old survives one failed read; the second in a row makes it unknown, and
// the day-after alert counts from then, not from the submit.
func TestTransferUnknownCountsFromWhenItBecameUnknown(t *testing.T) {
	tf := newTransferFixture(t)
	p := tf.submitted(t)
	p = tf.pass(t, p.ID) // pending
	tf.tick(3 * 24 * time.Hour)
	failing := &failingStatus{Registrar: tf.reg}
	tf.srv.cfg.Registrar = failing
	failing.fail = 1
	p = tf.pass(t, p.ID)
	if p.Facts.Registrar != rPending || p.Facts.ReadFailures != 1 {
		t.Fatalf("one failed read: %+v", p.Facts)
	}
	tf.tick(transferStatusEvery)
	failing.fail = 2
	p = tf.pass(t, p.ID)
	became := tf.now
	if p.Facts.Registrar != rUnknown || !p.Facts.UnknownSince.Equal(became) || tf.alerts(alertUnknown24h) != 0 {
		t.Fatalf("second failed read: %+v, alerts %v", p.Facts, tf.pages)
	}
	failing.fail = 1 << 20 // the outage goes on
	for tf.now.Before(became.Add(23 * time.Hour)) {
		tf.tick(time.Hour)
		p = tf.pass(t, p.ID)
	}
	if tf.alerts(alertUnknown24h) != 0 {
		t.Fatal("alerted within a day of becoming unknown")
	}
	tf.tick(2 * time.Hour)
	p = tf.pass(t, p.ID)
	if tf.alerts(alertUnknown24h) != 1 {
		t.Fatalf("no alert a day after becoming unknown: %v", tf.pages)
	}
	// It reads pending again: no longer unknown.
	failing.fail = 0
	tf.tick(transferStatusSlowEvery)
	p = tf.pass(t, p.ID)
	if p.Facts.Registrar != rPending || !p.Facts.UnknownSince.IsZero() || p.Facts.ReadFailures != 0 {
		t.Fatalf("read again: %+v", p.Facts)
	}
}

// failingStatus fails the next fail status reads.
type failingStatus struct {
	registrar.Registrar
	fail int
}

func (f *failingStatus) TransferStatus(ctx context.Context, domain, ref string) (registrar.TransferStatus, error) {
	if f.fail > 0 {
		f.fail--
		return registrar.TransferStatus{}, fmt.Errorf("%w: read failed", registrar.ErrIndeterminate)
	}
	return f.Registrar.TransferStatus(ctx, domain, ref)
}

func (f *failingStatus) TransferRecords(ctx context.Context, domain string) ([]registrar.TransferStatus, error) {
	if f.fail > 0 {
		f.fail--
		return nil, fmt.Errorf("%w: read failed", registrar.ErrIndeterminate)
	}
	return f.Registrar.TransferRecords(ctx, domain)
}

// shortRefunds answers every refund read 100 short of what was refunded.
type shortRefunds struct{ *billingtest.Fake }

func (s shortRefunds) Refund(ctx context.Context, id string) (billing.RefundInfo, error) {
	r, err := s.Fake.Refund(ctx, id)
	r.Amount -= 100
	return r, err
}

// TestTransferNoSilentLiveForever: the three paths that used to stay live
// with no signal now alert, and the always-refused refund has a door.
func TestTransferNoSilentLiveForever(t *testing.T) {
	t.Run("refund short of the capture alerts, then daily", func(t *testing.T) {
		tf := newTransferFixture(t)
		p := tf.failAfterCapture(t, "rejected")
		tf.srv.cfg.Billing.Provider = shortRefunds{tf.fake}
		for i := 0; i < 2; i++ {
			p = tf.pass(t, p.ID)
		}
		if !purchaseLive(p.State) || !p.Facts.RefundMismatch || tf.alerts(alertRefundMismatch) != 1 {
			t.Fatalf("short refund: %+v, alerts %d", p.Facts, tf.alerts(alertRefundMismatch))
		}
		for i := 0; i < 50; i++ {
			tf.tick(time.Hour)
			p = tf.pass(t, p.ID)
		}
		if got := tf.alerts(alertRefundMismatch); got != 3 || !purchaseLive(p.State) {
			t.Fatalf("over 50 h: %d alerts, state %s", got, p.State)
		}
	})
	t.Run("a payment not this purchase's alerts once", func(t *testing.T) {
		tf := newTransferFixture(t)
		p := tf.start(t)
		if err := tf.st.AdvanceDomainPurchase(p.ID, p.State, p.State, func(q *DomainPurchase) { q.Amount++ }); err != nil {
			t.Fatal(err)
		}
		tf.authorise(t, p)
		for i := 0; i < 3; i++ {
			p = tf.pass(t, p.ID)
		}
		if p.Facts.Registrar != rNotSent || !p.Facts.PaymentMismatch || tf.alerts(alertPaymentWrong) != 1 || purchaseCalls(tf.reg.Calls, "request-transfer:") != 0 {
			t.Fatalf("mismatched payment: %+v, alerts %d", p.Facts, tf.alerts(alertPaymentWrong))
		}
	})
	t.Run("a refund always refused: refunded_outside after the third refusal", func(t *testing.T) {
		tf := newTransferFixture(t)
		tf.srv.cfg.StoreOperators = []string{"operator@example.com"}
		p := tf.failAfterCapture(t, "rejected")
		tf.fake.BeforeSend = func(pr billing.Prepared) error {
			if pr.Kind == billing.PreparedRefund {
				return fmt.Errorf("%w: charge disputed", billing.ErrRefused)
			}
			return nil
		}
		listed := cliToken(t, tf.consoleFixture, "operator@example.com", "resolve-listed")
		path := "/api/cli/system/domains/purchases/" + p.ID + "/resolve"
		body := `{"outcome":"refunded_outside","note":"refunded by bank transfer"}`
		p = tf.pass(t, p.ID)
		if status, b := buyRequest(t, tf.purchaseFixture, "POST", path, listed, body); status != http.StatusConflict {
			t.Fatalf("after one refusal: %d %s", status, b)
		}
		for p.Facts.RefundRefusals < refundRefusedOutsideAfter {
			tf.tick(time.Hour)
			p = tf.pass(t, p.ID)
		}
		if status, b := buyRequest(t, tf.purchaseFixture, "POST", path, listed, body); status != http.StatusOK {
			t.Fatalf("after three refusals: %d %s", status, b)
		}
		got := tf.read(t, p.ID)
		if !got.Facts.RefundedOutside || got.Facts.Resolution != "" || got.RefundedOutsideBy != "operator@example.com" || got.RefundedOutsideNote != "refunded by bank transfer" {
			t.Fatalf("resolution: %+v", got)
		}
		events, _ := tf.st.Events(OpsAccountID, "platform", 1)
		if len(events) != 1 || !strings.Contains(events[0].Detail, "refunded_outside") {
			t.Fatalf("audit: %+v", events)
		}
		got = tf.pass(t, p.ID)
		if got.State != PurchaseFailed || tf.mails(transferOwnerCopy.FailedRefunded) != 1 {
			t.Fatalf("end: %+v", got)
		}
	})
}

// TestTransferRefundedOutsideEndsCapturedFailedTransfer: a captured
// transfer that failed (at the registrar, or by the operator's resolution
// of an unknown outcome) whose refund the provider has refused three times
// takes "refunded_outside" and ends failed. The external refund is kept
// apart from the registrar outcome: Resolution stays what it was, and the
// refund outside is recorded with who confirmed it and their note.
func TestTransferRefundedOutsideEndsCapturedFailedTransfer(t *testing.T) {
	for _, variant := range []string{"registrar failed", "operator resolved failed"} {
		t.Run(variant, func(t *testing.T) {
			tf := newTransferFixture(t)
			tf.srv.cfg.StoreOperators = []string{"operator@example.com"}
			listed := cliToken(t, tf.consoleFixture, "operator@example.com", "resolve-listed")
			var p *DomainPurchase
			if variant == "registrar failed" {
				p = tf.failAfterCapture(t, "rejected")
			} else {
				// Accepted and captured, then the registrar answers "none" for
				// good: unknown after acceptance; the operator resolves failed.
				p = tf.submitted(t)
				p = tf.pass(t, p.ID) // pending: capture
				p = tf.pass(t, p.ID) // captured
				delete(tf.reg.Transfers, "shop.com")
				tf.tick(transferStatusEvery)
				p = tf.pass(t, p.ID)
				if p.Facts.Registrar != rUnknown || !p.Facts.Accepted || tf.intentStatus(t, p) != "succeeded" {
					t.Fatalf("not unknown after acceptance: %+v", p.Facts)
				}
				if status, b := buyRequest(t, tf.purchaseFixture, "POST", "/api/cli/system/domains/purchases/"+p.ID+"/resolve", listed, `{"outcome":"failed","note":"registrar lost it"}`); status != http.StatusOK {
					t.Fatalf("resolve failed: %d %s", status, b)
				}
			}
			tf.fake.BeforeSend = func(pr billing.Prepared) error {
				if pr.Kind == billing.PreparedRefund {
					return fmt.Errorf("%w: charge disputed", billing.ErrRefused)
				}
				return nil
			}
			path := "/api/cli/system/domains/purchases/" + p.ID + "/resolve"
			body := `{"outcome":"refunded_outside","note":"refunded by bank transfer"}`
			p = tf.pass(t, p.ID)
			if status, b := buyRequest(t, tf.purchaseFixture, "POST", path, listed, body); status != http.StatusConflict {
				t.Fatalf("after one refusal: %d %s", status, b)
			}
			for i := 0; i < 100 && p.Facts.RefundRefusals < refundRefusedOutsideAfter; i++ {
				tf.tick(time.Hour)
				p = tf.pass(t, p.ID)
			}
			resolution := p.Facts.Resolution
			if status, b := buyRequest(t, tf.purchaseFixture, "POST", path, listed, body); status != http.StatusOK {
				t.Fatalf("after three refusals: %d %s (facts %+v)", status, b, p.Facts)
			}
			got := tf.read(t, p.ID)
			if !got.Facts.RefundedOutside || got.Facts.Resolution != resolution || got.RefundedOutsideBy != "operator@example.com" || got.RefundedOutsideNote != "refunded by bank transfer" {
				t.Fatalf("recorded: %+v by %q note %q", got.Facts, got.RefundedOutsideBy, got.RefundedOutsideNote)
			}
			if status, _ := buyRequest(t, tf.purchaseFixture, "POST", path, listed, body); status != http.StatusConflict {
				t.Fatal("refunded outside twice")
			}
			events, _ := tf.st.Events(OpsAccountID, "platform", 1)
			if len(events) != 1 || !strings.Contains(events[0].Detail, "refunded_outside") {
				t.Fatalf("audit: %+v", events)
			}
			got = tf.pass(t, p.ID)
			if got.State != PurchaseFailed || got.Facts.Registrar != p.Facts.Registrar || tf.mails(transferOwnerCopy.FailedRefunded) != 1 {
				t.Fatalf("end: %+v", got)
			}
		})
	}
}

// TestLapseAlertWordedFromRegistrarOutcome: the lapse alert names what the
// registrar has said, and every transfer alert names its kind.
func TestLapseAlertWordedFromRegistrarOutcome(t *testing.T) {
	for reg, want := range map[registrarOutcome]string{
		rNotSent: "not sent yet", rUnknown: "outcome unknown", rPending: "accepted", rCompleted: "completed",
	} {
		got := transferAlertReasonFor(alertLapse, transferFacts{Registrar: reg})
		if !strings.Contains(got, want) || (reg != rUnknown && strings.Contains(got, "unknown")) {
			t.Errorf("%v: %q, want it to say %q", reg, got, want)
		}
	}
	if got := transferAlertReasonFor(alertLapse, transferFacts{Registrar: rUnknown, Resolution: transferResolvedCompleted}); strings.Contains(got, "unknown") {
		t.Errorf("resolved completed: %q", got)
	}
}
