package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"unicode"
)

// maxPostalCodeLen bounds a field this package forwards verbatim into a
// form value and, on decode, never persists — but an unbounded string is
// still a way to inflate a request or a log line.
const maxPostalCodeLen = 20

// isoCountryRe enforces ISO 3166-1 alpha-2: exactly two upper-case ASCII
// letters. Stripe's address[country] accepts nothing else, and the two-letter
// shape also rejects every control character by construction.
var isoCountryRe = regexp.MustCompile(`^[A-Z]{2}$`)

func validCountry(country string) bool { return isoCountryRe.MatchString(country) }

// noControlChars guards free-form fields (postal code, account sqid) that
// carry no charset restriction of their own: a control character has no
// business in a billing address or an error log.
func noControlChars(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validPostalCode(postal string) bool {
	return len(postal) <= maxPostalCodeLen && noControlChars(postal)
}

// CustomerParams is exactly the billing location Stripe's tax engine needs.
// Deliberately absent: name, email, line1/2, city, state — this package
// never collects, stores or forwards a customer's full billing identity,
// only the country (and, where Stripe requires it, postal code) automatic
// tax actually consumes.
type CustomerParams struct {
	Country     string // ISO 3166-1 alpha-2, upper case (e.g. "US")
	PostalCode  string // optional; Stripe requires it for US, CA, IN
	AccountSqid string
	IntentID    string
}

func (p CustomerParams) valid() bool {
	if !validCountry(p.Country) {
		return false
	}
	if p.AccountSqid == "" || !noControlChars(p.AccountSqid) {
		return false
	}
	if !validID(p.IntentID) {
		return false
	}
	return validPostalCode(p.PostalCode)
}

func (p CustomerParams) setMetadata(form url.Values) {
	form.Set("metadata[account_sqid]", p.AccountSqid)
	form.Set("metadata[checkout_intent]", p.IntentID)
}

// Customer is a Stripe Customer trimmed to exactly what the tax-location
// flow needs to verify: which country Stripe is actually taxing at, and
// whether a saved shipping address exists to contest that (a shipping
// address wins over the billing address for tax purposes, so its mere
// presence — never its content — is what callers need). Deliberately
// absent: name, email, phone, the rest of the address, and any payment
// method; this package never stores or exposes a customer's full billing
// identity or card details.
type Customer struct {
	ID           string
	LiveMode     bool
	Country      string
	HasShipping  bool
	AutomaticTax string // tax.automatic_tax: "supported", "not_collecting", "unrecognized_location", "failed", or "" when tax was not expanded
	TaxCountry   string // tax.location.country; "" when tax was not expanded or has no location yet
	Metadata     map[string]string
}

// UnmarshalJSON decodes a Customer strictly enough that a null response
// body, or one missing "id" or "livemode", cannot pass. Both fields decode
// through pointers specifically so a caller can tell "absent" from "present
// and zero": a naive struct would decode a null object into LiveMode=false,
// which reads as test mode when the response in fact proved nothing at all.
func (cus *Customer) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID       *string `json:"id"`
		LiveMode *bool   `json:"livemode"`
		Address  *struct {
			Country string `json:"country"`
		} `json:"address"`
		Shipping json.RawMessage   `json:"shipping"`
		Metadata map[string]string `json:"metadata"`
		Tax      *struct {
			AutomaticTax string `json:"automatic_tax"`
			Location     *struct {
				Country string `json:"country"`
			} `json:"location"`
		} `json:"tax"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw.ID == nil || *raw.ID == "" || raw.LiveMode == nil {
		return errors.New("billingstripe: customer response missing id or livemode")
	}
	if !validID(*raw.ID) {
		return errors.New("billingstripe: customer id has unexpected shape")
	}
	cus.ID = *raw.ID
	cus.LiveMode = *raw.LiveMode
	if raw.Address != nil {
		cus.Country = raw.Address.Country
	}
	cus.HasShipping = len(raw.Shipping) > 0 && string(raw.Shipping) != "null"
	cus.Metadata = raw.Metadata
	if raw.Tax != nil {
		cus.AutomaticTax = raw.Tax.AutomaticTax
		if raw.Tax.Location != nil {
			cus.TaxCountry = raw.Tax.Location.Country
		}
	}
	return nil
}

// maxAccountSqidLen bounds the one value a 6b customer create carries.
const maxAccountSqidLen = 64

// customerMetadataForm is a customer create as Plan 6b makes it: the
// account's sqid in metadata and nothing else. No address: Checkout
// collects the billing address (billing_address_collection=required) and
// saves it on the customer (customer_update[address]=auto), and automatic
// tax reads it from there.
func customerMetadataForm(accountSqid string) (url.Values, error) {
	if accountSqid == "" || len(accountSqid) > maxAccountSqidLen || !noControlChars(accountSqid) {
		return nil, &Error{Code: CodeInvalidParams}
	}
	form := url.Values{}
	form.Set("metadata[account_sqid]", accountSqid)
	return form, nil
}

// CreateCustomer creates a Stripe Customer carrying only a billing country
// (and, when given, a postal code) plus the account/intent metadata
// entitlement needs to attribute the customer later. tax[validate_location]
// is set to "immediately" so a location Stripe's tax engine cannot resolve
// fails the create outright, before any Checkout Session — and so before
// any payment — is ever created against it.
func (c *Client) CreateCustomer(ctx context.Context, p CustomerParams, idempotencyKey string) (*Customer, error) {
	if !p.valid() {
		return nil, &Error{Code: CodeInvalidParams}
	}
	form := url.Values{}
	form.Set("address[country]", p.Country)
	if p.PostalCode != "" {
		form.Set("address[postal_code]", p.PostalCode)
	}
	form.Set("tax[validate_location]", "immediately")
	p.setMetadata(form)

	var cus Customer
	if err := c.do(ctx, http.MethodPost, "/v1/customers", form, idempotencyKey, &cus); err != nil {
		return nil, err
	}
	return &cus, nil
}

// UpdateCustomerLocation overwrites an existing Customer's billing location.
// Unlike CreateCustomer, it always sends address[postal_code] — as the given
// value, or as "" to clear one left over from a previous country — because a
// stale postal code from an earlier update must not silently keep steering
// tax at the old jurisdiction. line1, line2, city, state and shipping are
// cleared for the same reason: a saved shipping address, in particular,
// takes priority over the billing address for tax purposes, so leaving one
// in place would make this update a no-op from the tax engine's point of
// view.
func (c *Client) UpdateCustomerLocation(ctx context.Context, id string, p CustomerParams, idempotencyKey string) (*Customer, error) {
	if !validID(id) {
		return nil, &Error{Code: CodeInvalidID}
	}
	if !p.valid() {
		return nil, &Error{Code: CodeInvalidParams}
	}
	form := url.Values{}
	form.Set("address[country]", p.Country)
	form.Set("address[postal_code]", p.PostalCode)
	form.Set("address[line1]", "")
	form.Set("address[line2]", "")
	form.Set("address[city]", "")
	form.Set("address[state]", "")
	form.Set("shipping", "")
	form.Set("tax[validate_location]", "immediately")
	p.setMetadata(form)

	var cus Customer
	if err := c.do(ctx, http.MethodPost, "/v1/customers/"+id, form, idempotencyKey, &cus); err != nil {
		return nil, err
	}
	return &cus, nil
}

// GetCustomer reads back a Customer with tax expanded, so the country
// automatic tax actually resolved (and whether a shipping address exists to
// override it) is available in one call.
func (c *Client) GetCustomer(ctx context.Context, id string) (*Customer, error) {
	if !validID(id) {
		return nil, &Error{Code: CodeInvalidID}
	}
	form := url.Values{}
	form.Add("expand[]", "tax")
	var cus Customer
	if err := c.do(ctx, http.MethodGet, "/v1/customers/"+id, form, "", &cus); err != nil {
		return nil, err
	}
	return &cus, nil
}
