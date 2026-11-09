package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// balanceTxn is a Stripe balance transaction: one movement of the
// account's balance. Amount and Fee are signed, in Currency's minor units.
type balanceTxn struct {
	ID       string
	Type     string
	Amount   int64
	Fee      int64
	Currency string
	Created  time.Time
	Source   idOrExpanded
}

// UnmarshalJSON decodes a balance transaction strictly: a null object, or
// one missing its id or created time, cannot pass. A balance transaction
// carries no livemode; the charge it belongs to does.
func (t *balanceTxn) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID       *string      `json:"id"`
		Type     string       `json:"type"`
		Amount   int64        `json:"amount"`
		Fee      int64        `json:"fee"`
		Currency string       `json:"currency"`
		Created  *int64       `json:"created"`
		Source   idOrExpanded `json:"source"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw.ID == nil || !validID(*raw.ID) || raw.Created == nil {
		return errors.New("billingstripe: balance transaction missing id or created")
	}
	*t = balanceTxn{ID: *raw.ID, Type: raw.Type, Amount: raw.Amount, Fee: raw.Fee,
		Currency: raw.Currency, Created: time.Unix(*raw.Created, 0).UTC(), Source: raw.Source}
	return nil
}

// expandedTxn is an expanded balance transaction field: nil when null, an
// error when Stripe sent a bare id although the read asked to expand it.
func expandedTxn(v idOrExpanded) (*balanceTxn, error) {
	if v.Object == nil {
		if v.ID != "" {
			return nil, errors.New("billingstripe: balance transaction not expanded")
		}
		return nil, nil
	}
	var t balanceTxn
	if err := json.Unmarshal(v.Object, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// chargeInvoice is what a charge's invoice says about the payment.
type chargeInvoice struct {
	BillingReason string
	Tax           int64
	Subscription  string
}

// stripeRefund is a refund and the movements it made.
type stripeRefund struct {
	ID         string
	Amount     int64
	Charge     string
	Currency   string
	Status     string
	Txn        *balanceTxn // the debit, nil until there is one
	FailureTxn *balanceTxn // the reversal of a failed refund
}

func (r *stripeRefund) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID                        *string      `json:"id"`
		Amount                    int64        `json:"amount"`
		Charge                    idOrExpanded `json:"charge"`
		Currency                  string       `json:"currency"`
		Status                    string       `json:"status"`
		BalanceTransaction        idOrExpanded `json:"balance_transaction"`
		FailureBalanceTransaction idOrExpanded `json:"failure_balance_transaction"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw.ID == nil || !validID(*raw.ID) {
		return errors.New("billingstripe: refund missing id")
	}
	txn, err := expandedTxn(raw.BalanceTransaction)
	if err != nil {
		return err
	}
	failure, err := expandedTxn(raw.FailureBalanceTransaction)
	if err != nil {
		return err
	}
	*r = stripeRefund{ID: *raw.ID, Amount: raw.Amount, Charge: raw.Charge.ID, Currency: raw.Currency,
		Status: raw.Status, Txn: txn, FailureTxn: failure}
	return nil
}

// stripeCharge is a charge read with its balance transaction, invoice and
// refunds expanded.
type stripeCharge struct {
	ID            string
	LiveMode      bool
	Amount        int64 // as captured
	Currency      string
	Captured      bool
	Customer      string
	PaymentIntent string
	Txn           *balanceTxn
	FailureTxn    *balanceTxn // the money taken back when the payment failed after succeeding
	Invoice       *chargeInvoice
	Refunds       []stripeRefund
	RefundsMore   bool
}

