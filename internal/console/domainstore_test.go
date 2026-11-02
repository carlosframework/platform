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
