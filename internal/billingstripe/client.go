// Package billingstripe is a thin stdlib client for the Stripe API surface
// billing needs: Checkout, the Customer Portal, Subscriptions, Prices and
// Products, and webhook verification. adapter.go wraps it as a
// billing.Provider, which is all the console sees.
//
// No stripe-go, no retries (retry policy belongs to the caller: a billing
// call must never be retried with a fresh idempotency key, which is a
// decision only the caller's state machine can make safely), no network
// mutation beyond what a caller explicitly asks for.
package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// apiVersion is pinned so Stripe's response shapes never drift under us.
	// current_period_start/end still live on the subscription object at this
	// version; a later version moves them onto subscription items.
	apiVersion = "2025-02-24.acacia"

	defaultBaseURL = "https://api.stripe.com"

	// maxResponseBytes bounds how much of a response body we ever hold in
	// memory, independent of what Content-Length claims.
	maxResponseBytes = 1 << 20 // 1 MiB

	requestTimeout = 15 * time.Second
)

// Stable, sanitized error codes. Error never carries a response body,
// a Stripe error "message" (which can echo request parameters back) or
// any request secret — only these codes plus the HTTP status and, for a
// parsed Stripe API error, Stripe's own "type" and "code" enum values.
const (
	CodeInvalidParams         = "invalid_params"
	CodeInvalidID             = "invalid_id"
	CodeMissingIdempotencyKey = "missing_idempotency_key"
	CodeMutuallyExclusive     = "mutually_exclusive_params"
	CodeTimeout               = "timeout"
	CodeNetwork               = "network_error"
	CodeUnexpectedRedirect    = "unexpected_redirect"
	CodeUnexpectedRedirectURL = "unexpected_redirect_url"
	CodeResponseTooLarge      = "response_too_large"
	CodeDecodeError           = "decode_error"
	CodeAPIError              = "api_error"
	CodeBrokenPagination      = "broken_pagination"
	CodeTooManyRecords        = "too_many_records"
)

// Error is the only error shape this package returns. Its Error() string is
// stable and safe to log: no response body, no request body, no secret key.
type Error struct {
	Code       string
	HTTPStatus int    // 0 when the request never reached Stripe
	StripeType string // Stripe's error "type" field, present only for CodeAPIError
	StripeCode string // Stripe's error "code" field, present only for CodeAPIError
	// StripeParam is Stripe's error "param" field: the request parameter
	// the refusal is about. Present only for CodeAPIError.
	StripeParam string
	// Replayed reports that the provider answered from its memory of an
	// earlier request under the same idempotency key (its
	// Idempotent-Replayed header), and ran nothing now.
	Replayed bool
	// SessionID and Session are set only for CodeCurrencyMismatch: the
	// checkout session the provider did create, which is not the one that
	// was asked for. It exists and is open. The caller decides what to do
	// with it from the session itself (whose it is, above all), not from
	// the id alone.
	SessionID string
	Session   *Session
}

// RefusedParam reports whether Stripe refused the request outright as
// invalid because of the named parameter. Such a request was not executed.
func (e *Error) RefusedParam(name string) bool {
	return e != nil && e.Code == CodeAPIError && e.HTTPStatus == 400 && e.StripeType == "invalid_request_error" && e.StripeParam == name
}

func (e *Error) Error() string {
	parts := []string{"billingstripe: " + e.Code}
	if e.HTTPStatus != 0 {
		parts = append(parts, fmt.Sprintf("status=%d", e.HTTPStatus))
	}
	if e.StripeType != "" {
		parts = append(parts, "stripe_type="+e.StripeType)
	}
	if e.StripeCode != "" {
		parts = append(parts, "stripe_code="+e.StripeCode)
	}
	return strings.Join(parts, " ")
}

// Client calls the Stripe API. Zero value is not usable; build with
// NewClient.
type Client struct {
	secretKey  string
	baseURL    string
	httpClient *http.Client
}

