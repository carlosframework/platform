package console

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// expiryFixture is a bare Server over a fresh store, with the operator page
// captured (or failed, while pageErr is set).
type expiryFixture struct {
	srv     *Server
	st      *Store
	now     time.Time
	mu      sync.Mutex
	pages   []string
	pageErr error
}

func newExpiryFixture(t *testing.T) *expiryFixture {
	t.Helper()
	f := &expiryFixture{st: openTestStore(t), now: time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)}
	f.srv = &Server{store: f.st, transferClock: func() time.Time { return f.now }}
	previous := pageDomainPurchase
	pageDomainPurchase = func(_ context.Context, _, subject, body string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.pageErr != nil {
			return f.pageErr
		}
		f.pages = append(f.pages, subject+"\n"+body)
		return nil
	}
	t.Cleanup(func() { pageDomainPurchase = previous })
	return f
}

func (f *expiryFixture) register(t *testing.T, domain string, accountID int64, sqid string, expires time.Time) {
	t.Helper()
	if sqid != "" {
		if err := f.st.CreateAccount(accountID, sqid, "Shop", "owner@example.test", f.now); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.st.AddDomainRegistration(DomainRegistration{Domain: domain, AccountID: accountID, Expires: expires}); err != nil {
		t.Fatal(err)
	}
}

func (f *expiryFixture) taken() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.pages
	f.pages = nil
	return out
}

func (f *expiryFixture) alertedAt(t *testing.T, accountID int64, domain string) time.Time {
	t.Helper()
	r, err := f.st.DomainRegistrationFor(t.Context(), accountID, domain)
	if err != nil || r == nil {
		t.Fatalf("registration %s: %+v %v", domain, r, err)
	}
	return r.ExpiryAlertedAt
}

func TestExpiryPassAlertsOnceAtSixtyDays(t *testing.T) {
	f := newExpiryFixture(t)
	ctx := t.Context()
	id := testAccountID()
	expires := f.now.Add(60 * 24 * time.Hour)
	f.register(t, "shop.example", id, "acct1", expires)
	// A transferred-in registration has no zone; it is alerted all the same.
	f.register(t, "moved.example", id, "", f.now.Add(10*24*time.Hour))

	if err := f.srv.domainExpiryPass(ctx, f.now); err != nil {
		t.Fatal(err)
	}
	pages := f.taken()
	if len(pages) != 2 {
		t.Fatalf("pages = %q, want one per expiring registration", pages)
	}
	var shop string
	for _, p := range pages {
		if strings.Contains(p, "shop.example") {
			shop = p
		}
	}
	for _, want := range []string{"shop.example", "acct1", expires.Format("2 January 2006"), "Nothing renews domains yet"} {
		if !strings.Contains(shop, want) {
			t.Errorf("page %q lacks %q", shop, want)
		}
	}
	for _, p := range pages {
		if strings.ContainsAny(p, "—–") {
			t.Errorf("page has a dash: %q", p)
		}
	}
	if got := f.alertedAt(t, id, "shop.example"); !got.Equal(f.now) {
		t.Errorf("shop.example alerted at %v, want %v", got, f.now)
	}

	f.now = f.now.Add(24 * time.Hour)
	if err := f.srv.domainExpiryPass(ctx, f.now); err != nil {
		t.Fatal(err)
	}
	if pages := f.taken(); len(pages) != 0 {
		t.Fatalf("second pass paged again: %q", pages)
	}
}

func TestExpiryPassIgnoresLaterExpiries(t *testing.T) {
	f := newExpiryFixture(t)
	ctx := t.Context()
	id := testAccountID()
	f.register(t, "later.example", id, "acct1", f.now.Add(60*24*time.Hour+time.Second))
	f.register(t, "unknown.example", id, "", time.Time{}) // no expiry recorded

	if err := f.srv.domainExpiryPass(ctx, f.now); err != nil {
		t.Fatal(err)
	}
	if pages := f.taken(); len(pages) != 0 {
		t.Fatalf("paged for a later or unknown expiry: %q", pages)
	}
	if got := f.alertedAt(t, id, "later.example"); !got.IsZero() {
		t.Errorf("later.example marked alerted at %v", got)
	}

	// A day on, it is inside the window.
	f.now = f.now.Add(24 * time.Hour)
	if err := f.srv.domainExpiryPass(ctx, f.now); err != nil {
		t.Fatal(err)
	}
	if pages := f.taken(); len(pages) != 1 || !strings.Contains(pages[0], "later.example") {
		t.Fatalf("pages a day on = %q, want later.example", pages)
	}
}

func TestExpiryPassRetriesAfterFailedDelivery(t *testing.T) {
	f := newExpiryFixture(t)
	ctx := t.Context()
	id := testAccountID()
	f.register(t, "shop.example", id, "acct1", f.now.Add(30*24*time.Hour))

	f.pageErr = errors.New("sink down")
	if err := f.srv.domainExpiryPass(ctx, f.now); err == nil {
		t.Fatal("a failed page is not an error")
	}
	if got := f.alertedAt(t, id, "shop.example"); !got.IsZero() {
		t.Fatalf("marked alerted after a failed page: %v", got)
	}

	f.pageErr = nil
	f.now = f.now.Add(24 * time.Hour)
	if err := f.srv.domainExpiryPass(ctx, f.now); err != nil {
		t.Fatal(err)
	}
	if pages := f.taken(); len(pages) != 1 {
		t.Fatalf("pages after the sink recovered = %q, want one", pages)
	}
	if got := f.alertedAt(t, id, "shop.example"); !got.Equal(f.now) {
		t.Fatalf("alerted at %v, want %v", got, f.now)
	}
}

