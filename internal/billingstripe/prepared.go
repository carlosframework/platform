package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// A prepared request is the exact form body Send will send: url.Values
// encoded, which sorts its keys, so the same request always produces the
// same bytes. Every parameter is resolved before it is encoded (price and
// item ids, the coupon id, URLs, metadata, the proration timestamp and
// every constant), and nothing is added at send time.

// prepared builds a keyed POST.
func prepared(kind, path string, form url.Values, key string) (billing.Prepared, error) {
	if key == "" {
		return billing.Prepared{}, &Error{Code: CodeMissingIdempotencyKey}
	}
	return billing.Prepared{Kind: kind, Method: http.MethodPost, Path: path, Body: []byte(form.Encode()), Key: key}, nil
}

// PrepareCustomer encodes a customer create for the account: its metadata
// plus optional owner email and tax location. Checkout collects the full address.
func (p *Provider) PrepareCustomer(accountSqid, key string, details ...billing.CustomerDetails) (billing.Prepared, error) {
	form, err := customerMetadataForm(accountSqid)
	if err != nil {
		return billing.Prepared{}, err
	}
	if len(details) > 1 {
		return billing.Prepared{}, &Error{Code: CodeInvalidParams}
	}
	if len(details) == 1 {
		d := details[0]
		if !noControlChars(d.Email) || !validPostalCode(d.PostalCode) || (d.Country != "" && !validCountry(d.Country)) || (d.Country == "" && d.PostalCode != "") {
			return billing.Prepared{}, &Error{Code: CodeInvalidParams}
		}
		if d.Email != "" {
			form.Set("email", d.Email)
		}
		if d.Country != "" {
			form.Set("address[country]", d.Country)
		}
		if d.PostalCode != "" {
			form.Set("address[postal_code]", d.PostalCode)
		}
	}
	return prepared(billing.PreparedCustomer, "/v1/customers", form, key)
}

// PrepareCheckout encodes a Checkout Session create: subscription mode in
// the request's currency, its line items by price id, Adaptive Pricing
// off, the billing address required and saved on the customer, the
// customer's name saved and an optional tax id collected (so Stripe Tax can
// reverse charge an EU business), automatic tax, the provider-time expiry, the success and cancel URLs, the purchase
// metadata on the session and on the subscription it makes, and either the
// resolved coupon (req.Coupon) or promotion codes.
func (p *Provider) PrepareCheckout(req billing.CheckoutRequest) (billing.Prepared, error) {
	if req.ExpiresAt.IsZero() || req.ExpiresAt.Unix() <= 0 {
		return billing.Prepared{}, &Error{Code: CodeInvalidParams}
	}
	params := CreateCheckoutParams{
		SuccessURL: req.SuccessURL,
		CancelURL:  req.CancelURL,
		CustomerID: req.Customer,
		Metadata: CheckoutMetadata{
			AccountSqid: req.AccountSqid, IntentID: req.IntentID, PriceBook: req.Book, Currency: req.Currency, Role: req.Role,
		},
		HouseCoupon: req.Coupon,
		Currency:    req.Currency,
	}
	for _, it := range req.Items {
		params.Items = append(params.Items, LineItem{PriceID: it.PriceID, Quantity: it.Quantity})
	}
	form, err := checkoutForm(params)
	if err != nil {
		return billing.Prepared{}, err
	}
	form.Set("billing_address_collection", "required")
	form.Set("customer_update[address]", "auto")
	// Optional VAT number: Stripe Tax applies reverse charge when an EU
	// business that gives one is eligible for it (never for a domestic sale,
	// which keeps VAT). tax_id_collection[required] stays unset (it
	// defaults to never). Stripe requires customer_update[name]=auto beside
	// tax_id_collection when the session has a customer, as ours always
	// does. These ride only on a newly prepared request: Send resends a
	// stored Prepared's bytes as they are.
	form.Set("customer_update[name]", "auto")
	form.Set("tax_id_collection[enabled]", "true")
	form.Set("expires_at", strconv.FormatInt(req.ExpiresAt.Unix(), 10))
	return prepared(billing.PreparedCheckout, "/v1/checkout/sessions", form, req.IdempotencyKey)
}

// PrepareExpire encodes expiring an open Checkout Session. It has no body.
func (p *Provider) PrepareExpire(sessionID, key string) (billing.Prepared, error) {
	if !validID(sessionID) {
		return billing.Prepared{}, &Error{Code: CodeInvalidID}
	}
	return prepared(billing.PreparedExpire, "/v1/checkout/sessions/"+sessionID+"/expire", url.Values{}, key)
}