// String and GoString redact the secret key so an accidental %v/%+v of a
// Client — a log line, a debugger dump, a panic trace — never prints it.
func (c *Client) String() string { return fmt.Sprintf("billingstripe.Client{baseURL:%q}", c.baseURL) }

func (c *Client) GoString() string { return c.String() }

// Option configures a Client at construction.
type Option func(*Client)

// WithBaseURL points the client at something other than api.stripe.com —
// an httptest.Server in tests.
func WithBaseURL(base string) Option {
	return func(c *Client) { c.baseURL = strings.TrimRight(base, "/") }
}

// NewClient builds a Client. secretKey must be a restricted key (rk_...);
// a full secret key (sk_...) grants far more than this package uses and is
// refused rather than silently accepted.
func NewClient(secretKey string, opts ...Option) (*Client, error) {
	if !strings.HasPrefix(secretKey, "rk_") {
		return nil, &Error{Code: CodeInvalidParams}
	}
	c := &Client{
		secretKey: secretKey,
		baseURL:   defaultBaseURL,
		httpClient: &http.Client{
			Timeout: requestTimeout,
			// Never follow a redirect: Stripe's API does not issue them, and
			// following one would replay the Authorization header (and thus
			// the restricted key) against a host we did not choose. Treat any
			// 3xx as a hard failure instead of a hop.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c, nil
}

// validIDRe matches the charset real Stripe object ids use. Interpolating
// an id into a URL path without this check is a path-traversal vector
// ("../../v1/customers") and a request-smuggling one.
var validIDRe = regexp.MustCompile(`^[A-Za-z0-9_]{1,255}$`)

func validID(id string) bool { return validIDRe.MatchString(id) }

type stripeErrorEnvelope struct {
	Error struct {
		Type  string `json:"type"`
		Code  string `json:"code"`
		Param string `json:"param"`
		// message and param are deliberately not decoded: Stripe's message
		// text can interpolate request parameters (card numbers' last four,
		// email addresses, free-text fields), and this package promises
		// never to surface response-body content in an error.
	} `json:"error"`
}

// do executes one request. Every POST requires idempotencyKey; GET ignores
// it. No retries: a failed request is returned to the caller exactly once.
func (c *Client) do(ctx context.Context, method, path string, form url.Values, idempotencyKey string, out any) error {
	if method == http.MethodPost && idempotencyKey == "" {
		return &Error{Code: CodeMissingIdempotencyKey}
	}

	reqURL := c.baseURL + path
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader(form.Encode())
	} else if len(form) > 0 {
		reqURL += "?" + form.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, method, reqURL, body)
	if err != nil {
		return &Error{Code: CodeInvalidParams}
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)
	req.Header.Set("Stripe-Version", apiVersion)
	req.Header.Set("Accept", "application/json")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil || isTimeout(err) {
			return &Error{Code: CodeTimeout}
		}
		return &Error{Code: CodeNetwork}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		// CheckRedirect stopped us from following it, but a 3xx is still not
		// a status this API is supposed to return.
		return &Error{Code: CodeUnexpectedRedirect, HTTPStatus: resp.StatusCode}
	}

	limited := io.LimitReader(resp.Body, maxResponseBytes+1)
	respBody, err := io.ReadAll(limited)
	if err != nil {
		return &Error{Code: CodeNetwork}
	}
	if len(respBody) > maxResponseBytes {
		return &Error{Code: CodeResponseTooLarge, HTTPStatus: resp.StatusCode}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var env stripeErrorEnvelope
		_ = json.Unmarshal(respBody, &env) // best-effort; body itself never leaves this function
		return &Error{
			Code:        CodeAPIError,
			HTTPStatus:  resp.StatusCode,
			StripeType:  safeErrorEnum(env.Error.Type),
			StripeCode:  safeErrorEnum(env.Error.Code),
			StripeParam: safeErrorParam(env.Error.Param),
			Replayed:    resp.Header.Get("Idempotent-Replayed") == "true",
		}
	}

	if out == nil {
		return nil
	}
	if err := json.Unmarshal(respBody, out); err != nil {
		return &Error{Code: CodeDecodeError, HTTPStatus: resp.StatusCode}
	}
	return nil
}

