package billingtest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

func fakePaymentRequest() billing.PaymentCheckoutRequest {
	return billing.PaymentCheckoutRequest{AccountSqid: "bab", Customer: "cus_1", Currency: "eur", Amount: 1500, Description: "example.com", Reference: "purchase_1",
		SuccessURL: "https://console.example.com/done", CancelURL: "https://console.example.com/cancel", ExpiresAt: t0.Add(time.Hour), Key: "payment-key"}
}

func TestFakePaymentLifecycle(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(map[bool]string{false: "capture", true: "cancel"}[cancel], func(t *testing.T) {
			f := newFake(t)
			ctx := context.Background()
			prep, err := f.PreparePaymentCheckout(fakePaymentRequest())
			if err != nil {
				t.Fatal(err)
			}
			if f.Calls != 0 {
				t.Fatal("Prepare made a call")
			}
			res, err := f.Send(ctx, prep)
			if err != nil {
				t.Fatal(err)
			}
			if res.Payment == nil || res.Payment.Authorised || res.Payment.Status != "open" || res.Payment.IntentStatus != "" {
				t.Fatalf("open: %+v", res.Payment)
			}
			id := res.Payment.SessionID
			if _, err := f.CompletePaymentCheckout(id); err != nil {
				t.Fatal(err)
			}
			info, err := f.PaymentCheckout(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if !info.Authorised || info.Status != "complete" || info.IntentStatus != "requires_capture" || info.PaymentIntent == "" || info.Amount != 1500 || info.AmountTotal != 1500 || info.Currency != "eur" {
				t.Fatalf("authorised: %+v", info)
			}
			prepare := f.PrepareCapture
			status := "succeeded"
			if cancel {
				prepare = f.PrepareCancelPayment
				status = "canceled"
			}
			action, err := prepare(info.PaymentIntent, "action-key")
			if err != nil {
				t.Fatal(err)
			}
			f.LoseNextResponse = true
			if _, err := f.Send(ctx, action); !errors.Is(err, billing.ErrNoResponse) {
				t.Fatalf("lost: %v", err)
			}
			done, err := f.Send(ctx, action)
			if err != nil {
				t.Fatal(err)
			}
			if !done.Replayed || done.Payment == nil || done.Payment.Status != "" || done.Payment.IntentStatus != status || done.Payment.Amount != 0 || done.Payment.AmountTotal != 1500 {
				t.Fatalf("replay: %+v", done)
			}
			done.Payment.Status = "mutated"
			done.Payment.IntentStatus = "mutated"
			replay, err := f.Send(ctx, action)
			if err != nil || replay.Payment.Status != "" || replay.Payment.IntentStatus != status {
				t.Fatal("caller mutated stored answer")
			}
			info, err = f.PaymentCheckout(ctx, id)
			if err != nil || info.Authorised || info.Status != "complete" || info.IntentStatus != status {
				t.Fatalf("settled: %+v, %v", info, err)
			}
			if cancel {
				capture, err := f.PrepareCapture(info.PaymentIntent, "capture-after-cancel")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.Send(ctx, capture); !errors.Is(err, billing.ErrRefused) {
					t.Fatalf("capture after cancel: %v", err)
				}
			}
			replay, err = f.Send(ctx, prep)
			if err != nil || !replay.Replayed || replay.Payment.Status != "open" {
				t.Fatal("create replay was not frozen")
			}
		})
	}
}

func TestFakePaymentExpiryAndKeyMismatch(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	req := fakePaymentRequest()
	prep, err := f.PreparePaymentCheckout(req)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.Send(ctx, prep)
	if err != nil {
		t.Fatal(err)
	}
	req.Amount++
	different, err := f.PreparePaymentCheckout(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Send(ctx, different); !errors.Is(err, billing.ErrIdempotencyMismatch) {
		t.Fatalf("changed request: %v", err)
	}
	f.AdvanceProvider(time.Hour)
	info, err := f.PaymentCheckout(ctx, res.Payment.SessionID)
	if err != nil || info.Status != "expired" || info.IntentStatus != "" || info.Authorised {
		t.Fatalf("expired: %+v, %v", info, err)
	}
	if _, err := f.CompletePaymentCheckout(info.SessionID); !errors.Is(err, billing.ErrRefused) {
		t.Fatalf("completed expired session: %v", err)
	}
	if _, err := f.PaymentCheckout(ctx, "cs_missing"); !errors.Is(err, billing.ErrNotFound) {
		t.Fatalf("missing session: %v", err)
	}
}
