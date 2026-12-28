package billingstripe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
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
	// PortalConfiguration is the locked Customer Portal configuration
	// (bpc_...) every portal session opens under. Required.
	PortalConfiguration string
	// HouseCoupon is the configured house coupon, "" for none. Only the
	// readiness check reads it: a house Checkout carries its coupon id in
	// its own CheckoutRequest, frozen in the prepared bytes.
	HouseCoupon string
	// PriceIDs are configured price ids; the clock probe reads the first
	// in sorted order. None means no probe can be made.
	PriceIDs []string
	BaseURL  string // tests only; "" is api.stripe.com
}

// ValidPortalConfiguration reports whether id has the shape of a Customer
// Portal configuration id.
func ValidPortalConfiguration(id string) bool {
	return strings.HasPrefix(id, "bpc_") && len(id) > len("bpc_") && validID(id)
}

// maxWebhookSecrets is the primary plus two previous secrets during a
// rotation.
const maxWebhookSecrets = 3

// Provider is Stripe as a billing.Provider.
type Provider struct {
	client      *Client
	account     string
	secrets     []string
	liveMode    bool
	portal      string
	houseCoupon string
	probePrice  string // "" when no price is configured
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
	if !ValidPortalConfiguration(cfg.PortalConfiguration) {
		return nil, errors.New("billingstripe: the portal configuration is not a bpc_ id")
	}
	if cfg.HouseCoupon != "" && !ValidCouponID(cfg.HouseCoupon) {
		return nil, errors.New("billingstripe: the house coupon is not a coupon id")
	}
	probe := ""
	for _, id := range cfg.PriceIDs {
		if !validID(id) {
			return nil, errors.New("billingstripe: a configured price is not a price id")
		}
		if probe == "" || id < probe {
			probe = id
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
	return &Provider{
		client: c, account: cfg.Account, secrets: append([]string(nil), cfg.WebhookSecrets...), liveMode: cfg.LiveMode,
		portal: cfg.PortalConfiguration, houseCoupon: cfg.HouseCoupon, probePrice: probe,
	}, nil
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

// billableOf is whether Stripe counts a subscription in this status as
// running and charging: active, or past due while it retries a renewal.
// A trial, an incomplete first payment and every ended status are not.
func billableOf(status string) bool { return status == "active" || status == "past_due" }

// collectingOf is whether Stripe is still trying to collect money on a
// subscription: it is past due, unpaid or incomplete (an open invoice it
// retries or awaits), its latest invoice is open, or a charged change is
// waiting for its payment (pending_update). An ended subscription collects
// nothing.
func collectingOf(status, latestInvoiceStatus string, pendingUpdate bool) bool {
	switch status {
	case "past_due", "unpaid", "incomplete":
		return true
	case "active", "trialing":
		return latestInvoiceStatus == "open" || pendingUpdate
	default:
		return false
	}
}

// periodPaidOf is whether the running period has been paid for. Stripe drafts
// a renewal's invoice for about an hour before it charges, and that hour
// counts as paid. A change made with pending_if_incomplete applies only once
// its own invoice is paid, so an unpaid one says nothing about the period.
// Anything not named here isn't paid.
func periodPaidOf(status, reason, invoice string) bool {
	if status != "active" {
		return false
	}
	switch reason {
	case "subscription_create":
		return invoice == "paid"
	case "subscription_cycle":
		return invoice == "paid" || invoice == "draft"
	case "subscription_update":
		return true
	}
	return false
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
	case "charge.succeeded", "charge.captured", "charge.refunded":
		if err := json.Unmarshal(ev.Object, &obj); err != nil || !validID(obj.ID) {
			return billing.Event{}, fmt.Errorf("%w: %s has no usable charge id", billing.ErrBadEvent, ev.Type)
		}
		out.Object = obj.ID
		out.Kind = billing.EventPayment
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

// Subscription reads one subscription. Each discount's coupon is read
// again on its own, as only that read carries the products the coupon is
// limited to. A coupon read that fails leaves the yearly amount unknown and
// is logged; the subscription read still succeeds, so entitlement never
// waits on a coupon.
func (p *Provider) Subscription(ctx context.Context, id string) (*billing.Subscription, error) {
	s, date, err := p.client.getSubscription(ctx, id)
	if notFound(err) {
		return nil, billing.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	couponsRead := true
	read := map[string]*Coupon{}
	for i := range s.Discounts {
		cid := s.Discounts[i].Coupon.ID
		cp, ok := read[cid]
		if !ok {
			cp, err = p.client.GetCoupon(ctx, cid)
			if err != nil {
				log.Printf("billingstripe: subscription %s: reading coupon %q: %v; its yearly amount is unknown", s.ID, cid, err)
				couponsRead = false
				break
			}
			read[cid] = cp
		}
		s.Discounts[i].Coupon = *cp
	}
	out := subscriptionOf(s, date)
	if !couponsRead {
		out.Annual, out.AnnualKnown = 0, false
	}
	out.FreshRead = true
	return out, nil
}

// subscriptionOf maps a Stripe subscription, read at provider time date,
// onto the neutral one. It is a mapping only: a write's answer goes through
// it too, so it never sets FreshRead.
func subscriptionOf(s *Subscription, date time.Time) *billing.Subscription {
	out := &billing.Subscription{
		ID:                s.ID,
		Customer:          s.CustomerID,
		Account:           s.Metadata["account_sqid"],
		Role:              s.Metadata["role"],
		ProviderStatus:    s.Status,
		State:             stateOf(s.Status),
		Live:              liveOf(s.Status),
		Billable:          billableOf(s.Status),
		RenewalFailing:    s.Status == "past_due",
		Currency:          s.Currency,
		LiveMode:          s.LiveMode,
		PeriodStart:       s.CurrentPeriodStart,
		PeriodEnd:         s.CurrentPeriodEnd,
		PeriodPaid:        periodPaidOf(s.Status, s.LatestInvoiceReason, s.LatestInvoiceStatus),
		CancelAtPeriodEnd: s.CancelAtPeriodEnd,
		ItemsComplete:     !s.ItemsHasMore,
		PendingUpdate:     s.PendingUpdate,
		PendingExpires:    s.PendingExpires,
		Collecting:        collectingOf(s.Status, s.LatestInvoiceStatus, s.PendingUpdate),
		ProviderTime:      date,
	}
	for _, it := range s.Items {
		out.Items = append(out.Items, billing.Item{ItemID: it.ID, PriceID: it.PriceID, Quantity: it.Quantity, Currency: it.PriceCurrency})
	}
	out.Annual, out.AnnualKnown = annualOf(s)
	return out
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
		if err := p.checkProduct(ctx, price.ProductID, key); err != nil {
			return err
		}
		products[price.ProductID] = true
	}
	if err := p.checkPortal(ctx); err != nil {
		return err
	}
	if p.houseCoupon != "" {
		if err := p.checkHouseCoupon(ctx); err != nil {
			return err
		}
	}
	return nil
}

// CheckBoxPrices is Check's price half for the monthly box prices: each one
// on sale has the shape priceShapeProblem asks for, on an active product.
func (p *Provider) CheckBoxPrices(ctx context.Context, bp *billing.BoxPrices) error {
	products := map[string]bool{}
	for _, size := range slices.Sorted(maps.Keys(bp.Sizes)) {
		for _, currency := range slices.Sorted(maps.Keys(bp.Sizes[size])) {
			want, key := bp.Sizes[size][currency], billing.BoxPriceRef{Size: size, Currency: currency}.Key()
			price, err := p.client.GetPrice(ctx, want.Price)
			if err != nil {
				return fmt.Errorf("billing check: price %s: %w", key, err)
			}
			if why := p.priceShapeProblem(price, key, currency, want.Amount, "month"); why != "" {
				return fmt.Errorf("billing check: price %s: %s", key, why)
			}
			if products[price.ProductID] {
				continue
			}
			if err := p.checkProduct(ctx, price.ProductID, key); err != nil {
				return err
			}
			products[price.ProductID] = true
		}
	}
	return nil
}

// checkProduct is a price's product: active and in this mode.
func (p *Provider) checkProduct(ctx context.Context, id, key string) error {
	product, err := p.client.GetProduct(ctx, id)
	if err != nil {
		return fmt.Errorf("billing check: price %s: reading its product: %w", key, err)
	}
	if !product.Active || product.LiveMode != p.liveMode {
		return fmt.Errorf("billing check: price %s: its product is archived or in the other mode", key)
	}
	return nil
}

// portalCustomerUpdates is what a customer may edit about themselves in the
// portal: the billing details on an invoice, nothing that identifies the
// account.
var portalCustomerUpdates = map[string]bool{"address": true, "name": true, "tax_id": true}

// checkPortal is the locked portal (spec §10): active, in this mode, with
// payment method updates and invoice history on, subscription updates and
// cancellation off (every change goes through the console), and customer
// updates off or limited to address, name and tax id.
func (p *Provider) checkPortal(ctx context.Context) error {
	pc, err := p.client.GetPortalConfiguration(ctx, p.portal)
	if err != nil {
		return fmt.Errorf("billing check: reading the portal configuration: %w", err)
	}
	f := pc.Features
	why := ""
	switch {
	case !pc.Active:
		why = "not active"
	case pc.LiveMode != p.liveMode:
		why = "in the other mode"
	case !f.PaymentMethodUpdate.Enabled:
		why = "payment method updates are off"
	case !f.InvoiceHistory.Enabled:
		why = "invoice history is off"
	case f.SubscriptionUpdate.Enabled:
		why = "subscription updates are on"
	case f.SubscriptionCancel.Enabled:
		why = "cancellation is on"
	case f.CustomerUpdate.Enabled:
		for _, u := range f.CustomerUpdate.AllowedUpdates {
			if !portalCustomerUpdates[u] {
				why = "customers may edit more than address, name and tax id"
				break
			}
		}
	}
	if why != "" {
		return fmt.Errorf("billing check: the portal configuration: %s", why)
	}
	return nil
}

// checkHouseCoupon is the configured house coupon: valid, in this mode,
// 100% off with no amount off, forever, and unrestricted: not limited to
// some products, and with no redemption limit or deadline that would later
// invalidate it and fail every house Checkout at the provider.
func (p *Provider) checkHouseCoupon(ctx context.Context) error {
	cp, err := p.client.GetCoupon(ctx, p.houseCoupon)
	if err != nil {
		return fmt.Errorf("billing check: reading the house coupon: %w", err)
	}
	why := ""
	switch {
	case !cp.Valid:
		why = "not valid"
	case cp.LiveMode != p.liveMode:
		why = "in the other mode"
	case cp.PercentOff == nil || *cp.PercentOff != 100:
		why = "not 100% off"
	case cp.AmountOff != nil:
		why = "has an amount off"
	case cp.Duration != "forever":
		why = "not forever"
	case len(cp.AppliesToProducts) > 0:
		why = "limited to some products"
	case cp.MaxRedemptions != nil:
		why = "has a redemption limit"
	case cp.RedeemBy != nil:
		why = "has a redemption deadline"
	}
	if why != "" {
		return fmt.Errorf("billing check: the house coupon: %s", why)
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
	if !ok {
		return "the book does not price it"
	}
	return p.priceShapeProblem(price, ref.Key(), ref.Currency, want, "year")
}

// priceShapeProblem is what every price sold here must be: active, in this
// mode and currency, at the amount wanted, once every interval, licensed,
// per unit, tax exclusive, and carrying its own key. "" is no problem.
func (p *Provider) priceShapeProblem(price *Price, key, currency string, amount int64, interval string) string {
	switch {
	case !price.Active:
		return "not active"
	case price.LiveMode != p.liveMode:
		return "in the other mode"
	case price.Currency != currency:
		return "in another currency"
	case price.UnitAmount != amount:
		return "its amount is not the one configured"
	case price.Recurring.Interval != interval || price.Recurring.IntervalCount != 1:
		return "not billed once a " + interval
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
	case price.Metadata["price_key"] != key:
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
