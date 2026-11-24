package billingstripe

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// PreparePaymentCheckout encodes a one-off Checkout payment with manual capture
// and automatic tax, using req.Key. It makes no request.
func (p *Provider) PreparePaymentCheckout(req billing.PaymentCheckoutRequest) (billing.Prepared, error) {
	if !validID(req.Customer) {
		return billing.Prepared{}, &Error{Code: CodeInvalidID}
	}
	if req.AccountSqid == "" || req.Reference == "" || !validCurrency(req.Currency) || req.Amount <= 0 || req.Description == "" ||
		req.SuccessURL == "" || req.CancelURL == "" || req.ExpiresAt.IsZero() || req.ExpiresAt.Unix() <= 0 {
		return billing.Prepared{}, &Error{Code: CodeInvalidParams}
	}
	form := url.Values{
		"mode": {"payment"},
		"payment_intent_data[setup_future_usage]":           {"off_session"},
		"saved_payment_method_options[payment_method_save]": {"enabled"},
		"payment_intent_data[capture_method]":               {"manual"},
		"line_items[0][price_data][currency]":               {req.Currency},
		"line_items[0][price_data][unit_amount]":            {strconv.FormatInt(req.Amount, 10)},
		"line_items[0][price_data][product_data][name]":     {req.Description},
		"line_items[0][price_data][tax_behavior]":           {"exclusive"},
		"line_items[0][quantity]":                           {"1"},
		"automatic_tax[enabled]":                            {"true"},
		"adaptive_pricing[enabled]":                         {"false"},
		"billing_address_collection":                        {"required"},
		"customer_update[address]":                          {"auto"},
		"customer_update[name]":                             {"auto"},
		"tax_id_collection[enabled]":                        {"true"},
		"customer":                                          {req.Customer},
		"expires_at":                                        {strconv.FormatInt(req.ExpiresAt.Unix(), 10)},
		"metadata[account]":                                 {req.AccountSqid},
		"metadata[purchase]":                                {req.Reference},
		"success_url":                                       {req.SuccessURL},
		"cancel_url":                                        {req.CancelURL},
		"expand[]":                                          {"payment_intent"},
	}
	return prepared(billing.PreparedPaymentCheckout, "/v1/checkout/sessions", form, req.Key)
}

// PrepareCapture encodes capture of an authorised PaymentIntent under key.
// It makes no request.
func (p *Provider) PrepareCapture(paymentIntent, key string) (billing.Prepared, error) {
	if !validID(paymentIntent) {
		return billing.Prepared{}, &Error{Code: CodeInvalidID}
	}
	return prepared(billing.PreparedCapture, "/v1/payment_intents/"+paymentIntent+"/capture", url.Values{}, key)
}

// PrepareCancelPayment encodes release of a PaymentIntent's authorisation
// under key. It makes no request.
func (p *Provider) PrepareCancelPayment(paymentIntent, key string) (billing.Prepared, error) {
	if !validID(paymentIntent) {
		return billing.Prepared{}, &Error{Code: CodeInvalidID}
	}
	return prepared(billing.PreparedCancelPayment, "/v1/payment_intents/"+paymentIntent+"/cancel", url.Values{}, key)
}

type paymentIntent struct {
	ID           string       `json:"id"`
	Status       string       `json:"status"`
	Amount       *int64       `json:"amount"`
	Currency     string       `json:"currency"`
	LatestCharge idOrExpanded `json:"latest_charge"`
}

// captureBefore is when the intent's card authorisation lapses: the
// expanded latest charge's payment_method_details.card.capture_before
// (unix seconds), in UTC. Zero when the charge is not expanded, is not a
// card's, or does not say.
func (pi paymentIntent) captureBefore() (time.Time, error) {
	if pi.LatestCharge.Object == nil {
		return time.Time{}, nil
	}
	var ch struct {
		ID                   string `json:"id"`
		PaymentMethodDetails *struct {
			Card *struct {
				CaptureBefore *int64 `json:"capture_before"`
			} `json:"card"`
		} `json:"payment_method_details"`
	}
	if err := json.Unmarshal(pi.LatestCharge.Object, &ch); err != nil || !validID(ch.ID) {
		return time.Time{}, &Error{Code: CodeDecodeError}
	}
	if ch.PaymentMethodDetails == nil || ch.PaymentMethodDetails.Card == nil || ch.PaymentMethodDetails.Card.CaptureBefore == nil || *ch.PaymentMethodDetails.Card.CaptureBefore <= 0 {
		return time.Time{}, nil
	}
	return time.Unix(*ch.PaymentMethodDetails.Card.CaptureBefore, 0).UTC(), nil
}

func (pi paymentIntent) valid() bool {
	if !validID(pi.ID) || pi.Amount == nil || *pi.Amount <= 0 || !validCurrency(pi.Currency) {
		return false
	}
	switch pi.Status {
	case "requires_payment_method", "requires_confirmation", "requires_action", "processing", "requires_capture", "canceled", "succeeded":
		return true
	}
	return false
}