// PrepareChange encodes a subscription change: each item by id (its
// quantity, a new price, or deleted), or a new item by price and quantity.
// ProrateNone changes quantities with no charge (proration_behavior none).
// ProrateNow invoices the prorated difference at once and, through
// payment_behavior=pending_if_incomplete, applies the change only once
// that is paid (provider fact 8). ProrationDate goes in exactly as given,
// to the second.
func (p *Provider) PrepareChange(req billing.ChangeRequest) (billing.Prepared, error) {
	if !validID(req.Subscription) {
		return billing.Prepared{}, &Error{Code: CodeInvalidID}
	}
	if len(req.Items) == 0 {
		return billing.Prepared{}, &Error{Code: CodeInvalidParams}
	}
	form := url.Values{}
	for i, it := range req.Items {
		prefix := fmt.Sprintf("items[%d]", i)
		switch {
		case it.ItemID == "":
			if it.Delete || !validID(it.PriceID) || it.Quantity < 1 {
				return billing.Prepared{}, &Error{Code: CodeInvalidParams}
			}
			form.Set(prefix+"[price]", it.PriceID)
			form.Set(prefix+"[quantity]", strconv.FormatInt(it.Quantity, 10))
		case !validID(it.ItemID):
			return billing.Prepared{}, &Error{Code: CodeInvalidID}
		case it.Delete:
			form.Set(prefix+"[id]", it.ItemID)
			form.Set(prefix+"[deleted]", "true")
		default:
			if it.Quantity < 1 || (it.PriceID != "" && !validID(it.PriceID)) {
				return billing.Prepared{}, &Error{Code: CodeInvalidParams}
			}
			form.Set(prefix+"[id]", it.ItemID)
			if it.PriceID != "" {
				form.Set(prefix+"[price]", it.PriceID)
			}
			form.Set(prefix+"[quantity]", strconv.FormatInt(it.Quantity, 10))
		}
	}
	switch req.Proration {
	case billing.ProrateNone:
		form.Set("proration_behavior", ProrationNone)
	case billing.ProrateNow:
		form.Set("proration_behavior", ProrationAlwaysInvoice)
		form.Set("payment_behavior", "pending_if_incomplete")
	default:
		return billing.Prepared{}, &Error{Code: CodeInvalidParams}
	}
	if !req.ProrationDate.IsZero() {
		if req.ProrationDate.Unix() <= 0 {
			return billing.Prepared{}, &Error{Code: CodeInvalidParams}
		}
		form.Set("proration_date", strconv.FormatInt(req.ProrationDate.Unix(), 10))
	}
	return prepared(billing.PreparedChange, "/v1/subscriptions/"+req.Subscription, form, req.IdempotencyKey)
}

// PrepareRenewal encodes stopping (renew false) or resuming renewal at the
// period end.
func (p *Provider) PrepareRenewal(subscription string, renew bool, key string) (billing.Prepared, error) {
	if !validID(subscription) {
		return billing.Prepared{}, &Error{Code: CodeInvalidID}
	}
	form := url.Values{}
	form.Set("cancel_at_period_end", strconv.FormatBool(!renew))
	return prepared(billing.PreparedRenewal, "/v1/subscriptions/"+subscription, form, key)
}

// preparedPathRe is the only kind of path Send will put after the base URL:
// /v1/ and id-shaped segments, nothing that could leave the API's host or
// climb out of /v1.
var preparedPathRe = regexp.MustCompile(`^/v1(/[A-Za-z0-9_]+)+$`)

