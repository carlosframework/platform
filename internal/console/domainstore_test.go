package console

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registrar"
)

func TestOnlyOneLivePurchasePerDomain(t *testing.T) {
	for _, terminal := range []PurchaseState{PurchaseFailed, PurchaseDone, PurchaseExpired, PurchaseUnpaid} {
		t.Run(string(terminal), func(t *testing.T) {
			s := openTestStore(t)
			first := DomainPurchase{ID: "dp_0000000000000001", AccountID: 1, Domain: "shop.example", State: PurchaseAwaitingPayment}
			if err := s.CreateDomainPurchase(first); err != nil {
				t.Fatal(err)
			}
			second := first
			second.ID, second.AccountID = "dp_0000000000000002", 2
			if err := s.CreateDomainPurchase(second); !errors.Is(err, ErrDomainPurchaseLive) {
				t.Fatalf("second create: %v", err)
			}
			if err := s.AdvanceDomainPurchase(first.ID, first.State, terminal, nil); err != nil {
				t.Fatal(err)
			}
			if err := s.CreateDomainPurchase(second); err != nil {
				t.Fatal(err)
			}
			live, err := s.LiveDomainPurchases()
			if err != nil || len(live) != 1 || live[0].ID != second.ID {
				t.Fatalf("live = %+v, %v", live, err)
			}
			second.Domain = "other.example"
			if err := s.CreateDomainPurchase(second); err == nil || errors.Is(err, ErrDomainPurchaseLive) {
				t.Fatalf("duplicate ID misclassified: %v", err)
			}
		})
	}
}

func TestAdvanceIsCompareAndSet(t *testing.T) {
	s := openTestStore(t)
	p := DomainPurchase{ID: "dp_0000000000000001", AccountID: 123, Domain: "shop.example", App: "shop", Currency: "eur", Amount: 1500,
		State: PurchaseAwaitingPayment, CheckoutSession: "cs_1", CheckoutExpires: time.Now().UTC().Add(time.Hour).Truncate(time.Second)}
	if err := s.CreateDomainPurchase(p); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceDomainPurchase(p.ID, p.State, PurchaseAuthorised, func(row *DomainPurchase) {
		row.PaymentIntent, row.ZoneID, row.RegistrarID, row.Reason = "pi_1", "zone_1", "reg_1", "authorised"
		row.Attempts++
	}); err != nil {
		t.Fatal(err)
	}
	before, err := s.DomainPurchase(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if before.State != PurchaseAuthorised || before.PaymentIntent != "pi_1" || before.ZoneID != "zone_1" || before.RegistrarID != "reg_1" || before.Reason != "authorised" || before.Attempts != 1 || before.Amount != p.Amount || before.AccountID != p.AccountID || before.App != p.App || before.Currency != p.Currency || before.CheckoutSession != p.CheckoutSession || !before.CheckoutExpires.Equal(p.CheckoutExpires) || before.CreatedAt.IsZero() || before.UpdatedAt.IsZero() {
		t.Fatalf("round trip: %+v", before)
	}
	called := false
	if err := s.AdvanceDomainPurchase(p.ID, p.State, PurchaseFailed, func(row *DomainPurchase) { called = true; row.Reason = "stale" }); !errors.Is(err, ErrPurchaseStateMoved) {
		t.Fatalf("stale advance: %v", err)
	}
	after, err := s.DomainPurchase(p.ID)
	if err != nil || called || !reflect.DeepEqual(before, after) {
		t.Fatalf("stale update changed row: before=%+v after=%+v called=%v err=%v", before, after, called, err)
	}
	if err := s.AdvanceDomainPurchase("missing", p.State, PurchaseFailed, nil); !errors.Is(err, ErrPurchaseStateMoved) {
		t.Fatalf("missing advance: %v", err)
	}
	if row, err := s.DomainPurchase("missing"); err != nil || row != nil {
		t.Fatalf("missing lookup: %+v, %v", row, err)
	}
}

func TestPurchaseConcurrentAdvance(t *testing.T) {
	s := openTestStore(t)
	p := DomainPurchase{ID: "dp_0000000000000001", Domain: "shop.example", State: PurchaseAwaitingPayment}
	if err := s.CreateDomainPurchase(p); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	read := make(chan struct{}, 2)
	write := make(chan struct{})
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			results <- s.AdvanceDomainPurchase(p.ID, p.State, PurchaseAuthorised, func(p *DomainPurchase) {
				read <- struct{}{}
				<-write
				p.Attempts++
			})
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		select {
		case <-read:
		case <-time.After(5 * time.Second):
			close(write)
			t.Fatal("concurrent advances did not both read the starting state")
		}
	}
	close(write)
	wins, moved := 0, 0
	for i := 0; i < 2; i++ {
		err := <-results
		if err == nil {
			wins++
		} else if errors.Is(err, ErrPurchaseStateMoved) {
			moved++
		} else {
			t.Fatal(err)
		}
	}
	row, err := s.DomainPurchase(p.ID)
	if wins != 1 || moved != 1 || err != nil || row.Attempts != 1 {
		t.Fatalf("wins=%d moved=%d row=%+v err=%v", wins, moved, row, err)
	}
}

