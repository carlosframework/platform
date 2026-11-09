package billingtest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

func movementsAt(n int) []billing.Movement {
	out := make([]billing.Movement, n)
	// Seeded newest first, so the Fake has to order them itself.
	for i := range n {
		at := t0.Add(time.Duration(n-1-i) * time.Hour)
		out[i] = billing.Movement{ID: fmt.Sprintf("mv_%02d", n-1-i), Kind: billing.MovementCharge,
			Source: "ch_1", Charge: "ch_1", Amount: 1000, Fee: -45, Currency: "eur", At: at}
	}
	return out
}

func TestFakeMoneyMovementsWindowAndPages(t *testing.T) {
	ctx := context.Background()
	f := newFake(t)
	f.Movements = movementsAt(5) // at t0, t0+1h, ... t0+4h
	got, err := f.MoneyMovements(ctx, t0.Add(time.Hour), t0.Add(4*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range got {
		ids = append(ids, m.ID)
	}
	if fmt.Sprint(ids) != "[mv_01 mv_02 mv_03]" {
		t.Fatalf("window [t0+1h, t0+4h) = %v, want mv_01..mv_03 oldest first", ids)
	}
	if f.CallsBy["MoneyMovements"] != 1 {
		t.Fatalf("pages counted = %d, want 1", f.CallsBy["MoneyMovements"])
	}

	f = newFake(t)
	f.Movements = movementsAt(11)
	f.PageSize = 1
	if _, err := f.MoneyMovements(ctx, t0, t0.Add(24*time.Hour)); !errors.Is(err, billing.ErrIncomplete) {
		t.Fatalf("eleven one-movement pages: err = %v, want ErrIncomplete", err)
	}
	if f.CallsBy["MoneyMovements"] != billing.MaxListPages {
		t.Fatalf("pages counted = %d, want %d", f.CallsBy["MoneyMovements"], billing.MaxListPages)
	}

	f = newFake(t)
	f.Movements = movementsAt(10)
	f.PageSize = 1
	if got, err := f.MoneyMovements(ctx, t0, t0.Add(24*time.Hour)); err != nil || len(got) != 10 {
		t.Fatalf("ten one-movement pages: %d, %v; want all ten", len(got), err)
	}
}

func TestFakeChargePayments(t *testing.T) {
	ctx := context.Background()
	f := newFake(t)
	rec := billing.ChargeRecord{Captured: true, Charge: billing.Payment{Movement: "mv_1", Source: "ch_1", Kind: billing.PaymentSubscription,
		Reason: billing.ReasonFirst, Customer: "cus_1", Charge: "ch_1", Amount: 2800, Tax: 400, Currency: "eur"}}
	f.Charges = map[string]billing.ChargeRecord{"ch_1": rec}

	got, err := f.ChargePayments(ctx, "ch_1")
	if err != nil || !got.Captured || got.Charge.Movement != "mv_1" {
		t.Fatalf("ChargePayments(ch_1) = %+v, %v", got, err)
	}
	if _, err := f.ChargePayments(ctx, "ch_none"); !errors.Is(err, billing.ErrNotFound) {
		t.Fatalf("ChargePayments(ch_none) err = %v, want ErrNotFound", err)
	}

	f.Err = ErrInjected
	if _, err := f.MoneyMovements(ctx, t0, t0.Add(time.Hour)); !errors.Is(err, ErrInjected) {
		t.Fatalf("MoneyMovements under Err: %v", err)
	}
	if _, err := f.ChargePayments(ctx, "ch_1"); !errors.Is(err, ErrInjected) {
		t.Fatalf("ChargePayments under Err: %v", err)
	}
}

func TestFakeParsesPaymentEvent(t *testing.T) {
	f := newFake(t)
	h := http.Header{}
	h.Set("Fake-Signature", "ok")
	ev, err := f.ParseEvent([]byte(`{"id":"evt_1","kind":"payment","object":"ch_1","live":true}`), h, t0)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Kind != billing.EventPayment || ev.Object != "ch_1" || !ev.LiveMode {
		t.Fatalf("event = %+v", ev)
	}
}

func TestFakeMoneyErrAndChargeErr(t *testing.T) {
	ctx := context.Background()
	f := newFake(t)
	rec := billing.ChargeRecord{Captured: true, Charge: billing.Payment{Movement: "mv_1", Source: "ch_1", Charge: "ch_1"}}
	f.Charges = map[string]billing.ChargeRecord{"ch_1": rec, "ch_2": rec}
	f.Movements = movementsAt(2)

	// ChargeErr fails one charge only.
	f.ChargeErr = map[string]error{"ch_2": ErrInjected}
	if _, err := f.ChargePayments(ctx, "ch_2"); !errors.Is(err, ErrInjected) {
		t.Fatalf("ChargePayments(ch_2) under ChargeErr: %v", err)
	}
	if _, err := f.ChargePayments(ctx, "ch_1"); err != nil {
		t.Fatalf("ChargePayments(ch_1) beside ChargeErr: %v", err)
	}
	if f.CallsBy["ChargePayments"] != 2 {
		t.Fatalf("ChargePayments counted %d, want 2", f.CallsBy["ChargePayments"])
	}
	f.ChargeErr = nil

	// MoneyErr fails the two money reads and nothing else.
	f.MoneyErr = ErrInjected
	if _, err := f.MoneyMovements(ctx, t0, t0.Add(24*time.Hour)); !errors.Is(err, ErrInjected) {
		t.Fatalf("MoneyMovements under MoneyErr: %v", err)
	}
	if f.CallsBy["MoneyMovements"] != 1 {
		t.Fatalf("failed MoneyMovements counted %d, want 1", f.CallsBy["MoneyMovements"])
	}
	if _, err := f.ChargePayments(ctx, "ch_1"); !errors.Is(err, ErrInjected) {
		t.Fatalf("ChargePayments under MoneyErr: %v", err)
	}
	f.Subs["sub_1"] = &billing.Subscription{ID: "sub_1", Customer: "cus_1"}
	if _, err := f.Subscription(ctx, "sub_1"); err != nil {
		t.Fatalf("Subscription under MoneyErr: %v", err)
	}
}