func isTimeout(err error) bool {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Timeout()
	}
	return false
}

// validateRedirectURL enforces that a session's hosted URL actually points
// at the Stripe-operated host it is supposed to, so a compromised or
// misconfigured upstream can't hand back a phishing redirect that our own
// client then treats as trustworthy. Validating the caller-supplied
// success/cancel/return URLs is the caller's job; this is the other
// direction — what Stripe hands back to us.
func validateRedirectURL(raw, wantHost string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != wantHost {
		return &Error{Code: CodeUnexpectedRedirectURL}
	}
	return nil
}

// idOrExpanded decodes a Stripe expandable field: a bare id string, a full
// object (when the caller asked Stripe to expand it), or null.
type idOrExpanded struct {
	ID     string
	Object json.RawMessage // non-nil only when Stripe sent a full object
}

func (v *idOrExpanded) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*v = idOrExpanded{}
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &v.ID)
	}
	var withID struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(b, &withID); err != nil {
		return err
	}
	v.ID = withID.ID
	v.Object = b
	return nil
}

// Session is a Checkout Session, trimmed to the fields the spec's
// entitlement flow needs.
type Session struct {
	ID                string
	URL               string
	Status            string
	PaymentStatus     string
	CustomerID        string
	SubscriptionID    string
	Subscription      *Subscription // set only when the caller asked Stripe to expand it
	ClientReferenceID string
	Metadata          map[string]string
	ExpiresAt         int64
	BillingCountry    string
	LiveMode          bool
	// Currency is the session's own currency, lower case, as Stripe
	// reports it ("" when the response carried none).
	Currency string
	// AdaptivePricing is true when the response says Adaptive Pricing is
	// enabled for the session, and Converted when it carries a currency
	// conversion. Prices here are fixed per currency: a session with
	// either is not one this package asked for.
	AdaptivePricing bool
	Converted       bool
}

// UnmarshalJSON decodes a Session strictly enough that a null response body,
// or one missing "id" or "livemode", cannot pass. Both fields decode through
// pointers specifically so a caller can tell "absent" from "present and
// zero": a naive struct would decode a null object into LiveMode=false,
// which reads as test mode when the response in fact proved nothing at all.
func (s *Session) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID                *string           `json:"id"`
		URL               string            `json:"url"`
		Status            string            `json:"status"`
		PaymentStatus     string            `json:"payment_status"`
		Customer          idOrExpanded      `json:"customer"`
		Subscription      idOrExpanded      `json:"subscription"`
		ClientReferenceID string            `json:"client_reference_id"`
		Metadata          map[string]string `json:"metadata"`
		ExpiresAt         int64             `json:"expires_at"`
		LiveMode          *bool             `json:"livemode"`
		Currency          string            `json:"currency"`
		AdaptivePricing   *struct {
			Enabled bool `json:"enabled"`
		} `json:"adaptive_pricing"`
		CurrencyConversion json.RawMessage `json:"currency_conversion"`
		CustomerDetails    struct {
			Address struct {
				Country string `json:"country"`
			} `json:"address"`
		} `json:"customer_details"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw.ID == nil || *raw.ID == "" || raw.LiveMode == nil {
		return errors.New("billingstripe: session response missing id or livemode")
	}
	if !validID(*raw.ID) {
		return errors.New("billingstripe: session id has unexpected shape")
	}
	*s = Session{}
	s.ID = *raw.ID
	s.URL = raw.URL
	s.Status = raw.Status
	s.PaymentStatus = raw.PaymentStatus
	s.CustomerID = raw.Customer.ID
	s.SubscriptionID = raw.Subscription.ID
	s.ClientReferenceID = raw.ClientReferenceID
	s.Metadata = raw.Metadata
	s.ExpiresAt, s.LiveMode, s.BillingCountry = raw.ExpiresAt, *raw.LiveMode, raw.CustomerDetails.Address.Country
	s.Currency = raw.Currency
	s.AdaptivePricing = raw.AdaptivePricing != nil && raw.AdaptivePricing.Enabled
	s.Converted = len(raw.CurrencyConversion) > 0 && string(raw.CurrencyConversion) != "null"
	if raw.Subscription.Object != nil {
		var sub Subscription
		if err := json.Unmarshal(raw.Subscription.Object, &sub); err != nil {
			return err
		}
		s.Subscription = &sub
	}
	return nil
}

// SubscriptionItem is one line of a subscription. Subscription.Items
// carries every item Stripe returned — this package never picks "the
// first" and drops the rest; a caller that only supports one item must
// reject a multi-item subscription itself.
type SubscriptionItem struct {
	ID       string
	PriceID  string
	Quantity int64
	// PriceCurrency is the currency of the item's price, lower case, as
	// Stripe reports it ("" when the response carried none).
	PriceCurrency string
}

func (it *SubscriptionItem) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID       string `json:"id"`
		Quantity int64  `json:"quantity"`
		Price    struct {
			ID       string `json:"id"`
			Currency string `json:"currency"`
		} `json:"price"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	it.ID = raw.ID
	it.Quantity = raw.Quantity
	it.PriceID = raw.Price.ID
	it.PriceCurrency = raw.Price.Currency
	return nil
}

