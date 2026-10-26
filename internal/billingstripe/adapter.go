package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/plans"
)

// ProviderConfig is what NewProvider needs. The secret key and the webhook
// secrets come from the console's EnvironmentFile and never appear in a
// log line: Provider's String and GoString redact them.
type ProviderConfig struct {
	SecretKey      string
	Account        string   // acct_...
	WebhookSecrets []string // primary first, up to 3
	LiveMode       bool
	BaseURL        string // tests only; "" is api.stripe.com
}

// maxWebhookSecrets is the primary plus two previous secrets during a
// rotation.
const maxWebhookSecrets = 3

// Provider is Stripe as a billing.Provider.
type Provider struct {
	client   *Client
	account  string
	secrets  []string
	liveMode bool
}

var _ billing.Provider = (*Provider)(nil)

// NewProvider checks cfg and builds a Provider. A test-mode provider needs
// an rk_test_ key and a live one an rk_live_ key.
func NewProvider(cfg ProviderConfig) (*Provider, error) {
	prefix := "rk_test_"
	if cfg.LiveMode {
		prefix = "rk_live_"
	}
	if !strings.HasPrefix(cfg.SecretKey, prefix) {
		return nil, errors.New("billingstripe: the secret key is not a restricted key for this mode")
	}
	if !strings.HasPrefix(cfg.Account, "acct_") || !validID(cfg.Account) {
		return nil, errors.New("billingstripe: the account is not an acct_ id")
	}
	if len(cfg.WebhookSecrets) == 0 || len(cfg.WebhookSecrets) > maxWebhookSecrets {
		return nil, fmt.Errorf("billingstripe: 1 to %d webhook secrets are needed", maxWebhookSecrets)
	}
	for _, s := range cfg.WebhookSecrets {
		if s == "" {
			return nil, errors.New("billingstripe: a webhook secret is empty")
		}
	}
	var opts []Option
	if cfg.BaseURL != "" {
		opts = append(opts, WithBaseURL(cfg.BaseURL))
	}
	c, err := NewClient(cfg.SecretKey, opts...)
	if err != nil {
		return nil, err
	}
	return &Provider{client: c, account: cfg.Account, secrets: append([]string(nil), cfg.WebhookSecrets...), liveMode: cfg.LiveMode}, nil
}

// String and GoString keep the key and secrets out of any formatted value.
func (p *Provider) String() string {
	return fmt.Sprintf("billingstripe.Provider{account:%q, live:%v}", p.account, p.liveMode)
}

func (p *Provider) GoString() string { return p.String() }

// Client is the underlying API client, for the calls Plan 6b adds.
func (p *Provider) Client() *Client { return p.client }

// stateOf maps a Stripe subscription status onto what the plan does with
// it: active, trialing and past due keep paid limits while Stripe retries;
// incomplete changes nothing; everything else, an unknown word included,
// has ended.
func stateOf(status string) billing.State {
	switch status {
	case "active", "trialing", "past_due":
		return billing.StatePaid
	case "incomplete":
		return billing.StatePending
	default:
		return billing.StateEnded
	}
}

// liveOf is settlement, separate from stateOf's entitlement: whether Stripe
// may still charge or collect on a subscription in this status. Unpaid has
// lost paid limits but is still live (Call 2: a problem on it cannot be
// closed until it is cancelled).
func liveOf(status string) bool {
	switch status {
	case "active", "trialing", "past_due", "incomplete", "unpaid":
		return true
	default:
		return false
	}
}

// ParseEvent verifies a delivery's signature and reduces it to what to
// read. Nothing else from the body is used.
func (p *Provider) ParseEvent(raw []byte, header http.Header, now time.Time) (billing.Event, error) {
	ev, err := VerifyEvent(raw, header.Get("Stripe-Signature"), p.secrets, now)
	if err != nil {
		return billing.Event{}, fmt.Errorf("%w: %v", billing.ErrBadEvent, err)
	}
	out := billing.Event{ID: ev.ID, LiveMode: ev.LiveMode, Kind: billing.EventIgnored}
	var obj struct {
		ID           string       `json:"id"`
		Subscription idOrExpanded `json:"subscription"`
	}
	switch ev.Type {
	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted",
		"checkout.session.completed":
		if err := json.Unmarshal(ev.Object, &obj); err != nil || !validID(obj.ID) {
			return billing.Event{}, fmt.Errorf("%w: %s has no usable object id", billing.ErrBadEvent, ev.Type)
		}
		out.Object = obj.ID
		out.Kind = billing.EventSubscription
		if ev.Type == "checkout.session.completed" {
			out.Kind = billing.EventCheckout
		}
	case "invoice.paid", "invoice.payment_failed":
		if err := json.Unmarshal(ev.Object, &obj); err != nil {
			return billing.Event{}, fmt.Errorf("%w: %s object does not decode", billing.ErrBadEvent, ev.Type)
		}
		if obj.Subscription.ID == "" {
			return out, nil // an invoice for no subscription: nothing to read
		}
		if !validID(obj.Subscription.ID) {
			return billing.Event{}, fmt.Errorf("%w: %s names an unusable subscription id", billing.ErrBadEvent, ev.Type)
		}
		out.Object = obj.Subscription.ID
		out.Kind = billing.EventSubscription
	}
	return out, nil
}

// notFound reports Stripe's 404.
func notFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == CodeAPIError && e.HTTPStatus == http.StatusNotFound
}

