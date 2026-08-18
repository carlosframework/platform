// stripe.go: the console's thin Stripe client. Six calls, form-encoded,
// stdlib only — the spec rules out stripe-go. The key never reaches a log:
// errors carry method, path and Stripe's own message.
package console

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type stripeClient struct {
	base  string
	key   string
	httpc *http.Client
}

func newStripeClient(key, base string) *stripeClient {
	return &stripeClient{base: base, key: key, httpc: &http.Client{Timeout: 15 * time.Second}}
}

func (c *stripeClient) do(ctx context.Context, method, path string, form url.Values, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		msg := e.Error.Message
		if msg == "" {
			msg = resp.Status
		}
		return fmt.Errorf("stripe: %s %s: %s", method, path, msg)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

// checkoutParams describes a Checkout Session request. Customer wins over
// CustomerEmail when set.
type checkoutParams struct {
	Price, Quantity       string // Quantity is decimal int as string
	Sqid                  string // client_reference_id + subscription metadata
	Customer              string // existing cus_… ; wins over CustomerEmail when set
	CustomerEmail         string
	SuccessURL, CancelURL string
}

func (c *stripeClient) CreateCheckoutSession(ctx context.Context, p checkoutParams) (redirectURL string, err error) {
	form := url.Values{
		"mode":                    {"subscription"},
		"line_items[0][price]":    {p.Price},
		"line_items[0][quantity]": {p.Quantity},
		"client_reference_id":     {p.Sqid},
		"subscription_data[metadata][account_sqid]": {p.Sqid},
		"automatic_tax[enabled]":                    {"true"},
		"success_url":                               {p.SuccessURL},
		"cancel_url":                                {p.CancelURL},
	}
	if p.Customer != "" {
		form.Set("customer", p.Customer)
	} else {
		form.Set("customer_email", p.CustomerEmail)
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := c.do(ctx, http.MethodPost, "/v1/checkout/sessions", form, &out); err != nil {
		return "", err
	}
	return out.URL, nil
}

// stripeCheckoutSession is the subset of a Checkout Session the console
// acts on. Status "complete" is the only session state sync-on-return acts
// on, and SubscriptionStatus is why the session alone is not enough: a
// Checkout session stays "complete" in Stripe forever, so the subscription
// it created is the only thing that can say whether it is still LIVE.
type stripeCheckoutSession struct {
	ID                 string
	Status             string
	ClientReferenceID  string
	Customer           string
	Subscription       string // the session's subscription id, "" if none
	SubscriptionStatus string // that subscription's status, "" if none
}

// GetCheckoutSession fetches one Checkout Session with its subscription
// EXPANDED — Stripe sends `subscription` as a bare id string unexpanded and
// as a full object when expanded, and this call always expands, so the
// decode below is written for the object shape only. A future caller that
// drops the expand would get a decode error, not a silent empty status.
func (c *stripeClient) GetCheckoutSession(ctx context.Context, id string) (stripeCheckoutSession, error) {
	q := url.Values{"expand[]": {"subscription"}}
	var wire struct {
		ID                string `json:"id"`
		Status            string `json:"status"`
		ClientReferenceID string `json:"client_reference_id"`
		Customer          string `json:"customer"`
		Subscription      struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"subscription"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/checkout/sessions/"+url.PathEscape(id)+"?"+q.Encode(), nil, &wire); err != nil {
		return stripeCheckoutSession{}, err
	}
	return stripeCheckoutSession{
		ID:                 wire.ID,
		Status:             wire.Status,
		ClientReferenceID:  wire.ClientReferenceID,
		Customer:           wire.Customer,
		Subscription:       wire.Subscription.ID,
		SubscriptionStatus: wire.Subscription.Status,
	}, nil
}

func (c *stripeClient) CreatePortalSession(ctx context.Context, customer, returnURL string) (redirectURL string, err error) {
	form := url.Values{
		"customer":   {customer},
		"return_url": {returnURL},
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := c.do(ctx, http.MethodPost, "/v1/billing_portal/sessions", form, &out); err != nil {
		return "", err
	}
	return out.URL, nil
}

// stripeSubscription is the subset of a Stripe subscription the console
// converges on.
type stripeSubscription struct {
	ID, Status, Customer string
	Created              int64  // unix seconds; duplicate tie-break = oldest wins
	AccountSqid          string // metadata["account_sqid"], "" if absent
	ItemID               string // first subscription item, "" if none (defensive)
	Quantity             int64
}

// ListSubscriptions returns every subscription (status=all), paginated.
func (c *stripeClient) ListSubscriptions(ctx context.Context) ([]stripeSubscription, error) {
	var out []stripeSubscription
	after := ""
	for {
		q := url.Values{"status": {"all"}, "limit": {"100"}}
		if after != "" {
			q.Set("starting_after", after)
		}
		var page struct {
			Data []struct {
				ID       string            `json:"id"`
				Status   string            `json:"status"`
				Created  int64             `json:"created"`
				Customer string            `json:"customer"`
				Metadata map[string]string `json:"metadata"`
				Items    struct {
					Data []struct {
						ID       string `json:"id"`
						Quantity int64  `json:"quantity"`
					} `json:"data"`
				} `json:"items"`
			} `json:"data"`
			HasMore bool `json:"has_more"`
		}
		if err := c.do(ctx, http.MethodGet, "/v1/subscriptions?"+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		for _, d := range page.Data {
			sub := stripeSubscription{ID: d.ID, Status: d.Status, Customer: d.Customer,
				Created: d.Created, AccountSqid: d.Metadata["account_sqid"]}
			if len(d.Items.Data) > 0 {
				sub.ItemID, sub.Quantity = d.Items.Data[0].ID, d.Items.Data[0].Quantity
			}
			out = append(out, sub)
			after = d.ID
		}
		if !page.HasMore || len(page.Data) == 0 {
			return out, nil
		}
	}
}

// SetSubscriptionQuantity sets a subscription item's quantity with no
// proration.
func (c *stripeClient) SetSubscriptionQuantity(ctx context.Context, itemID string, qty int64) error {
	form := url.Values{
		"quantity":           {strconv.FormatInt(qty, 10)},
		"proration_behavior": {"none"},
	}
	return c.do(ctx, http.MethodPost, "/v1/subscription_items/"+url.PathEscape(itemID), form, nil)
}

func (c *stripeClient) CancelSubscription(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/subscriptions/"+url.PathEscape(id), nil, nil)
}

// stripeLive reports whether status holds the hosted tier. past_due is
// deliberately live — Stripe's smart retries chase the card; the tier
// survives the chase (spec "Grace semantics").
func stripeLive(status string) bool {
	switch status {
	case "active", "trialing", "past_due":
		return true
	default:
		return false
	}
}

// stripeLapsed reports whether status means the subscription no longer
// holds the tier and won't recover on its own.
func stripeLapsed(status string) bool {
	switch status {
	case "canceled", "unpaid", "incomplete_expired":
		return true
	default:
		return false
	}
}
