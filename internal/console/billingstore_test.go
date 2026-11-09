package console

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

var billingNow = time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)

func TestNotePriceBook(t *testing.T) {
	s := openTestStore(t)
	if err := s.NotePriceBook("example-v1", "aaaaaaaaaaaa", "draft", billingNow); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := s.NotePriceBook("example-v1", "aaaaaaaaaaaa", "draft", billingNow.Add(time.Hour)); err != nil {
		t.Fatalf("same digest again: %v", err)
	}
	if err := s.NotePriceBook("example-v1", "bbbbbbbbbbbb", "approved", billingNow); !errors.Is(err, ErrPriceBookEdited) {
		t.Fatalf("same version, other digest: %v, want ErrPriceBookEdited", err)
	}
	if err := s.NotePriceBook("example-v2", "bbbbbbbbbbbb", "approved", billingNow); err != nil {
		t.Fatalf("second version: %v", err)
	}
	var first int64
	if err := s.db.QueryRow(`SELECT first_seen FROM billing_price_books WHERE version = 'example-v1'`).Scan(&first); err != nil || first != billingNow.Unix() {
		t.Errorf("first_seen = %d, %v; want the first start", first, err)
	}
}

func TestBillingCustomerIsUnique(t *testing.T) {
	st, ids := planStore(t, "bab", "bdk")
	if err := st.SetBillingCustomer(ids["bab"], "cus_1", billingNow); err != nil {
		t.Fatal(err)
	}
	if err := st.SetBillingCustomer(ids["bab"], "cus_1", billingNow); err != nil {
		t.Errorf("same customer again: %v", err)
	}
	if err := st.SetBillingCustomer(ids["bdk"], "cus_1", billingNow); err == nil {
		t.Error("cus_1 bound to a second account")
	}
	if err := st.SetBillingCustomer(ids["bab"], "cus_2", billingNow); err == nil {
		t.Error("an account's customer replaced")
	}
	b, err := st.BillingAccountByCustomer("cus_1")
	if err != nil || b == nil || b.AccountID != ids["bab"] {
		t.Fatalf("BillingAccountByCustomer = %+v, %v", b, err)
	}
	if b, err := st.BillingAccountByCustomer("cus_none"); b != nil || err != nil {
		t.Errorf("unknown customer = %+v, %v", b, err)
	}
	if b, err := st.BillingAccount(ids["bdk"]); b != nil || err != nil {
		t.Errorf("account with no billing row = %+v, %v", b, err)
	}
}

func TestBillingStateRoundTrips(t *testing.T) {
	st, ids := planStore(t, "bab")
	if err := st.SetBillingCustomer(ids["bab"], "cus_1", billingNow); err != nil {
		t.Fatal(err)
	}
	want := billingAccount{
		AccountID: ids["bab"], Customer: "cus_1", Subscription: "sub_1", ProviderStatus: "past_due",
		State: billing.StatePaid, Book: "example-v1", Currency: "usd",
		PeriodEnd: billingNow.AddDate(1, 0, 0), CancelAtPeriodEnd: true,
		PaidPacks: map[string]int{"apps": 3}, PaidPeriodEnd: billingNow.AddDate(1, 0, 0), SyncedAt: billingNow,
		Plan: "community", Seats: 11, PaidSeats: 14, Live: true, Collecting: true, PendingUpdate: true,
		PendingExpires: billingNow.Add(23 * time.Hour), SeatsCheckedAt: billingNow.Add(-time.Hour),
		SeatDriftAt: billingNow.Add(-2 * time.Hour), SeatDriftMembers: 9, CustomerAttempt: 2,
		CustomerPrepared: &billing.Prepared{Kind: billing.PreparedCustomer, Method: "POST", Path: "/v1/customers",
			Body: []byte("metadata[account]=bab&\x00\xff"), Key: "customer:bab:2"},
		CustomerFirstSentAt: billingNow.Add(-3 * time.Minute),
	}
	put := want
	put.Customer = "cus_ignored" // PutBillingState writes every column but the customer
	if err := st.PutBillingState(put); err != nil {
		t.Fatal(err)
	}
	got, err := st.BillingAccount(ids["bab"])
	if err != nil || got == nil {
		t.Fatalf("BillingAccount = %v, %v", got, err)
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("round trip:\n got %+v\nwant %+v", *got, want)
	}
	live, err := st.LiveBillingAccounts(0, 10)
	if err != nil || len(live) != 1 || live[0].AccountID != ids["bab"] {
		t.Errorf("LiveBillingAccounts = %+v, %v", live, err)
	}
	put.State = billing.StateEnded
	if err := st.PutBillingState(put); err != nil {
		t.Fatal(err)
	}
	if live, err := st.LiveBillingAccounts(0, 10); err != nil || len(live) != 0 {
		t.Errorf("ended: LiveBillingAccounts = %+v, %v", live, err)
	}
}

