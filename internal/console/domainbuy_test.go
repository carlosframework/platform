package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billing/billingtest"
	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/registrar/registrartest"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/zonehost"
	"github.com/carlosframework/platform/internal/zonehost/zonehosttest"
)

type purchaseFixture struct {
	*billingFixture
	reg  *registrartest.Fake
	zone *zonehosttest.Fake
}

func newPurchaseFixture(t *testing.T) *purchaseFixture {
	t.Helper()
	previousPage := pageDomainPurchase
	pageDomainPurchase = func(context.Context, string, string, string) error { return nil }
	t.Cleanup(func() { pageDomainPurchase = previousPage })
	reg := registrartest.New()
	reg.BalanceMoney = registrar.Money{Currency: "usd", Minor: 100000}
	reg.Available["shop.com"] = registrar.Availability{Available: true, Cost: registrar.Money{Currency: "usd", Minor: 900}}
	zone := zonehosttest.New("ns1.carloku.test", "ns2.carloku.test", "ns3.carloku.test", "ns4.carloku.test")
	bf := newBillingFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(c *Config) {
		c.Registrar, c.ZoneHost = reg, zone
		c.EdgeIPs = []string{"192.0.2.10"}
		c.DomainCatalog = &domainreg.Catalog{Version: "test", DailyCap: 3, TLDs: map[string]domainreg.TLD{"com": {Register: map[string]int64{"usd": 1500}, MaxCost: registrar.Money{Currency: "usd", Minor: 1000}}}}
	}})
	bf.put(bf.personalSub("sub_1", "active", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := bf.st.CreateAppIn(bf.acct.ID, "kass", "buyer@example.test", time.Now()); err != nil {
		t.Fatal(err)
	}
	bf.srv.cfg.Registry = attachRegistry(t, registry.Route{Host: "app.example.test", Account: bf.acct.Sqid, App: "kass", Kind: "static", Status: "ready", Channel: "canary/live"})
	bf.srv.billing.ready.Store(true)
	bf.srv.consoleMail = &fakeConsoleMail{ready: true}
	bf.srv.sendFederated = nil
	return &purchaseFixture{bf, reg, zone}
}

func purchaseContact() registrar.Contact {
	return registrar.Contact{FirstName: "Jane", LastName: "Buyer", Email: "buyer@example.test", PhoneCountryCode: "353", Phone: "871234567", Street: "Main Street", City: "Dublin", PostalCode: "D01 A123", Country: "IE"}
}
func (f *purchaseFixture) start(t *testing.T) *DomainPurchase {
	t.Helper()
	p, url, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer@example.test")
	if ref != nil || p == nil || url == "" {
		t.Fatalf("start: %+v %q %+v", p, url, ref)
	}
	return p
}
func (f *purchaseFixture) read(t *testing.T, id string) *DomainPurchase {
	t.Helper()
	p, err := f.st.DomainPurchase(id)
	if err != nil || p == nil {
		t.Fatalf("read: %+v %v", p, err)
	}
	return p
}
func (f *purchaseFixture) advance(t *testing.T, id string) *DomainPurchase {
	t.Helper()
	if err := f.srv.advancePurchase(context.Background(), id); err != nil {
		p := f.read(t, id)
		expected := (errors.Is(err, registrar.ErrIndeterminate) || errors.Is(err, registrar.ErrRefused) || errors.Is(err, registrar.ErrUnavailable)) && (p.State == PurchaseRegistering || p.State == PurchaseFailed)
		if !expected {
			t.Fatal(err)
		}
	}
	return f.read(t, id)
}
func (f *purchaseFixture) until(t *testing.T, id string, state PurchaseState) *DomainPurchase {
	t.Helper()
	for i := 0; i < 12; i++ {
		p := f.read(t, id)
		if p.State == state {
			return p
		}
		f.advance(t, id)
	}
	t.Fatalf("did not reach %s: %+v", state, f.read(t, id))
	return nil
}
func (f *purchaseFixture) authorise(t *testing.T, p *DomainPurchase) {
	t.Helper()
	if _, err := f.fake.CompletePaymentCheckout(p.CheckoutSession); err != nil {
		t.Fatal(err)
	}
	f.until(t, p.ID, PurchaseAuthorised)
}
func purchaseCalls(calls []string, prefix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}
func (f *purchaseFixture) sent(kind string) int {
	n := 0
	for _, p := range f.fake.Sent {
		if p.Kind == kind {
			n++
		}
	}
	return n
}

func TestPurchaseHappyPathAttachesApexAndWWW(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseDone)
	r := f.reg.Domains[p.Domain]
	if !reflect.DeepEqual(r.Nameservers, f.zone.Nameservers()) || purchaseCalls(f.reg.Calls, "register:") != 1 || f.sent(billing.PreparedCapture) != 1 {
		t.Fatalf("register/capture: %+v %v %v", r, f.reg.Calls, f.fake.Sent)
	}
	for _, host := range []string{p.Domain, "www." + p.Domain} {
		c, err := domains.GetClaim(context.Background(), f.rel, host)
		if err != nil || c.App != "kass" || c.Account != f.acct.Sqid || c.CreatedBy != "buyer@example.test" {
			t.Fatalf("claim: %+v %v", c, err)
		}
	}
	var renew bool
	if err := f.st.db.QueryRow(`SELECT auto_renew FROM domain_registrations WHERE domain=?`, p.Domain).Scan(&renew); err != nil || !renew {
		t.Fatalf("registration: %v %v", renew, err)
	}
}
func TestPurchaseCheckoutExpiredLeavesNothing(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	if err := f.st.AdvanceDomainPurchase(p.ID, p.State, p.State, func(p *DomainPurchase) { p.CheckoutExpires = time.Now().Add(-time.Minute) }); err != nil {
		t.Fatal(err)
	}
	f.until(t, p.ID, PurchaseExpired)
	if len(f.zone.Zones) != 0 || len(f.reg.Domains) != 0 || f.sent(billing.PreparedCapture) != 0 {
		t.Fatal("expired purchase made resources")
	}
}
func TestPurchaseNameTakenAfterPaymentCancelsAndCleansUp(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	f.reg.RegisterErr = registrar.ErrUnavailable
	p = f.until(t, p.ID, PurchaseFailed)
	if p.Reason != "taken" || len(f.zone.Zones) != 0 || f.sent(billing.PreparedCancelPayment) != 1 {
		t.Fatalf("cleanup: %+v %v", p, f.fake.Sent)
	}
}
func TestPurchaseIndeterminateRegisterNeverCancels(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	f.reg.RegisterErr = registrar.ErrIndeterminate
	f.until(t, p.ID, PurchaseRegistering)
	f.advance(t, p.ID)
	if f.sent(billing.PreparedCancelPayment) != 0 || purchaseCalls(f.reg.Calls, "register:") != 1 {
		t.Fatal("unknown outcome cancelled or retried early")
	}
	f.reg.Domains[p.Domain] = registrar.Registered{Domain: p.Domain, RegistrarID: "ours", Expires: time.Now().AddDate(1, 0, 0)}
	ageRegisteringPurchase(t, f, p.ID, 11*time.Minute)
	f.until(t, p.ID, PurchaseRegistered)
}
func TestPurchaseResumesAfterRestartWithoutDoubleRegister(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	f.reg.RegisterErr = registrar.ErrIndeterminate
	f.until(t, p.ID, PurchaseRegistering)
	f.reg.Domains[p.Domain] = registrar.Registered{Domain: p.Domain, RegistrarID: "ours", Expires: time.Now().AddDate(1, 0, 0)}
	ageRegisteringPurchase(t, f, p.ID, 11*time.Minute)
	srv, err := NewServer(f.srv.cfg, f.st)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = srv
	f.srv.billing.ready.Store(true)
	f.until(t, p.ID, PurchaseDone)
	if purchaseCalls(f.reg.Calls, "register:") != 1 || f.sent(billing.PreparedCapture) != 1 {
		t.Fatal("restart duplicated money flow")
	}
}
func TestPurchaseCaptureFailsMarksUnpaidKeepsDomain(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	p = f.until(t, p.ID, PurchaseRegistered)
	cancel, err := f.fake.PrepareCancelPayment(p.PaymentIntent, "external-cancel")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.fake.Send(context.Background(), cancel); err != nil {
		t.Fatal(err)
	}
	f.until(t, p.ID, PurchaseUnpaid)
	if len(f.reg.Domains) != 1 || len(f.zone.Zones) != 1 {
		t.Fatal("lost customer's domain")
	}
	var renew bool
	if err := f.st.db.QueryRow(`SELECT auto_renew FROM domain_registrations WHERE domain=?`, p.Domain).Scan(&renew); err != nil || renew {
		t.Fatalf("unpaid renew: %v %v", renew, err)
	}
}
func TestStartRefusesClaimHeldElsewhereBeforePayment(t *testing.T) {
	for _, host := range []string{"shop.com", "www.shop.com"} {
		t.Run(host, func(t *testing.T) {
			f := newPurchaseFixture(t)
			if _, _, err := domains.AttachClaim(context.Background(), f.rel, domains.Claim{Schema: 1, Host: host, Account: "foreign", App: "other", CreatedBy: "other"}); err != nil {
				t.Fatal(err)
			}
			_, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer")
			want := claimRefusal(host, domains.ErrHostUnavailable)
			if ref == nil || *ref != *want || f.sent(billing.PreparedPaymentCheckout) != 0 {
				t.Fatalf("refusal: %+v", ref)
			}
		})
	}
}
func TestStartRefusesFreePlan(t *testing.T) {
	f := newPurchaseFixture(t)
	if _, err := f.st.SetAccountPlan(f.acct.ID, "free", nil, 0, PlanSourceOperator, nil, "test", "operator", time.Now()); err != nil {
		t.Fatal(err)
	}
	_, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer")
	if ref == nil || f.sent(billing.PreparedPaymentCheckout) != 0 {
		t.Fatal("free plan bought domain")
	}
}
func TestStartRefusesOverDailyCap(t *testing.T) {
	f := newPurchaseFixture(t)
	f.srv.cfg.DomainCatalog.DailyCap = 1
	if err := f.st.CreateDomainPurchase(DomainPurchase{AccountID: f.acct.ID, Domain: "earlier.com", App: "kass", State: PurchaseExpired}); err != nil {
		t.Fatal(err)
	}
	_, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer")
	if ref == nil || f.sent(billing.PreparedPaymentCheckout) != 0 {
		t.Fatal("cap bypassed")
	}
}
func TestStartRefusesLowRegistrarBalance(t *testing.T) {
	f := newPurchaseFixture(t)
	alerts := 0
	pageDomainPurchase = func(context.Context, string, string, string) error { alerts++; return nil }
	f.reg.BalanceMoney.Minor = 1
	_, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer")
	if ref == nil || ref.Msg != "buying domains is unavailable right now" || f.sent(billing.PreparedPaymentCheckout) != 0 || alerts != 1 {
		t.Fatalf("balance refusal: %+v", ref)
	}
}