// Subscription, trimmed to the fields entitlement and billing need.
type Subscription struct {
	ID                 string
	CustomerID         string
	Status             string
	Created            time.Time
	CurrentPeriodStart time.Time
	CurrentPeriodEnd   time.Time
	CancelAtPeriodEnd  bool
	Metadata           map[string]string
	Items              []SubscriptionItem
	LiveMode           bool
	ItemsHasMore       bool
	// Currency is the subscription's own currency, lower case, as Stripe
	// reports it ("" when the response carried none).
	Currency string
}

// UnmarshalJSON decodes a Subscription strictly enough that a null response
// body, or one missing "id" or "livemode", cannot pass. Both fields decode
// through pointers specifically so a caller can tell "absent" from "present
// and zero": a naive struct would decode a null object into LiveMode=false,
// which reads as test mode when the response in fact proved nothing at all.
func (s *Subscription) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID                 *string           `json:"id"`
		Customer           idOrExpanded      `json:"customer"`
		Status             string            `json:"status"`
		Created            int64             `json:"created"`
		CurrentPeriodStart int64             `json:"current_period_start"`
		CurrentPeriodEnd   int64             `json:"current_period_end"`
		CancelAtPeriodEnd  bool              `json:"cancel_at_period_end"`
		Metadata           map[string]string `json:"metadata"`
		LiveMode           *bool             `json:"livemode"`
		Currency           string            `json:"currency"`
		Items              struct {
			Data    []SubscriptionItem `json:"data"`
			HasMore bool               `json:"has_more"`
		} `json:"items"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw.ID == nil || *raw.ID == "" || raw.LiveMode == nil {
		return errors.New("billingstripe: subscription response missing id or livemode")
	}
	if !validID(*raw.ID) {
		return errors.New("billingstripe: subscription id has unexpected shape")
	}
	*s = Subscription{}
	s.ID = *raw.ID
	s.CustomerID = raw.Customer.ID
	s.Status = raw.Status
	s.Created = time.Unix(raw.Created, 0).UTC()
	s.CurrentPeriodStart = time.Unix(raw.CurrentPeriodStart, 0).UTC()
	s.CurrentPeriodEnd = time.Unix(raw.CurrentPeriodEnd, 0).UTC()
	s.CancelAtPeriodEnd = raw.CancelAtPeriodEnd
	s.Metadata = raw.Metadata
	s.Items = raw.Items.Data
	s.LiveMode, s.ItemsHasMore = *raw.LiveMode, raw.Items.HasMore
	s.Currency = raw.Currency
	return nil
}

// PortalSession is a Customer Portal session.
type PortalSession struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

// CheckoutMetadata is written to both the session and the subscription it
// creates. The customer the console created for the account is the
// purchase's identity; the metadata lets an operator, and the console's
// identity checks, see which account, intent, book and currency a
// subscription was bought under without trusting anything the buyer typed.
type CheckoutMetadata struct {
	AccountSqid string
	IntentID    string
	PriceBook   string
	Currency    string
}

func (m CheckoutMetadata) valid() bool {
	return m.AccountSqid != "" && validID(m.IntentID) && m.PriceBook != "" && validCurrency(m.Currency)
}

// validCurrency accepts a lower-case three-letter code. Which currencies
// are sold is the caller's rule; this only keeps anything else out of a
// request.
func validCurrency(c string) bool {
	if len(c) != 3 {
		return false
	}
	for i := 0; i < 3; i++ {
		if c[i] < 'a' || c[i] > 'z' {
			return false
		}
	}
	return true
}

func (m CheckoutMetadata) set(form url.Values, prefix string) {
	form.Set(prefix+"[account_sqid]", m.AccountSqid)
	form.Set(prefix+"[checkout_intent]", m.IntentID)
	form.Set(prefix+"[price_book]", m.PriceBook)
	form.Set(prefix+"[currency]", m.Currency)
}

// LineItem is one price on a checkout, with its quantity.
type LineItem struct {
	PriceID  string
	Quantity int64
}

// CreateCheckoutParams. Deliberately absent: CustomerEmail (when neither
// CustomerID nor an email is set, Checkout collects the buyer's identity
// itself), payment_method_types (it overrides the Dashboard's dynamic
// methods) and currency_options (a price here is in one currency).
//
// Prices are fixed in each currency they are sold in, so a session is
// created in exactly the currency the buyer chose, and Adaptive Pricing,
// which would present and charge a converted amount, is switched off on
// every session.
type CreateCheckoutParams struct {
	// Items is the plan's price at quantity 1 and one line per pack: every
	// item a subscription is bought with, all in Currency.
	Items             []LineItem
	SuccessURL        string
	CancelURL         string
	CustomerID        string // optional: an existing Stripe customer
	ClientReferenceID string
	Metadata          CheckoutMetadata

	// HouseCoupon, when set, attaches a 100%-off coupon and suppresses
	// promotion codes (Stripe refuses a session carrying both). Leave empty
	// for the ordinary path, which enables promotion codes.
	HouseCoupon string

	// Currency is the currency the session must be in: the prices' own.
	// It is sent to Stripe, which refuses a session whose prices are in
	// another currency, and the session that comes back is checked
	// against it. Required.
	Currency string
}

// CodeCurrencyMismatch: Stripe answered with a session that is not in the
// currency asked for, or that has Adaptive Pricing or a conversion on it.
const CodeCurrencyMismatch = "currency_mismatch"

// FixedCurrency reports whether a session is in exactly currency, with no
// Adaptive Pricing and no conversion: what every session this package
// creates must be, and what a caller checks again when it reads one back.
func (s *Session) FixedCurrency(currency string) bool {
	return validCurrency(currency) && s.Currency == currency && !s.AdaptivePricing && !s.Converted
}

// CreateCheckout starts a subscription-mode Checkout Session at exactly the
// configured price and quantity. idempotencyKey is required and is never
// generated by this package — a caller retrying a failed create must reuse
// the same key, or it is not a retry.
func (c *Client) CreateCheckout(ctx context.Context, p CreateCheckoutParams, idempotencyKey string) (*Session, error) {
	if len(p.Items) == 0 {
		return nil, &Error{Code: CodeInvalidParams}
	}
	for _, it := range p.Items {
		if !validID(it.PriceID) {
			return nil, &Error{Code: CodeInvalidID}
		}
		if it.Quantity < 1 {
			return nil, &Error{Code: CodeInvalidParams}
		}
	}
	if p.SuccessURL == "" || p.CancelURL == "" {
		return nil, &Error{Code: CodeInvalidParams}
	}
	if !p.Metadata.valid() {
		return nil, &Error{Code: CodeInvalidParams}
	}
	if !validID(p.CustomerID) {
		return nil, &Error{Code: CodeInvalidID}
	}
	if !validCurrency(p.Currency) || p.Metadata.Currency != p.Currency {
		return nil, &Error{Code: CodeInvalidParams}
	}

	form := url.Values{}
	form.Set("mode", "subscription")
	form.Set("currency", p.Currency)
	form.Set("adaptive_pricing[enabled]", "false")
	for i, it := range p.Items {
		form.Set(fmt.Sprintf("line_items[%d][price]", i), it.PriceID)
		form.Set(fmt.Sprintf("line_items[%d][quantity]", i), strconv.FormatInt(it.Quantity, 10))
	}
	form.Set("success_url", p.SuccessURL)
	form.Set("cancel_url", p.CancelURL)
	form.Set("automatic_tax[enabled]", "true")
	if p.ClientReferenceID != "" {
		form.Set("client_reference_id", p.ClientReferenceID)
	}
	if p.CustomerID != "" {
		form.Set("customer", p.CustomerID)
	}
	if p.HouseCoupon != "" {
		form.Set("discounts[0][coupon]", p.HouseCoupon)
	} else {
		form.Set("allow_promotion_codes", "true")
	}
	p.Metadata.set(form, "metadata")
	p.Metadata.set(form, "subscription_data[metadata]")

	var sess Session
	if err := c.do(ctx, http.MethodPost, "/v1/checkout/sessions", form, idempotencyKey, &sess); err != nil {
		return nil, err
	}
	if err := validateRedirectURL(sess.URL, "checkout.stripe.com"); err != nil {
		return nil, err
	}
	if !sess.FixedCurrency(p.Currency) {
		return nil, &Error{Code: CodeCurrencyMismatch, SessionID: sess.ID, Session: &sess}
	}
	return &sess, nil
}

// GetCheckout reads back a Checkout Session with its subscription expanded,
// so a completed session's subscription state is available in one call.
func (c *Client) GetCheckout(ctx context.Context, id string) (*Session, error) {
	if !validID(id) {
		return nil, &Error{Code: CodeInvalidID}
	}
	form := url.Values{}
	form.Add("expand[]", "subscription")
	var sess Session
	if err := c.do(ctx, http.MethodGet, "/v1/checkout/sessions/"+id, form, "", &sess); err != nil {
		return nil, err
	}
	return &sess, nil
}

// ExpireCheckout expires an open Checkout Session early.
func (c *Client) ExpireCheckout(ctx context.Context, id, idempotencyKey string) (*Session, error) {
	if !validID(id) {
		return nil, &Error{Code: CodeInvalidID}
	}
	var sess Session
	if err := c.do(ctx, http.MethodPost, "/v1/checkout/sessions/"+id+"/expire", nil, idempotencyKey, &sess); err != nil {
		return nil, err
	}
	return &sess, nil
}

// CreatePortal opens a Customer Portal session for card updates,
// cancellation and invoice history, against the given Configuration —
// configurationID is required rather than left to Stripe's account-default
// configuration, so the caller (and GetPortalConfiguration) always knows
// exactly which feature set a session was opened under.
func (c *Client) CreatePortal(ctx context.Context, customerID, returnURL, configurationID, idempotencyKey string) (*PortalSession, error) {
	if !validID(customerID) {
		return nil, &Error{Code: CodeInvalidID}
	}
	if returnURL == "" {
		return nil, &Error{Code: CodeInvalidParams}
	}
	if !validID(configurationID) {
		return nil, &Error{Code: CodeInvalidID}
	}
	form := url.Values{}
	form.Set("customer", customerID)
	form.Set("return_url", returnURL)
	form.Set("configuration", configurationID)
	var ps PortalSession
	if err := c.do(ctx, http.MethodPost, "/v1/billing_portal/sessions", form, idempotencyKey, &ps); err != nil {
		return nil, err
	}
	if err := validateRedirectURL(ps.URL, "billing.stripe.com"); err != nil {
		return nil, err
	}
	return &ps, nil
}

// GetSubscription reads one subscription.
func (c *Client) GetSubscription(ctx context.Context, id string) (*Subscription, error) {
	if !validID(id) {
		return nil, &Error{Code: CodeInvalidID}
	}
	var sub Subscription
	if err := c.do(ctx, http.MethodGet, "/v1/subscriptions/"+id, nil, "", &sub); err != nil {
		return nil, err
	}
	return &sub, nil
}

// Proration behaviours UpdateQuantityWith accepts. They are Stripe's own
// values for proration_behavior.
const (
	ProrationAlwaysInvoice    = "always_invoice"    // invoice and collect the proration now
	ProrationCreateProrations = "create_prorations" // add it to the next invoice
	ProrationNone             = "none"              // change the quantity, prorate nothing
)

// UpdateQuantity changes one subscription item's quantity, invoicing the
// proration immediately (always_invoice) rather than deferring it to the
// next regular invoice.
func (c *Client) UpdateQuantity(ctx context.Context, itemID string, quantity int64, idempotencyKey string) (*SubscriptionItem, error) {
	return c.UpdateQuantityWith(ctx, itemID, quantity, ProrationAlwaysInvoice, time.Time{}, idempotencyKey)
}

// UpdateQuantityWith changes one subscription item's quantity under the
// named proration behaviour. When the proration is collected is a product
// decision the caller carries; nothing here defaults it.
//
// A non-zero prorationDate is sent as proration_date: the proration is
// computed as of that instant, and the provider refuses the request when
// the instant lies outside the subscription's current period. A caller that
// decided the update in one period therefore cannot have it charged into
// the next.
func (c *Client) UpdateQuantityWith(ctx context.Context, itemID string, quantity int64, proration string, prorationDate time.Time, idempotencyKey string) (*SubscriptionItem, error) {
	if !validID(itemID) {
		return nil, &Error{Code: CodeInvalidID}
	}
	if quantity < 1 {
		return nil, &Error{Code: CodeInvalidParams}
	}
	switch proration {
	case ProrationAlwaysInvoice, ProrationCreateProrations, ProrationNone:
	default:
		return nil, &Error{Code: CodeInvalidParams}
	}
	form := url.Values{}
	form.Set("quantity", strconv.FormatInt(quantity, 10))
	form.Set("proration_behavior", proration)
	if !prorationDate.IsZero() {
		if prorationDate.Unix() <= 0 {
			return nil, &Error{Code: CodeInvalidParams}
		}
		form.Set("proration_date", strconv.FormatInt(prorationDate.Unix(), 10))
	}
	var item SubscriptionItem
	if err := c.do(ctx, http.MethodPost, "/v1/subscription_items/"+itemID, form, idempotencyKey, &item); err != nil {
		return nil, err
	}
	return &item, nil
}

// What a fence request found (FenceQuantityKey).
const (
	// FenceTaken: the fence request ran. The key now belongs to it, so the
	// operation's own request never ran under this key, and cannot while
	// the provider remembers the key.
	FenceTaken = "fence"
	// FenceHeldByRequest: the provider refused the fence request because
	// the key already belongs to a request with other parameters, which is
	// the operation's own. That request began executing. It says nothing
	// about how it ended: it may have succeeded, failed for good, or ended
	// in an error the provider itself calls indeterminate (a 500, which it
	// may still reconcile). A second copy of it runs nothing.
	FenceHeldByRequest = "request"
)

// FenceQuantityKey tries to make the provider refuse any later quantity
// update sent under idempotencyKey, without changing anything a customer is
// billed for.
//
// The provider remembers an idempotency key with the parameters it was
// first used with, and refuses the key with any other parameters. This
// sends a metadata-only update of the item under the key. It returns
// FenceTaken or FenceHeldByRequest (above), or "" with no error when a
// request under the key is executing at this moment (a 409); the caller
// asks again later.
//
// Every other answer is an error and means nothing is known to hold the
// key. That includes a missing item: a 404 saves no result, and the same
// answer comes back for an item id that belongs to another account or
// mode.
//
// The provider's memory of a key is not permanent. Stripe documents that a
// key may be removed once it is at least 24 hours old, counted from the
// request that first used it. FenceTaken therefore holds for 24 hours from
// this call, and FenceHeldByRequest only until 24 hours after the
// operation's own request, which may be nearly over.
func (c *Client) FenceQuantityKey(ctx context.Context, itemID string, generation int64, idempotencyKey string) (kind string, err error) {
	if !validID(itemID) {
		return "", &Error{Code: CodeInvalidID}
	}
	if generation < 0 {
		return "", &Error{Code: CodeInvalidParams}
	}
	form := url.Values{}
	form.Set("metadata[quantity_fence]", strconv.FormatInt(generation, 10))
	var item SubscriptionItem
	err = c.do(ctx, http.MethodPost, "/v1/subscription_items/"+itemID, form, idempotencyKey, &item)
	if err == nil {
		if item.ID != itemID {
			return "", &Error{Code: CodeDecodeError}
		}
		return FenceTaken, nil
	}
	var refused *Error
	if errors.As(err, &refused) && refused.Code == CodeAPIError {
		switch {
		case refused.HTTPStatus == http.StatusBadRequest && refused.StripeType == "idempotency_error":
			return FenceHeldByRequest, nil
		case refused.HTTPStatus == http.StatusConflict:
			return "", nil
		}
	}
	return "", err
}

// ListCustomerSubscriptions reads one page of a customer's subscriptions in
// every status, newest first (Stripe's list order), at most limit. One
// request; it never pages.
func (c *Client) ListCustomerSubscriptions(ctx context.Context, customerID string, limit int) ([]Subscription, error) {
	if !validID(customerID) {
		return nil, &Error{Code: CodeInvalidID}
	}
	if limit < 1 || limit > listPageLimit {
		return nil, &Error{Code: CodeInvalidParams}
	}
	form := url.Values{}
	form.Set("customer", customerID)
	form.Set("status", "all")
	form.Set("limit", strconv.Itoa(limit))
	var page subscriptionListResponse
	if err := c.do(ctx, http.MethodGet, "/v1/subscriptions", form, "", &page); err != nil {
		return nil, err
	}
	for _, s := range page.Data {
		if !validID(s.ID) {
			return nil, &Error{Code: CodeDecodeError}
		}
	}
	return page.Data, nil
}

type subscriptionListResponse struct {
	Data    []Subscription `json:"data"`
	HasMore bool           `json:"has_more"`
}

const (
	listPageLimit  = 100
	listMaxRecords = 10000
)

// ListSubscriptions walks every page of Stripe's subscription list across
// every status (Stripe's default list excludes canceled subscriptions,
// which this package must still see to reconcile entitlement), stopping at
// listMaxRecords (a runaway account list must not be read into memory
// without bound) and refusing to loop forever against a cursor stuck on a
// page that reports more records but returns none, or against a cursor
// that revisits an id it has already seen — including a multi-page cycle
// (A -> B -> A) that a same-as-last-page check alone would miss.
func (c *Client) ListSubscriptions(ctx context.Context) ([]Subscription, error) {
	var out []Subscription
	cursor := ""
	seen := map[string]bool{}
	for {
		form := url.Values{}
		form.Set("limit", strconv.Itoa(listPageLimit))
		form.Set("status", "all")
		if cursor != "" {
			form.Set("starting_after", cursor)
		}
		var page subscriptionListResponse
		if err := c.do(ctx, http.MethodGet, "/v1/subscriptions", form, "", &page); err != nil {
			return nil, err
		}
		if len(page.Data) == 0 {
			if page.HasMore {
				return nil, &Error{Code: CodeBrokenPagination}
			}
			break
		}
		for _, sub := range page.Data {
			if !validID(sub.ID) || seen[sub.ID] {
				return nil, &Error{Code: CodeBrokenPagination}
			}
			seen[sub.ID] = true
		}
		out = append(out, page.Data...)
		if len(out) > listMaxRecords {
			return nil, &Error{Code: CodeTooManyRecords}
		}
		if !page.HasMore {
			break
		}
		cursor = page.Data[len(page.Data)-1].ID
	}
	return out, nil
}
