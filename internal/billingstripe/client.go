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
	"bytes"
	"context"
	"crypto/tls"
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
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/billing"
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

// Stable, sanitized error codes. Error never carries a response body or
// any request secret: only these codes plus the HTTP status and, for a
// parsed Stripe API error, Stripe's own "type", "code" and "param" values.
// Stripe's "message" (which can echo request parameters back) travels only
// on a 401 or 403, where it describes the key, not the request: it names
// the permission a restricted key lacks. Any key-shaped token in it is
// redacted.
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
	// StripeMessage is Stripe's error "message", present only for a
	// CodeAPIError on a 401 or 403 (see stripeKeyMessage): control
	// characters dropped, key-shaped tokens redacted, length capped.
	StripeMessage string
	// Replayed reports that the provider answered from its memory of an
	// earlier request under the same idempotency key (its
	// Idempotent-Replayed header), and ran nothing now.
	Replayed bool
	// Cause is why a CodeDecodeError was refused, when the decoder said:
	// a list object that did not decode, naming what it was.
	Cause error
}

// Unwrap is the decode refusal's cause, nil when there is none.
func (e *Error) Unwrap() error { return e.Cause }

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
	if e.StripeParam != "" {
		parts = append(parts, "stripe_param="+e.StripeParam)
	}
	if e.StripeMessage != "" {
		parts = append(parts, "stripe_message="+strconv.Quote(e.StripeMessage))
	}
	if e.Cause != nil {
		parts = append(parts, "cause="+e.Cause.Error())
	}
	return strings.Join(parts, " ")
}

// Client calls the Stripe API. Zero value is not usable; build with
// NewClient.
type Client struct {
	secretKey  string
	baseURL    string
	httpClient *http.Client // reads: pooled connections
	// writeClient sends every POST, each on a connection of its own (see
	// newWriteTransport).
	writeClient *http.Client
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
	// Never follow a redirect: Stripe's API does not issue them, and
	// following one would replay the Authorization header (and thus the
	// restricted key) against a host we did not choose. Treat any 3xx as a
	// hard failure instead of a hop.
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := &Client{
		secretKey:   secretKey,
		baseURL:     defaultBaseURL,
		httpClient:  &http.Client{Timeout: requestTimeout, CheckRedirect: noRedirect},
		writeClient: &http.Client{Timeout: requestTimeout, CheckRedirect: noRedirect, Transport: newWriteTransport()},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c, nil
}

// newWriteTransport is the transport every POST goes through: HTTP/1.1,
// one connection per request, never reused.
//
// net/http resends a request by itself when a reused connection drops
// after the request was written, if it counts the request as replayable.
// A POST with an Idempotency-Key header does whenever its body can be
// rewound, and always when its body is empty, as an expiry's is (NewRequest
// makes it http.NoBody). No body type gives an empty POST both a
// Content-Length of 0 and no replay. A fresh connection is never retried,
// so with keep-alives off a POST is exactly one request on the wire, and
// every resend is the caller's decision. HTTP/2 is off for the same
// reason: its transport retries streams on its own rules. Writes are rare,
// so a handshake each costs little; reads keep pooled connections.
func newWriteTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableKeepAlives = true
	t.ForceAttemptHTTP2 = false
	t.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	// Clone copies DefaultTransport's TLS config, and once DefaultTransport
	// has been used (the read client does) its NextProtos hold "h2". With
	// that, the handshake offers h2 by ALPN, Stripe picks it, and this
	// HTTP/1.x transport reads an HTTP/2 SETTINGS frame as a malformed
	// response. Offer HTTP/1.1 only, on a config of our own.
	if t.TLSClientConfig != nil {
		t.TLSClientConfig = t.TLSClientConfig.Clone()
	} else {
		t.TLSClientConfig = &tls.Config{}
	}
	t.TLSClientConfig.NextProtos = []string{"http/1.1"}
	return t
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
		// Message is kept only for a 401 or 403 (stripeKeyMessage): on
		// other statuses Stripe's text can interpolate request parameters
		// (card numbers' last four, email addresses, free-text fields).
		Message string `json:"message"`
	} `json:"error"`
}

// maxStripeMessage caps the message an Error carries, in bytes.
const maxStripeMessage = 400

// keyToken matches a whole word holding anything shaped like a Stripe key
// or signing secret, masked or not, wherever in the word it starts
// ("x_rk_live_..." too): Stripe masks keys in its messages, but redact
// anyway. A plain word that happens to hold "sk_" ("desk_top") is
// redacted as well; over-redacting a log line is the safe side.
var keyToken = regexp.MustCompile(`(?i)[A-Za-z0-9_*.\-]*(?:rk|sk|pk|whsec)_[A-Za-z0-9_*.\-]*`)

