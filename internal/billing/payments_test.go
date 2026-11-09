package billing

import (
	"math"
	"testing"
	"time"
)

func TestSettledShare(t *testing.T) {
	cases := []struct {
		name                 string
		part, whole, settled int64
		want                 int64
	}{
		{"tax of a eur charge settled in eur after conversion", 400, 2800, 2610, 373},
		{"nothing charged", 400, 0, 2610, 0},
		{"a refund keeps its sign", 400, 2800, -2610, -373},
		{"exact", 500, 1000, 300, 150},
		{"half rounds away from zero", 1, 2, 1, 1},
		{"negative half rounds away from zero", 1, 2, -1, -1},
		{"product beyond int64, answer within", 4000000000, 8000000000, 8000000000, 4000000000},
		{"product beyond int64, negative", 4000000000, 8000000000, -8000000000, -4000000000},
		{"half of the largest settled", 1, 2, math.MaxInt64, 4611686018427387904},
		{"half of the smallest settled", 1, 2, math.MinInt64, -4611686018427387904},
		{"all of the smallest", math.MinInt64, math.MinInt64, math.MinInt64, math.MinInt64},
		{"whole at the smallest", 1, math.MinInt64, math.MinInt64, 1},
		{"remainder near the bound", math.MaxInt64 - 1, math.MaxInt64, math.MaxInt64, math.MaxInt64 - 1},
		{"beyond int64 saturates", math.MaxInt64, 1, 2, math.MaxInt64},
		{"below int64 saturates", math.MaxInt64, 1, -2, math.MinInt64},
	}
	for _, c := range cases {
		if got := SettledShare(c.part, c.whole, c.settled); got != c.want {
			t.Errorf("%s: SettledShare(%d, %d, %d) = %d, want %d", c.name, c.part, c.whole, c.settled, got, c.want)
		}
	}
}

func TestFeePayment(t *testing.T) {
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	m := Movement{ID: "mv_1", Kind: MovementFee, Type: "provider_fee", Amount: -45, Currency: "eur", At: at}
	p := FeePayment(m, true)
	if p.Kind != PaymentFee || p.Settled != -45 || p.Fee != 0 || p.Movement != m.ID || p.Source != "" {
		t.Fatalf("FeePayment = %+v", p)
	}
	if p.SettledCurrency != "eur" || !p.At.Equal(at) || !p.LiveMode {
		t.Fatalf("FeePayment currency/time/mode = %+v", p)
	}
	// A fee row prints like any other: charged in its own currency (the
	// fee, negative), no tax, and a reason.
	if p.Currency != "eur" || p.Amount != -45 || p.Tax != 0 || p.SettledTax != 0 || p.Reason != ReasonOther {
		t.Fatalf("FeePayment charged/reason = %+v", p)
	}
}
