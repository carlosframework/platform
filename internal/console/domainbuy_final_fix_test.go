package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/zonehost"
)

type refusedContactRegistrar struct {
	registrar.Registrar
	calls int
}

func (r *refusedContactRegistrar) EnsureContact(context.Context, string, registrar.Contact) (string, error) {
	r.calls++
	return "", fmt.Errorf("postal code: %w", registrar.ErrRefused)
}

func TestContactRefusalFailsAtOnce(t *testing.T) {
	f := newPurchaseFixture(t)
	r := &refusedContactRegistrar{Registrar: f.reg}
	f.srv.cfg.Registrar = r
	tok := buyToken(t, f)
	status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", tok, buyBody())
	if status != 422 || !strings.Contains(body, `"code":"contact"`) || !strings.Contains(body, domainBuyCopy["contactError"]) {
		t.Errorf("contact refusal: %d %s", status, body)
	}
	var id string
	if err := f.st.db.QueryRow(`SELECT id FROM domain_purchases`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	p := f.read(t, id)
	if p.State != PurchaseFailed || p.Reason != "contact" {
		t.Errorf("purchase: %s %s", p.State, p.Reason)
	}
	_ = f.srv.advancePurchase(context.Background(), id)
	if r.calls != 1 || len(f.fake.Sent) != 0 || len(f.zone.Zones) != 0 {
		t.Fatalf("contact retried or made payment/zone effects: %d", r.calls)
	}
	f.srv.cfg.Registrar = f.reg
	status, body = buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", tok, buyBody())
	if status != 200 {
		t.Fatalf("corrected contact cannot buy: %d %s", status, body)
	}
}

func TestOwnLivePurchaseResumes(t *testing.T) {
	for _, state := range []PurchaseState{PurchaseAwaitingPayment, PurchaseAuthorised, PurchaseRegistered} {
		t.Run(string(state), func(t *testing.T) {
			f := newPurchaseFixture(t)
			p := f.start(t)
			if state != PurchaseAwaitingPayment {
				f.authorise(t, p)
				p = f.until(t, p.ID, state)
			}
			f.srv.cfg.DomainCatalog.DailyCap = 1
			before := len(f.fake.Sent)
			status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", buyToken(t, f), `{"name":"SHOP.COM.","app":"kass","currency":"usd","price":1500}`)
			var got struct {
				ID       string
				State    PurchaseState
				Checkout string `json:"checkout_url"`
			}
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatal(err)
			}
			if status != 200 || got.ID != p.ID || got.State != state || (got.Checkout != "") != (state == PurchaseAwaitingPayment) {
				t.Fatalf("resume: %d %s", status, body)
			}
			if len(f.fake.Sent) != before {
				t.Fatal("resume recreated checkout")
			}
		})
	}
}

func TestOwnLostCheckoutResumes(t *testing.T) {
	f := newPurchaseFixture(t)
	f.fake.LoseNextResponse = true
	p, _, _ := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer")
	if p == nil {
		t.Fatal("missing journal")
	}
	status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", buyToken(t, f), `{"name":"shop.com","app":"kass","currency":"usd","price":1500}`)
	if status != 200 || !strings.Contains(body, p.ID) || !strings.Contains(body, `"checkout_url":"https://`) {
		t.Fatalf("resume: %d %s", status, body)
	}
	if f.sent(billing.PreparedPaymentCheckout) != 2 {
		t.Fatal("lost checkout was not replayed")
	}
}

func TestCheckoutCancelPageOffersContinue(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	c := newBrowser(t)
	f.setUser("owner" + f.acct.Sqid + "@example.com")
	signUp(t, f.consoleFixture, c, "resume-browser")
	info, err := f.fake.PaymentCheckout(context.Background(), p.CheckoutSession)
	if err != nil {
		t.Fatal(err)
	}
	var request struct {
		Request billing.PaymentCheckoutRequest
	}
	if err := json.Unmarshal(p.CheckoutPrepared.Body, &request); err != nil {
		t.Fatal(err)
	}
	back := f.srv.cfg.Origin + domainPurchaseURL(f.acct.Sqid, p.App, p.ID)
	if request.Request.CancelURL != back {
		t.Fatalf("cancel URL: %v", request)
	}
	status, _, body := get(t, c, f.ts.URL+domainPurchaseURL(f.acct.Sqid, p.App, p.ID))
	if status != 200 || !strings.Contains(body, `href="`+info.URL+`"`) || !strings.Contains(body, ">continue to payment</a>") {
		t.Fatalf("missing continue link: status=%d", status)
	}
	values := url.Values{"csrf": {sessionToken(t, f.consoleFixture, c)}, "name": {"shop.com"}, "currency": {"usd"}, "price": {"1500"}}
	status, loc, _ := postForm(t, c, f.ts.URL+"/a/"+f.acct.Sqid+"/apps/kass/domains/buy", values)
	if status != 303 || loc != info.URL {
		t.Fatalf("browser resume: %d %s", status, loc)
	}
	f.authorise(t, p)
	status, _, body = get(t, c, f.ts.URL+domainPurchaseURL(f.acct.Sqid, p.App, p.ID))
	if status != 200 || strings.Contains(body, `href="`+info.URL+`"`) {
		t.Fatal("closed checkout still offered")
	}
	status, loc, _ = postForm(t, c, f.ts.URL+"/a/"+f.acct.Sqid+"/apps/kass/domains/buy", values)
	if status != 303 || loc != domainPurchaseURL(f.acct.Sqid, p.App, p.ID) {
		t.Fatalf("active purchase resume: %d %s", status, loc)
	}
}

