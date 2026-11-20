package console

// Plan 2a Task 4: purchases with no app, purchases bound to a frozen saved
// contact, finishing unpointed when the app is gone, the start's insert
// under the billing hold, and buying off while host claims are on.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/registrar/registrartest"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/zonehost"
	"github.com/carlosframework/platform/internal/zonehost/zonehosttest"
)

// pausingRegistrar records the owner handle every Register names and, when
// entered is set, stops the first EnsureContact until release is closed.
type pausingRegistrar struct {
	*registrartest.Fake
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	owners  []string
}

func (r *pausingRegistrar) EnsureContact(ctx context.Context, existing string, c registrar.Contact) (string, error) {
	if r.entered != nil {
		r.once.Do(func() {
			close(r.entered)
			<-r.release
		})
	}
	return r.Fake.EnsureContact(ctx, existing, c)
}

func (r *pausingRegistrar) Register(ctx context.Context, req registrar.Registration) (registrar.Registered, error) {
	r.mu.Lock()
	r.owners = append(r.owners, req.OwnerHandle)
	r.mu.Unlock()
	return r.Fake.Register(ctx, req)
}

func (r *pausingRegistrar) lastOwner() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.owners) == 0 {
		return ""
	}
	return r.owners[len(r.owners)-1]
}

func (f *purchaseFixture) startWith(t *testing.T, app string, sel purchaseContactSelection) *DomainPurchase {
	t.Helper()
	p, url, ref := startQuotedSelection(f.srv, context.Background(), f.acct, app, "shop.com", sel, "IE", "buyer@example.test")
	if ref != nil || p == nil || url == "" {
		t.Fatalf("start: %+v %q %+v", p, url, ref)
	}
	return p
}

func (f *purchaseFixture) saveContact(t *testing.T, c registrar.Contact) SavedContact {
	t.Helper()
	sc, err := f.st.AddSavedContact(context.Background(), f.acct.ID, c, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

func (f *purchaseFixture) registrant(t *testing.T, domain string) registrar.Contact {
	t.Helper()
	r, err := f.st.DomainRegistrationFor(context.Background(), f.acct.ID, domain)
	if err != nil || r == nil {
		t.Fatalf("registration: %+v %v", r, err)
	}
	return r.Registrant
}

// assertUnpointed is the zone of an unpointed domain: SetManaged ran with
// the empty set, so no apex, www or proof records stand.
func (f *purchaseFixture) assertUnpointed(t *testing.T, domain string) {
	t.Helper()
	m, ok := f.zone.Managed[domain]
	if !ok || len(m.Apex) != 0 || m.WWW || len(m.TXT) != 0 {
		t.Fatalf("managed set: %+v (set %v)", m, ok)
	}
}

func (f *purchaseFixture) assertNoClaims(t *testing.T, domain string) {
	t.Helper()
	for _, host := range []string{domain, "www." + domain} {
		if c, err := domains.GetClaim(context.Background(), f.rel, host); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("claim %s: %+v %v", host, c, err)
		}
	}
}

func newContact() *registrar.Contact {
	c := purchaseContact()
	return &c
}

func TestPurchaseWithoutAppRegistersAndAttachesNothing(t *testing.T) {
	f := newPurchaseFixture(t)
	f.srv.cfg.DomainProof = true
	p := f.startWith(t, "", purchaseContactSelection{New: newContact()})
	if p.App != "" || p.ContactID == "" || p.ContactVersion != 1 || p.Contact != purchaseContact() {
		t.Fatalf("started: %+v", p)
	}
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseZoneReady)
	f.assertUnpointed(t, p.Domain)
	p = f.until(t, p.ID, PurchaseDone)
	if p.App != "" || p.Reason != "" || f.sent(billing.PreparedCapture) != 1 || purchaseCalls(f.reg.Calls, "register:") != 1 {
		t.Fatalf("done: %+v %v", p, f.fake.Sent)
	}
	if got := f.registrant(t, p.Domain); got != purchaseContact() {
		t.Fatalf("registrant: %+v", got)
	}
	f.assertNoClaims(t, p.Domain)
	f.assertUnpointed(t, p.Domain)
}