type purchaseApex []zonehost.ApexTarget

func (a purchaseApex) ApexTargets(context.Context) ([]zonehost.ApexTarget, error) { return a, nil }
func TestApexFromSteeringSource(t *testing.T) {
	f := newPurchaseFixture(t)
	want := purchaseApex{{IP: "192.0.2.2", Region: "eu-west-1", SetID: "ie", HealthCheckID: "hc-ie"}, {IP: "192.0.2.3", Region: "us-east-1", SetID: "us", HealthCheckID: "hc-us"}}
	f.srv.cfg.DomainApex = want
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseZoneReady)
	if !reflect.DeepEqual(f.zone.Managed[p.Domain].Apex, []zonehost.ApexTarget(want)) {
		t.Fatalf("apex: %+v", f.zone.Managed)
	}
}
func TestApexStaticWithoutSteering(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseZoneReady)
	if !reflect.DeepEqual(f.zone.Managed[p.Domain].Apex, []zonehost.ApexTarget{{IP: "192.0.2.10"}}) {
		t.Fatalf("apex: %+v", f.zone.Managed)
	}
}

type retryTakenRegistrar struct {
	*registrartest.Fake
	retries int
}

func (r *retryTakenRegistrar) Register(ctx context.Context, req registrar.Registration) (registrar.Registered, error) {
	r.retries++
	if r.retries == 1 {
		return r.Fake.Register(ctx, req)
	}
	r.Domains[req.Domain] = registrar.Registered{Domain: req.Domain, RegistrarID: "ours", Expires: time.Now().AddDate(1, 0, 0)}
	return registrar.Registered{}, registrar.ErrUnavailable
}
func TestPurchaseRetryAfterIndeterminateTakenMeansOurs(t *testing.T) {
	f := newPurchaseFixture(t)
	r := &retryTakenRegistrar{Fake: f.reg}
	f.srv.cfg.Registrar = r
	p := f.start(t)
	f.authorise(t, p)
	f.reg.RegisterErr = registrar.ErrIndeterminate
	f.until(t, p.ID, PurchaseRegistering)
	f.advance(t, p.ID)
	ageRegisteringPurchase(t, f, p.ID, 11*time.Minute)
	f.until(t, p.ID, PurchaseDone)
	if r.retries != 2 || f.sent(billing.PreparedCancelPayment) != 0 || f.sent(billing.PreparedCapture) != 1 {
		t.Fatalf("retry: %d %+v", r.retries, f.fake.Sent)
	}
}
func TestPurchaseCaptureRefusedAfterWindowRereadsSuccess(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	p = f.until(t, p.ID, PurchaseRegistered)
	prepared, err := f.fake.PrepareCapture(p.PaymentIntent, p.ID+":capture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.fake.Send(context.Background(), prepared); err != nil {
		t.Fatal(err)
	}
	f.fake.AdvanceProvider(25 * time.Hour)
	f.until(t, p.ID, PurchaseDone)
	info, err := f.fake.PaymentCheckout(context.Background(), p.CheckoutSession)
	if err != nil || info.IntentStatus != "succeeded" || f.sent(billing.PreparedCancelPayment) != 0 || f.sent(billing.PreparedCapture) != 2 {
		t.Fatalf("payment: %+v %v", info, err)
	}
}
func TestPurchaseEngineConcurrentAdvance(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseZoneReady)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f.srv.advancePurchase(context.Background(), p.ID); err != nil && !errors.Is(err, ErrPurchaseStateMoved) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	f.until(t, p.ID, PurchaseDone)
	if purchaseCalls(f.reg.Calls, "register:") != 1 {
		t.Fatalf("concurrent registration: %v", f.reg.Calls)
	}
}