// TestExpiryPassRunsWithoutPurchaseConfig: a console that holds
// registrations but has no registrar (or DNS host, or billing) configured
// buys nothing, yet still alerts on expiries.
func TestExpiryPassRunsWithoutPurchaseConfig(t *testing.T) {
	f := newExpiryFixture(t)
	id := testAccountID()
	f.register(t, "shop.example", id, "acct1", f.now.Add(30*24*time.Hour))
	// A later expiry is paged after shop.example (the pass goes in expiry
	// order, one registration at a time), so its page is the signal that
	// shop.example's alert has been recorded.
	f.register(t, "later.example", id, "", f.now.Add(40*24*time.Hour))
	paged := make(chan string, 2)
	capture := pageDomainPurchase
	pageDomainPurchase = func(ctx context.Context, level, subject, body string) error {
		err := capture(ctx, level, subject, body)
		select {
		case paged <- subject + "\n" + body:
		default:
		}
		return err
	}
	if f.srv.cfg.Registrar != nil || f.srv.cfg.ZoneHost != nil || f.srv.billing != nil {
		t.Fatal("the fixture has purchase configuration")
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.srv.StartDomainPurchasePass(ctx)
	}()
	var pages []string
	for len(pages) < 2 {
		select {
		case page := <-paged:
			pages = append(pages, page)
		case <-done:
			t.Fatalf("the pass returned after %d pages", len(pages))
		case <-time.After(10 * time.Second):
			t.Fatalf("%d expiry pages from a console without purchase configuration, want 2", len(pages))
		}
	}
	cancel()
	<-done
	if !strings.Contains(pages[0], "shop.example") || !strings.Contains(pages[1], "later.example") {
		t.Fatalf("pages = %q", pages)
	}
	if got := f.alertedAt(t, id, "shop.example"); !got.Equal(f.now) {
		t.Fatalf("alerted at %v, want %v", got, f.now)
	}
}

// TestExpiryPassPastExpiryCopy: a registration already past its expiry date
// is paged as expired, never with "before that date".
func TestExpiryPassPastExpiryCopy(t *testing.T) {
	f := newExpiryFixture(t)
	id := testAccountID()
	expired := f.now.Add(-3 * 24 * time.Hour)
	f.register(t, "gone.example", id, "acct1", expired)
	f.register(t, "soon.example", id, "", f.now.Add(5*24*time.Hour))
	if err := f.srv.domainExpiryPass(t.Context(), f.now); err != nil {
		t.Fatal(err)
	}
	pages := f.taken()
	if len(pages) != 2 {
		t.Fatalf("pages = %q", pages)
	}
	for _, p := range pages {
		switch {
		case strings.Contains(p, "gone.example"):
			if strings.Contains(p, "before that date") || !strings.Contains(p, "expired on "+expired.Format("2 January 2006")) {
				t.Errorf("past expiry page = %q", p)
			}
		case strings.Contains(p, "soon.example"):
			if !strings.Contains(p, "before that date") || strings.Contains(p, "expired") {
				t.Errorf("coming expiry page = %q", p)
			}
		}
		if !strings.Contains(p, "Nothing renews domains yet") {
			t.Errorf("page lacks the no-renewals line: %q", p)
		}
	}
}

// TestExpiryPassRunsOnceADay: the purchase pass loop runs the expiry pass
// on its first run and then at most once every 24 hours, whatever the
// outcome.
func TestExpiryPassRunsOnceADay(t *testing.T) {
	f := newExpiryFixture(t)
	ctx := t.Context()
	id := testAccountID()
	f.register(t, "shop.example", id, "acct1", f.now.Add(30*24*time.Hour))
	f.pageErr = errors.New("sink down")
	var daily domainExpiryDaily
	attempts := 0
	pageFailing := pageDomainPurchase
	pageDomainPurchase = func(ctx context.Context, level, subject, body string) error {
		attempts++
		return pageFailing(ctx, level, subject, body)
	}

	if err := daily.pass(ctx, f.srv); err == nil {
		t.Fatal("first run: a failed page is not an error")
	}
	f.now = f.now.Add(23 * time.Hour)
	if err := daily.pass(ctx, f.srv); err != nil {
		t.Fatalf("inside the day: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts inside the day = %d, want 1", attempts)
	}
	f.pageErr = nil
	f.now = f.now.Add(time.Hour)
	if err := daily.pass(ctx, f.srv); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || !f.alertedAt(t, id, "shop.example").Equal(f.now) {
		t.Fatalf("a day on: attempts %d, alerted %v", attempts, f.alertedAt(t, id, "shop.example"))
	}
}