// UnmarshalJSON decodes a charge strictly: a null object, or one missing
// "id" or "livemode", cannot pass (see Subscription.UnmarshalJSON).
func (c *stripeCharge) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID                 *string      `json:"id"`
		LiveMode           *bool        `json:"livemode"`
		Amount             int64        `json:"amount"`
		AmountCaptured     *int64       `json:"amount_captured"`
		Currency           string       `json:"currency"`
		Captured           bool         `json:"captured"`
		Customer           idOrExpanded `json:"customer"`
		PaymentIntent      idOrExpanded `json:"payment_intent"`
		BalanceTransaction idOrExpanded `json:"balance_transaction"`
		FailureTxn         idOrExpanded `json:"failure_balance_transaction"`
		Invoice            idOrExpanded `json:"invoice"`
		Refunds            *struct {
			Data    []stripeRefund `json:"data"`
			HasMore bool           `json:"has_more"`
		} `json:"refunds"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw.ID == nil || *raw.ID == "" || raw.LiveMode == nil {
		return errors.New("billingstripe: charge response missing id or livemode")
	}
	if !validID(*raw.ID) {
		return errors.New("billingstripe: charge id has unexpected shape")
	}
	txn, err := expandedTxn(raw.BalanceTransaction)
	if err != nil {
		return err
	}
	failure, err := expandedTxn(raw.FailureTxn)
	if err != nil {
		return err
	}
	*c = stripeCharge{
		ID: *raw.ID, LiveMode: *raw.LiveMode, Amount: raw.Amount, Currency: raw.Currency, Captured: raw.Captured,
		Customer: raw.Customer.ID, PaymentIntent: raw.PaymentIntent.ID, Txn: txn, FailureTxn: failure,
	}
	if raw.AmountCaptured != nil {
		c.Amount = *raw.AmountCaptured
	}
	if raw.Invoice.Object == nil && raw.Invoice.ID != "" {
		return errors.New("billingstripe: charge invoice not expanded")
	}
	if raw.Invoice.Object != nil {
		var inv struct {
			BillingReason string       `json:"billing_reason"`
			Tax           *int64       `json:"tax"`
			Subscription  idOrExpanded `json:"subscription"`
		}
		if err := json.Unmarshal(raw.Invoice.Object, &inv); err != nil {
			return err
		}
		c.Invoice = &chargeInvoice{BillingReason: inv.BillingReason, Subscription: inv.Subscription.ID}
		if inv.Tax != nil {
			c.Invoice.Tax = *inv.Tax
		}
	}
	if raw.Refunds != nil {
		c.Refunds, c.RefundsMore = raw.Refunds.Data, raw.Refunds.HasMore
	}
	return nil
}

// movementKindOf maps a balance transaction type onto the neutral kind.
func movementKindOf(typ string) billing.MovementKind {
	switch typ {
	case "charge", "payment":
		return billing.MovementCharge
	case "refund", "payment_refund":
		return billing.MovementRefund
	case "refund_failure":
		return billing.MovementRefundFailure
	case "payment_failure_refund":
		return billing.MovementPaymentFailure
	case "stripe_fee", "stripe_fx_fee", "tax_fee":
		return billing.MovementFee
	default:
		return billing.MovementOther
	}
}

// unixCeil is t in whole seconds, rounded up: the first second at or after
// t. Stripe's created times are whole seconds, so created[gte]=unixCeil(from)
// and created[lt]=unixCeil(to) is exactly [from, to).
func unixCeil(t time.Time) int64 {
	s := t.Unix()
	if t.Nanosecond() > 0 {
		s++
	}
	return s
}

// MoneyMovements reads every balance movement created in [from, to),
// oldest first. Exhaustive: billing.ErrIncomplete past MaxListPages pages.
func (p *Provider) MoneyMovements(ctx context.Context, from, to time.Time) ([]billing.Movement, error) {
	q := url.Values{
		"created[gte]": {strconv.FormatInt(unixCeil(from), 10)},
		"created[lt]":  {strconv.FormatInt(unixCeil(to), 10)},
		"expand[]":     {"data.source"},
	}
	out := []billing.Movement{}
	err := p.client.listAll(ctx, "/v1/balance_transactions", q, func(raw json.RawMessage) (string, error) {
		var t balanceTxn
		if err := json.Unmarshal(raw, &t); err != nil {
			return "", err
		}
		m, err := movementOf(t)
		if err != nil {
			return "", fmt.Errorf("balance movement %s (%s): %w", t.ID, t.Type, err)
		}
		out = append(out, m)
		return t.ID, nil
	})
	if err != nil {
		return nil, err
	}
	// Stripe lists newest first.
	slices.SortStableFunc(out, func(a, b billing.Movement) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// movementOf maps one balance transaction onto the neutral Movement.
func movementOf(t balanceTxn) (billing.Movement, error) {
	m := billing.Movement{
		ID: t.ID, Kind: movementKindOf(t.Type), Type: t.Type, Source: t.Source.ID,
		Amount: t.Amount, Fee: t.Fee, Currency: t.Currency, At: t.Created,
	}
	// A charge, refund, refund failure or payment failure must name its
	// charge: the money pass reads the charge to record and attribute it.
	switch m.Kind {
	case billing.MovementCharge:
		if !validID(t.Source.ID) {
			return billing.Movement{}, errors.New("billingstripe: charge movement names no charge")
		}
		m.Charge = t.Source.ID
	case billing.MovementRefund, billing.MovementRefundFailure:
		if t.Source.Object == nil || !validID(t.Source.ID) {
			return billing.Movement{}, errors.New("billingstripe: refund movement source not expanded")
		}
		var r struct {
			Charge idOrExpanded `json:"charge"`
		}
		if err := json.Unmarshal(t.Source.Object, &r); err != nil {
			return billing.Movement{}, err
		}
		if !validID(r.Charge.ID) {
			return billing.Movement{}, errors.New("billingstripe: refund movement names no charge")
		}
		m.Charge = r.Charge.ID
	case billing.MovementPaymentFailure:
		// The charge whose payment failed: the source itself when it is
		// the charge, else the charge the source names.
		if t.Source.Object == nil || !validID(t.Source.ID) {
			return billing.Movement{}, errors.New("billingstripe: payment failure source not expanded")
		}
		var src struct {
			Object string       `json:"object"`
			Charge idOrExpanded `json:"charge"`
		}
		if err := json.Unmarshal(t.Source.Object, &src); err != nil {
			return billing.Movement{}, err
		}
		m.Charge = src.Charge.ID
		if src.Object == "charge" {
			m.Charge = t.Source.ID
		}
		if !validID(m.Charge) {
			return billing.Movement{}, errors.New("billingstripe: payment failure names no charge")
		}
	}
	return m, nil
}

// chargeKindOf is what a charge paid for, from its invoice's billing
// reason. Only a subscription's first and renewal invoices are its
// payments; a change's proration and anything else is once-off.
func chargeKindOf(inv *chargeInvoice) (billing.PaymentKind, string) {
	if inv == nil {
		return billing.PaymentOnceOff, billing.ReasonOther
	}
	switch inv.BillingReason {
	case "subscription_create":
		return billing.PaymentSubscription, billing.ReasonFirst
	case "subscription_cycle":
		return billing.PaymentSubscription, billing.ReasonRenewal
	case "subscription_update":
		return billing.PaymentOnceOff, billing.ReasonChange
	default:
		return billing.PaymentOnceOff, billing.ReasonOther
	}
}

// ChargePayments reads a charge and its refunds: one Payment per balance
// movement they made, the charge's payment failure among the refunds. ErrNotFound when Stripe has no such charge; Captured
// false, and nothing else, when no money moved.
func (p *Provider) ChargePayments(ctx context.Context, charge string) (billing.ChargeRecord, error) {
	if !validID(charge) {
		return billing.ChargeRecord{}, &Error{Code: CodeInvalidID}
	}
	q := url.Values{"expand[]": {
		"balance_transaction", "failure_balance_transaction", "invoice", "refunds",
		"refunds.data.balance_transaction", "refunds.data.failure_balance_transaction",
	}}
	var ch stripeCharge
	err := p.client.do(ctx, http.MethodGet, "/v1/charges/"+charge, q, "", &ch)
	if notFound(err) {
		return billing.ChargeRecord{}, billing.ErrNotFound
	}
	if err != nil {
		return billing.ChargeRecord{}, err
	}
	if ch.ID != charge {
		return billing.ChargeRecord{}, &Error{Code: CodeDecodeError}
	}
	if !ch.Captured || ch.Txn == nil {
		return billing.ChargeRecord{}, nil
	}
	refunds := ch.Refunds
	if ch.RefundsMore {
		refunds = nil
		rq := url.Values{"charge": {charge}, "expand[]": {"data.balance_transaction", "data.failure_balance_transaction"}}
		err := p.client.listAll(ctx, "/v1/refunds", rq, func(raw json.RawMessage) (string, error) {
			var r stripeRefund
			if err := json.Unmarshal(raw, &r); err != nil {
				return "", err
			}
			if r.Charge != charge {
				return "", fmt.Errorf("billingstripe: refund %s is of another charge", r.ID)
			}
			refunds = append(refunds, r)
			return r.ID, nil
		})
		if err != nil {
			return billing.ChargeRecord{}, err
		}
	}

	kind, reason := chargeKindOf(ch.Invoice)
	c := billing.Payment{
		Movement: ch.Txn.ID, Source: ch.ID, Kind: kind, Reason: reason,
		Customer: ch.Customer, PaymentIntent: ch.PaymentIntent, Charge: ch.ID,
		Amount: ch.Amount, Currency: ch.Currency,
		Settled: ch.Txn.Amount, Fee: ch.Txn.Fee, SettledCurrency: ch.Txn.Currency,
		At: ch.Txn.Created, LiveMode: ch.LiveMode,
	}
	if ch.Invoice != nil {
		c.Tax, c.Subscription = ch.Invoice.Tax, ch.Invoice.Subscription
	}
	c.SettledTax = billing.SettledShare(c.Tax, c.Amount, c.Settled)
	rec := billing.ChargeRecord{Captured: true, Charge: c}
	if ch.FailureTxn != nil {
		// The payment failed after it succeeded: the whole charge, tax
		// and all, went back out.
		f := billing.Payment{
			Movement: ch.FailureTxn.ID, Source: ch.ID, Kind: billing.PaymentRefund, Reason: billing.ReasonPaymentFailed,
			Customer: c.Customer, Subscription: c.Subscription, PaymentIntent: c.PaymentIntent, Charge: ch.ID,
			Amount: -c.Amount, Tax: -c.Tax, Currency: c.Currency,
			Settled: ch.FailureTxn.Amount, Fee: ch.FailureTxn.Fee, SettledCurrency: ch.FailureTxn.Currency,
			At: ch.FailureTxn.Created, LiveMode: ch.LiveMode,
		}
		f.SettledTax = billing.SettledShare(f.Tax, f.Amount, f.Settled)
		rec.Refunds = append(rec.Refunds, f)
	}

	for _, r := range refunds {
		if r.Txn == nil && r.FailureTxn == nil {
			continue // pending with no movement yet, or canceled
		}
		currency := r.Currency
		if currency == "" {
			currency = ch.Currency
		}
		amount := -r.Amount
		tax := billing.SettledShare(c.Tax, c.Amount, amount)
		base := billing.Payment{
			Source: r.ID, Kind: billing.PaymentRefund, Reason: billing.ReasonOther,
			Customer: c.Customer, Subscription: c.Subscription, PaymentIntent: c.PaymentIntent, Charge: ch.ID,
			Currency: currency, LiveMode: ch.LiveMode,
		}
		if r.Txn != nil {
			d := base
			d.Movement, d.Amount, d.Tax = r.Txn.ID, amount, tax
			d.Settled, d.Fee, d.SettledCurrency, d.At = r.Txn.Amount, r.Txn.Fee, r.Txn.Currency, r.Txn.Created
			d.SettledTax = billing.SettledShare(d.Tax, d.Amount, d.Settled)
			rec.Refunds = append(rec.Refunds, d)
		}
		if r.FailureTxn != nil {
			v := base
			v.Reason = billing.ReasonReversed
			v.Movement, v.Amount, v.Tax = r.FailureTxn.ID, -amount, -tax
			v.Settled, v.Fee, v.SettledCurrency, v.At = r.FailureTxn.Amount, r.FailureTxn.Fee, r.FailureTxn.Currency, r.FailureTxn.Created
			v.SettledTax = billing.SettledShare(v.Tax, v.Amount, v.Settled)
			rec.Refunds = append(rec.Refunds, v)
		}
	}
	return rec, nil
}
