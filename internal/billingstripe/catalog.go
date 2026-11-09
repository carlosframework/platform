package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
)

func safeErrorEnum(value string) string {
	switch value {
	case "customer_tax_location_invalid", "api_error", "card_error", "idempotency_error", "invalid_request_error", "rate_limit_error", "authentication_error", "card_declined", "resource_missing", "parameter_invalid_integer", "parameter_missing", "idempotency_key_in_use":
		return value
	default:
		return ""
	}
}

// safeErrorParam is safeErrorEnum for the error's "param": only the
// parameter names a caller acts on are kept, so nothing else from the
// provider's response body travels with the error.
func safeErrorParam(value string) string {
	switch value {
	case "proration_date", "quantity":
		return value
	default:
		return ""
	}
}

type Price struct {
	ProductID         string
	CurrencyOptions   map[string]json.RawMessage
	ID                string
	Active            bool
	LiveMode          bool
	Currency          string
	UnitAmount        int64
	TaxBehavior       string
	BillingScheme     string
	TransformQuantity json.RawMessage
	Metadata          map[string]string
	Recurring         struct {
		Interval      string `json:"interval"`
		IntervalCount int64  `json:"interval_count"`
		UsageType     string `json:"usage_type"`
	}
}

// UnmarshalJSON decodes a Price strictly enough that a null response body,
// or one missing "id" or "livemode", cannot pass. Both fields decode
// through pointers specifically so a caller can tell "absent" from "present
// and zero": a naive struct would decode a null object into LiveMode=false,
// which reads as test mode when the response in fact proved nothing at all.
func (p *Price) UnmarshalJSON(b []byte) error {
	var raw struct {
		ProductID         string                     `json:"product"`
		CurrencyOptions   map[string]json.RawMessage `json:"currency_options"`
		ID                *string                    `json:"id"`
		Active            bool                       `json:"active"`
		LiveMode          *bool                      `json:"livemode"`
		Currency          string                     `json:"currency"`
		UnitAmount        int64                      `json:"unit_amount"`
		TaxBehavior       string                     `json:"tax_behavior"`
		BillingScheme     string                     `json:"billing_scheme"`
		TransformQuantity json.RawMessage            `json:"transform_quantity"`
		Metadata          map[string]string          `json:"metadata"`
		Recurring         struct {
			Interval      string `json:"interval"`
			IntervalCount int64  `json:"interval_count"`
			UsageType     string `json:"usage_type"`
		} `json:"recurring"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw.ID == nil || *raw.ID == "" || raw.LiveMode == nil {
		return errors.New("billingstripe: price response missing id or livemode")
	}
	if !validID(*raw.ID) {
		return errors.New("billingstripe: price id has unexpected shape")
	}
	*p = Price{}
	p.ProductID = raw.ProductID
	p.CurrencyOptions = raw.CurrencyOptions
	p.ID = *raw.ID
	p.Active = raw.Active
	p.LiveMode = *raw.LiveMode
	p.Currency = raw.Currency
	p.UnitAmount = raw.UnitAmount
	p.TaxBehavior = raw.TaxBehavior
	p.BillingScheme = raw.BillingScheme
	p.TransformQuantity = raw.TransformQuantity
	p.Metadata = raw.Metadata
	p.Recurring = raw.Recurring
	return nil
}

func (c *Client) GetPrice(ctx context.Context, id string) (*Price, error) {
	if !validID(id) {
		return nil, &Error{Code: CodeInvalidID}
	}
	var x Price
	if err := c.do(ctx, http.MethodGet, "/v1/prices/"+id, url.Values{"expand[]": {"currency_options"}}, "", &x); err != nil {
		return nil, err
	}
	return &x, nil
}

type TaxRegistration struct {
	ID             string `json:"id"`
	Country        string `json:"country"`
	Status         string `json:"status"`
	ActiveFrom     int64  `json:"active_from"`
	CountryOptions map[string]struct {
		Type string `json:"type"`
	} `json:"country_options"`
}

func (c *Client) ListCheckouts(ctx context.Context, createdAfter, createdBefore int64) ([]Session, error) {
	return c.listCheckouts(ctx, "", createdAfter, createdBefore)
}

// ListCheckoutsForCustomer lists only the Checkout Sessions belonging to one
// Stripe customer, within a bounded creation window. The billing reconciler
// uses it to recover a single intent's lost checkout without ever opening a
// global, ever-growing window over every account's sessions.
func (c *Client) ListCheckoutsForCustomer(ctx context.Context, customerID string, createdAfter, createdBefore int64) ([]Session, error) {
	if !validID(customerID) {
		return nil, &Error{Code: CodeInvalidID}
	}
	return c.listCheckouts(ctx, customerID, createdAfter, createdBefore)
}

func (c *Client) listCheckouts(ctx context.Context, customerID string, createdAfter, createdBefore int64) ([]Session, error) {
	if createdAfter < 0 || createdBefore < createdAfter {
		return nil, &Error{Code: CodeInvalidParams}
	}
	var out []Session
	after := ""
	seen := map[string]bool{}
	for {
		q := url.Values{"limit": {"100"}, "created[gte]": {strconv.FormatInt(createdAfter, 10)}, "created[lte]": {strconv.FormatInt(createdBefore, 10)}}
		if customerID != "" {
			q.Set("customer", customerID)
		}
		if after != "" {
			q.Set("starting_after", after)
		}
		var page struct {
			Data    []json.RawMessage `json:"data"`
			HasMore bool              `json:"has_more"`
		}
		// A listing that fails after its first page returns, with the
		// error, the sessions of the pages it did read: each of those was
		// a provider answer, and a caller that records what it reads must
		// not lose them to a later page's failure. A caller that wants a
		// whole listing checks the error, as before.
		if err := c.do(ctx, http.MethodGet, "/v1/checkout/sessions", q, "", &page); err != nil {
			return out, err
		}
		// Each session on the page is decoded on its own: one that does
		// not decode fails the listing, and the ones that did decode are
		// still returned with that error. A page that repeats a session,
		// or carries one with no usable id, is broken pagination and the
		// listing is refused the same way, with what the page did say: a
		// session seen twice is two answers about it, and the second may
		// differ.
		var pageErr error
		lastID := ""
		for _, raw := range page.Data {
			var session Session
			if err := json.Unmarshal(raw, &session); err != nil {
				pageErr = &Error{Code: CodeDecodeError, HTTPStatus: http.StatusOK}
				continue
			}
			if !validID(session.ID) {
				if pageErr == nil {
					pageErr = &Error{Code: CodeBrokenPagination}
				}
				continue
			}
			if seen[session.ID] && pageErr == nil {
				pageErr = &Error{Code: CodeBrokenPagination}
			}
			seen[session.ID] = true
			out = append(out, session)
			lastID = session.ID
		}
		if pageErr != nil {
			return out, pageErr
		}
		if len(out) > 10000 {
			return out, &Error{Code: CodeTooManyRecords}
		}
		if !page.HasMore {
			return out, nil
		}
		if len(page.Data) == 0 {
			return out, &Error{Code: CodeBrokenPagination}
		}
		after = lastID
	}
}

func (c *Client) ActiveTaxRegistrations(ctx context.Context) ([]TaxRegistration, error) {
	var page struct {
		Data    []TaxRegistration `json:"data"`
		HasMore bool              `json:"has_more"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/tax/registrations", url.Values{"status": {"active"}, "limit": {"100"}}, "", &page); err != nil {
		return nil, err
	}
	if page.HasMore {
		return nil, &Error{Code: CodeTooManyRecords}
	}
	return page.Data, nil
}