func TestPurchaseAppPurgedMidwayFinishesUnpointed(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseRegistered)
	if len(f.zone.Managed[p.Domain].Apex) == 0 {
		t.Fatal("pointed zone expected before the app goes")
	}
	if err := f.st.TrashAppRow(f.acct.ID, "kass", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.st.PurgeAppRow(f.acct.ID, "kass"); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := f.st.db.QueryRow(`SELECT count(*) FROM apps WHERE account_id=? AND app='kass'`, f.acct.ID).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("app not purged: %d %v", rows, err)
	}
	p = f.until(t, p.ID, PurchaseDone)
	if p.App != "" || p.Reason != "app_gone" || f.sent(billing.PreparedCapture) != 1 || f.sent(billing.PreparedCancelPayment) != 0 {
		t.Fatalf("done: %+v %v", p, f.fake.Sent)
	}
	f.assertUnpointed(t, p.Domain)
	f.assertNoClaims(t, p.Domain)
	if got := f.registrant(t, p.Domain); got != purchaseContact() {
		t.Fatalf("registrant: %+v", got)
	}
}

// failClaimDeleteStore fails the first Delete of one key, or every one
// when always is set.
type failClaimDeleteStore struct {
	release.Store
	key    string
	always bool
	failed bool
}

func (s *failClaimDeleteStore) Delete(ctx context.Context, key string) error {
	if key == s.key && (s.always || !s.failed) {
		s.failed = true
		return errors.New("bucket unavailable")
	}
	return s.Store.Delete(ctx, key)
}

func TestPurchasePartialAttachThenTrashReleasesClaim(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseRegistered)
	foreign := domains.Claim{Schema: 1, Host: "www." + p.Domain, Account: "foreign", App: "other", CreatedBy: "other"}
	if _, _, err := domains.AttachClaim(ctx, f.rel, foreign); err != nil {
		t.Fatal(err)
	}
	// Capture, then the apex attaches and www is refused.
	p = f.advance(t, p.ID)
	p = f.advance(t, p.ID)
	if p.State != PurchaseCaptured || p.Attempts != 1 {
		t.Fatalf("partial attach: %+v", p)
	}
	if c, err := domains.GetClaim(ctx, f.rel, p.Domain); err != nil || c.App != "kass" || c.Account != f.acct.Sqid {
		t.Fatalf("apex claim: %+v %v", c, err)
	}
	if err := f.st.TrashAppRow(f.acct.ID, "kass", time.Now()); err != nil {
		t.Fatal(err)
	}
	failing := &failClaimDeleteStore{Store: f.srv.cfg.Releases, key: domains.ClaimKey(p.Domain)}
	f.srv.cfg.Releases = failing
	if err := f.srv.advancePurchase(ctx, p.ID); err == nil {
		t.Fatal("a failed release must be an error for the pass")
	}
	if p = f.read(t, p.ID); p.State != PurchaseCaptured || p.App != "kass" || !failing.failed {
		t.Fatalf("after a failed release: %+v", p)
	}
	if _, ok := f.zone.Managed[p.Domain]; !ok || len(f.zone.Managed[p.Domain].Apex) == 0 {
		t.Fatal("zone unpointed before the claims were released")
	}
	p = f.advance(t, p.ID)
	if p.State != PurchaseDone || p.App != "" || p.Reason != "app_gone" {
		t.Fatalf("finish: %+v", p)
	}
	if c, err := domains.GetClaim(ctx, f.rel, p.Domain); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("apex claim kept: %+v %v", c, err)
	}
	if c, err := domains.GetClaim(ctx, f.rel, "www."+p.Domain); err != nil || c.Account != "foreign" || c.App != "other" {
		t.Fatalf("foreign www claim touched: %+v %v", c, err)
	}
	f.assertUnpointed(t, p.Domain)
	if f.sent(billing.PreparedCapture) != 1 {
		t.Fatalf("captures: %v", f.fake.Sent)
	}
}

func TestBuyingOffWhileHostClaimOn(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	before := f.read(t, p.ID)
	zoneCalls, regCalls, sent := len(f.zone.Calls), len(f.reg.Calls), len(f.fake.Sent)

	f.srv.cfg.HostClaim = true
	if f.srv.domainBuyReady() || f.srv.domainPurchaseReady() {
		t.Fatal("buying is on while host claims are on")
	}
	tok := buyToken(t, f)
	for _, r := range []struct{ method, path, body string }{{"POST", "/check", `{"name":"shop.com"}`}, {"POST", "/purchases", buyBody()}, {"GET", "/purchases/" + p.ID, ""}} {
		if status, body := buyRequest(t, f, r.method, buyAPIPath(f)+r.path, tok, r.body); status != http.StatusNotFound {
			t.Fatalf("%s %s: %d %s", r.method, r.path, status, body)
		}
	}
	// The doors are not even registered on a host-claim console.
	for _, d := range routeDecls {
		if strings.Contains(d.Pattern, "/domains/buy") || strings.Contains(d.Pattern, "/domains/check") || strings.Contains(d.Pattern, "/domains/purchases") {
			if d.Gate != gateNoHostClaim {
				t.Errorf("%s is registered on a host-claim console", d.Pattern)
			}
		}
	}
	if err := f.srv.domainPurchasePass(context.Background()); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		f.srv.StartDomainPurchasePass(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the purchase pass runs on a host-claim console")
	}
	after := f.read(t, p.ID)
	if after.State != before.State || after.Revision != before.Revision || len(f.zone.Calls) != zoneCalls || len(f.reg.Calls) != regCalls || len(f.fake.Sent) != sent {
		t.Fatalf("live purchase moved: %+v -> %+v", before, after)
	}
}