// Send makes exactly one request: p.Body byte for byte, under p.Key, with
// no retry by this package or by net/http. A nil error is definite
// success; any other error wraps one of the outcome classes (classify),
// or is billing.ErrIdempotencyMismatch. Result carries the response's
// Idempotent-Replayed and Date headers whenever a response arrived.
func (p *Provider) Send(ctx context.Context, prep billing.Prepared) (billing.Result, error) {
	switch prep.Kind {
	case billing.PreparedSetupCheckout, billing.PreparedCustomer, billing.PreparedCheckout, billing.PreparedExpire, billing.PreparedChange, billing.PreparedRenewal,
		billing.PreparedPaymentCheckout, billing.PreparedCapture, billing.PreparedCancelPayment, billing.PreparedRefund:
	default:
		return billing.Result{}, fmt.Errorf("%w: unknown prepared kind %q, not sent", billing.ErrRefused, prep.Kind)
	}
	if prep.Method != http.MethodPost || prep.Key == "" || !preparedPathRe.MatchString(prep.Path) {
		return billing.Result{}, fmt.Errorf("%w: malformed prepared request, not sent", billing.ErrRefused)
	}
	var raw json.RawMessage
	meta, err := p.client.exchange(ctx, http.MethodPost, prep.Path, "", prep.Body, prep.Key, &raw)
	res := billing.Result{Replayed: meta.Replayed, ProviderTime: meta.Date}
	if err != nil {
		return res, classify(err)
	}
	if err := decodeResult(prep, raw, meta.Date, &res); err != nil {
		// The provider executed the request and answered 2xx, but not with
		// what was asked for: the outcome is not known to be the one
		// intended, and a resend replays the same answer.
		return res, fmt.Errorf("%w: %v", billing.ErrIndeterminate, err)
	}
	return res, nil
}

// decodeResult reads a 2xx answer to prep by its kind.
func decodeResult(prep billing.Prepared, raw json.RawMessage, date time.Time, res *billing.Result) error {
	switch prep.Kind {
	case billing.PreparedSetupCheckout:
		var sess struct {
			ID, URL, Mode, Status, Customer string
			LiveMode                        *bool `json:"livemode"`
		}
		if err := json.Unmarshal(raw, &sess); err != nil {
			return errors.New("billingstripe: setup answer does not decode")
		}
		form, _ := url.ParseQuery(string(prep.Body))
		if !validID(sess.ID) || sess.Mode != "setup" || sess.LiveMode == nil || sess.Customer != form.Get("customer") || sess.Status != "open" || validateRedirectURL(sess.URL, "checkout.stripe.com") != nil {
			return errors.New("billingstripe: invalid setup session")
		}
		res.Checkout = &billing.CheckoutInfo{ID: sess.ID, URL: sess.URL, Customer: sess.Customer, State: billing.CheckoutOpen}
	case billing.PreparedPaymentCheckout, billing.PreparedCapture, billing.PreparedCancelPayment:
		info, err := paymentResult(prep, raw)
		if err != nil {
			return err
		}
		res.Payment = &info
	case billing.PreparedRefund:
		info, err := refundResult(prep, raw)
		if err != nil {
			return err
		}
		res.Refund = &info
	case billing.PreparedCustomer:
		var cus Customer
		if err := json.Unmarshal(raw, &cus); err != nil {
			return errors.New("billingstripe: customer answer does not decode")
		}
		res.Customer = cus.ID
	case billing.PreparedCheckout, billing.PreparedExpire:
		var sess Session
		if err := json.Unmarshal(raw, &sess); err != nil {
			return errors.New("billingstripe: session answer does not decode")
		}
		if prep.Kind == billing.PreparedCheckout {
			form, _ := url.ParseQuery(string(prep.Body))
			if !sess.FixedCurrency(form.Get("currency")) {
				return &Error{Code: CodeCurrencyMismatch}
			}
		} else if prep.Path != "/v1/checkout/sessions/"+sess.ID+"/expire" {
			return errors.New("billingstripe: the expired session is not the one asked for")
		}
		info, err := sessionInfo(&sess)
		if err != nil {
			return err
		}
		res.Checkout = &info
	case billing.PreparedChange, billing.PreparedRenewal:
		var sub Subscription
		if err := json.Unmarshal(raw, &sub); err != nil {
			return errors.New("billingstripe: subscription answer does not decode")
		}
		if prep.Path != "/v1/subscriptions/"+sub.ID {
			return errors.New("billingstripe: the subscription answered is not the one asked for")
		}
		res.Subscription = subscriptionOf(&sub, date)
	}
	return nil
}