// stripeKeyMessage is a 401 or 403 message made safe to log: control
// characters dropped first, so dropping one cannot rejoin a key the
// redaction already passed over, then key-shaped tokens redacted, then
// capped at maxStripeMessage bytes on a rune boundary.
func stripeKeyMessage(msg string) string {
	msg = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == '\u2028' || r == '\u2029' || r == utf8.RuneError {
			return -1
		}
		return r
	}, msg)
	msg = keyToken.ReplaceAllString(msg, "[redacted]")
	msg = strings.TrimSpace(msg)
	if len(msg) > maxStripeMessage {
		cut := maxStripeMessage
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut] + "..."
	}
	return msg
}

// keyWord matches a Stripe error code or param name: a short word of
// lowercase letters, digits, underscores, dots and brackets.
var keyWord = regexp.MustCompile(`^[a-z0-9_.\[\]]{1,64}$`)

// stripeKeyWord keeps a 401 or 403 error's code or param when it is
// word-shaped and not key-shaped, and drops it otherwise.
func stripeKeyWord(v string) string {
	if !keyWord.MatchString(v) || keyToken.MatchString(v) {
		return ""
	}
	return v
}

// response is what every answer carries besides its body.
type response struct {
	Status int
	// Date is the response's Date header, zero when it had none or it did
	// not parse.
	Date time.Time
	// Replayed is the Idempotent-Replayed header: the provider answered
	// from its memory of an earlier request under the same key (fact 7).
	Replayed bool
}

// do executes one request. Every POST requires idempotencyKey; GET ignores
// it. No retries: a failed request is returned to the caller exactly once.
func (c *Client) do(ctx context.Context, method, path string, form url.Values, idempotencyKey string, out any) error {
	_, err := c.call(ctx, method, path, form, idempotencyKey, out)
	return err
}

// call is do, also returning the response's headers of interest. A POST
// sends form as its body; any other method sends it as the query.
func (c *Client) call(ctx context.Context, method, path string, form url.Values, idempotencyKey string, out any) (response, error) {
	var body []byte
	query := ""
	if method == http.MethodPost {
		body = []byte(form.Encode())
	} else if len(form) > 0 {
		query = form.Encode()
	}
	return c.exchange(ctx, method, path, query, body, idempotencyKey, out)
}

// exchange makes one request with body as given, byte for byte. A POST is
// exactly one request on the wire (newWriteTransport). A GET is a read on a
// pooled connection: net/http may resend it by itself when a kept-alive
// connection drops, which is harmless, so a read counted as one request is
// the caller's count, not a wire guarantee. Every response that arrives, whatever its status,
// reports its Date header to ctx's billing.ClockRecorder (Invariant 9); a
// transport failure before the headers reports nothing.
func (c *Client) exchange(ctx context.Context, method, path, query string, body []byte, idempotencyKey string, out any) (response, error) {
	var meta response
	if method == http.MethodPost && idempotencyKey == "" {
		return meta, &Error{Code: CodeMissingIdempotencyKey}
	}

	reqURL := c.baseURL + path
	if query != "" {
		reqURL += "?" + query
	}
	var rd io.Reader
	hc := c.httpClient
	if method == http.MethodPost {
		rd = bytes.NewReader(body) // an exact Content-Length, 0 included
		hc = c.writeClient
	}

	req, err := http.NewRequestWithContext(ctx, method, reqURL, rd)
	if err != nil {
		return meta, &Error{Code: CodeInvalidParams}
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)
	req.Header.Set("Stripe-Version", apiVersion)
	req.Header.Set("Accept", "application/json")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}

	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil || isTimeout(err) {
			return meta, &Error{Code: CodeTimeout}
		}
		return meta, &Error{Code: CodeNetwork}
	}
	defer resp.Body.Close()
	meta.Status = resp.StatusCode
	meta.Replayed = resp.Header.Get("Idempotent-Replayed") == "true"
	if d, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		meta.Date = d.UTC()
	}
	billing.ObserveDate(ctx, meta.Date)

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		// CheckRedirect stopped us from following it, but a 3xx is still not
		// a status this API is supposed to return.
		return meta, &Error{Code: CodeUnexpectedRedirect, HTTPStatus: resp.StatusCode}
	}

	limited := io.LimitReader(resp.Body, maxResponseBytes+1)
	respBody, err := io.ReadAll(limited)
	if err != nil {
		return meta, &Error{Code: CodeNetwork, HTTPStatus: resp.StatusCode}
	}
	if len(respBody) > maxResponseBytes {
		return meta, &Error{Code: CodeResponseTooLarge, HTTPStatus: resp.StatusCode}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var env stripeErrorEnvelope
		_ = json.Unmarshal(respBody, &env) // best-effort; body itself never leaves this function
		apiErr := &Error{
			Code:        CodeAPIError,
			HTTPStatus:  resp.StatusCode,
			StripeType:  safeErrorEnum(env.Error.Type),
			StripeCode:  safeErrorEnum(env.Error.Code),
			StripeParam: safeErrorParam(env.Error.Param),
			Replayed:    meta.Replayed,
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			apiErr.StripeMessage = stripeKeyMessage(env.Error.Message)
			if apiErr.StripeCode == "" {
				apiErr.StripeCode = stripeKeyWord(env.Error.Code)
			}
			if apiErr.StripeParam == "" {
				apiErr.StripeParam = stripeKeyWord(env.Error.Param)
			}
		}
		return meta, apiErr
	}

	if out == nil {
		return meta, nil
	}
	if err := json.Unmarshal(respBody, out); err != nil {
		return meta, &Error{Code: CodeDecodeError, HTTPStatus: resp.StatusCode}
	}
	return meta, nil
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
	// UnitAmount is the price's unit_amount, nil when the response carried
	// none (a tiered or decimal price).
	UnitAmount *int64
	// HasDiscounts is the item carrying discounts of its own.
	HasDiscounts bool
	// Interval is the price's recurring interval ("year", "month", ...),
	// "" when the response carried none.
	Interval string
}

