package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// MerchantAccount reads the account belonging to the credential, without a
// Connect account selector. The caller pins its expected merchant ID.
func (c *Client) MerchantAccount(ctx context.Context) (string, error) {
	var account struct {
		ID string `json:"id"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/account", nil, "", &account); err != nil {
		return "", err
	}
	if !validID(account.ID) || !strings.HasPrefix(account.ID, "acct_") {
		return "", &Error{Code: CodeDecodeError}
	}
	return account.ID, nil
}

type Product struct {
	ID       string
	Active   bool
	LiveMode bool
	TaxCode  string
}

// UnmarshalJSON decodes a Product strictly enough that a null response
// body, or one missing "id" or "livemode", cannot pass. Both fields decode
// through pointers specifically so a caller can tell "absent" from "present
// and zero": a naive struct would decode a null object into LiveMode=false,
// which reads as test mode when the response in fact proved nothing at all.
func (pr *Product) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID       *string `json:"id"`
		Active   bool    `json:"active"`
		LiveMode *bool   `json:"livemode"`
		TaxCode  string  `json:"tax_code"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw.ID == nil || *raw.ID == "" || raw.LiveMode == nil {
		return errors.New("billingstripe: product response missing id or livemode")
	}
	if !validID(*raw.ID) {
		return errors.New("billingstripe: product id has unexpected shape")
	}
	*pr = Product{}
	pr.ID = *raw.ID
	pr.Active = raw.Active
	pr.LiveMode = *raw.LiveMode
	pr.TaxCode = raw.TaxCode
	return nil
}

func (c *Client) GetProduct(ctx context.Context, id string) (*Product, error) {
	if !validID(id) {
		return nil, &Error{Code: CodeInvalidID}
	}
	var product Product
	if err := c.do(ctx, http.MethodGet, "/v1/products/"+id, nil, "", &product); err != nil {
		return nil, err
	}
	if product.ID != id {
		return nil, &Error{Code: CodeDecodeError}
	}
	return &product, nil
}
