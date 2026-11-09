package billing

import (
	"math"
	"math/big"
	"time"
)

// MovementKind is what a balance movement is, in neutral words.
type MovementKind string

const (
	MovementCharge        MovementKind = "charge"
	MovementRefund        MovementKind = "refund"
	MovementRefundFailure MovementKind = "refund_failure"
	// MovementPaymentFailure is a delayed payment method (a bank debit)
	// failing after its charge succeeded: the money goes back out.
	MovementPaymentFailure MovementKind = "payment_failure"
	MovementFee            MovementKind = "fee"
	MovementOther          MovementKind = "other"
)

// Movement is one movement of the provider's balance: money arriving,
// leaving or being charged by the provider itself.
type Movement struct {
	ID     string
	Kind   MovementKind
	Type   string // the provider's own word, for logs
	Source string // the charge or refund it settles
	Charge string // for charge, refund, refund failure and payment failure: the charge
	// Amount and Fee are settled, signed, in Currency's minor units.
	Amount, Fee int64
	Currency    string // settlement
	At          time.Time
}

// PaymentKind is what a recorded payment is.
type PaymentKind string

const (
	PaymentSubscription PaymentKind = "subscription"
	PaymentOnceOff      PaymentKind = "once_off"
	PaymentRefund       PaymentKind = "refund"
	PaymentFee          PaymentKind = "fee"
)

// Payment reasons.
const (
	ReasonFirst    = "first"
	ReasonRenewal  = "renewal"
	ReasonChange   = "change"
	ReasonDomain   = "domain"
	ReasonOther    = "other"
	ReasonReversed = "reversed" // a refund that failed and came back
	// ReasonPaymentFailed is a charge's payment failing after it
	// succeeded (a bank debit returned): the money went back out.
	ReasonPaymentFailed = "payment_failed"
)

// Payment is one balance movement as the money record keeps it: what was
// charged (Amount, Tax, Currency) and what settled (Settled, Fee,
// SettledTax, SettledCurrency).
type Payment struct {
	Movement string // the provider's balance-movement id: the record's key
	Source   string // the charge or refund it settles; "" for a fee
	Kind     PaymentKind
	Reason   string

	Customer, Subscription, PaymentIntent, Charge string

	// Amount and Tax are as charged, signed: negative for refund debits
	// and fees, positive for reversals.
	Amount, Tax int64
	Currency    string

	Settled, Fee, SettledTax int64
	SettledCurrency          string

	At       time.Time
	LiveMode bool
}

// ChargeRecord is a charge and its refunds. Refunds holds, per refund, its
// debit (Kind refund, negative) and, when the refund failed, its reversal
// (Kind refund, Reason reversed, positive, the debit's tax negated), each
// with its own Movement; and, when the charge's payment failed after it
// succeeded, that failure (Kind refund, Reason payment_failed, Source the
// charge, the charge's amount and tax negated).
type ChargeRecord struct {
	Captured bool
	Charge   Payment
	Refunds  []Payment
}

// SettledShare is round(part × settled / whole), rounding halves away from
// zero, and 0 when whole is 0: the settled tax of a charge, or a refund's
// share of it. The sign follows settled. The arithmetic is exact (no
// intermediate overflow); a result beyond int64, which a share no larger
// than its whole never is, saturates at the nearest bound.
func SettledShare(part, whole, settled int64) int64 {
	if whole == 0 {
		return 0
	}
	n := new(big.Int).Mul(big.NewInt(part), big.NewInt(settled))
	w := big.NewInt(whole)
	q, r := new(big.Int).QuoRem(n, w, new(big.Int))
	twiceR := new(big.Int).Lsh(new(big.Int).Abs(r), 1)
	if twiceR.Cmp(new(big.Int).Abs(w)) >= 0 {
		q.Add(q, big.NewInt(int64(n.Sign()*w.Sign())))
	}
	switch {
	case q.IsInt64():
		return q.Int64()
	case q.Sign() > 0:
		return math.MaxInt64
	default:
		return math.MinInt64
	}
}

// FeePayment records a fee movement: the provider charging the balance
// directly, with nothing charged to a customer. What was charged is the
// fee itself, in its own currency, with no tax and reason other.
func FeePayment(m Movement, live bool) Payment {
	return Payment{
		Movement:        m.ID,
		Kind:            PaymentFee,
		Reason:          ReasonOther,
		Amount:          m.Amount,
		Currency:        m.Currency,
		Settled:         m.Amount,
		SettledCurrency: m.Currency,
		At:              m.At,
		LiveMode:        live,
	}
}
