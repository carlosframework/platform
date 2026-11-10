package console

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/fxrate"
)

// fakeRates is an fxrate.Source counting its calls; err, when set, is
// every call's answer.
type fakeRates struct {
	mu    sync.Mutex
	calls int
	rates fxrate.Rates
	err   error
}

func (f *fakeRates) Latest(context.Context) (fxrate.Rates, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return fxrate.Rates{}, f.err
	}
	return f.rates, nil
}

func (f *fakeRates) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestEURCents(t *testing.T) {
	r := eurRates{Day: "2026-11-06", PerEUR: map[string]float64{"usd": 1.12}}
	if got, ok := r.eurCents(2800, "usd"); !ok || got != 2500 {
		t.Errorf("eurCents(2800, usd) = %d, %v; want 2500, true", got, ok)
	}
	if got, ok := r.eurCents(2400, "eur"); !ok || got != 2400 {
		t.Errorf("eurCents(2400, eur) = %d, %v; want 2400, true", got, ok)
	}
	// A zero-decimal currency's minor unit is its whole unit: ¥1,200 at
	// 160 per euro is €7.50, and a refund converts the same way.
	r.PerEUR["jpy"] = 160
	if got, ok := r.eurCents(1200, "jpy"); !ok || got != 750 {
		t.Errorf("eurCents(1200, jpy) = %d, %v; want 750, true", got, ok)
	}
	if got, ok := r.eurCents(-400, "jpy"); !ok || got != -250 {
		t.Errorf("eurCents(-400, jpy) = %d, %v; want -250, true", got, ok)
	}
	if got, ok := r.eurCents(2400, "chf"); ok {
		t.Errorf("eurCents(2400, chf) = %d, true; want false", got)
	}
	// A quotient that is infinite or past int64 is no number, not a wrapped one.
	r.PerEUR["xts"] = math.SmallestNonzeroFloat64
	if got, ok := r.eurCents(2800, "xts"); ok {
		t.Errorf("eurCents(2800) at a tiny rate = %d, true; want false", got)
	}
	r.PerEUR["xxx"] = 0.5
	if got, ok := r.eurCents(math.MaxInt64, "xxx"); ok {
		t.Errorf("eurCents(MaxInt64) at 0.5 = %d, true; want false", got)
	}
	if got, ok := r.eurCents(math.MinInt64, "xxx"); ok {
		t.Errorf("eurCents(MinInt64) at 0.5 = %d, true; want false", got)
	}
}

func TestRatesPassFetchesDaily(t *testing.T) {
	bf := newBillingFixture(t)
	src := &fakeRates{rates: fxrate.Rates{Day: "2026-11-06", PerEUR: map[string]float64{"usd": 1.0823, "gbp": 0.8412}}}
	bf.srv.billing.cfg.Rates = src
	ctx := context.Background()
	now := billingNow

	if err := bf.srv.billingRatesPass(ctx, now); err != nil {
		t.Fatal(err)
	}
	if src.count() != 1 {
		t.Fatalf("first pass: %d fetches, want 1", src.count())
	}
	got, err := bf.st.LatestEURRates()
	if err != nil {
		t.Fatal(err)
	}
	if got.Day != "2026-11-06" || got.PerEUR["usd"] != 1.0823 || got.PerEUR["gbp"] != 0.8412 || !got.FetchedAt.Equal(now.Truncate(time.Second)) {
		t.Fatalf("LatestEURRates = %+v", got)
	}

	if err := bf.srv.billingRatesPass(ctx, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if src.count() != 1 {
		t.Fatalf("pass 2 h later: %d fetches, want 1", src.count())
	}

	later := now.Add(21 * time.Hour)
	if err := bf.srv.billingRatesPass(ctx, later); err != nil {
		t.Fatal(err)
	}
	if src.count() != 2 {
		t.Fatalf("pass 21 h later: %d fetches, want 2", src.count())
	}
	// The same ECB day fetched again refreshes FetchedAt.
	if got, err = bf.st.LatestEURRates(); err != nil || !got.FetchedAt.Equal(later.Truncate(time.Second)) {
		t.Fatalf("after refetch LatestEURRates = %+v, %v; want FetchedAt %v", got, err, later)
	}
}

func TestRatesPassSkipsWithoutSource(t *testing.T) {
	bf := newBillingFixture(t)
	if err := bf.srv.billingRatesPass(context.Background(), billingNow); err != nil {
		t.Fatal(err)
	}
	got, err := bf.st.LatestEURRates()
	if err != nil || got.Day != "" {
		t.Fatalf("LatestEURRates = %+v, %v; want none", got, err)
	}
}

func TestRatesPassKeepsLastGood(t *testing.T) {
	bf := newBillingFixture(t)
	if err := bf.st.PutEURRates(fxrate.Rates{Day: "2026-11-05", PerEUR: map[string]float64{"usd": 1.08}}, billingNow.Add(-30*time.Hour)); err != nil {
		t.Fatal(err)
	}
	src := &fakeRates{err: errors.New("ecb down")}
	bf.srv.billing.cfg.Rates = src
	if err := bf.srv.billingRatesPass(context.Background(), billingNow); err == nil {
		t.Fatal("billingRatesPass with a failing source: no error")
	}
	if src.count() != 1 {
		t.Fatalf("%d fetches, want 1", src.count())
	}
	got, err := bf.st.LatestEURRates()
	if err != nil {
		t.Fatal(err)
	}
	if got.Day != "2026-11-05" || got.PerEUR["usd"] != 1.08 {
		t.Fatalf("LatestEURRates = %+v, want the stored 2026-11-05 set", got)
	}
}

func TestLatestEURRatesNewestDay(t *testing.T) {
	st := openTestStore(t)
	if err := st.PutEURRates(fxrate.Rates{Day: "2026-11-05", PerEUR: map[string]float64{"usd": 1.08, "gbp": 0.84}}, billingNow); err != nil {
		t.Fatal(err)
	}
	if err := st.PutEURRates(fxrate.Rates{Day: "2026-11-06", PerEUR: map[string]float64{"usd": 1.09}}, billingNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := st.LatestEURRates()
	if err != nil {
		t.Fatal(err)
	}
	if got.Day != "2026-11-06" || len(got.PerEUR) != 1 || got.PerEUR["usd"] != 1.09 {
		t.Fatalf("LatestEURRates = %+v, want only the 2026-11-06 set", got)
	}
}