func TestBillingAccountAnnualRoundTrip(t *testing.T) {
	st, ids := planStore(t, "bab")
	if err := st.SetBillingCustomer(ids["bab"], "cus_1", billingNow); err != nil {
		t.Fatal(err)
	}
	b, err := st.BillingAccount(ids["bab"])
	if err != nil || b == nil || b.Annual != -1 || !b.FactsReadAt.IsZero() {
		t.Fatalf("fresh row = %+v, %v; want Annual -1 and no facts read", b, err)
	}
	if b.Billable || b.RenewalFailing {
		t.Fatalf("fresh row = %+v; want not billable, no failing renewal", b)
	}
	b.Annual, b.FactsReadAt, b.Billable, b.RenewalFailing = 2400, billingNow, true, true
	if err := st.PutBillingState(*b); err != nil {
		t.Fatal(err)
	}
	got, err := st.BillingAccount(ids["bab"])
	if err != nil || got.Annual != 2400 || !got.FactsReadAt.Equal(billingNow) || !got.Billable || !got.RenewalFailing {
		t.Fatalf("after put = %+v, %v; want Annual 2400 read at %v", got, err, billingNow)
	}
}

func TestLiveBillingAccountsPagesAndSkipsDeleted(t *testing.T) {
	st, ids := planStore(t, "bab", "bdk", "bdm")
	for i, sqid := range []string{"bab", "bdk", "bdm"} {
		if err := st.SetBillingCustomer(ids[sqid], "cus_"+sqid, billingNow); err != nil {
			t.Fatal(err)
		}
		if err := st.PutBillingState(billingAccount{AccountID: ids[sqid], Subscription: "sub_" + sqid, State: billing.StatePending, PaidPacks: map[string]int{}}); err != nil {
			t.Fatal(err, i)
		}
	}
	if _, err := st.db.Exec(`UPDATE accounts SET deleted_at = 1 WHERE id = ?`, ids["bdk"]); err != nil {
		t.Fatal(err)
	}
	page, err := st.LiveBillingAccounts(0, 1)
	if err != nil || len(page) != 1 || page[0].AccountID != ids["bab"] {
		t.Fatalf("page 1 = %+v, %v", page, err)
	}
	page, err = st.LiveBillingAccounts(page[0].AccountID, 5)
	if err != nil || len(page) != 1 || page[0].AccountID != ids["bdm"] {
		t.Fatalf("page 2 = %+v, %v", page, err)
	}
}

