package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

// PortalToggleFeature is the shape shared by every Customer Portal feature
// that is nothing but an on/off switch.
type PortalToggleFeature struct {
	Enabled bool
}

// PortalCustomerUpdateFeature also carries which fields a customer may edit.
// AllowedUpdates is the raw enum Stripe returns (e.g. "email", "address",
// "shipping", "phone", "tax_id") — this package does not interpret the
// list, only surfaces it, so a caller can refuse a configuration that
// permits editing address or shipping (both feed the tax location this
// package's Customer flow already validated).
type PortalCustomerUpdateFeature struct {
	Enabled        bool
	AllowedUpdates []string
}

// PortalSubscriptionCancelFeature also carries the cancellation mode:
// "immediately" or "at_period_end".
type PortalSubscriptionCancelFeature struct {
	Enabled bool
	Mode    string
}

// PortalFeatures is the subset of a Configuration's features block the
// pricing spec's entitlement model cares about. Deliberately absent:
// business_profile, login_page, metadata, subscription_update's
// default_allowed_updates, subscription_cancel's cancellation_reason and
// proration_behavior — none of them change what a customer can do to their
// entitlement, only how the portal looks or explains itself.
type PortalFeatures struct {
	CustomerUpdate      PortalCustomerUpdateFeature
	SubscriptionUpdate  PortalToggleFeature
	SubscriptionCancel  PortalSubscriptionCancelFeature
	PaymentMethodUpdate PortalToggleFeature
	InvoiceHistory      PortalToggleFeature
}

// PortalConfiguration is a Customer Portal Configuration
// (https://docs.stripe.com/api/customer_portal/configurations/object),
// trimmed to what a caller needs to decide whether a configuration is safe
// to point CreatePortal at.
type PortalConfiguration struct {
	ID       string
	LiveMode bool
	Active   bool
	Features PortalFeatures
}

// UnmarshalJSON decodes a PortalConfiguration strictly enough that a null
// response body, or one missing "id" or "livemode", cannot pass silently as
// a zero-value (inactive, test-mode) configuration. Both fields decode
// through pointers for exactly that reason: a naive struct would decode a
// null object into LiveMode=false, which reads as "confirmed test mode"
// when the response in fact proved nothing.
func (pc *PortalConfiguration) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID       *string `json:"id"`
		LiveMode *bool   `json:"livemode"`
		Active   bool    `json:"active"`
		Features struct {
			CustomerUpdate struct {
				Enabled        bool     `json:"enabled"`
				AllowedUpdates []string `json:"allowed_updates"`
			} `json:"customer_update"`
			SubscriptionUpdate struct {
				Enabled bool `json:"enabled"`
			} `json:"subscription_update"`
			SubscriptionCancel struct {
				Enabled bool   `json:"enabled"`
				Mode    string `json:"mode"`
			} `json:"subscription_cancel"`
			PaymentMethodUpdate struct {
				Enabled bool `json:"enabled"`
			} `json:"payment_method_update"`
			InvoiceHistory struct {
				Enabled bool `json:"enabled"`
			} `json:"invoice_history"`
		} `json:"features"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw.ID == nil || *raw.ID == "" || raw.LiveMode == nil {
		return errors.New("billingstripe: portal configuration response missing id or livemode")
	}
	if !validID(*raw.ID) {
		return errors.New("billingstripe: portal configuration id has unexpected shape")
	}
	pc.ID = *raw.ID
	pc.LiveMode = *raw.LiveMode
	pc.Active = raw.Active
	pc.Features.CustomerUpdate.Enabled = raw.Features.CustomerUpdate.Enabled
	pc.Features.CustomerUpdate.AllowedUpdates = raw.Features.CustomerUpdate.AllowedUpdates
	pc.Features.SubscriptionUpdate.Enabled = raw.Features.SubscriptionUpdate.Enabled
	pc.Features.SubscriptionCancel.Enabled = raw.Features.SubscriptionCancel.Enabled
	pc.Features.SubscriptionCancel.Mode = raw.Features.SubscriptionCancel.Mode
	pc.Features.PaymentMethodUpdate.Enabled = raw.Features.PaymentMethodUpdate.Enabled
	pc.Features.InvoiceHistory.Enabled = raw.Features.InvoiceHistory.Enabled
	return nil
}

// GetPortalConfiguration reads back a Customer Portal Configuration so a
// caller can verify its shape (active, correct mode, cancellation and
// update policy) before ever pointing CreatePortal at it. Thin on purpose:
// this package makes no policy judgment about what a configuration should
// allow — that belongs to the console, which owns the entitlement rules a
// configuration must not be allowed to violate.
func (c *Client) GetPortalConfiguration(ctx context.Context, id string) (*PortalConfiguration, error) {
	if !validID(id) {
		return nil, &Error{Code: CodeInvalidID}
	}
	var pc PortalConfiguration
	if err := c.do(ctx, http.MethodGet, "/v1/billing_portal/configurations/"+id, nil, "", &pc); err != nil {
		return nil, err
	}
	return &pc, nil
}