func setupClaimPurchase(t *testing.T, cx *claimCase) {
	t.Helper()
	enableBilling(t, cx.srv)
	cx.srv.billing.ready.Store(true)
	cx.srv.cfg.Registrar = registrartest.New()
	cx.srv.cfg.ZoneHost = zonehosttest.New("ns1.carloku.test")
	cx.srv.cfg.DomainCatalog = &domainreg.Catalog{DailyCap: 3}
	appID := cx.appIDs[claimAppRef{Account: "bab", App: "kass"}]
	scope := []claimSQLScope{{AccountID: OpsAccountID, App: "kass", AppID: appID, Mode: claimModeEffect}}
	err := cx.st.withClaimSQL(gateCtx(t), scope, allowAllClaimSQL, func(st *Store) error {
		return st.CreateDomainPurchase(DomainPurchase{ID: "dp_claim_purchase", AccountID: OpsAccountID, App: "kass", Domain: "shop.com", State: PurchaseAwaitingPayment, CheckoutExpires: time.Now().Add(-time.Minute)})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPurchaseCheckoutLostResponseReplaysStoredRequest(t *testing.T) {
	f := newPurchaseFixture(t)
	f.fake.LoseNextResponse = true
	p, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer@example.test")
	if p == nil || ref == nil {
		t.Fatalf("lost checkout response: %+v %+v", p, ref)
	}
	if p.CheckoutSession != "" {
		t.Fatal("unexpected session response")
	}
	p = f.advance(t, p.ID)
	if p.CheckoutSession == "" || f.sent(billing.PreparedPaymentCheckout) != 2 {
		t.Fatal("checkout did not recover")
	}
	sent := f.fake.Sent
	if !reflect.DeepEqual(sent[0], sent[1]) {
		t.Fatal("checkout replay changed request")
	}
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseDone)
}

func TestPurchaseCheckoutUnknownPastExpiryStaysLive(t *testing.T) {
	f := newPurchaseFixture(t)
	f.fake.LoseNextResponse = true
	p, _, _ := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer@example.test")
	if p == nil {
		t.Fatal("missing pending purchase")
	}
	if err := f.st.AdvanceDomainPurchase(p.ID, p.State, p.State, func(p *DomainPurchase) { p.CheckoutExpires = time.Now().Add(-time.Minute) }); err != nil {
		t.Fatal(err)
	}
	err := f.srv.advancePurchase(context.Background(), p.ID)
	if !errors.Is(err, billing.ErrIndeterminate) || f.read(t, p.ID).State != PurchaseAwaitingPayment || f.sent(billing.PreparedCancelPayment) != 0 {
		t.Fatalf("unknown checkout: %v", err)
	}
}

func TestPurchaseCaptureAmbiguousNeverMarksUnpaid(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	p = f.until(t, p.ID, PurchaseRegistered)
	f.fake.FailBeforeDelivery = 1
	err := f.srv.advancePurchase(context.Background(), p.ID)
	if !errors.Is(err, billing.ErrNoResponse) || f.read(t, p.ID).State != PurchaseRegistered {
		t.Fatalf("capture uncertainty: %v", err)
	}
	f.until(t, p.ID, PurchaseDone)
}

func TestPurchaseProofTXTForBothHosts(t *testing.T) {
	f := newPurchaseFixture(t)
	f.srv.cfg.DomainProof = true
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseZoneReady)
	got := f.zone.Managed[p.Domain]
	if !got.WWW || len(got.TXT) != 2 {
		t.Fatalf("managed records: %+v", got)
	}
	for i, host := range []string{p.Domain, "www." + p.Domain} {
		want := f.srv.domainChallenge(host, f.acct.Sqid)
		if got.TXT[i].Name != want.Name || got.TXT[i].Value != want.Value {
			t.Fatalf("proof: %+v", got.TXT)
		}
	}
}

func TestPurchaseWebhookNudgesOnlyStoredSession(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	select {
	case <-f.srv.purchaseWake:
	default:
	}
	if status := billingDeliver(t, f.consoleFixture, "checkout", p.CheckoutSession, false); status != 204 {
		t.Fatalf("webhook: %d", status)
	}
	select {
	case <-f.srv.purchaseWake:
	default:
		t.Fatal("purchase webhook did not nudge")
	}
	if p := f.read(t, p.ID); p.State != PurchaseAwaitingPayment {
		t.Fatal("webhook advanced without a payment read")
	}
	for i := 0; i < 1000; i++ {
		f.srv.nudgePurchase(p.ID)
	}
}

func TestPurchaseSameStateCASRejectsStaleRetry(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	f.reg.RegisterErr = registrar.ErrIndeterminate
	p = f.until(t, p.ID, PurchaseRegistering)
	stale := *p
	if err := f.srv.movePurchase(context.Background(), p, PurchaseRegistering, func(p *DomainPurchase) { p.Attempts++ }); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.movePurchase(context.Background(), &stale, PurchaseRegistering, func(p *DomainPurchase) { p.Attempts++ }); !errors.Is(err, ErrPurchaseStateMoved) {
		t.Fatalf("stale retry won: %v", err)
	}
}

func TestPurchaseClaimGateBlocksZoneEffects(t *testing.T) {
	cx := newClaimCase(t)
	setupClaimPurchase(t, cx)
	p, err := cx.st.DomainPurchase("dp_claim_purchase")
	if err != nil {
		t.Fatal(err)
	}
	if err := cx.srv.movePurchase(context.Background(), p, PurchaseAuthorised, nil); err != nil {
		t.Fatal(err)
	}
	zone := cx.srv.cfg.ZoneHost.(*zonehosttest.Fake)
	restore := cx.foreign(t, claimAppRef{Account: "bab", App: "kass"})
	defer restore()
	if err := cx.srv.advancePurchase(context.Background(), p.ID); err == nil {
		t.Fatal("foreign operation allowed purchase")
	}
	if len(zone.Calls) != 0 {
		t.Fatalf("foreign operation reached zone host: %v", zone.Calls)
	}
}

func TestPurchaseClaimWorkerWritesThroughPermit(t *testing.T) {
	cx := newClaimCase(t)
	setupClaimPurchase(t, cx)
	if err := cx.srv.domainPurchasePass(context.Background()); err != nil {
		t.Fatal(err)
	}
	p, err := cx.st.DomainPurchase("dp_claim_purchase")
	if err != nil || p.State != PurchaseExpired {
		t.Fatalf("pass: %+v %v", p, err)
	}
}

func TestPurchaseExistingFlowContinuesWithBuyDoorDisabled(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	f.srv.cfg.DomainCatalog = nil
	if f.srv.domainBuyReady() {
		t.Fatal("buy door is still ready")
	}
	f.until(t, p.ID, PurchaseDone)
}

func TestMigrateDomainPurchaseRetryDetails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "purchase.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p := DomainPurchase{ID: "dp_upgrade", AccountID: 1, Domain: "shop.com", App: "shop", State: PurchaseAwaitingPayment}
	if err := st.CreateDomainPurchase(p); err != nil {
		t.Fatal(err)
	}
	for _, col := range []string{"details", "revision"} {
		if _, err := st.db.Exec("ALTER TABLE domain_purchases DROP COLUMN " + col); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	row, err := st.DomainPurchase(p.ID)
	if err != nil || row == nil || row.State != p.State || row.Revision != 0 || row.Principal != "" {
		t.Fatalf("upgrade: %+v %v", row, err)
	}
	if err := st.AdvanceDomainPurchase(p.ID, p.State, p.State, func(p *DomainPurchase) {
		p.Principal = "buyer@example.test"
		p.OwnerHandle = "contact-1"
		p.Contact = purchaseContact()
	}); err != nil {
		t.Fatal(err)
	}
	row, err = st.DomainPurchase(p.ID)
	if err != nil || row.Revision != 1 || row.Principal != "buyer@example.test" || row.OwnerHandle != "contact-1" || row.Contact != purchaseContact() {
		t.Fatalf("details: %+v %v", row, err)
	}
}

func TestPurchaseUnpaidNotifiesOwnersAndOperator(t *testing.T) {
	f := newPurchaseFixture(t)
	previousCopy, previousPage := domainPurchaseCopy, pageDomainPurchase
	t.Cleanup(func() { domainPurchaseCopy = previousCopy; pageDomainPurchase = previousPage })
	domainPurchaseCopy.OperatorSubject = "purchase"
	domainPurchaseCopy.OperatorBody = "%s %s %s %s"
	var alerts []string
	pageDomainPurchase = func(ctx context.Context, level, subject, body string) error {
		alerts = append(alerts, body)
		return nil
	}
	mail := &fakeConsoleMail{ready: true}
	f.srv.consoleMail = mail
	f.srv.sendFederated = nil
	p := f.start(t)
	f.authorise(t, p)
	p = f.until(t, p.ID, PurchaseRegistered)
	cancel, err := f.fake.PrepareCancelPayment(p.PaymentIntent, "external-cancel")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.fake.Send(context.Background(), cancel); err != nil {
		t.Fatal(err)
	}
	f.until(t, p.ID, PurchaseUnpaid)
	if len(alerts) != 1 || !strings.Contains(alerts[0], p.ID) || !strings.Contains(alerts[0], "unpaid") {
		t.Fatalf("alerts: %v", alerts)
	}
	if len(mail.sentCopy()) != 1 {
		t.Fatalf("owner emails: %v", mail.sentCopy())
	}
	want := "Your domain is registered, but the payment did not go through. We will contact you about paying for it."
	if got := strings.SplitN(mail.sentCopy()[0], "|", 2)[1]; got != want {
		t.Fatalf("owner email body = %q, want %q", got, want)
	}
}

func TestPurchaseRetryRefusalDoesNotDisproveEarlierRegistration(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	f.reg.RegisterErr = registrar.ErrIndeterminate
	f.until(t, p.ID, PurchaseRegistering)
	ageRegisteringPurchase(t, f, p.ID, 11*time.Minute)
	f.reg.RegisterErr = registrar.ErrRefused
	p = f.advance(t, p.ID)
	if p.State != PurchaseRegistering || p.Attempts != 2 || f.sent(billing.PreparedCancelPayment) != 0 {
		t.Fatalf("retry refused: %+v", p)
	}
}

func TestPurchaseAttachRefusalAlertsAfterTen(t *testing.T) {
	f := newPurchaseFixture(t)
	previousCopy, previousPage := domainPurchaseCopy, pageDomainPurchase
	t.Cleanup(func() { domainPurchaseCopy = previousCopy; pageDomainPurchase = previousPage })
	domainPurchaseCopy.OperatorSubject = "purchase"
	domainPurchaseCopy.OperatorBody = "%s %s %s %s"
	calls := 0
	pageDomainPurchase = func(context.Context, string, string, string) error { calls++; return nil }
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseCaptured)
	f.srv.cfg.Registry = ""
	for i := 0; i < 9; i++ {
		f.advance(t, p.ID)
	}
	if calls != 0 {
		t.Fatal("alerted before ten refusals")
	}
	p = f.advance(t, p.ID)
	if calls != 1 || p.State != PurchaseCaptured || p.Reason == "" || p.Attempts != 10 {
		t.Fatalf("attach refusal: %+v alerts=%d", p, calls)
	}
	if f.sent(billing.PreparedCancelPayment) != 0 {
		t.Fatal("cancelled captured payment")
	}
}