// classify maps a failed request onto the outcome classes (provider facts
// 1 to 5):
//
//   - 402 or a card_error: ErrPaymentFailed, the charge declined;
//   - a 409 saying a request under the same key is still executing
//     (idempotency_key_in_use, or an idempotency_error): ErrInFlight
//     (fact 3);
//   - any other 409, such as a lock on the object held by a concurrent
//     request: ErrNotExecuted (fact 2: a conflict with a concurrently
//     executing request begins no execution and saves nothing);
//   - an idempotency_error that is not a 409: ErrIdempotencyMismatch, the
//     key is held for other parameters (a programming error, none of the
//     classes);
//   - 429: ErrNotExecuted;
//   - any other 4xx: ErrRefused;
//   - 5xx (its body read or not), a redirect, or an answer that cannot be
//     read: ErrIndeterminate;
//   - a transport error or timeout before any status: ErrNoResponse;
//   - a request refused before it was sent: ErrRefused.
//
// The *Error stays wrapped for the log: its text carries no response body
// and no secret.
func classify(err error) error {
	var e *Error
	if !errors.As(err, &e) {
		return fmt.Errorf("%w: %w", billing.ErrIndeterminate, err)
	}
	class := billing.ErrIndeterminate
	switch e.Code {
	case CodeTimeout, CodeNetwork:
		class = billing.ErrNoResponse
		if e.HTTPStatus >= 500 {
			// The status arrived and the body was lost: still a 5xx, so still
			// indeterminate (fact 5), never a resend (Invariant 8).
			class = billing.ErrIndeterminate
		}
	case CodeMissingIdempotencyKey, CodeInvalidParams, CodeInvalidID:
		class = billing.ErrRefused
	case CodeAPIError:
		switch {
		case e.HTTPStatus == http.StatusPaymentRequired || e.StripeType == "card_error":
			class = billing.ErrPaymentFailed
		case e.HTTPStatus == http.StatusConflict:
			class = billing.ErrNotExecuted
			if e.StripeType == "idempotency_error" || e.StripeCode == "idempotency_key_in_use" {
				class = billing.ErrInFlight
			}
		case e.StripeType == "idempotency_error":
			class = billing.ErrIdempotencyMismatch
		case e.HTTPStatus == http.StatusTooManyRequests:
			class = billing.ErrNotExecuted
		case e.HTTPStatus >= 500:
			class = billing.ErrIndeterminate
		case e.HTTPStatus >= 400:
			class = billing.ErrRefused
		}
	}
	return fmt.Errorf("%w: %w", class, err)
}

// sessionInfo maps a Checkout Session onto the neutral read.
func sessionInfo(s *Session) (billing.CheckoutInfo, error) {
	info := billing.CheckoutInfo{
		ID: s.ID, Subscription: s.SubscriptionID, Customer: s.CustomerID, IntentID: s.Metadata["checkout_intent"], Reference: s.Metadata["purchase"],
		Role: s.Metadata["role"],
	}
	switch s.Status {
	case "open":
		info.State = billing.CheckoutOpen
	case "complete":
		info.State = billing.CheckoutComplete
	case "expired":
		info.State = billing.CheckoutExpired
	default:
		return billing.CheckoutInfo{}, fmt.Errorf("billingstripe: session %s has an unknown status", s.ID)
	}
	if s.URL != "" {
		if err := validateRedirectURL(s.URL, "checkout.stripe.com"); err != nil {
			return billing.CheckoutInfo{}, err
		}
		info.URL = s.URL
	}
	if s.ExpiresAt > 0 {
		info.ExpiresAt = time.Unix(s.ExpiresAt, 0).UTC()
	}
	return info, nil
}

