package console

import (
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