func TestOneOpenProblemPerReason(t *testing.T) {
	st, ids := planStore(t, "bab")
	opened, err := st.OpenBillingProblem(ids["bab"], "sub_1", problemUnrecognised, "price x is not in the price map", billingNow)
	if err != nil || !opened {
		t.Fatalf("first open = %v, %v", opened, err)
	}
	if opened, err := st.OpenBillingProblem(ids["bab"], "sub_1", problemUnrecognised, "again", billingNow); err != nil || opened {
		t.Fatalf("second open = %v, %v; want false", opened, err)
	}
	if opened, err := st.OpenBillingProblem(ids["bab"], "sub_1", problemSecondSubscription, "", billingNow); err != nil || !opened {
		t.Fatalf("another reason = %v, %v", opened, err)
	}
	open, err := st.BillingProblems(false)
	if err != nil || len(open) != 2 {
		t.Fatalf("open problems = %+v, %v", open, err)
	}
	id := open[1].ID // newest first: the unrecognised one is second
	if open[1].Reason != problemUnrecognised {
		t.Fatalf("order = %+v", open)
	}
	if err := st.CloseBillingProblem(id, "op@example.com", "refunded and cancelled", billingNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.CloseBillingProblem(id, "op@example.com", "again", billingNow); err == nil {
		t.Error("closed twice")
	}
	p, err := st.BillingProblem(id)
	if err != nil || p == nil || p.ClosedBy != "op@example.com" || p.Note != "refunded and cancelled" || !p.ClosedAt.Equal(billingNow.Add(time.Hour)) {
		t.Errorf("closed problem = %+v, %v", p, err)
	}
	if opened, err := st.OpenBillingProblem(ids["bab"], "sub_1", problemUnrecognised, "", billingNow); err != nil || !opened {
		t.Fatalf("open after close = %v, %v", opened, err)
	}
	if open, _ := st.BillingProblems(false); len(open) != 2 {
		t.Errorf("open problems = %d, want 2", len(open))
	}
	if all, _ := st.BillingProblems(true); len(all) != 3 {
		t.Errorf("all problems = %d, want 3", len(all))
	}
	if p, err := st.BillingProblem(9999); p != nil || err != nil {
		t.Errorf("unknown problem = %+v, %v", p, err)
	}
}

func testIntent(accountID int64, id string) checkoutIntent {
	return checkoutIntent{
		AccountID: accountID, ID: id, Book: "example-v1", Plan: "community", Currency: "usd", Seats: 12,
		Packs: map[string]int{"apps": 2, "email": 1},
		Prepared: billing.Prepared{Kind: billing.PreparedCheckout, Method: "POST", Path: "/v1/checkout/sessions",
			Body: []byte("line_items[0][quantity]=12&metadata[intent]=" + id + "&\x00\xfe\xff\r\n"), Key: "checkout:" + id},
		State: intentCreating, CreatedAt: billingNow, ExpiresAt: billingNow.Add(time.Hour), FirstSentAt: billingNow.Add(time.Second),
	}
}

func TestCheckoutIntentRoundTrip(t *testing.T) {
	st, ids := planStore(t, "bab", "bdk")
	want := testIntent(ids["bab"], "ci_1")
	if err := st.PutCheckoutIntent(want); err != nil {
		t.Fatal(err)
	}
	got, err := st.CheckoutIntent(ids["bab"])
	if err != nil || got == nil {
		t.Fatalf("CheckoutIntent = %v, %v", got, err)
	}
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", *got, want)
	}
	if !bytes.Equal(got.Prepared.Body, want.Prepared.Body) {
		t.Fatalf("prepared body changed: %q", got.Prepared.Body)
	}
	// The create answered: open, with a session; then an expiry is prepared.
	want.Session, want.URL, want.State = "cs_1", "https://pay.example.com/cs_1", intentOpen
	if err := st.PutCheckoutIntent(want); err != nil {
		t.Fatal(err)
	}
	want.ExpirePrepared = &billing.Prepared{Kind: billing.PreparedExpire, Method: "POST", Path: "/v1/checkout/sessions/cs_1/expire",
		Body: []byte{}, Key: "expire:ci_1"}
	want.ReturnedAt = billingNow.Add(10 * time.Minute)
	if err := st.PutCheckoutIntent(want); err != nil {
		t.Fatal(err)
	}
	got, err = st.CheckoutIntentBySession("cs_1")
	if err != nil || got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("CheckoutIntentBySession = %+v, %v\nwant %+v", got, err, want)
	}
	if !bytes.Equal(got.Prepared.Body, want.Prepared.Body) || got.ExpirePrepared == nil || got.ExpirePrepared.Key != "expire:ci_1" {
		t.Fatalf("prepared requests changed: %+v %+v", got.Prepared, got.ExpirePrepared)
	}
	for _, s := range []string{"", "cs_none"} {
		if got, err := st.CheckoutIntentBySession(s); got != nil || err != nil {
			t.Errorf("session %q = %+v, %v", s, got, err)
		}
	}
	if got, err := st.CheckoutIntent(ids["bdk"]); got != nil || err != nil {
		t.Errorf("no intent = %+v, %v", got, err)
	}

	// A prepared request is never edited, and an outstanding intent is
	// never replaced.
	edited := want
	edited.Prepared.Body = append([]byte(nil), want.Prepared.Body...)
	edited.Prepared.Body[0] = 'X'
	if err := st.PutCheckoutIntent(edited); err == nil {
		t.Error("the create's prepared bytes were edited")
	}
	edited = want
	edited.ExpirePrepared = &billing.Prepared{Kind: billing.PreparedExpire, Method: "POST", Path: "/v1/checkout/sessions/cs_1/expire", Key: "expire:other"}
	if err := st.PutCheckoutIntent(edited); err == nil {
		t.Error("the expiry's prepared request was edited")
	}
	if err := st.PutCheckoutIntent(testIntent(ids["bab"], "ci_2")); err == nil {
		t.Error("an open intent was replaced")
	}
	// The session belongs to one intent.
	other := testIntent(ids["bdk"], "ci_3")
	other.Session = "cs_1"
	if err := st.PutCheckoutIntent(other); err == nil {
		t.Error("two intents share a session")
	}
	other.Session = ""
	if err := st.PutCheckoutIntent(other); err != nil {
		t.Fatal(err)
	}

	list, err := st.NonTerminalCheckoutIntents(10)
	if err != nil || len(list) != 2 {
		t.Fatalf("NonTerminalCheckoutIntents = %+v, %v", list, err)
	}
	if list, err := st.NonTerminalCheckoutIntents(1); err != nil || len(list) != 1 {
		t.Fatalf("limit 1: %d, %v", len(list), err)
	}
	// Terminal: history, so a new intent may take its place.
	want.State, want.ResolvedAt = intentExpired, billingNow.Add(20*time.Minute)
	if err := st.PutCheckoutIntent(want); err != nil {
		t.Fatal(err)
	}
	list, _ = st.NonTerminalCheckoutIntents(10)
	if len(list) != 1 || list[0].ID != "ci_3" {
		t.Fatalf("after expiry: %+v", list)
	}
	next := testIntent(ids["bab"], "ci_4")
	if err := st.PutCheckoutIntent(next); err != nil {
		t.Fatalf("new intent after a terminal one: %v", err)
	}
	if got, _ := st.CheckoutIntent(ids["bab"]); got == nil || got.ID != "ci_4" || got.Session != "" {
		t.Fatalf("replacement = %+v", got)
	}
	if got, _ := st.CheckoutIntentBySession("cs_1"); got != nil {
		t.Fatalf("the replaced intent's session still resolves: %+v", got)
	}
}