func paymentSessionInfo(raw json.RawMessage) (billing.PaymentInfo, error) {
	var s struct {
		ID              string       `json:"id"`
		URL             string       `json:"url"`
		Mode            string       `json:"mode"`
		Status          string       `json:"status"`
		LiveMode        *bool        `json:"livemode"`
		Amount          *int64       `json:"amount_subtotal"`
		AmountTotal     *int64       `json:"amount_total"`
		Currency        string       `json:"currency"`
		PaymentIntent   idOrExpanded `json:"payment_intent"`
		AdaptivePricing struct {
			Enabled bool `json:"enabled"`
		} `json:"adaptive_pricing"`
		CurrencyConversion json.RawMessage `json:"currency_conversion"`
	}
	err := json.Unmarshal(raw, &s)
	if err != nil {
		return billing.PaymentInfo{}, &Error{Code: CodeDecodeError}
	}
	if !validID(s.ID) || s.Mode != "payment" || s.LiveMode == nil || s.Amount == nil || *s.Amount <= 0 || s.AmountTotal == nil || *s.AmountTotal < *s.Amount || !validCurrency(s.Currency) {
		return billing.PaymentInfo{}, &Error{Code: CodeDecodeError}
	}
	if s.AdaptivePricing.Enabled || (len(s.CurrencyConversion) > 0 && string(s.CurrencyConversion) != "null") {
		return billing.PaymentInfo{}, &Error{Code: CodeCurrencyMismatch}
	}
	switch s.Status {
	case "open", "complete", "expired":
	default:
		return billing.PaymentInfo{}, &Error{Code: CodeDecodeError}
	}
	if s.URL != "" {
		if err := validateRedirectURL(s.URL, "checkout.stripe.com"); err != nil {
			return billing.PaymentInfo{}, err
		}
	}
	info := billing.PaymentInfo{SessionID: s.ID, URL: s.URL, PaymentIntent: s.PaymentIntent.ID, Status: s.Status, Amount: *s.Amount, AmountTotal: *s.AmountTotal, Currency: s.Currency}
	if s.PaymentIntent.ID != "" && !validID(s.PaymentIntent.ID) {
		return billing.PaymentInfo{}, &Error{Code: CodeDecodeError}
	}
	if s.PaymentIntent.Object != nil {
		var pi paymentIntent
		if err := json.Unmarshal(s.PaymentIntent.Object, &pi); err != nil || !pi.valid() || pi.Currency != s.Currency || *pi.Amount != *s.AmountTotal {
			return billing.PaymentInfo{}, &Error{Code: CodeDecodeError}
		}
		info.IntentStatus = pi.Status
		info.Authorised = s.Status == "complete" && pi.Status == "requires_capture"
		if info.CaptureBefore, err = pi.captureBefore(); err != nil {
			return billing.PaymentInfo{}, err
		}
	} else if s.Status == "complete" {
		return billing.PaymentInfo{}, &Error{Code: CodeDecodeError}
	}
	return info, nil
}

// PaymentCheckout reads a session, its expanded PaymentIntent and the
// intent's latest charge (for CaptureBefore). Status is the session status;
// IntentStatus is the intent status. ErrNotFound if absent.
func (p *Provider) PaymentCheckout(ctx context.Context, sessionID string) (billing.PaymentInfo, error) {
	if !validID(sessionID) {
		return billing.PaymentInfo{}, &Error{Code: CodeInvalidID}
	}
	var raw json.RawMessage
	err := p.client.do(ctx, http.MethodGet, "/v1/checkout/sessions/"+sessionID, url.Values{"expand[]": {"payment_intent", "payment_intent.latest_charge"}}, "", &raw)
	if notFound(err) {
		return billing.PaymentInfo{}, billing.ErrNotFound
	}
	if err != nil {
		return billing.PaymentInfo{}, err
	}
	info, err := paymentSessionInfo(raw)
	if err != nil {
		return billing.PaymentInfo{}, err
	}
	if info.SessionID != sessionID {
		return billing.PaymentInfo{}, &Error{Code: CodeDecodeError}
	}
	return info, nil
}

func paymentResult(prep billing.Prepared, raw json.RawMessage) (billing.PaymentInfo, error) {
	if prep.Kind == billing.PreparedPaymentCheckout {
		info, err := paymentSessionInfo(raw)
		if err != nil {
			return billing.PaymentInfo{}, err
		}
		form, err := url.ParseQuery(string(prep.Body))
		if err != nil {
			return billing.PaymentInfo{}, &Error{Code: CodeInvalidParams}
		}
		amount, err := strconv.ParseInt(form.Get("line_items[0][price_data][unit_amount]"), 10, 64)
		if err != nil || amount != info.Amount || form.Get("line_items[0][price_data][currency]") != info.Currency {
			return billing.PaymentInfo{}, &Error{Code: CodeCurrencyMismatch}
		}
		return info, nil
	}
	var pi paymentIntent
	if err := json.Unmarshal(raw, &pi); err != nil || !pi.valid() {
		return billing.PaymentInfo{}, &Error{Code: CodeDecodeError}
	}
	action, status := "capture", "succeeded"
	if prep.Kind == billing.PreparedCancelPayment {
		action, status = "cancel", "canceled"
	}
	if prep.Path != "/v1/payment_intents/"+pi.ID+"/"+action || pi.Status != status {
		return billing.PaymentInfo{}, &Error{Code: CodeDecodeError}
	}
	return billing.PaymentInfo{PaymentIntent: pi.ID, IntentStatus: pi.Status, AmountTotal: *pi.Amount, Currency: pi.Currency}, nil
}

func (p *Provider) PrepareSetupCheckout(req billing.SetupCheckoutRequest) (billing.Prepared, error) {
	if !validID(req.Customer) || req.AccountSqid == "" || req.SuccessURL == "" || req.CancelURL == "" {
		return billing.Prepared{}, &Error{Code: CodeInvalidParams}
	}
	return prepared(billing.PreparedSetupCheckout, "/v1/checkout/sessions", url.Values{
		"mode": {"setup"}, "customer": {req.Customer}, "payment_method_types[0]": {"card"},
		"metadata[account]": {req.AccountSqid}, "setup_intent_data[metadata][account]": {req.AccountSqid},
		"success_url": {req.SuccessURL}, "cancel_url": {req.CancelURL},
	}, req.Key)
}