func TestPurchaseHappyPathWithClaimSQLGate(t *testing.T) {
	cx := newClaimCase(t)
	cx.claimedRoute(t)
	cx.settleRegistrations(t, "bab", "titogo")
	fake := enableBilling(t, cx.srv)
	acct, err := cx.st.AccountByID(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if err := cx.st.SetBillingCustomer(acct.ID, "cus_1", time.Now()); err != nil {
		t.Fatal(err)
	}
	bf := &billingFixture{consoleFixture: cx.consoleFixture, fake: fake, acct: acct}
	bf.put(bf.personalSub("sub_1", "active", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", time.Now()); err != nil {
		t.Fatal(err)
	}
	reg := registrartest.New()
	reg.BalanceMoney = registrar.Money{Currency: "usd", Minor: 100000}
	reg.Available["shop.com"] = registrar.Availability{Available: true, Cost: registrar.Money{Currency: "usd", Minor: 900}}
	zone := zonehosttest.New("ns1.carloku.test", "ns2.carloku.test")
	cx.srv.cfg.Registrar = reg
	cx.srv.cfg.ZoneHost = zone
	cx.srv.cfg.EdgeIPs = []string{"192.0.2.10"}
	cx.srv.cfg.DomainCatalog = &domainreg.Catalog{Version: "test", DailyCap: 3, TLDs: map[string]domainreg.TLD{"com": {Register: map[string]int64{"usd": 1500}, MaxCost: registrar.Money{Currency: "usd", Minor: 1000}}}}
	cx.srv.billing.ready.Store(true)
	f := &purchaseFixture{billingFixture: bf, reg: reg, zone: zone}
	p, _, ref := startQuotedPurchase(f.srv, context.Background(), acct, "titogo", "shop.com", purchaseContact(), "buyer@example.test")
	if ref != nil || p == nil {
		t.Fatalf("start: %+v", ref)
	}
	resumed, checkout, duplicate := startQuotedPurchase(f.srv, context.Background(), acct, "titogo", "shop.com", purchaseContact(), "buyer@example.test")
	if duplicate != nil || resumed == nil || resumed.ID != p.ID || checkout == "" || f.sent(billing.PreparedPaymentCheckout) != 1 {
		t.Fatalf("resume: %+v %q %+v", resumed, checkout, duplicate)
	}
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseDone)
	for _, host := range []string{p.Domain, "www." + p.Domain} {
		claim, err := domains.GetClaim(context.Background(), cx.rel, host)
		if err != nil || claim.Account != acct.Sqid || claim.App != "titogo" {
			t.Fatalf("claim: %+v %v", claim, err)
		}
	}
}

func TestPurchaseCheckoutUsesQuoteAndPurchaseReturnPage(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	if len(f.fake.Sent) != 1 {
		t.Fatalf("checkout sends: %d", len(f.fake.Sent))
	}
	var body struct {
		Request billing.PaymentCheckoutRequest
	}
	if err := json.Unmarshal(f.fake.Sent[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	r := body.Request
	back := f.srv.cfg.Origin + domainPurchaseURL(f.acct.Sqid, "kass", p.ID)
	if r.Reference != p.ID || r.Amount != 1500 || r.Currency != "usd" || r.Customer != "cus_1" || r.SuccessURL != back || r.CancelURL != back || r.Description != p.Domain || f.fake.Sent[0].Key != p.ID || r.ExpiresAt.Sub(p.CreatedAt) != time.Hour {
		t.Fatal("checkout did not preserve the quote, expiry, purchase identity and return page")
	}
}

func TestPurchaseResumesContactSnapshotBeforeCheckout(t *testing.T) {
	f := newPurchaseFixture(t)
	handle, err := f.reg.EnsureContact(context.Background(), "", purchaseContact())
	if err != nil {
		t.Fatal(err)
	}
	p := DomainPurchase{ID: newDomainPurchaseID(), AccountID: f.acct.ID, App: "kass", Domain: "shop.com", Currency: "usd", Amount: 1500, State: PurchaseAwaitingPayment, CheckoutExpires: time.Now().Add(time.Hour), purchaseDetails: purchaseDetails{Principal: "buyer@example.test", OwnerHandle: handle, Contact: purchaseContact()}}
	if err := f.st.CreateDomainPurchase(p); err != nil {
		t.Fatal(err)
	}
	f.advance(t, p.ID)
	contact, stored, err := f.st.DomainContact(f.acct.ID)
	if err != nil || stored != handle || contact != purchaseContact() {
		t.Fatalf("contact snapshot was not saved: handle=%q error=%v", stored, err)
	}
}

// Seed retry clocks through the durable JSON so the regression also runs on
// the pre-fix schema, whose decoder ignores these new fields.
func ageRegisteringPurchase(t *testing.T, f *purchaseFixture, id string, age time.Duration) {
	t.Helper()
	var raw string
	if err := f.st.db.QueryRow(`SELECT details FROM domain_purchases WHERE id=?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var details map[string]any
	if err := json.Unmarshal([]byte(raw), &details); err != nil {
		t.Fatal(err)
	}
	details["RegisterStartedAt"] = time.Now().Add(-age).UTC()
	details["RegisterNextAt"] = time.Now().Add(-time.Second).UTC()
	data, err := json.Marshal(details)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.db.Exec(`UPDATE domain_purchases SET details=?, updated_at=? WHERE id=?`, string(data), time.Now().Add(-11*time.Minute).Unix(), id); err != nil {
		t.Fatal(err)
	}
}

func unresolvedPurchase(t *testing.T, f *purchaseFixture) *DomainPurchase {
	t.Helper()
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseZoneReady)
	f.reg.RegisterErr = registrar.ErrIndeterminate
	err := f.srv.advancePurchase(context.Background(), p.ID)
	if err != nil && !errors.Is(err, registrar.ErrIndeterminate) {
		t.Fatal(err)
	}
	return f.read(t, p.ID)
}

func TestRegisteringDeadlineCancelsAndFails(t *testing.T) {
	f := newPurchaseFixture(t)
	p := unresolvedPurchase(t, f)
	ageRegisteringPurchase(t, f, p.ID, 24*time.Hour)
	alerts := 0
	pageDomainPurchase = func(context.Context, string, string, string) error { alerts++; return nil }
	f.reg.RegisterErr = registrar.ErrRefused
	if err := f.srv.advancePurchase(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	p = f.read(t, p.ID)
	if p.State != PurchaseFailed || p.Reason != "unconfirmed" || f.sent(billing.PreparedCancelPayment) != 1 || len(f.zone.Zones) != 0 || alerts == 0 {
		t.Fatalf("deadline: state=%s reason=%s cancels=%d zones=%d alerts=%d", p.State, p.Reason, f.sent(billing.PreparedCancelPayment), len(f.zone.Zones), alerts)
	}
	if f.sent(billing.PreparedCapture) != 0 || purchaseCalls(f.reg.Calls, "register:") != 1 {
		t.Fatal("deadline retried or captured")
	}
}

func TestRegisteringAlertsOperatorAfterAnHour(t *testing.T) {
	f := newPurchaseFixture(t)
	p := unresolvedPurchase(t, f)
	alerts := 0
	pageDomainPurchase = func(context.Context, string, string, string) error { alerts++; return nil }
	if err := f.srv.advancePurchase(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	if alerts != 0 {
		t.Fatal("early alert")
	}
	ageRegisteringPurchase(t, f, p.ID, time.Hour)
	f.reg.RegisterErr = registrar.ErrIndeterminate
	err := f.srv.advancePurchase(context.Background(), p.ID)
	if err != nil && !errors.Is(err, registrar.ErrIndeterminate) {
		t.Fatal(err)
	}
	calls := len(f.reg.Calls)
	for i := 0; i < 3; i++ {
		if err := f.srv.advancePurchase(context.Background(), p.ID); err != nil {
			t.Fatal(err)
		}
	}
	if alerts != 1 || f.read(t, p.ID).State != PurchaseRegistering || f.sent(billing.PreparedCancelPayment) != 0 {
		t.Fatalf("alerts=%d state=%s", alerts, f.read(t, p.ID).State)
	}
	if len(f.reg.Calls) != calls {
		t.Fatal("registrar polled during retry backoff")
	}
}

func TestCheckoutCreateRefusedFailsAtOnce(t *testing.T) {
	f := newPurchaseFixture(t)
	f.fake.BeforeSend = func(billing.Prepared) error { return billing.ErrRefused }
	p, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer@example.test")
	if p == nil || ref == nil {
		t.Fatal("expected refused create")
	}
	p = f.read(t, p.ID)
	if p.State != PurchaseFailed || p.Reason != "payment_setup" || p.CheckoutSession != "" {
		t.Fatalf("state=%s reason=%s session=%s", p.State, p.Reason, p.CheckoutSession)
	}
	if len(f.zone.Zones) != 0 || f.sent(billing.PreparedCancelPayment) != 0 {
		t.Fatal("refused create made effects")
	}
}

func TestStepErrorsAreReturnedAndLogged(t *testing.T) {
	for _, fault := range []error{registrar.ErrIndeterminate, errors.New("registrar credentials rejected")} {
		t.Run(fault.Error(), func(t *testing.T) {
			f := newPurchaseFixture(t)
			p := f.start(t)
			f.authorise(t, p)
			f.until(t, p.ID, PurchaseZoneReady)
			f.reg.RegisterErr = fault
			if err := f.srv.advancePurchase(context.Background(), p.ID); !errors.Is(err, fault) {
				t.Errorf("step error=%v, want %v", err, fault)
			}
			ageRegisteringPurchase(t, f, p.ID, 20*time.Minute)
			f.reg.RegisterErr = fault
			var logs bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(previous)
			// A later purchase must still run after the first one reports an error.
			other := DomainPurchase{ID: "dp_after_error", AccountID: f.acct.ID, App: "kass", Domain: "other.com", State: PurchaseAwaitingPayment, CheckoutExpires: time.Now().Add(-time.Hour)}
			if err := f.st.CreateDomainPurchase(other); err != nil {
				t.Fatal(err)
			}
			err := f.srv.domainPurchasePass(context.Background())
			if !errors.Is(err, fault) || !strings.Contains(logs.String(), p.ID) || !strings.Contains(logs.String(), fault.Error()) {
				t.Errorf("pass error=%v logs=%q", err, logs.String())
			}
			if f.read(t, other.ID).State != PurchaseExpired {
				t.Fatal("pass stopped after error")
			}
		})
	}
}

func TestLostCheckoutCreateExpiresWhenNoneListed(t *testing.T) {
	f := newPurchaseFixture(t)
	f.fake.Err = billing.ErrIndeterminate
	p, _, _ := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer@example.test")
	if p == nil {
		t.Fatal("missing purchase")
	}
	f.fake.Err = nil
	if err := f.st.AdvanceDomainPurchase(p.ID, p.State, p.State, func(p *DomainPurchase) { p.CheckoutExpires = time.Now().Add(-time.Hour - time.Second) }); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.advancePurchase(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	if f.read(t, p.ID).State != PurchaseExpired {
		t.Fatal("lost checkout never expired")
	}
	if f.fake.CallsBy["CustomerCheckouts"] == 0 {
		t.Fatal("expired without checking provider sessions")
	}
	if f.sent(billing.PreparedCapture) != 0 || f.sent(billing.PreparedCancelPayment) != 0 {
		t.Fatal("expired checkout touched payment")
	}
}

func TestLostCheckoutCreateAdoptsListedSession(t *testing.T) {
	f := newPurchaseFixture(t)
	f.fake.LoseNextResponse = true
	p, _, _ := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer@example.test")
	if p == nil || p.CheckoutSession != "" {
		t.Fatal("expected lost response")
	}
	// Retrieve the response only in the test; the engine must recover by listing.
	result, err := f.fake.Send(context.Background(), *p.CheckoutPrepared)
	if err != nil {
		t.Fatal(err)
	}
	session := result.Payment.SessionID
	if _, err := f.fake.CompletePaymentCheckout(session); err != nil {
		t.Fatal(err)
	}
	if err := f.st.AdvanceDomainPurchase(p.ID, p.State, p.State, func(p *DomainPurchase) { p.CheckoutExpires = time.Now().Add(-time.Hour - time.Second) }); err != nil {
		t.Fatal(err)
	}
	sent := len(f.fake.Sent)
	if err := f.srv.advancePurchase(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	if f.read(t, p.ID).CheckoutSession != session || len(f.fake.Sent) != sent || f.fake.CallsBy["CustomerCheckouts"] == 0 {
		t.Fatal("did not adopt listed session")
	}
	f.until(t, p.ID, PurchaseDone)
}

type purchaseCountingStore struct {
	*claimCountingStore
	operations int
	before     func(context.Context) error
}

func (s *purchaseCountingStore) RunAppMutation(ctx context.Context, account, app, action string, fn func(context.Context) error) error {
	s.operations++
	return s.Store.(interface {
		RunAppMutation(context.Context, string, string, string, func(context.Context) error) error
	}).RunAppMutation(ctx, account, app, action, func(ctx context.Context) error {
		if s.before != nil {
			if err := s.before(ctx); err != nil {
				return err
			}
		}
		return fn(ctx)
	})
}

func TestPollStepsTakeNoAppOperation(t *testing.T) {
	cx := newClaimCase(t)
	setupClaimPurchase(t, cx)
	// No transition on this pass: a live, open payment session is just a poll.
	fake := cx.srv.billing.cfg.Provider
	prepared, err := fake.PreparePaymentCheckout(billing.PaymentCheckoutRequest{AccountSqid: "bab", Customer: "cus_1", Currency: "usd", Amount: 1500, Description: "shop.com", Reference: "dp_claim_purchase", SuccessURL: "https://example.test/ok", CancelURL: "https://example.test/back", ExpiresAt: time.Now().Add(time.Hour), Key: "dp_claim_purchase"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := fake.Send(context.Background(), prepared)
	if err != nil {
		t.Fatal(err)
	}
	p, err := cx.st.DomainPurchase("dp_claim_purchase")
	if err != nil {
		t.Fatal(err)
	}
	if err := cx.srv.movePurchase(context.Background(), p, p.State, func(p *DomainPurchase) {
		p.CheckoutSession = result.Payment.SessionID
		p.CheckoutExpires = time.Now().Add(time.Hour)
	}); err != nil {
		t.Fatal(err)
	}
	counter := &purchaseCountingStore{claimCountingStore: &claimCountingStore{Store: cx.srv.cfg.Releases}}
	cx.srv.cfg.Releases = counter
	billingFake := fake.(*billingtest.Fake)
	reads := billingFake.CallsBy["PaymentCheckout"]
	err = cx.srv.domainPurchasePass(context.Background())
	if billingFake.CallsBy["PaymentCheckout"] != reads+1 {
		t.Fatal("open poll must make exactly one Stripe session read")
	}
	if err != nil || counter.operations != 0 || counter.calls.Load() != 0 {
		t.Fatalf("pass=%v operations=%d store calls=%d", err, counter.operations, counter.calls.Load())
	}
}

func TestPurchaseRereadsJournalInsideOperation(t *testing.T) {
	cx := newClaimCase(t)
	setupClaimPurchase(t, cx)
	p, err := cx.st.DomainPurchase("dp_claim_purchase")
	if err != nil {
		t.Fatal(err)
	}
	if err := cx.srv.movePurchase(context.Background(), p, PurchaseAuthorised, nil); err != nil {
		t.Fatal(err)
	}
	counter := &purchaseCountingStore{claimCountingStore: &claimCountingStore{Store: cx.srv.cfg.Releases}}
	counter.before = func(ctx context.Context) error {
		return cx.srv.movePurchase(ctx, p, PurchaseFailed, nil)
	}
	cx.srv.cfg.Releases = counter
	if err := cx.srv.advancePurchase(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	zone := cx.srv.cfg.ZoneHost.(*zonehosttest.Fake)
	if len(zone.Calls) != 0 {
		t.Fatalf("stale worker made zone effects: %v", zone.Calls)
	}
	fresh, err := cx.st.DomainPurchase(p.ID)
	if err != nil || fresh.State != PurchaseFailed {
		t.Fatalf("purchase=%+v error=%v", fresh, err)
	}
}

func startQuotedPurchase(s *Server, ctx context.Context, acct *Account, app, name string, c registrar.Contact, principal string) (*DomainPurchase, string, *doorRefusal) {
	currency, _ := s.billing.cfg.Book.ChooseCurrency("", c.Country)
	if b, _ := s.store.BillingAccount(acct.ID); b != nil && b.Currency != "" {
		currency = b.Currency
	}
	q := domainreg.Quote{Currency: currency, Price: s.cfg.DomainCatalog.TLDs["com"].Register[currency]}
	if own, _ := s.ownLiveDomainPurchase(ctx, acct.ID, name); own != nil {
		q.Currency, q.Price = own.Currency, own.Amount
	}
	p, link, _, ref := s.startDomainPurchase(ctx, acct, app, name, c, principal, q)
	return p, link, ref
}