// Coupon is a Stripe coupon trimmed to what the house-account flow must
// prove before it is ever attached to a Checkout Session: that it is a
// live-mode, still-valid, 100%-off-forever discount that carries no fixed
// amount and, if it restricts the products it applies to, includes the
// product being purchased. Anything less would let a coupon that charges
// the house account at renewal (a "once" duration, or a percent below 100)
// slip through unnoticed.
type Coupon struct {
	ID         string
	Valid      bool
	LiveMode   bool
	PercentOff *float64
	AmountOff  *int64
	// Currency is AmountOff's currency, lower case ("" for a percent-off
	// coupon).
	Currency          string
	Duration          string
	AppliesToProducts []string
	// MaxRedemptions and RedeemBy are limits after which the coupon stops
	// being valid; nil when it has none.
	MaxRedemptions *int64
	RedeemBy       *int64
}

func (cp *Coupon) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID         *string  `json:"id"`
		Valid      *bool    `json:"valid"`
		LiveMode   *bool    `json:"livemode"`
		PercentOff *float64 `json:"percent_off"`
		AmountOff  *int64   `json:"amount_off"`
		Currency   string   `json:"currency"`
		Duration   string   `json:"duration"`
		MaxRedeem  *int64   `json:"max_redemptions"`
		RedeemBy   *int64   `json:"redeem_by"`
		AppliesTo  *struct {
			Products []string `json:"products"`
		} `json:"applies_to"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw.ID == nil || *raw.ID == "" || raw.LiveMode == nil || raw.Valid == nil {
		return errors.New("billingstripe: coupon response missing id, valid or livemode")
	}
	if !ValidCouponID(*raw.ID) {
		return errors.New("billingstripe: coupon id has unexpected shape")
	}
	*cp = Coupon{}
	cp.ID = *raw.ID
	cp.Valid = *raw.Valid
	cp.LiveMode = *raw.LiveMode
	cp.PercentOff = raw.PercentOff
	cp.AmountOff = raw.AmountOff
	cp.Currency = raw.Currency
	cp.Duration = raw.Duration
	cp.MaxRedemptions = raw.MaxRedeem
	cp.RedeemBy = raw.RedeemBy
	if raw.AppliesTo != nil {
		cp.AppliesToProducts = raw.AppliesTo.Products
	}
	return nil
}

// couponIDRe is the charset of a coupon id: Stripe's generated ids and
// custom ones of letters, digits, '_' and '-'. Nothing that could leave the
// URL path segment it is placed in.
var couponIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

// ValidCouponID reports whether id can name a coupon in a request.
func ValidCouponID(id string) bool { return couponIDRe.MatchString(id) }

// GetCoupon reads one coupon, with applies_to expanded so a product-limited
// coupon's product list is available in the same call (Stripe returns
// applies_to only when asked).
func (c *Client) GetCoupon(ctx context.Context, id string) (*Coupon, error) {
	if !ValidCouponID(id) {
		return nil, &Error{Code: CodeInvalidID}
	}
	var cp Coupon
	if err := c.do(ctx, http.MethodGet, "/v1/coupons/"+id, url.Values{"expand[]": {"applies_to"}}, "", &cp); err != nil {
		return nil, err
	}
	if cp.ID != id {
		return nil, &Error{Code: CodeDecodeError}
	}
	return &cp, nil
}