// Subscription reads one subscription.
func (p *Provider) Subscription(ctx context.Context, id string) (*billing.Subscription, error) {
	s, err := p.client.GetSubscription(ctx, id)
	if notFound(err) {
		return nil, billing.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	out := &billing.Subscription{
		ID:                s.ID,
		Customer:          s.CustomerID,
		Account:           s.Metadata["account_sqid"],
		ProviderStatus:    s.Status,
		State:             stateOf(s.Status),
		Live:              liveOf(s.Status),
		Currency:          s.Currency,
		LiveMode:          s.LiveMode,
		PeriodEnd:         s.CurrentPeriodEnd,
		CancelAtPeriodEnd: s.CancelAtPeriodEnd,
		ItemsComplete:     !s.ItemsHasMore,
	}
	for _, it := range s.Items {
		out.Items = append(out.Items, billing.Item{PriceID: it.PriceID, Quantity: it.Quantity, Currency: it.PriceCurrency})
	}
	return out, nil
}

// CustomerSubscriptions lists a customer's subscriptions, newest first.
func (p *Provider) CustomerSubscriptions(ctx context.Context, customer string) ([]string, error) {
	subs, err := p.client.ListCustomerSubscriptions(ctx, customer, billing.MaxCustomerSubscriptions)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(subs))
	for _, s := range subs {
		ids = append(ids, s.ID)
	}
	return ids, nil
}

// CheckoutSubscription is the subscription a checkout session made.
func (p *Provider) CheckoutSubscription(ctx context.Context, checkoutID string) (string, error) {
	s, err := p.client.GetCheckout(ctx, checkoutID)
	if notFound(err) {
		return "", billing.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return s.SubscriptionID, nil
}

// Check is the readiness check. The credential belongs to the configured
// account, and every price of the book the price map names is exactly what
// the book says: active, in this mode and currency, at the book's amount,
// yearly, licensed, per unit, tax exclusive, with no quantity transform, no
// currency but its own, and its own key in metadata[price_key]. Each
// price's product is active. The first failure is returned naming the key,
// with no ids or amounts.
func (p *Provider) Check(ctx context.Context, book *plans.PriceBook, prices billing.PriceMap) error {
	acct, err := p.client.MerchantAccount(ctx)
	if err != nil {
		return fmt.Errorf("billing check: reading the account: %w", err)
	}
	if acct != p.account {
		return errors.New("billing check: the secret key belongs to another account")
	}
	products := map[string]bool{}
	for _, ref := range prices.Refs(book.Version) {
		key := ref.Key()
		id, _ := prices.ID(ref)
		price, err := p.client.GetPrice(ctx, id)
		if err != nil {
			return fmt.Errorf("billing check: price %s: %w", key, err)
		}
		if why := p.priceProblem(price, ref, book); why != "" {
			return fmt.Errorf("billing check: price %s: %s", key, why)
		}
		if products[price.ProductID] {
			continue
		}
		product, err := p.client.GetProduct(ctx, price.ProductID)
		if err != nil {
			return fmt.Errorf("billing check: price %s: reading its product: %w", key, err)
		}
		if !product.Active || product.LiveMode != p.liveMode {
			return fmt.Errorf("billing check: price %s: its product is archived or in the other mode", key)
		}
		products[price.ProductID] = true
	}
	return nil
}

func (p *Provider) priceProblem(price *Price, ref billing.PriceRef, book *plans.PriceBook) string {
	var want int64
	var ok bool
	if ref.Kind == billing.KindPack {
		want, ok = book.PackPrice(ref.Name, ref.Currency)
	} else {
		want, ok = book.PlanPrice(ref.Name, ref.Currency)
	}
	switch {
	case !ok:
		return "the book does not price it"
	case !price.Active:
		return "not active"
	case price.LiveMode != p.liveMode:
		return "in the other mode"
	case price.Currency != ref.Currency:
		return "in another currency"
	case price.UnitAmount != want:
		return "its amount is not the book's"
	case price.Recurring.Interval != "year" || price.Recurring.IntervalCount != 1:
		return "not billed once a year"
	case price.Recurring.UsageType != "licensed":
		return "not licensed"
	case price.BillingScheme != "per_unit":
		return "not per unit"
	case price.TaxBehavior != "exclusive":
		return "not tax exclusive"
	case len(price.TransformQuantity) > 0 && string(price.TransformQuantity) != "null":
		return "has a quantity transform"
	case !priceCurrencyOptionsAreOwn(price):
		return "has another currency option"
	case price.Metadata["price_key"] != ref.Key():
		return "its metadata price_key is not its key"
	}
	return ""
}

// priceCurrencyOptionsAreOwn reports whether a price has no currency option
// but its own. A price here is in one currency: a second currency on it
// would let a session be presented and charged in that one. Stripe, asked
// to expand currency_options, is understood to answer with the price's own
// currency among them, so an entry under the price's currency, saying the
// price's own amount and tax behaviour, is the price itself and not an
// option. Which shape Stripe returns for a single-currency price is on the
// test-mode rehearsal list; either passes, and a second currency never does.
func priceCurrencyOptionsAreOwn(price *Price) bool {
	if len(price.CurrencyOptions) == 0 {
		return true
	}
	if len(price.CurrencyOptions) != 1 {
		return false
	}
	raw, ok := price.CurrencyOptions[price.Currency]
	if !ok {
		return false
	}
	var own struct {
		UnitAmount  *int64 `json:"unit_amount"`
		TaxBehavior string `json:"tax_behavior"`
	}
	if err := json.Unmarshal(raw, &own); err != nil || own.UnitAmount == nil || *own.UnitAmount != price.UnitAmount {
		return false
	}
	return own.TaxBehavior == "" || own.TaxBehavior == price.TaxBehavior
}