func TestPurchasesTodayCountsUTCDay(t *testing.T) {
	s := openTestStore(t)
	now := time.Date(2026, 11, 1, 23, 30, 0, 0, time.FixedZone("west", -7*3600))
	start := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	for i, at := range []time.Time{start.Add(-time.Second), start, start.Add(23 * time.Hour), start.Add(24 * time.Hour)} {
		if err := s.CreateDomainPurchase(DomainPurchase{ID: fmt.Sprintf("dp_%016x", i), AccountID: 123, Domain: fmt.Sprintf("d%d.example", i), State: PurchaseFailed, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateDomainPurchase(DomainPurchase{AccountID: 456, Domain: "other.example", CreatedAt: start}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PurchasesToday(123, now); err != nil || n != 2 {
		t.Fatalf("today = %d, %v; want 2", n, err)
	}
	if n, err := s.PurchasesToday(999, now); err != nil || n != 0 {
		t.Fatalf("other account = %d, %v", n, err)
	}
}

func TestDomainContactRoundTrip(t *testing.T) {
	s := openTestStore(t)
	if c, h, err := s.DomainContact(123); err != nil || c != (registrar.Contact{}) || h != "" {
		t.Fatalf("absent: %+v, %q, %v", c, h, err)
	}
	want := registrar.Contact{FirstName: "Jane", LastName: "Doe", Company: "Example", Email: "jane@example.com", PhoneCountryCode: "353", Phone: "123456789", Street: "Main Street", HouseNumber: "12A", City: "Dublin", State: "Dublin", PostalCode: "D01TEST", Country: "IE"}
	for _, handle := range []string{"contact-1", "contact-2"} {
		if err := s.SetDomainContact(123, want, handle); err != nil {
			t.Fatal(err)
		}
		got, h, err := s.DomainContact(123)
		if err != nil || got != want || h != handle {
			t.Fatalf("contact: %+v, %q, %v", got, h, err)
		}
		want.HouseNumber = "14"
	}
	if _, h, err := s.DomainContact(456); err != nil || h != "" {
		t.Fatalf("account isolation: %q, %v", h, err)
	}
}

func TestPurchaseGeneratedIDs(t *testing.T) {
	s := openTestStore(t)
	for _, domain := range []string{"one.example", "two.example"} {
		if err := s.CreateDomainPurchase(DomainPurchase{Domain: domain}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.LiveDomainPurchases()
	if err != nil || len(rows) != 2 {
		t.Fatalf("purchases: %+v, %v", rows, err)
	}
	valid := regexp.MustCompile(`^dp_[0-9a-f]{16}$`)
	for _, row := range rows {
		if !valid.MatchString(row.ID) || row.State != PurchaseAwaitingPayment || !row.CheckoutExpires.IsZero() {
			t.Fatalf("generated purchase: %+v", row)
		}
	}
	if rows[0].ID == rows[1].ID {
		t.Fatal("duplicate generated ID")
	}
}

func TestMigrateDomainsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if s != nil {
			s.Close()
		}
	})
	if err := s.SetDomainContact(123, registrar.Contact{HouseNumber: "12"}, "contact-1"); err != nil {
		t.Fatal(err)
	}
	p := DomainPurchase{ID: "dp_0000000000000001", Domain: "shop.example", State: PurchaseRegistering}
	if err := s.CreateDomainPurchase(p); err != nil {
		t.Fatal(err)
	}
	expires := time.Date(2027, 11, 1, 0, 0, 0, 0, time.UTC)
	for i, renew := range []bool{true, false} {
		r := DomainRegistration{Domain: fmt.Sprintf("registered%d.example", i), AccountID: 123, RegistrarID: "reg_1", ZoneID: "zone_1", Expires: expires, AutoRenew: renew}
		if err := s.AddDomainRegistration(r); err != nil {
			t.Fatal(err)
		}
		if err := s.AddDomainRegistration(r); err == nil {
			t.Fatal("duplicate registration accepted")
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if c, h, err := s.DomainContact(123); err != nil || h != "contact-1" || c.HouseNumber != "12" {
		t.Fatalf("contact after reopen: %+v %q %v", c, h, err)
	}
	if row, err := s.DomainPurchase(p.ID); err != nil || row == nil || row.State != PurchaseRegistering {
		t.Fatalf("purchase after reopen: %+v, %v", row, err)
	}
	p.ID = "dp_0000000000000002"
	if err := s.CreateDomainPurchase(p); !errors.Is(err, ErrDomainPurchaseLive) {
		t.Fatalf("index after reopen: %v", err)
	}
	for i, wantRenew := range []bool{true, false} {
		var account, expiry, created int64
		var registrarID, zoneID string
		var renew bool
		err := s.db.QueryRow(`SELECT account_id, registrar_id, zone_id, expires_at, auto_renew, created_at FROM domain_registrations WHERE domain = ?`, fmt.Sprintf("registered%d.example", i)).Scan(&account, &registrarID, &zoneID, &expiry, &renew, &created)
		if err != nil || account != 123 || registrarID != "reg_1" || zoneID != "zone_1" || expiry != expires.Unix() || renew != wantRenew || created == 0 {
			t.Fatalf("registration: %d %q %q %d %v %d %v", account, registrarID, zoneID, expiry, renew, created, err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO domain_registrations (domain, account_id, registrar_id, zone_id, expires_at, created_at) VALUES ('default.example', 123, '', '', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	var renew sql.NullBool
	if err := s.db.QueryRow(`SELECT auto_renew FROM domain_registrations WHERE domain = 'default.example'`).Scan(&renew); err != nil || !renew.Valid || !renew.Bool {
		t.Fatalf("default renewal: %+v %v", renew, err)
	}
}

func TestDomainPurchaseClaimGate(t *testing.T) {
	s := openGatedStore(t)
	seedGateApp(t, s)
	if err := s.SetDomainContact(gateAcct, registrar.Contact{FirstName: "Jane"}, "contact-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddDomainRegistration(DomainRegistration{Domain: "shop.example", AccountID: gateAcct, AutoRenew: true}); err != nil {
		t.Fatal(err)
	}
	p := DomainPurchase{ID: "dp_0000000000000001", AccountID: gateAcct, App: gateScope.App, Domain: "shop.example", State: PurchaseAwaitingPayment}
	requireDenied(t, "purchase without permit", s.CreateDomainPurchase(p))
	if err := s.withClaimSQL(gateCtx(t), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error { return v.CreateDomainPurchase(p) }); err != nil {
		t.Fatal(err)
	}
	requireDenied(t, "advance without permit", s.AdvanceDomainPurchase(p.ID, p.State, PurchaseAuthorised, nil))
	if err := s.withClaimSQL(gateCtx(t), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		return v.AdvanceDomainPurchase(p.ID, p.State, PurchaseAuthorised, func(row *DomainPurchase) { row.PaymentIntent = "pi_1" })
	}); err != nil {
		t.Fatal(err)
	}
	row, err := s.DomainPurchase(p.ID)
	if err != nil || row == nil || row.State != PurchaseAuthorised || row.PaymentIntent != "pi_1" {
		t.Fatalf("gated purchase: %+v, %v", row, err)
	}
}

func savedTestContact(first string) registrar.Contact {
	return registrar.Contact{FirstName: first, LastName: "Doe", Email: first + "@example.com", PhoneCountryCode: "353", Phone: "123456789",
		Street: "Main Street", HouseNumber: "12", City: "Dublin", PostalCode: "D01TEST", Country: "IE"}
}

func TestSavedContactsOrderAndAccountScope(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	base := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	if _, err := s.AddSavedContact(ctx, 1, registrar.Contact{FirstName: "Half"}, base); err == nil {
		t.Fatal("invalid contact saved")
	}
	var ids []string
	for i, name := range []string{"alpha", "bravo", "charlie", "delta"} {
		c, err := s.AddSavedContact(ctx, 1, savedTestContact(name), base.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`^dc_[0-9a-f]{12}$`).MatchString(c.ID) || c.AccountID != 1 || c.Version != 1 || c.RegistrarHandle != "" ||
			!c.LastUsed.IsZero() || !c.CreatedAt.Equal(base.Add(time.Duration(i)*time.Minute)) || c.Contact != savedTestContact(name) {
			t.Fatalf("added: %+v", c)
		}
		ids = append(ids, c.ID)
	}
	other, err := s.AddSavedContact(ctx, 2, savedTestContact("other"), base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// bravo used last, alpha before it; charlie and delta never used: newest first.
	if err := s.TouchSavedContact(ctx, 1, ids[0], base.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchSavedContact(ctx, 1, ids[1], base.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchSavedContact(ctx, 1, other.ID, base.Add(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	list, err := s.SavedContacts(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range list {
		got = append(got, c.Contact.FirstName)
	}
	if want := []string{"bravo", "alpha", "delta", "charlie"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if !list[0].LastUsed.Equal(base.Add(3 * time.Hour)) {
		t.Fatalf("last used: %+v", list[0])
	}
	if c, err := s.SavedContact(ctx, 1, other.ID); err != nil || c != nil {
		t.Fatalf("another account's contact: %+v, %v", c, err)
	}
	if c, err := s.SavedContact(ctx, 1, "dc_000000000000"); err != nil || c != nil {
		t.Fatalf("missing contact: %+v, %v", c, err)
	}
	if c, err := s.SavedContact(ctx, 2, other.ID); err != nil || c == nil || !c.LastUsed.IsZero() || c.Contact.FirstName != "other" {
		t.Fatalf("other account touched across accounts or missing: %+v, %v", c, err)
	}
	if err := s.EditSavedContact(ctx, 1, other.ID, savedTestContact("stolen")); !errors.Is(err, ErrSavedContactNotFound) {
		t.Fatalf("cross-account edit: %v", err)
	}
	if err := s.RemoveSavedContact(ctx, 1, other.ID); !errors.Is(err, ErrSavedContactNotFound) {
		t.Fatalf("cross-account remove: %v", err)
	}
	if list, err := s.SavedContacts(ctx, 2); err != nil || len(list) != 1 || list[0].Contact.FirstName != "other" {
		t.Fatalf("other account list: %+v, %v", list, err)
	}
	if err := s.RemoveSavedContact(ctx, 1, ids[0]); err != nil {
		t.Fatal(err)
	}
	if list, err := s.SavedContacts(ctx, 1); err != nil || len(list) != 3 {
		t.Fatalf("after remove: %+v, %v", list, err)
	}
}

func TestEditSavedContactBumpsVersionClearsHandle(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	c, err := s.AddSavedContact(ctx, 1, savedTestContact("jane"), now)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.SetSavedContactHandle(ctx, 1, c.ID, 1, "handle-1"); err != nil || !ok {
		t.Fatalf("set handle: %v, %v", ok, err)
	}
	if err := s.TouchSavedContact(ctx, 1, c.ID, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.EditSavedContact(ctx, 1, c.ID, registrar.Contact{FirstName: "Half"}); err == nil {
		t.Fatal("invalid edit accepted")
	}
	edited := savedTestContact("janet")
	if err := s.EditSavedContact(ctx, 1, c.ID, edited); err != nil {
		t.Fatal(err)
	}
	got, err := s.SavedContact(ctx, 1, c.ID)
	if err != nil || got == nil {
		t.Fatalf("after edit: %+v, %v", got, err)
	}
	if got.Version != 2 || got.RegistrarHandle != "" || got.Contact != edited || !got.CreatedAt.Equal(now) || !got.LastUsed.Equal(now.Add(time.Hour)) {
		t.Fatalf("after edit: %+v", got)
	}
	if err := s.EditSavedContact(ctx, 1, c.ID, edited); err != nil {
		t.Fatal(err)
	}
	if got, err := s.SavedContact(ctx, 1, c.ID); err != nil || got.Version != 3 {
		t.Fatalf("second edit: %+v, %v", got, err)
	}
	if err := s.EditSavedContact(ctx, 1, "dc_000000000000", edited); !errors.Is(err, ErrSavedContactNotFound) {
		t.Fatalf("missing edit: %v", err)
	}
}

func TestSetSavedContactHandleIsConditional(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	c, err := s.AddSavedContact(ctx, 1, savedTestContact("jane"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EditSavedContact(ctx, 1, c.ID, savedTestContact("janet")); err != nil {
		t.Fatal(err)
	}
	// A purchase that froze version 1 mints a handle after the edit: refused.
	if ok, err := s.SetSavedContactHandle(ctx, 1, c.ID, 1, "stale"); err != nil || ok {
		t.Fatalf("stale version: %v, %v", ok, err)
	}
	if got, _ := s.SavedContact(ctx, 1, c.ID); got.RegistrarHandle != "" || got.Version != 2 {
		t.Fatalf("stale write changed row: %+v", got)
	}
	if ok, err := s.SetSavedContactHandle(ctx, 2, c.ID, 2, "cross"); err != nil || ok {
		t.Fatalf("other account: %v, %v", ok, err)
	}
	if ok, err := s.SetSavedContactHandle(ctx, 1, c.ID, 2, "first"); err != nil || !ok {
		t.Fatalf("matching version: %v, %v", ok, err)
	}
	if ok, err := s.SetSavedContactHandle(ctx, 1, c.ID, 2, "second"); err != nil || ok {
		t.Fatalf("existing handle: %v, %v", ok, err)
	}
	if got, _ := s.SavedContact(ctx, 1, c.ID); got.RegistrarHandle != "first" || got.Version != 2 {
		t.Fatalf("handle: %+v", got)
	}
}

// seedLegacyDomainState writes what a console.db from before saved contacts
// holds: a domain_contacts row, registrations with no registrant, and the
// purchases they came from. It clears the backfill marker the open just wrote.
func seedLegacyDomainState(t *testing.T, s *Store) (registered, done registrar.Contact) {
	t.Helper()
	if err := s.SetDomainContact(123, savedTestContact("legacy"), "contact-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM domain_meta WHERE key = 'saved_contacts_backfilled'`); err != nil {
		t.Fatal(err)
	}
	registered, done = savedTestContact("registered"), savedTestContact("done")
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	purchases := []DomainPurchase{
		{ID: "dp_0000000000000001", AccountID: 123, Domain: "one.example", State: PurchaseRegistered, CreatedAt: t0, purchaseDetails: purchaseDetails{Contact: registered, OwnerHandle: "contact-1"}},
		{ID: "dp_0000000000000002", AccountID: 123, Domain: "two.example", State: PurchaseFailed, CreatedAt: t0, purchaseDetails: purchaseDetails{Contact: savedTestContact("older")}},
		{ID: "dp_0000000000000003", AccountID: 123, Domain: "two.example", State: PurchaseDone, CreatedAt: t0.Add(time.Hour), purchaseDetails: purchaseDetails{Contact: done}},
		{ID: "dp_0000000000000004", AccountID: 123, Domain: "two.example", State: PurchaseExpired, CreatedAt: t0.Add(2 * time.Hour)},
		{ID: "dp_0000000000000005", AccountID: 456, Domain: "two.example", State: PurchaseFailed, CreatedAt: t0.Add(3 * time.Hour), purchaseDetails: purchaseDetails{Contact: savedTestContact("stranger")}},
	}
	for _, p := range purchases {
		if err := s.CreateDomainPurchase(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"one.example", "two.example", "three.example"} {
		if err := s.AddDomainRegistration(DomainRegistration{Domain: d, AccountID: 123, RegistrarID: "reg_" + d, ZoneID: "zone", Expires: t0.AddDate(1, 0, 0)}); err != nil {
			t.Fatal(err)
		}
	}
	if n := countWhere(t, s, "domain_registrations", "registrant = '{}'"); n != 3 {
		t.Fatalf("registrations without registrant = %d, want 3", n)
	}
	return registered, done
}

func TestMigrateDomainsBackfillsContactsAndRegistrant(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	before, err := s.SavedContacts(ctx, 123)
	if err != nil || len(before) != 0 {
		t.Fatalf("fresh store: %+v, %v", before, err)
	}
	registered, done := seedLegacyDomainState(t, s)
	for i := 0; i < 2; i++ {
		if err := s.migrateDomains(); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.SavedContacts(ctx, 123)
	if err != nil || len(list) != 1 {
		t.Fatalf("saved contacts: %+v, %v", list, err)
	}
	c := list[0]
	if c.RegistrarHandle != "contact-1" || c.Version != 1 || c.Contact != savedTestContact("legacy") || c.LastUsed.IsZero() || c.AccountID != 123 {
		t.Fatalf("backfilled contact: %+v", c)
	}
	for domain, want := range map[string]registrar.Contact{"one.example": registered, "two.example": done, "three.example": {}} {
		r, err := s.DomainRegistrationFor(ctx, 123, domain)
		if err != nil || r == nil || r.Registrant != want {
			t.Fatalf("%s registrant: %+v, %v; want %+v", domain, r, err, want)
		}
	}
	// Purchases are not rewritten: a legacy purchase keeps its own frozen copy.
	if p, err := s.DomainPurchase("dp_0000000000000001"); err != nil || p.ContactID != "" || p.ContactVersion != 0 || p.OwnerHandle != "contact-1" || p.Contact != registered {
		t.Fatalf("legacy purchase: %+v, %v", p, err)
	}
	if c, h, err := s.DomainContact(123); err != nil || h != "contact-1" || c.FirstName != "legacy" {
		t.Fatalf("domain_contacts stays: %+v %q %v", c, h, err)
	}
}

func TestMigratedContactRemovalSurvivesReopen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "console.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	seedLegacyDomainState(t, s)
	if err := s.migrateDomains(); err != nil {
		t.Fatal(err)
	}
	list, err := s.SavedContacts(ctx, 123)
	if err != nil || len(list) != 1 {
		t.Fatalf("saved contacts: %+v, %v", list, err)
	}
	if err := s.RemoveSavedContact(ctx, 123, list[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	if list, err := s.SavedContacts(ctx, 123); err != nil || len(list) != 0 {
		t.Fatalf("removed contact came back: %+v, %v", list, err)
	}
}

// TestBackfillSkipsMalformedPurchaseDetails: a purchase whose details do
// not parse is logged and skipped by the registrant backfill; the store
// still opens, and the other registrations are backfilled (the next
// readable purchase of the same domain, if any, supplies the contact).
func TestBackfillSkipsMalformedPurchaseDetails(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "console.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	registered, done := seedLegacyDomainState(t, s)
	// two.example's newest purchase, and three.example's only one, are
	// malformed.
	if _, err := s.db.Exec(`UPDATE domain_purchases SET details = '{not json' WHERE id = 'dp_0000000000000004'`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateDomainPurchase(DomainPurchase{ID: "dp_0000000000000006", AccountID: 123, Domain: "three.example", State: PurchaseFailed,
		CreatedAt: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE domain_purchases SET details = '[' WHERE id = 'dp_0000000000000006'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(path); err != nil {
		t.Fatalf("a malformed purchase row stopped the store opening: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	for domain, want := range map[string]registrar.Contact{"one.example": registered, "two.example": done, "three.example": {}} {
		r, err := s.DomainRegistrationFor(ctx, 123, domain)
		if err != nil || r == nil || r.Registrant != want {
			t.Fatalf("%s registrant: %+v, %v; want %+v", domain, r, err, want)
		}
	}
}

func TestDomainObligations(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	jane := savedTestContact("jane")
	for _, r := range []DomainRegistration{
		{Domain: "zed.example", AccountID: 1, Registrant: jane},
		{Domain: "alpha.example", AccountID: 1},
		{Domain: "dup.example", AccountID: 1},
		{Domain: "theirs.example", AccountID: 2},
	} {
		if err := s.AddDomainRegistration(r); err != nil {
			t.Fatal(err)
		}
	}
	for i, p := range []DomainPurchase{
		{Domain: "live.example", AccountID: 1, State: PurchaseAwaitingPayment, CreatedAt: t0, purchaseDetails: purchaseDetails{ContactID: "dc_000000000001", ContactVersion: 3}},
		{Domain: "dup.example", AccountID: 1, State: PurchaseRegistered, CreatedAt: t0.Add(time.Hour)},
		{Domain: "gone.example", AccountID: 1, State: PurchaseFailed, CreatedAt: t0.Add(2 * time.Hour)},
		{Domain: "finished.example", AccountID: 1, State: PurchaseDone, CreatedAt: t0.Add(3 * time.Hour)},
		{Domain: "other.example", AccountID: 2, State: PurchaseAuthorised, CreatedAt: t0.Add(4 * time.Hour)},
	} {
		p.ID = fmt.Sprintf("dp_%016x", i+1)
		if err := s.CreateDomainPurchase(p); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.DomainObligations(ctx, 1)
	if want := []string{"alpha.example", "dup.example", "live.example", "zed.example"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("obligations = %v, %v; want %v", got, err, want)
	}
	if got, err := s.DomainObligations(ctx, 3); err != nil || len(got) != 0 {
		t.Fatalf("empty account: %v, %v", got, err)
	}
	regs, err := s.DomainRegistrations(ctx, 1)
	if err != nil || len(regs) != 3 || regs[0].Domain != "alpha.example" || regs[1].Domain != "dup.example" || regs[2].Domain != "zed.example" || regs[2].Registrant != jane || regs[0].Registrant != (registrar.Contact{}) {
		t.Fatalf("registrations: %+v, %v", regs, err)
	}
	if r, err := s.DomainRegistrationFor(ctx, 1, "theirs.example"); err != nil || r != nil {
		t.Fatalf("another account's registration: %+v, %v", r, err)
	}
	if r, err := s.DomainRegistrationFor(ctx, 1, "missing.example"); err != nil || r != nil {
		t.Fatalf("missing registration: %+v, %v", r, err)
	}
	purchases, err := s.AccountDomainPurchases(ctx, 1)
	if err != nil || len(purchases) != 2 || purchases[0].Domain != "dup.example" || purchases[1].Domain != "live.example" {
		t.Fatalf("account purchases: %+v, %v", purchases, err)
	}
	if purchases[1].ContactID != "dc_000000000001" || purchases[1].ContactVersion != 3 {
		t.Fatalf("frozen contact reference: %+v", purchases[1])
	}
}

func TestAppLessPurchaseRowAllowedByGate(t *testing.T) {
	if !claimSQLTables["domain_purchases"].FreeWhenNoApp {
		t.Fatal("domain_purchases must be FreeWhenNoApp")
	}
	s := openGatedStore(t)
	seedGateApp(t, s)
	// A "Not yet" purchase names no app: it is not app-scoped, so no permit is needed.
	p := DomainPurchase{ID: "dp_0000000000000001", AccountID: gateAcct, Domain: "shop.example", State: PurchaseAwaitingPayment}
	if err := s.CreateDomainPurchase(p); err != nil {
		t.Fatalf("app-less purchase: %v", err)
	}
	if err := s.AdvanceDomainPurchase(p.ID, p.State, PurchaseAuthorised, func(row *DomainPurchase) { row.PaymentIntent = "pi_1" }); err != nil {
		t.Fatalf("app-less advance: %v", err)
	}
	requireDenied(t, "pointing a purchase at an app without a permit",
		s.AdvanceDomainPurchase(p.ID, PurchaseAuthorised, PurchaseZoneReady, func(row *DomainPurchase) { row.App = gateScope.App }))
	withApp := DomainPurchase{ID: "dp_0000000000000002", AccountID: gateAcct, App: gateScope.App, Domain: "blog.example", State: PurchaseAwaitingPayment}
	requireDenied(t, "app purchase without permit", s.CreateDomainPurchase(withApp))
	if row, err := s.DomainPurchase(p.ID); err != nil || row == nil || row.App != "" || row.State != PurchaseAuthorised {
		t.Fatalf("app-less row: %+v, %v", row, err)
	}
}