func TestIntentTerminal(t *testing.T) {
	for state, want := range map[string]bool{
		intentCreating: false, intentOpen: false,
		intentCompleted: true, intentExpired: true, intentAbandoned: true,
	} {
		if got := intentTerminal(&checkoutIntent{State: state}); got != want {
			t.Errorf("intentTerminal(%q) = %v, want %v", state, got, want)
		}
	}
}

func TestBillingHouseOnOff(t *testing.T) {
	st, ids := planStore(t, "bab", "bdk")
	if on, err := st.BillingHouse(ids["bab"]); on || err != nil {
		t.Fatalf("initially = %v, %v", on, err)
	}
	if err := st.SetBillingHouse(ids["bab"], true, "ops@example.com", "staff account", billingNow); err != nil {
		t.Fatal(err)
	}
	if on, err := st.BillingHouse(ids["bab"]); !on || err != nil {
		t.Fatalf("on = %v, %v", on, err)
	}
	if on, _ := st.BillingHouse(ids["bdk"]); on {
		t.Fatal("house leaked to another account")
	}
	// Setting it again records who set it last.
	if err := st.SetBillingHouse(ids["bab"], true, "lead@example.com", "still staff", billingNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var by, note string
	var at int64
	if err := st.db.QueryRow(`SELECT set_by, note, set_at FROM billing_house WHERE account_id = ?`, ids["bab"]).Scan(&by, &note, &at); err != nil {
		t.Fatal(err)
	}
	if by != "lead@example.com" || note != "still staff" || at != billingNow.Add(time.Hour).Unix() {
		t.Fatalf("row = %q %q %d", by, note, at)
	}
	if err := st.SetBillingHouse(ids["bab"], false, "ops@example.com", "left", billingNow); err != nil {
		t.Fatal(err)
	}
	if on, err := st.BillingHouse(ids["bab"]); on || err != nil {
		t.Fatalf("off = %v, %v", on, err)
	}
	if err := st.SetBillingHouse(ids["bab"], false, "ops@example.com", "again", billingNow); err != nil {
		t.Fatalf("off twice: %v", err)
	}
}

func TestRetirementRowsExpire(t *testing.T) {
	st, ids := planStore(t, "bab", "bdk")
	if r, err := st.BillingRetiring(ids["bab"], billingNow); r || err != nil {
		t.Fatalf("initially = %v, %v", r, err)
	}
	if err := st.BeginBillingRetirement(ids["bab"], "owner@example.com", billingNow); err != nil {
		t.Fatal(err)
	}
	if r, err := st.BillingRetiring(ids["bab"], billingNow.Add(retirementTTL-time.Second)); !r || err != nil {
		t.Fatalf("within the hour = %v, %v", r, err)
	}
	if r, _ := st.BillingRetiring(ids["bdk"], billingNow); r {
		t.Fatal("retirement leaked to another account")
	}
	if r, err := st.BillingRetiring(ids["bab"], billingNow.Add(retirementTTL)); r || err != nil {
		t.Fatalf("after an hour = %v, %v", r, err)
	}
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM billing_retirements WHERE account_id = ?`, ids["bab"]).Scan(&n); err != nil || n != 0 {
		t.Fatalf("stale row not cleared: %d, %v", n, err)
	}
	// Begin again restarts the clock; End clears it.
	if err := st.BeginBillingRetirement(ids["bab"], "owner@example.com", billingNow); err != nil {
		t.Fatal(err)
	}
	if err := st.BeginBillingRetirement(ids["bab"], "owner@example.com", billingNow.Add(50*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if r, _ := st.BillingRetiring(ids["bab"], billingNow.Add(80*time.Minute)); !r {
		t.Fatal("a second begin did not restart the clock")
	}
	if err := st.EndBillingRetirement(ids["bab"]); err != nil {
		t.Fatal(err)
	}
	if r, _ := st.BillingRetiring(ids["bab"], billingNow); r {
		t.Fatal("ended retirement still retiring")
	}
	if err := st.EndBillingRetirement(ids["bab"]); err != nil {
		t.Fatalf("end twice: %v", err)
	}
}