func ageSetupPurchase(t *testing.T, f *purchaseFixture, id string, age time.Duration) {
	t.Helper()
	var raw string
	if err := f.st.db.QueryRow(`SELECT details FROM domain_purchases WHERE id=?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var details map[string]any
	if err := json.Unmarshal([]byte(raw), &details); err != nil {
		t.Fatal(err)
	}
	details["SetupStartedAt"] = time.Now().Add(-age).UTC()
	data, err := json.Marshal(details)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.st.db.Exec(`UPDATE domain_purchases SET details=? WHERE id=?`, string(data), id); err != nil {
		t.Fatal(err)
	}
}

func TestSetupDeadlineAlertAndFailure(t *testing.T) {
	for _, stage := range []string{"create", "records", "zone_ready"} {
		t.Run(stage, func(t *testing.T) {
			f := newPurchaseFixture(t)
			p := f.start(t)
			f.authorise(t, p)
			if stage == "zone_ready" {
				f.until(t, p.ID, PurchaseZoneReady)
			}
			alerts := 0
			pageDomainPurchase = func(context.Context, string, string, string) error { alerts++; return nil }
			fail := func() {
				if stage == "create" {
					f.zone.CreateErr = errors.New("quota")
				} else if stage == "records" {
					f.zone.SetErr = errors.New("records")
				} else {
					f.fake.Err = billing.ErrNoResponse
				}
			}
			for _, age := range []time.Duration{29 * time.Minute, 30 * time.Minute, 31 * time.Minute, 24 * time.Hour} {
				ageSetupPurchase(t, f, p.ID, age)
				f.fake.Err = nil
				if age < 24*time.Hour {
					fail()
				}
				_ = f.srv.advancePurchase(context.Background(), p.ID)
				want := 1
				if age < 30*time.Minute {
					want = 0
				}
				if alerts != want {
					t.Errorf("at %v alerts=%d want=%d", age, alerts, want)
				}
			}
			f.fake.Err = nil
			_ = f.srv.advancePurchase(context.Background(), p.ID)
			p = f.read(t, p.ID)
			if p.State != PurchaseFailed || p.Reason != "setup_timeout" || f.sent(billing.PreparedCancelPayment) != 1 || len(f.zone.Zones) != 0 || purchaseCalls(f.reg.Calls, "register:") != 0 {
				t.Fatalf("timeout: state=%s reason=%s cancels=%d zones=%d registrar=%v", p.State, p.Reason, f.sent(billing.PreparedCancelPayment), len(f.zone.Zones), f.reg.Calls)
			}
		})
	}
}

func TestRegisterRequiresLivePaymentHold(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprint(retry), func(t *testing.T) {
			f := newPurchaseFixture(t)
			var p *DomainPurchase
			if retry {
				p = unresolvedPurchase(t, f)
				ageRegisteringPurchase(t, f, p.ID, 11*time.Minute)
			} else {
				p = f.start(t)
				f.authorise(t, p)
				p = f.until(t, p.ID, PurchaseZoneReady)
			}
			prep, err := f.fake.PrepareCancelPayment(p.PaymentIntent, "external-cancel")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.fake.Send(context.Background(), prep); err != nil {
				t.Fatal(err)
			}
			calls := purchaseCalls(f.reg.Calls, "register:")
			if err = f.srv.advancePurchase(context.Background(), p.ID); err != nil {
				t.Fatal(err)
			}
			p = f.read(t, p.ID)
			if p.State != PurchaseFailed || p.Reason != "payment_hold_lost" || purchaseCalls(f.reg.Calls, "register:") != calls || f.sent(billing.PreparedCancelPayment) != 1 || len(f.zone.Zones) != 0 {
				t.Fatalf("lost hold: %s %s calls=%v", p.State, p.Reason, f.reg.Calls)
			}
		})
	}
}

type lookupFailureRegistrar struct{ registrar.Registrar }

func (r lookupFailureRegistrar) Lookup(context.Context, string) (registrar.Registered, bool, error) {
	return registrar.Registered{}, false, registrar.ErrIndeterminate
}
func TestRegisteringDeadlineLookupFoundRegisters(t *testing.T) {
	f := newPurchaseFixture(t)
	p := unresolvedPurchase(t, f)
	ageRegisteringPurchase(t, f, p.ID, 24*time.Hour)
	f.reg.Domains[p.Domain] = registrar.Registered{Domain: p.Domain, RegistrarID: "ours", Expires: time.Now().AddDate(1, 0, 0)}
	p = f.advance(t, p.ID)
	if p.State != PurchaseRegistered || f.sent(billing.PreparedCancelPayment) != 0 || len(f.zone.Zones) != 1 || purchaseCalls(f.reg.Calls, "register:") != 1 {
		t.Fatalf("found at deadline: %s", p.State)
	}
	f.until(t, p.ID, PurchaseDone)
	if f.sent(billing.PreparedCapture) != 1 {
		t.Fatal("did not capture found registration")
	}
}
func TestRegisteringDeadlineLookupErrorStaysLive(t *testing.T) {
	f := newPurchaseFixture(t)
	p := unresolvedPurchase(t, f)
	ageRegisteringPurchase(t, f, p.ID, 24*time.Hour)
	f.srv.cfg.Registrar = lookupFailureRegistrar{f.reg}
	for i := 0; i < 2; i++ {
		if err := f.srv.advancePurchase(context.Background(), p.ID); !errors.Is(err, registrar.ErrIndeterminate) {
			t.Fatalf("lookup error: %v", err)
		}
		p = f.read(t, p.ID)
		if p.State != PurchaseRegistering || f.sent(billing.PreparedCancelPayment) != 0 || f.sent(billing.PreparedCapture) != 0 || len(f.zone.Zones) != 1 || purchaseCalls(f.reg.Calls, "register:") != 1 {
			t.Fatalf("uncertain deadline: %s", p.State)
		}
	}
}

func TestPurchaseRefusalAlertsRateLimited(t *testing.T) {
	for _, cause := range []string{"cost", "balance"} {
		t.Run(cause, func(t *testing.T) {
			f := newPurchaseFixture(t)
			f.srv.cfg.DomainCatalog.TLDs["net"] = f.srv.cfg.DomainCatalog.TLDs["com"]
			for _, name := range []string{"shop.com", "other.com", "shop.net"} {
				a := f.reg.Available["shop.com"]
				if cause == "cost" {
					a.Cost.Minor = 1001
				}
				f.reg.Available[name] = a
			}
			if cause == "balance" {
				f.reg.BalanceMoney.Minor = 0
			}
			alerts := 0
			pageDomainPurchase = func(context.Context, string, string, string) error { alerts++; return nil }
			for _, name := range []string{"shop.com", "other.com", "shop.net", "shop.com"} {
				_, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", name, purchaseContact(), "buyer")
				if ref == nil || ref.Status != 503 {
					t.Fatalf("refusal: %+v", ref)
				}
			}
			want := 1
			if cause == "cost" {
				want = 2
			}
			if alerts != want {
				t.Fatalf("alerts=%d want=%d", alerts, want)
			}
		})
	}
}

func TestPurchaseAlertHourlyBoundaryAndConcurrency(t *testing.T) {
	now := time.Now()
	l := purchaseAlertLimiter{now: func() time.Time { return now }}
	var count atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.allow("balance") {
				count.Add(1)
			}
		}()
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatalf("concurrent alerts=%d", count.Load())
	}
	now = now.Add(time.Hour - time.Nanosecond)
	if l.allow("balance") {
		t.Fatal("early hourly refill")
	}
	now = now.Add(time.Nanosecond)
	if !l.allow("balance") || l.allow("balance") {
		t.Fatal("hourly boundary")
	}
	if !l.allow("cost:com") || !l.allow("cost:net") || l.allow("cost:com") {
		t.Fatal("cost keys not per TLD")
	}
}

func TestSetupClockAndAlertSurviveRestartAndTransition(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	p = f.read(t, p.ID)
	if p.SetupStartedAt.IsZero() {
		t.Fatal("authorisation did not persist setup clock")
	}
	ageSetupPurchase(t, f, p.ID, 30*time.Minute)
	started := f.read(t, p.ID).SetupStartedAt
	alerts := 0
	pageDomainPurchase = func(context.Context, string, string, string) error { alerts++; return nil }
	f.until(t, p.ID, PurchaseZoneReady)
	srv, err := NewServer(f.srv.cfg, f.st)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = srv
	f.srv.billing.ready.Store(true)
	f.until(t, p.ID, PurchaseRegistered)
	p = f.read(t, p.ID)
	if alerts != 1 || !p.SetupStartedAt.Equal(started) || !p.SetupAlerted {
		t.Fatalf("clock or alert reset: alerts=%d details=%+v", alerts, p.purchaseDetails)
	}
}

func TestSetupTimeoutRetriesCleanupWithoutRegister(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseZoneReady)
	ageSetupPurchase(t, f, p.ID, 24*time.Hour)
	f.fake.FailBeforeDelivery = 1
	if err := f.srv.advancePurchase(context.Background(), p.ID); !errors.Is(err, billing.ErrNoResponse) {
		t.Fatalf("cancel failure: %v", err)
	}
	p = f.read(t, p.ID)
	if p.State != PurchaseZoneReady || p.Reason != "setup_timeout" {
		t.Fatalf("cleanup not checkpointed: %s %s", p.State, p.Reason)
	}
	f.until(t, p.ID, PurchaseFailed)
	if len(f.zone.Zones) != 0 || purchaseCalls(f.reg.Calls, "register:") != 0 || f.sent(billing.PreparedCapture) != 0 {
		t.Fatal("cleanup retried registration or leaked zone")
	}
}

func TestOwnLivePurchaseCheckReturnsStoredQuote(t *testing.T) {
	for _, state := range []PurchaseState{PurchaseAwaitingPayment, PurchaseRegistered} {
		t.Run(string(state), func(t *testing.T) {
			f := newPurchaseFixture(t)
			p := f.start(t)
			if state != PurchaseAwaitingPayment {
				f.authorise(t, p)
				f.until(t, p.ID, state)
			}
			// A catalog change or a now-registered name must not block resuming its checkout.
			delete(f.srv.cfg.DomainCatalog.TLDs, "com")
			calls := len(f.reg.Calls)
			status, body := buyRequest(t, f, "POST", buyAPIPath(f)+"/check", buyToken(t, f), `{"name":"SHOP.COM."}`)
			var quote struct {
				Domain, Currency string
				Price            int64
				Available        bool
			}
			if err := json.Unmarshal([]byte(body), &quote); err != nil {
				t.Fatal(err)
			}
			if status != 200 || quote.Domain != p.Domain || quote.Currency != p.Currency || quote.Price != p.Amount || !quote.Available || len(f.reg.Calls) != calls {
				t.Fatalf("own check: %d %s", status, body)
			}
		})
	}
}

type partialCreateZoneHost struct {
	zonehost.Host
	calls int
}

func (h *partialCreateZoneHost) CreateZone(ctx context.Context, domain, key string) (zonehost.Zone, error) {
	h.calls++
	z, err := h.Host.CreateZone(ctx, domain, key)
	if err != nil {
		return z, err
	}
	if h.calls == 1 {
		return z, errors.New("branding failed after create")
	}
	return z, nil
}
func TestSetupRetainsZoneFromPartialCreate(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run(fmt.Sprint(timeout), func(t *testing.T) {
			f := newPurchaseFixture(t)
			p := f.start(t)
			f.authorise(t, p)
			h := &partialCreateZoneHost{Host: f.zone}
			f.srv.cfg.ZoneHost = h
			if err := f.srv.advancePurchase(context.Background(), p.ID); err == nil {
				t.Fatal("partial create should fail")
			}
			p = f.read(t, p.ID)
			if p.ZoneID == "" || p.State != PurchaseAuthorised {
				t.Fatalf("lost partial zone: %+v", p)
			}
			if timeout {
				ageSetupPurchase(t, f, p.ID, 24*time.Hour)
				f.until(t, p.ID, PurchaseFailed)
				if len(f.zone.Zones) != 0 || h.calls != 1 {
					t.Fatal("timeout leaked or recreated zone")
				}
			} else {
				f.until(t, p.ID, PurchaseZoneReady)
				if h.calls != 2 {
					t.Fatal("branding was not retried")
				}
			}
		})
	}
}
