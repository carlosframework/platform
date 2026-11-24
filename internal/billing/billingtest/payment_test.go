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

// capturedPayment drives a one-off payment to captured and returns its
// PaymentIntent.
func capturedPayment(t *testing.T, f *Fake) string {
	t.Helper()
	ctx := context.Background()
	prep, err := f.PreparePaymentCheckout(fakePaymentRequest())
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.Send(ctx, prep)
	if err != nil {
		t.Fatal(err)
	}
	pi, err := f.CompletePaymentCheckout(res.Payment.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.PaymentCheckout(ctx, res.Payment.SessionID)
	if err != nil || !info.CaptureBefore.Equal(t0.Add(7*24*time.Hour)) {
		t.Fatalf("capture before: %+v, %v", info, err)
	}
	early, err := f.PrepareRefund(pi, "purchase_1", 1, "refund-before-capture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Send(ctx, early); !errors.Is(err, billing.ErrRefused) {
		t.Fatalf("refund before capture: %v", err)
	}
	capture, err := f.PrepareCapture(pi, "capture-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Send(ctx, capture); err != nil {
		t.Fatal(err)
	}
	return pi
}

func TestFakeRefundLifecyclePendingToSucceededOrFailed(t *testing.T) {
	for _, final := range []string{billing.RefundSucceeded, billing.RefundFailed} {
		t.Run(final, func(t *testing.T) {
			f := newFake(t)
			ctx := context.Background()
			pi := capturedPayment(t, f)
			prep, err := f.PrepareRefund(pi, "purchase_1", 1, "refund-key")
			if err != nil {
				t.Fatal(err)
			}
			f.NextRefundStatus = billing.RefundPending
			f.LoseNextResponse = true
			if _, err := f.Send(ctx, prep); !errors.Is(err, billing.ErrNoResponse) {
				t.Fatalf("lost: %v", err)
			}
			res, err := f.Send(ctx, prep)
			if err != nil || !res.Replayed || res.Refund == nil {
				t.Fatalf("replay: %+v, %v", res, err)
			}
			want := billing.RefundInfo{ID: res.Refund.ID, PaymentIntent: pi, Status: billing.RefundPending, Amount: 1500, Currency: "eur", Purchase: "purchase_1", Attempt: 1}
			if *res.Refund != want || want.ID == "" {
				t.Fatalf("pending: %+v", res.Refund)
			}
			id := want.ID
			second, err := f.PrepareRefund(pi, "purchase_1", 2, "refund-key-2")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Send(ctx, second); !errors.Is(err, billing.ErrRefused) {
				t.Fatalf("second refund while one is pending: %v", err)
			}
			got, err := f.Refund(ctx, id)
			if err != nil || got != want {
				t.Fatalf("read pending: %+v, %v", got, err)
			}
			if err := f.SettleRefund(id, final); err != nil {
				t.Fatal(err)
			}
			if err := f.SettleRefund(id, billing.RefundSucceeded); err == nil {
				t.Fatal("settled a refund twice")
			}
			want.Status = final
			got, err = f.Refund(ctx, id)
			if err != nil || got != want {
				t.Fatalf("read settled: %+v, %v", got, err)
			}
			list, err := f.Refunds(ctx, pi)
			if err != nil || len(list) != 1 || list[0] != want {
				t.Fatalf("list: %+v, %v", list, err)
			}
			replay, err := f.Send(ctx, prep)
			if err != nil || !replay.Replayed || replay.Refund.Status != billing.RefundPending {
				t.Fatalf("create replay was not frozen: %+v, %v", replay, err)
			}
			// The refused second create stays refused under its key.
			if _, err := f.Send(ctx, second); !errors.Is(err, billing.ErrRefused) {
				t.Fatalf("refused create replay: %v", err)
			}
			// A failed refund leaves the money with us: another attempt may
			// refund it. A succeeded one leaves nothing to refund.
			third, err := f.PrepareRefund(pi, "purchase_1", 2, "refund-key-3")
			if err != nil {
				t.Fatal(err)
			}
			res2, err := f.Send(ctx, third)
			if final == billing.RefundFailed {
				if err != nil || res2.Refund == nil || res2.Refund.Status != billing.RefundSucceeded || res2.Refund.Attempt != 2 || res2.Refund.ID == id {
					t.Fatalf("retry after failure: %+v, %v", res2, err)
				}
				if list, err := f.Refunds(ctx, pi); err != nil || len(list) != 2 {
					t.Fatalf("list after retry: %+v, %v", list, err)
				}
			} else if !errors.Is(err, billing.ErrRefused) {
				t.Fatalf("refund after a full refund: %v", err)
			}
			if _, err := f.Refund(ctx, "re_missing"); !errors.Is(err, billing.ErrNotFound) {
				t.Fatalf("missing refund: %v", err)
			}
			if _, err := f.Refunds(ctx, "pi_missing"); !errors.Is(err, billing.ErrNotFound) {
				t.Fatalf("missing intent: %v", err)
			}
			if f.CallsBy["Refund"] != 3 || f.CallsBy["Refunds"] < 2 {
				t.Fatalf("calls: %v", f.CallsBy)
			}
			for _, bad := range []func() (billing.Prepared, error){
				func() (billing.Prepared, error) { return f.PrepareRefund("", "purchase_1", 1, "k") },
				func() (billing.Prepared, error) { return f.PrepareRefund(pi, "", 1, "k") },
				func() (billing.Prepared, error) { return f.PrepareRefund(pi, "purchase_1", 0, "k") },
				func() (billing.Prepared, error) { return f.PrepareRefund(pi, "purchase_1", 1, "") },
			} {
				if _, err := bad(); err == nil {
					t.Error("invalid refund accepted")
				}
			}
		})
	}
}

// TestFakeAuthorisationLapsesOnlyWhenAsked: by default an authorisation
// never lapses; with LapseAuthorisations it turns canceled at its
// CaptureBefore and a capture then refuses.
func TestFakeAuthorisationLapsesOnlyWhenAsked(t *testing.T) {
	for _, lapse := range []bool{false, true} {
		f := newFake(t)
		f.LapseAuthorisations = lapse
		f.CaptureWindow = 48 * time.Hour
		ctx := context.Background()
		prep, err := f.PreparePaymentCheckout(fakePaymentRequest())
		if err != nil {
			t.Fatal(err)
		}
		res, err := f.Send(ctx, prep)
		if err != nil {
			t.Fatal(err)
		}
		pi, err := f.CompletePaymentCheckout(res.Payment.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		f.AdvanceProvider(48*time.Hour - time.Second)
		if info, _ := f.PaymentCheckout(ctx, res.Payment.SessionID); info.IntentStatus != "requires_capture" {
			t.Fatalf("lapse=%v: before the deadline: %+v", lapse, info)
		}
		f.AdvanceProvider(time.Second)
		info, err := f.PaymentCheckout(ctx, res.Payment.SessionID)
		want := "requires_capture"
		if lapse {
			want = "canceled"
		}
		if err != nil || info.IntentStatus != want || info.Authorised != !lapse {
			t.Fatalf("lapse=%v: at the deadline: %+v %v", lapse, info, err)
		}
		capture, err := f.PrepareCapture(pi, "capture-key")
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.Send(ctx, capture)
		if lapse != errors.Is(err, billing.ErrRefused) || (!lapse && err != nil) {
			t.Fatalf("lapse=%v: capture: %v", lapse, err)
		}
	}
}

// TestFakeDeclineThenAuthoriseInSameSession: a declined card leaves the
// session open with its PaymentIntent needing a payment method; a retry
// in the same session authorises that same PaymentIntent.
func TestFakeDeclineThenAuthoriseInSameSession(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	prep, err := f.PreparePaymentCheckout(fakePaymentRequest())
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.Send(ctx, prep)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.DeclinePaymentCheckout(res.Payment.SessionID); err != nil {
		t.Fatal(err)
	}
	info, err := f.PaymentCheckout(ctx, res.Payment.SessionID)
	if err != nil || info.Status != "open" || info.IntentStatus != "requires_payment_method" || info.Authorised || info.PaymentIntent == "" {
		t.Fatalf("declined: %+v %v", info, err)
	}
	pi, err := f.CompletePaymentCheckout(res.Payment.SessionID)
	if err != nil || pi != info.PaymentIntent {
		t.Fatalf("retry: %q %v, want %q", pi, err, info.PaymentIntent)
	}
	if err := f.DeclinePaymentCheckout(res.Payment.SessionID); !errors.Is(err, billing.ErrRefused) {
		t.Fatalf("decline after completion: %v", err)
	}
}