func (it *SubscriptionItem) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID        string            `json:"id"`
		Quantity  int64             `json:"quantity"`
		Discounts []json.RawMessage `json:"discounts"`
		Price     struct {
			ID         string `json:"id"`
			Currency   string `json:"currency"`
			UnitAmount *int64 `json:"unit_amount"`
			Recurring  *struct {
				Interval string `json:"interval"`
			} `json:"recurring"`
		} `json:"price"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	it.ID = raw.ID
	it.Quantity = raw.Quantity
	it.PriceID = raw.Price.ID
	it.PriceCurrency = raw.Price.Currency
	it.UnitAmount = raw.Price.UnitAmount
	it.HasDiscounts = len(raw.Discounts) > 0
	it.Interval = ""
	if raw.Price.Recurring != nil {
		it.Interval = raw.Price.Recurring.Interval
	}
	return nil
}

// Discount is one discount on a subscription: its coupon and when it stops
// applying (zero End: it has no end).
type Discount struct {
	Coupon Coupon
	End    time.Time
}

// UnmarshalJSON decodes an expanded discount or a bare discount id. A bare
// id, or a coupon that does not decode, leaves a Coupon with no amount:
// whatever reads it cannot tell what it takes off, and must say so rather
// than fail the subscription it came with.
func (d *Discount) UnmarshalJSON(b []byte) error {
	var v idOrExpanded
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*d = Discount{}
	if v.Object == nil {
		return nil
	}
	var raw struct {
		Coupon json.RawMessage `json:"coupon"`
		End    *int64          `json:"end"`
	}
	if err := json.Unmarshal(v.Object, &raw); err != nil {
		return err
	}
	if raw.End != nil && *raw.End > 0 {
		d.End = time.Unix(*raw.End, 0).UTC()
	}
	var cp Coupon
	if err := json.Unmarshal(raw.Coupon, &cp); err == nil {
		d.Coupon = cp
		return nil
	}
	var id struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw.Coupon, &id) == nil {
		d.Coupon.ID = id.ID
	}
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
	// PendingUpdate is a pending_update on the subscription: a charged
	// change waiting for its payment, dropped at PendingExpires.
	PendingUpdate  bool
	PendingExpires time.Time
	// LatestInvoiceStatus is the latest invoice's status ("open", "paid",
	// ...), "" unless the read expanded latest_invoice.
	LatestInvoiceStatus string
	// LatestInvoiceReason is its billing_reason, read with the status.
	LatestInvoiceReason string
	// Discounts are the subscription's own discounts, in the order Stripe
	// lists them. Each carries its coupon only when the read expanded
	// discounts.
	Discounts []Discount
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
		PendingUpdate *struct {
			ExpiresAt int64 `json:"expires_at"`
		} `json:"pending_update"`
		LatestInvoice idOrExpanded `json:"latest_invoice"`
		Discounts     []Discount   `json:"discounts"`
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
	s.Discounts = raw.Discounts
	if raw.PendingUpdate != nil {
		s.PendingUpdate = true
		if raw.PendingUpdate.ExpiresAt > 0 {
			s.PendingExpires = time.Unix(raw.PendingUpdate.ExpiresAt, 0).UTC()
		}
	}
	if raw.LatestInvoice.Object != nil {
		var inv struct {
			Status string `json:"status"`
			Reason string `json:"billing_reason"`
		}
		if err := json.Unmarshal(raw.LatestInvoice.Object, &inv); err != nil {
			return err
		}
		s.LatestInvoiceStatus, s.LatestInvoiceReason = inv.Status, inv.Reason
	}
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
	Role        string // left out of the request when empty, as for a plan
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
	if m.Role != "" {
		form.Set(prefix+"[role]", m.Role)
	}
}

// LineItem is one price on a checkout, with its quantity.
type LineItem struct {
	PriceID  string
	Quantity int64
}

// CreateCheckoutParams is a Checkout Session create, which checkoutForm
// encodes and PrepareCheckout completes. Deliberately absent:
// CustomerEmail (the customer is always the console's), payment_method_types
// (it overrides the Dashboard's dynamic methods) and currency_options (a
// price here is in one currency).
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

// CodeCurrencyMismatch: Stripe answered a Checkout create with a session
// that is not in the currency asked for, or that has Adaptive Pricing or a
// conversion on it.
const CodeCurrencyMismatch = "currency_mismatch"

// FixedCurrency reports whether a session is in exactly currency, with no
// Adaptive Pricing and no conversion: what every session this package
// creates must be, and what a caller checks again when it reads one back.
func (s *Session) FixedCurrency(currency string) bool {
	return validCurrency(currency) && s.Currency == currency && !s.AdaptivePricing && !s.Converted
}

// checkoutForm validates p and encodes the parameters every Checkout
// Session this package creates carries.
func checkoutForm(p CreateCheckoutParams) (url.Values, error) {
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
		if !ValidCouponID(p.HouseCoupon) {
			return nil, &Error{Code: CodeInvalidID}
		}
		form.Set("discounts[0][coupon]", p.HouseCoupon)
	} else if p.Metadata.Role == "" {
		form.Set("allow_promotion_codes", "true")
	}
	p.Metadata.set(form, "metadata")
	p.Metadata.set(form, "subscription_data[metadata]")
	return form, nil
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

// GetSubscription reads one subscription, with its latest invoice
// expanded so whether it is still being collected is in the same read, and
// its discounts expanded so their coupons are too.
func (c *Client) GetSubscription(ctx context.Context, id string) (*Subscription, error) {
	sub, _, err := c.getSubscription(ctx, id)
	return sub, err
}

// getSubscription is GetSubscription, also returning the response's Date.
func (c *Client) getSubscription(ctx context.Context, id string) (*Subscription, time.Time, error) {
	if !validID(id) {
		return nil, time.Time{}, &Error{Code: CodeInvalidID}
	}
	var sub Subscription
	meta, err := c.call(ctx, http.MethodGet, "/v1/subscriptions/"+id, url.Values{"expand[]": {"latest_invoice", "discounts"}}, "", &sub)
	if err != nil {
		return nil, meta.Date, err
	}
	return &sub, meta.Date, nil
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

// listPage is one page of any Stripe list.
type listPage struct {
	Data    []json.RawMessage `json:"data"`
	HasMore bool              `json:"has_more"`
}

// listAll pages through a Stripe list to completion (Invariant 3): up to
// billing.MaxListPages pages of listPageLimit, each continuing with
// starting_after the last id of the one before, and every status the
// query does not exclude. each decodes one object and returns its id, or
// errListDone to stop with success once what it looks for is found. A
// list longer than billing.MaxListPages pages is billing.ErrIncomplete; a
// page that says there is more but holds nothing, or repeats an id, is
// broken pagination. An object each refuses is a CodeDecodeError carrying
// each's error as its Cause. Either way nothing is returned for the caller
// to act on.
func (c *Client) listAll(ctx context.Context, path string, query url.Values, each func(raw json.RawMessage) (string, error)) error {
	seen := map[string]bool{}
	after := ""
	for page := 1; ; page++ {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("limit", strconv.Itoa(listPageLimit))
		if after != "" {
			q.Set("starting_after", after)
		}
		var lp listPage
		if err := c.do(ctx, http.MethodGet, path, q, "", &lp); err != nil {
			return err
		}
		for _, raw := range lp.Data {
			id, err := each(raw)
			if errors.Is(err, errListDone) {
				return nil
			}
			if err != nil {
				return &Error{Code: CodeDecodeError, HTTPStatus: http.StatusOK, Cause: err}
			}
			if !validID(id) || seen[id] {
				return &Error{Code: CodeBrokenPagination}
			}
			seen[id] = true
			after = id
		}
		if !lp.HasMore {
			return nil
		}
		if len(lp.Data) == 0 {
			return &Error{Code: CodeBrokenPagination}
		}
		if page == billing.MaxListPages {
			return billing.ErrIncomplete
		}
	}
}