func TestPurchaseSavedContactWithHandleSkipsRegistrar(t *testing.T) {
	f := newPurchaseFixture(t)
	reg := &pausingRegistrar{Fake: f.reg}
	f.srv.cfg.Registrar = reg
	sc := f.saveContact(t, purchaseContact())
	if ok, err := f.st.SetSavedContactHandle(context.Background(), f.acct.ID, sc.ID, sc.Version, "contact-saved"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	p := f.startWith(t, "kass", purchaseContactSelection{ID: sc.ID})
	if p.ContactID != sc.ID || p.ContactVersion != 1 || p.OwnerHandle != "contact-saved" || p.Contact != purchaseContact() {
		t.Fatalf("frozen: %+v", p.purchaseDetails)
	}
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseDone)
	if n := purchaseCalls(f.reg.Calls, "contact:"); n != 0 || reg.lastOwner() != "contact-saved" {
		t.Fatalf("registrar contact calls=%d owner=%q", n, reg.lastOwner())
	}
	used, err := f.st.SavedContact(context.Background(), f.acct.ID, sc.ID)
	if err != nil || used == nil || used.LastUsed.IsZero() {
		t.Fatalf("saved contact not touched: %+v %v", used, err)
	}
}

type startResult struct {
	p   *DomainPurchase
	url string
	ref *doorRefusal
}

func (f *purchaseFixture) startPaused(t *testing.T, reg *pausingRegistrar, sel purchaseContactSelection) <-chan startResult {
	t.Helper()
	reg.entered, reg.release = make(chan struct{}), make(chan struct{})
	f.srv.cfg.Registrar = reg
	out := make(chan startResult, 1)
	go func() {
		p, url, ref := startQuotedSelection(f.srv, context.Background(), f.acct, "kass", "shop.com", sel, "IE", "buyer@example.test")
		out <- startResult{p, url, ref}
	}()
	select {
	case <-reg.entered:
	case r := <-out:
		t.Fatalf("start finished without asking for a contact: %+v", r)
	}
	return out
}

func TestContactEditDuringPurchaseKeepsFrozenContact(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	sc := f.saveContact(t, purchaseContact())
	reg := &pausingRegistrar{Fake: f.reg}
	started := f.startPaused(t, reg, purchaseContactSelection{ID: sc.ID})
	edited := purchaseContact()
	edited.FirstName = "Janet"
	if err := f.st.EditSavedContact(ctx, f.acct.ID, sc.ID, edited); err != nil {
		t.Fatal(err)
	}
	close(reg.release)
	r := <-started
	if r.ref != nil || r.p == nil || r.url == "" {
		t.Fatalf("start: %+v", r)
	}
	p := f.read(t, r.p.ID)
	if p.OwnerHandle == "" || p.Contact != purchaseContact() || p.ContactVersion != 1 {
		t.Fatalf("frozen: %+v", p.purchaseDetails)
	}
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseDone)
	if reg.lastOwner() != p.OwnerHandle {
		t.Fatalf("registered with %q, want %q", reg.lastOwner(), p.OwnerHandle)
	}
	if got := f.registrant(t, p.Domain); got != purchaseContact() {
		t.Fatalf("registrant: %+v", got)
	}
	saved, err := f.st.SavedContact(ctx, f.acct.ID, sc.ID)
	if err != nil || saved == nil || saved.RegistrarHandle != "" || saved.Version != 2 || saved.Contact != edited {
		t.Fatalf("saved contact: %+v %v", saved, err)
	}
}