// LiveSubscriptions pages through every subscription of the customer, in
// every status, and names the live ones (liveOf). Exhaustive:
// billing.ErrIncomplete past billing.MaxListPages pages.
func (p *Provider) LiveSubscriptions(ctx context.Context, customer string) ([]string, error) {
	if !validID(customer) {
		return nil, &Error{Code: CodeInvalidID}
	}
	out := []string{}
	err := p.client.listAll(ctx, "/v1/subscriptions", url.Values{"customer": {customer}, "status": {"all"}}, func(raw json.RawMessage) (string, error) {
		var s Subscription
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", err
		}
		if liveOf(s.Status) {
			out = append(out, s.ID)
		}
		return s.ID, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CustomerCheckouts pages through the customer's Checkout Sessions created
// at or after createdAfter, to the second (created[gte]), in every status.
// Exhaustive.
func (p *Provider) CustomerCheckouts(ctx context.Context, customer string, createdAfter time.Time) ([]billing.CheckoutInfo, error) {
	if !validID(customer) {
		return nil, &Error{Code: CodeInvalidID}
	}
	q := url.Values{"customer": {customer}, "created[gte]": {strconv.FormatInt(createdAfter.Unix(), 10)}}
	out := []billing.CheckoutInfo{}
	err := p.client.listAll(ctx, "/v1/checkout/sessions", q, func(raw json.RawMessage) (string, error) {
		var s Session
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", err
		}
		info, err := sessionInfo(&s)
		if err != nil {
			return "", err
		}
		out = append(out, info)
		return s.ID, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Checkout reads one Checkout Session.
func (p *Provider) Checkout(ctx context.Context, sessionID string) (billing.CheckoutInfo, error) {
	s, err := p.client.GetCheckout(ctx, sessionID)
	if notFound(err) {
		return billing.CheckoutInfo{}, billing.ErrNotFound
	}
	if err != nil {
		return billing.CheckoutInfo{}, err
	}
	return sessionInfo(s)
}

// errListDone stops listAll early: what was looked for has been found.
var errListDone = errors.New("billingstripe: list done")

// RenewalInvoice finds the subscription's renewal invoice for the period
// starting at periodStart and sums what it billed per price.
//
// Stripe's invoice list cannot filter on billing_reason, so this pages the
// subscription's invoices in every status (newest first, stopping at the
// match) and picks the subscription_cycle invoice for that period. A
// renewal invoice's own period looks back one period (Stripe: "This looks
// back one period for a subscription invoice"), so the renewal for the
// period starting at periodStart is the one whose period_end is
// periodStart; matching period_start would find the next year's renewal.
// Then it pages that invoice's lines exhaustively and sums the quantity of
// each subscription line by price, leaving out proration lines and
// one-off invoice items, which are not the renewal's quantities.
func (p *Provider) RenewalInvoice(ctx context.Context, subscription string, periodStart time.Time) (billing.InvoiceQuantities, error) {
	if !validID(subscription) {
		return billing.InvoiceQuantities{}, &Error{Code: CodeInvalidID}
	}
	want := periodStart.Unix()
	match := ""
	err := p.client.listAll(ctx, "/v1/invoices", url.Values{"subscription": {subscription}}, func(raw json.RawMessage) (string, error) {
		var inv struct {
			ID            string `json:"id"`
			BillingReason string `json:"billing_reason"`
			PeriodEnd     int64  `json:"period_end"`
		}
		if err := json.Unmarshal(raw, &inv); err != nil {
			return "", err
		}
		if inv.BillingReason == "subscription_cycle" && inv.PeriodEnd == want && validID(inv.ID) {
			match = inv.ID
			return inv.ID, errListDone
		}
		return inv.ID, nil
	})
	if err != nil {
		return billing.InvoiceQuantities{}, err
	}
	if match == "" {
		return billing.InvoiceQuantities{}, billing.ErrNotFound
	}
	out := billing.InvoiceQuantities{Invoice: match, PeriodStart: time.Unix(want, 0).UTC(), ByPrice: map[string]int64{}}
	err = p.client.listAll(ctx, "/v1/invoices/"+match+"/lines", nil, func(raw json.RawMessage) (string, error) {
		var line struct {
			ID        string `json:"id"`
			Type      string `json:"type"`
			Proration bool   `json:"proration"`
			Quantity  int64  `json:"quantity"`
			Price     *struct {
				ID string `json:"id"`
			} `json:"price"`
		}
		if err := json.Unmarshal(raw, &line); err != nil {
			return "", err
		}
		if line.Type == "subscription" && !line.Proration && line.Price != nil && line.Price.ID != "" {
			out.ByPrice[line.Price.ID] += line.Quantity
		}
		return line.ID, nil
	})
	if err != nil {
		return billing.InvoiceQuantities{}, err
	}
	return out, nil
}

// PortalURL opens a Customer Portal session under the locked configuration.
// It is a write: its failures are classified like Send's.
func (p *Provider) PortalURL(ctx context.Context, customer, returnURL, key string) (string, error) {
	ps, err := p.client.CreatePortal(ctx, customer, returnURL, p.portal, key)
	if err != nil {
		return "", classify(err)
	}
	return ps.URL, nil
}

// ClockProbe is one GET of the first configured price, in sorted order,
// made only for its Date header, which the client reports to ctx's
// recorder. It reads Prices, already granted, and needs no customer.
func (p *Provider) ClockProbe(ctx context.Context) error {
	if p.probePrice == "" {
		return errors.New("billingstripe: no price is configured for the clock probe")
	}
	return p.client.do(ctx, http.MethodGet, "/v1/prices/"+p.probePrice, nil, "", nil)
}
