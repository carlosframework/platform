package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/carlosframework/platform/internal/billing"
)

// maxMetadataValue is Stripe's limit on a metadata value's length.
const maxMetadataValue = 500

// PrepareRefund encodes a full refund of a captured PaymentIntent (no
// amount: Stripe refunds what is left) under key, its metadata naming the
// purchase and the attempt. It makes no request.
func (p *Provider) PrepareRefund(paymentIntent, purchase string, attempt int, key string) (billing.Prepared, error) {
	if !validID(paymentIntent) {
		return billing.Prepared{}, &Error{Code: CodeInvalidID}
	}
	if purchase == "" || len(purchase) > maxMetadataValue || !noControlChars(purchase) || attempt < 1 {
		return billing.Prepared{}, &Error{Code: CodeInvalidParams}
	}
	form := url.Values{
		"payment_intent":     {paymentIntent},
		"metadata[purchase]": {purchase},
		"metadata[attempt]":  {strconv.Itoa(attempt)},
	}
	return prepared(billing.PreparedRefund, "/v1/refunds", form, key)
}

// refundInfo reduces a Stripe Refund object to the neutral read. Anything
// but a refund of a PaymentIntent, with a positive amount, a currency and
// one of the documented statuses, does not decode.
func refundInfo(raw json.RawMessage) (billing.RefundInfo, error) {
	var r struct {
		ID            string            `json:"id"`
		Status        string            `json:"status"`
		Amount        *int64            `json:"amount"`
		Currency      string            `json:"currency"`
		PaymentIntent idOrExpanded      `json:"payment_intent"`
		Metadata      map[string]string `json:"metadata"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return billing.RefundInfo{}, &Error{Code: CodeDecodeError}
	}
	if !validID(r.ID) || r.Amount == nil || *r.Amount <= 0 || !validCurrency(r.Currency) || !validID(r.PaymentIntent.ID) {
		return billing.RefundInfo{}, &Error{Code: CodeDecodeError}
	}
	switch r.Status {
	case billing.RefundPending, billing.RefundRequiresAction, billing.RefundSucceeded, billing.RefundFailed, billing.RefundCanceled:
	default:
		return billing.RefundInfo{}, &Error{Code: CodeDecodeError}
	}
	info := billing.RefundInfo{ID: r.ID, PaymentIntent: r.PaymentIntent.ID, Status: r.Status, Amount: *r.Amount, Currency: r.Currency, Purchase: r.Metadata["purchase"]}
	if n, err := strconv.Atoi(r.Metadata["attempt"]); err == nil && n > 0 {
		info.Attempt = n
	}
	return info, nil
}

// refundResult reads a refund create's answer: the refund must be of the
// PaymentIntent asked for and carry the purchase and attempt sent.
func refundResult(prep billing.Prepared, raw json.RawMessage) (billing.RefundInfo, error) {
	info, err := refundInfo(raw)
	if err != nil {
		return billing.RefundInfo{}, err
	}
	form, err := url.ParseQuery(string(prep.Body))
	if err != nil {
		return billing.RefundInfo{}, &Error{Code: CodeInvalidParams}
	}
	if info.PaymentIntent != form.Get("payment_intent") || info.Purchase != form.Get("metadata[purchase]") || strconv.Itoa(info.Attempt) != form.Get("metadata[attempt]") {
		return billing.RefundInfo{}, errors.New("billingstripe: the refund answered is not the one asked for")
	}
	return info, nil
}

// Refund reads one refund. ErrNotFound when Stripe has none.
func (p *Provider) Refund(ctx context.Context, refundID string) (billing.RefundInfo, error) {
	if !validID(refundID) {
		return billing.RefundInfo{}, &Error{Code: CodeInvalidID}
	}
	var raw json.RawMessage
	err := p.client.do(ctx, http.MethodGet, "/v1/refunds/"+refundID, nil, "", &raw)
	if notFound(err) {
		return billing.RefundInfo{}, billing.ErrNotFound
	}
	if err != nil {
		return billing.RefundInfo{}, err
	}
	info, err := refundInfo(raw)
	if err != nil {
		return billing.RefundInfo{}, err
	}
	if info.ID != refundID {
		return billing.RefundInfo{}, &Error{Code: CodeDecodeError}
	}
	return info, nil
}

// Refunds pages through every refund of the PaymentIntent
// (payment_intent=), each checked to be of that intent. Exhaustive:
// billing.ErrIncomplete past billing.MaxListPages pages. ErrNotFound when
// Stripe has no such PaymentIntent.
func (p *Provider) Refunds(ctx context.Context, paymentIntent string) ([]billing.RefundInfo, error) {
	if !validID(paymentIntent) {
		return nil, &Error{Code: CodeInvalidID}
	}
	out := []billing.RefundInfo{}
	err := p.client.listAll(ctx, "/v1/refunds", url.Values{"payment_intent": {paymentIntent}}, func(raw json.RawMessage) (string, error) {
		info, err := refundInfo(raw)
		if err != nil {
			return "", err
		}
		if info.PaymentIntent != paymentIntent {
			return "", errors.New("billingstripe: a listed refund is of another PaymentIntent")
		}
		out = append(out, info)
		return info.ID, nil
	})
	if notFound(err) {
		return nil, billing.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}