func TestContactRemovedDuringPurchaseStillFinishes(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	sc := f.saveContact(t, purchaseContact())
	reg := &pausingRegistrar{Fake: f.reg}
	started := f.startPaused(t, reg, purchaseContactSelection{ID: sc.ID})
	if err := f.st.RemoveSavedContact(ctx, f.acct.ID, sc.ID); err != nil {
		t.Fatal(err)
	}
	close(reg.release)
	r := <-started
	if r.ref != nil || r.p == nil {
		t.Fatalf("start: %+v", r)
	}
	p := f.read(t, r.p.ID)
	f.authorise(t, p)
	p = f.until(t, p.ID, PurchaseDone)
	if got := f.registrant(t, p.Domain); got != purchaseContact() {
		t.Fatalf("registrant: %+v", got)
	}
	if reg.lastOwner() == "" || reg.lastOwner() != p.OwnerHandle {
		t.Fatalf("owner: %q vs %q", reg.lastOwner(), p.OwnerHandle)
	}
	if c, err := f.st.SavedContact(ctx, f.acct.ID, sc.ID); err != nil || c != nil {
		t.Fatalf("removed contact came back: %+v %v", c, err)
	}
}

// stripContactID turns a purchase into one made before saved contacts.
func stripContactID(t *testing.T, f *purchaseFixture, id string) {
	t.Helper()
	var raw string
	if err := f.st.db.QueryRow(`SELECT details FROM domain_purchases WHERE id=?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var details map[string]any
	if err := json.Unmarshal([]byte(raw), &details); err != nil {
		t.Fatal(err)
	}
	delete(details, "ContactID")
	delete(details, "ContactVersion")
	data, err := json.Marshal(details)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.db.Exec(`UPDATE domain_purchases SET details=? WHERE id=?`, string(data), id); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyPurchaseFinishesFromItsOwnContact(t *testing.T) {
	t.Run("awaiting_payment", func(t *testing.T) {
		f := newPurchaseFixture(t)
		// The old single contact row and its handle are never used again.
		if err := f.st.SetDomainContact(f.acct.ID, purchaseContact(), "contact-legacy"); err != nil {
			t.Fatal(err)
		}
		p := DomainPurchase{ID: newDomainPurchaseID(), AccountID: f.acct.ID, App: "kass", Domain: "shop.com", Currency: "usd", Amount: 1500,
			State: PurchaseAwaitingPayment, CheckoutExpires: time.Now().Add(time.Hour), purchaseDetails: purchaseDetails{Principal: "buyer@example.test", Contact: purchaseContact()}}
		if err := f.st.CreateDomainPurchase(p); err != nil {
			t.Fatal(err)
		}
		got := f.advance(t, p.ID)
		if got.OwnerHandle == "" || got.OwnerHandle == "contact-legacy" || got.CheckoutSession == "" {
			t.Fatalf("checkout: %+v", got)
		}
		for _, call := range f.reg.Calls {
			if strings.HasPrefix(call, "contact:") && call != "contact:" {
				t.Fatalf("legacy handle sent to the registrar: %v", f.reg.Calls)
			}
		}
		f.authorise(t, got)
		done := f.until(t, p.ID, PurchaseDone)
		if f.registrant(t, done.Domain) != purchaseContact() {
			t.Fatal("registrant")
		}
		if c, handle, err := f.st.DomainContact(f.acct.ID); err != nil || handle != "contact-legacy" || c != purchaseContact() {
			t.Fatalf("legacy contact row rewritten: %+v %q %v", c, handle, err)
		}
		if contacts, err := f.st.SavedContacts(context.Background(), f.acct.ID); err != nil || len(contacts) != 0 {
			t.Fatalf("legacy purchase wrote saved contacts: %+v %v", contacts, err)
		}
	})
	t.Run("registering", func(t *testing.T) {
		f := newPurchaseFixture(t)
		p := f.start(t)
		f.authorise(t, p)
		f.reg.RegisterErr = registrar.ErrIndeterminate
		f.until(t, p.ID, PurchaseRegistering)
		stripContactID(t, f, p.ID)
		f.reg.Domains[p.Domain] = registrar.Registered{Domain: p.Domain, RegistrarID: "ours", Expires: time.Now().AddDate(1, 0, 0)}
		ageRegisteringPurchase(t, f, p.ID, 11*time.Minute)
		done := f.until(t, p.ID, PurchaseDone)
		if done.ContactID != "" || f.registrant(t, done.Domain) != purchaseContact() {
			t.Fatalf("legacy registering: %+v", done)
		}
	})
}

func TestRegisteredRetryBackfillsRegistrant(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	p = f.until(t, p.ID, PurchaseZoneReady)
	// A crash after the insert and before the state update, by a build that
	// wrote no registrant.
	if err := f.st.AddDomainRegistration(DomainRegistration{Domain: p.Domain, AccountID: f.acct.ID, RegistrarID: "registration-" + p.Domain, ZoneID: p.ZoneID, Expires: time.Now().AddDate(1, 0, 0), AutoRenew: true}); err != nil {
		t.Fatal(err)
	}
	f.until(t, p.ID, PurchaseRegistered)
	if got := f.registrant(t, p.Domain); got != purchaseContact() {
		t.Fatalf("registrant: %+v", got)
	}
}

func TestPurchaseOtherAccountsContactRefused(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	other, err := f.st.AddSavedContact(ctx, f.acct.ID+1000, purchaseContact(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c := purchaseContact()
	for name, sel := range map[string]purchaseContactSelection{
		"other account": {ID: other.ID},
		"missing":       {ID: "dc_000000000000"},
		"both":          {ID: other.ID, New: &c},
		"neither":       {},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, ref := startQuotedSelection(f.srv, ctx, f.acct, "kass", "shop.com", sel, "IE", "buyer")
			if ref == nil || ref.Status != http.StatusUnprocessableEntity || ref.Msg != domainBuyCopy["contactError"] {
				t.Fatalf("refusal: %+v", ref)
			}
			var n int
			if err := f.st.db.QueryRow(`SELECT count(*) FROM domain_purchases`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("purchases=%d %v", n, err)
			}
			if f.sent(billing.PreparedPaymentCheckout) != 0 || purchaseCalls(f.reg.Calls, "contact:") != 0 {
				t.Fatal("refusal made provider writes")
			}
		})
	}
	if contacts, err := f.st.SavedContacts(ctx, f.acct.ID); err != nil || len(contacts) != 0 {
		t.Fatalf("refused starts saved contacts: %+v %v", contacts, err)
	}
}

func TestStartWithoutAppStillNeedsPaidPlanAndCap(t *testing.T) {
	t.Run("plan", func(t *testing.T) {
		f := newPurchaseFixture(t)
		if _, err := f.st.SetAccountPlan(f.acct.ID, "free", nil, PlanSourceOperator, nil, "test", "operator", time.Now()); err != nil {
			t.Fatal(err)
		}
		_, _, ref := startQuotedSelection(f.srv, context.Background(), f.acct, "", "shop.com", purchaseContactSelection{New: newContact()}, "IE", "buyer")
		if ref == nil || f.sent(billing.PreparedPaymentCheckout) != 0 {
			t.Fatal("free plan bought a domain with no app")
		}
	})
	t.Run("cap", func(t *testing.T) {
		f := newPurchaseFixture(t)
		f.srv.cfg.DomainCatalog.DailyCap = 1
		if err := f.st.CreateDomainPurchase(DomainPurchase{AccountID: f.acct.ID, Domain: "earlier.com", State: PurchaseExpired}); err != nil {
			t.Fatal(err)
		}
		_, _, ref := startQuotedSelection(f.srv, context.Background(), f.acct, "", "shop.com", purchaseContactSelection{New: newContact()}, "IE", "buyer")
		if ref == nil || ref.Status != http.StatusTooManyRequests || f.sent(billing.PreparedPaymentCheckout) != 0 {
			t.Fatalf("cap bypassed with no app: %+v", ref)
		}
	})
	t.Run("unknown app", func(t *testing.T) {
		f := newPurchaseFixture(t)
		_, _, ref := startQuotedSelection(f.srv, context.Background(), f.acct, "nope", "shop.com", purchaseContactSelection{New: newContact()}, "IE", "buyer")
		if ref == nil || ref.Status != http.StatusNotFound {
			t.Fatalf("unknown app: %+v", ref)
		}
	})
}

func TestStartRefusedOnceAccountRetiring(t *testing.T) {
	f := newPurchaseFixture(t)
	hooked := false
	previous := domainPurchaseBeforeInsert
	domainPurchaseBeforeInsert = func(ctx context.Context, s *Server, acct *Account) {
		hooked = true
		// Deletion marks the account under the same billing hold, so by
		// the time a start holds it the mark is either there or not yet.
		if err := s.store.BeginBillingRetirement(acct.ID, "owner@example.com", time.Now()); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { domainPurchaseBeforeInsert = previous })
	_, _, ref := startQuotedSelection(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContactSelection{New: newContact()}, "IE", "buyer")
	if !hooked || ref == nil || *ref != *domainBuyUnavailable() {
		t.Fatalf("hooked=%v refusal=%+v", hooked, ref)
	}
	var n int
	if err := f.st.db.QueryRow(`SELECT count(*) FROM domain_purchases`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("purchases=%d %v", n, err)
	}
	if f.sent(billing.PreparedPaymentCheckout) != 0 || purchaseCalls(f.reg.Calls, "contact:") != 0 {
		t.Fatal("refused start made provider writes")
	}
	if contacts, err := f.st.SavedContacts(context.Background(), f.acct.ID); err != nil || len(contacts) != 0 {
		t.Fatalf("refused start saved a contact: %+v %v", contacts, err)
	}
}

func TestStaleAppLessSnapshotHasNoEffects(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	p := f.startWith(t, "", purchaseContactSelection{New: newContact()})
	f.authorise(t, p)
	for _, state := range []PurchaseState{PurchaseAuthorised, PurchaseCaptured} {
		t.Run(string(state), func(t *testing.T) {
			p := f.until(t, p.ID, state)
			stale := *p
			if err := f.srv.movePurchase(ctx, p, p.State, nil); err != nil {
				t.Fatal(err)
			}
			zoneCalls, regCalls, sent := len(f.zone.Calls), len(f.reg.Calls), len(f.fake.Sent)
			err := f.srv.advancePurchaseStep(ctx, f.acct, &stale)
			if !errors.Is(err, ErrPurchaseStateMoved) {
				t.Fatalf("stale step: %v", err)
			}
			if len(f.zone.Calls) != zoneCalls || len(f.reg.Calls) != regCalls || len(f.fake.Sent) != sent {
				t.Fatalf("stale snapshot had effects: zone %v reg %v", f.zone.Calls[zoneCalls:], f.reg.Calls[regCalls:])
			}
			if got := f.read(t, p.ID); got.State != state || got.Revision != p.Revision {
				t.Fatalf("stale snapshot moved the purchase: %+v", got)
			}
		})
	}
	f.until(t, p.ID, PurchaseDone)
}

// addContact saves c for the fixture's account, the contact a door with no
// contact in its request buys with and a quote takes its country from.
func (f *purchaseFixture) addContact(c registrar.Contact) error {
	_, err := f.st.AddSavedContact(context.Background(), f.acct.ID, c, time.Now())
	return err
}

// partialAttachTrashed is a captured purchase whose apex attached and whose
// www attach was refused by a foreign claim (Attempts 1), with its app then
// moved to Trash.
func partialAttachTrashed(t *testing.T, f *purchaseFixture) *DomainPurchase {
	t.Helper()
	ctx := context.Background()
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseRegistered)
	foreign := domains.Claim{Schema: 1, Host: "www." + p.Domain, Account: "foreign", App: "other", CreatedBy: "other"}
	if _, _, err := domains.AttachClaim(ctx, f.rel, foreign); err != nil {
		t.Fatal(err)
	}
	f.advance(t, p.ID)
	p = f.advance(t, p.ID)
	if p.State != PurchaseCaptured || p.Attempts != 1 {
		t.Fatalf("partial attach: %+v", p)
	}
	if err := f.st.TrashAppRow(f.acct.ID, "kass", time.Now()); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPurchaseAppGoneReleaseFailureAlertsAtTen(t *testing.T) {
	f := newPurchaseFixture(t)
	p := partialAttachTrashed(t, f)
	var alerts []string
	pageDomainPurchase = func(_ context.Context, _, _, body string) error { alerts = append(alerts, body); return nil }
	failing := &failClaimDeleteStore{Store: f.srv.cfg.Releases, key: domains.ClaimKey(p.Domain), always: true}
	f.srv.cfg.Releases = failing
	for pass := 2; pass <= 12; pass++ {
		if err := f.srv.advancePurchase(context.Background(), p.ID); err == nil {
			t.Fatalf("pass %d: a failed release must be an error for the pass", pass)
		}
		got := f.read(t, p.ID)
		if got.State != PurchaseCaptured || got.App != "kass" || got.Attempts != pass || got.Reason != "release_failed" {
			t.Fatalf("pass %d: %+v", pass, got)
		}
		want := 0
		if pass >= 10 {
			want = 1
		}
		if len(alerts) != want {
			t.Fatalf("pass %d: %d alerts %q", pass, len(alerts), alerts)
		}
	}
	if !strings.Contains(alerts[0], "release") || !strings.Contains(alerts[0], p.Domain) {
		t.Fatalf("alert does not name the failed release: %q", alerts[0])
	}
	if f.sent(billing.PreparedCapture) != 1 {
		t.Fatalf("captures: %v", f.fake.Sent)
	}
	failing.always = false
	if p = f.advance(t, p.ID); p.State != PurchaseDone || p.Reason != "app_gone" {
		t.Fatalf("finish after the release works: %+v", p)
	}
}

func TestNewContactEqualToSavedReusesIt(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	f.reg.Available["other.com"] = registrar.Availability{Available: true, Cost: registrar.Money{Currency: "usd", Minor: 900}}
	first := f.startWith(t, "kass", purchaseContactSelection{New: newContact()})
	f.authorise(t, first)
	first = f.until(t, first.ID, PurchaseDone)
	contacts, err := f.st.SavedContacts(ctx, f.acct.ID)
	if err != nil || len(contacts) != 1 || contacts[0].ID != first.ContactID || contacts[0].RegistrarHandle != first.OwnerHandle || first.OwnerHandle == "" {
		t.Fatalf("after the first purchase: %+v %v (purchase %+v)", contacts, err, first.purchaseDetails)
	}
	calls := purchaseCalls(f.reg.Calls, "contact:")
	second, url, ref := startQuotedSelection(f.srv, ctx, f.acct, "kass", "other.com", purchaseContactSelection{New: newContact()}, "IE", "buyer@example.test")
	if ref != nil || second == nil || url == "" {
		t.Fatalf("second start: %+v %q %+v", second, url, ref)
	}
	if second.ContactID != first.ContactID || second.ContactVersion != 1 || second.OwnerHandle != first.OwnerHandle || second.Contact != purchaseContact() {
		t.Fatalf("second froze %+v, want the first's contact %q handle %q", second.purchaseDetails, first.ContactID, first.OwnerHandle)
	}
	if purchaseCalls(f.reg.Calls, "contact:") != calls {
		t.Fatalf("second purchase minted a handle: %v", f.reg.Calls)
	}
	if contacts, err := f.st.SavedContacts(ctx, f.acct.ID); err != nil || len(contacts) != 1 {
		t.Fatalf("saved contacts: %+v %v", contacts, err)
	}
	// A contact differing in any field is a new one.
	other := purchaseContact()
	other.Company = "Shop Ltd"
	f.reg.Available["third.com"] = registrar.Availability{Available: true, Cost: registrar.Money{Currency: "usd", Minor: 900}}
	f.srv.cfg.DomainCatalog.DailyCap = 5
	if _, _, ref := startQuotedSelection(f.srv, ctx, f.acct, "kass", "third.com", purchaseContactSelection{New: &other}, "IE", "buyer@example.test"); ref != nil {
		t.Fatalf("third start: %+v", ref)
	}
	if contacts, err := f.st.SavedContacts(ctx, f.acct.ID); err != nil || len(contacts) != 2 {
		t.Fatalf("saved contacts after a different contact: %+v %v", contacts, err)
	}
}

// appliedThenLostZone applies a SetManaged and then reports an error, once,
// the answer of a DNS write whose response was lost.
type appliedThenLostZone struct {
	*zonehosttest.Fake
	lose bool
}

func (z *appliedThenLostZone) SetManaged(ctx context.Context, zone zonehost.Zone, m zonehost.ManagedSet) error {
	if err := z.Fake.SetManaged(ctx, zone, m); err != nil {
		return err
	}
	if z.lose {
		z.lose = false
		return errors.New("zone host: response lost")
	}
	return nil
}

func TestAppGoneCleanupFinishesAfterAppRestored(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "nothing attached", true: "apex attached"}[partial], func(t *testing.T) {
			f := newPurchaseFixture(t)
			ctx := context.Background()
			var p *DomainPurchase
			if partial {
				p = partialAttachTrashed(t, f)
			} else {
				p = f.start(t)
				f.authorise(t, p)
				f.until(t, p.ID, PurchaseRegistered)
				if err := f.st.TrashAppRow(f.acct.ID, "kass", time.Now()); err != nil {
					t.Fatal(err)
				}
				p = f.advance(t, p.ID)
				if p.State != PurchaseCaptured {
					t.Fatalf("capture: %+v", p)
				}
			}
			f.srv.cfg.ZoneHost = &appliedThenLostZone{Fake: f.zone, lose: true}
			if err := f.srv.advancePurchase(ctx, p.ID); err == nil {
				t.Fatal("the lost DNS answer must be an error for the pass")
			}
			if p = f.read(t, p.ID); p.State != PurchaseCaptured || p.App != "kass" {
				t.Fatalf("after the lost answer: %+v", p)
			}
			f.assertUnpointed(t, p.Domain)
			if err := f.st.RestoreAppRow(f.acct.ID, "kass"); err != nil {
				t.Fatal(err)
			}
			if ok, err := f.st.HasAppInContext(ctx, f.acct.ID, "kass"); err != nil || !ok {
				t.Fatalf("app not restored: %v %v", ok, err)
			}
			p = f.advance(t, p.ID)
			if p.State != PurchaseDone || p.App != "" || p.Reason != "app_gone" {
				t.Fatalf("retry after the app came back: %+v", p)
			}
			if c, err := domains.GetClaim(ctx, f.rel, p.Domain); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("apex claim: %+v %v", c, err)
			}
			if c, err := domains.GetClaim(ctx, f.rel, "www."+p.Domain); partial {
				if err != nil || c.Account != "foreign" {
					t.Fatalf("foreign www claim touched: %+v %v", c, err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("www claim: %+v %v", c, err)
			}
			f.assertUnpointed(t, p.Domain)
			if f.sent(billing.PreparedCapture) != 1 {
				t.Fatalf("captures: %v", f.fake.Sent)
			}
		})
	}
}

// TestPurchaseAppGoneFirstRouteRecordBeforeClaim: a paid purchase whose app
// went to Trash, with an ordinary first-route claim (Route "") and its
// record on the apex. The cleanup retires the record before it deletes the
// claim; a failed record retirement leaves the claim and the record, and
// keeps the purchase captured on its app for the next pass.
func TestPurchaseAppGoneFirstRouteRecordBeforeClaim(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseRegistered)
	foreign := domains.Claim{Schema: 1, Host: "www." + p.Domain, Account: "foreign", App: "other", CreatedBy: "other"}
	if _, _, err := domains.AttachClaim(ctx, f.rel, foreign); err != nil {
		t.Fatal(err)
	}
	// Capture, then the apex attaches and www is refused.
	p = f.advance(t, p.ID)
	p = f.advance(t, p.ID)
	if p.State != PurchaseCaptured {
		t.Fatalf("partial attach: %+v", p)
	}
	// The apex becomes an ordinary first-route claim with its record.
	if err := f.rel.Delete(ctx, domains.ClaimKey(p.Domain)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := domains.AttachClaim(ctx, f.rel, domains.Claim{Schema: 1, Host: p.Domain, Account: f.acct.Sqid, App: "kass",
		CreatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if err := provision.CreateRecord(ctx, f.rel, provision.Record{Schema: 1, Host: p.Domain, App: "kass", Account: f.acct.Sqid,
		Channel: "edge", Kind: "static", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.TrashAppRow(f.acct.ID, "kass", time.Now()); err != nil {
		t.Fatal(err)
	}
	recordKey := provision.RecordKey(f.acct.Sqid, "kass", p.Domain)
	h := &hookStore{Store: f.srv.cfg.Releases, failDelete: map[string]int{recordKey: 1}}
	f.srv.cfg.Releases = h

	if err := f.srv.advancePurchase(ctx, p.ID); err == nil {
		t.Fatal("a failed record retirement must be an error for the pass")
	}
	if p = f.read(t, p.ID); p.State != PurchaseCaptured || p.App != "kass" || p.Reason != "release_failed" {
		t.Fatalf("after a failed record retirement: %+v", p)
	}
	if c, err := domains.GetClaim(ctx, f.rel, p.Domain); err != nil || c.App != "kass" || c.Route != "" {
		t.Fatalf("the claim went with its record still there: %+v %v", c, err)
	}
	if _, err := provision.GetRecord(ctx, f.rel, f.acct.Sqid, "kass", p.Domain); err != nil {
		t.Fatalf("record after the failure: %v", err)
	}
	if len(f.zone.Managed[p.Domain].Apex) == 0 {
		t.Fatal("zone unpointed before the claims were released")
	}

	p = f.advance(t, p.ID)
	if p.State != PurchaseDone || p.App != "" || p.Reason != "app_gone" {
		t.Fatalf("finish: %+v", p)
	}
	if _, err := provision.GetRecord(ctx, f.rel, f.acct.Sqid, "kass", p.Domain); err == nil {
		t.Fatal("the record outlived the cleanup")
	}
	if c, err := domains.GetClaim(ctx, f.rel, p.Domain); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("apex claim kept: %+v %v", c, err)
	}
	rec, claim := slices.Index(h.deletes, recordKey), slices.Index(h.deletes, domains.ClaimKey(p.Domain))
	if rec < 0 || claim < 0 || rec > claim {
		t.Fatalf("deletes %v: want the record (%d) before the claim (%d)", h.deletes, rec, claim)
	}
	if c, err := domains.GetClaim(ctx, f.rel, "www."+p.Domain); err != nil || c.Account != "foreign" {
		t.Fatalf("foreign www claim touched: %+v %v", c, err)
	}
	f.assertUnpointed(t, p.Domain)
}
