package console

import (
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// billingWebhookMaxBody bounds a delivery.
const billingWebhookMaxBody = 1 << 20

// handleBillingWebhook is POST /billing/webhook (plans 6a). It is
// unauthenticated like /api/ses/events: the provider's signature, checked
// by Provider.ParseEvent, is its whole security model. The event only names
// what to read; the plan follows the fresh read. The answer body is always
// empty: the sender is the provider, not a person.
//
//   - billing off: 404;
//   - not ready (the readiness check has not passed): 503, and the provider
//     redelivers;
//   - a body over 1 MiB, a refused signature or shape, or the other mode: 400;
//   - an ignored kind, or a checkout that made no subscription: 204;
//   - a subscription (or a checkout's subscription) synced: 204, or 503 on
//     a transient error;
//   - a payment: the charge read and its balance movements recorded
//     (recordCharge): 204, or 503 on an error, and the provider redelivers.
func (s *Server) handleBillingWebhook(w http.ResponseWriter, r *http.Request) {
	if s.billing == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !s.billing.ready.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, billingWebhookMaxBody)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	cfg := s.billing.cfg
	now := time.Now()
	ev, err := cfg.Provider.ParseEvent(raw, r.Header, now)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if ev.LiveMode != cfg.LiveMode {
		log.Printf("console: billing webhook: event %s is in the other mode; refused", ev.ID)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	subscription := ""
	switch ev.Kind {
	case billing.EventSubscription:
		subscription = ev.Object
	case billing.EventPayment:
		if err := s.recordCharge(s.billingClock(r.Context()), ev.Object, now); err != nil {
			log.Printf("console: billing webhook: event %s: recording charge %s: %v", ev.ID, ev.Object, err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	case billing.EventCheckout:
		purchases, readErr := s.store.LiveDomainPurchases()
		if readErr != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		for _, p := range purchases {
			if p.CheckoutSession == ev.Object {
				// Either kind: the nudge only wakes the purchase pass, which
				// sends a transfer to its own steps (advancePurchaseStep).
				s.nudgePurchase(p.ID)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		// A session an intent records: observe the intent (plans 6b), which
		// syncs a completed session's subscription.
		observed, err := s.observeCheckoutEvent(s.billingClock(r.Context()), ev.Object, now)
		if err != nil {
			log.Printf("console: billing webhook: event %s: observing its checkout: %v", ev.ID, err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if observed {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		subscription, err = cfg.Provider.CheckoutSubscription(r.Context(), ev.Object)
		if errors.Is(err, billing.ErrNotFound) {
			subscription, err = "", nil
		}
		if err != nil {
			log.Printf("console: billing webhook: event %s: reading checkout: %v", ev.ID, err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
	}
	if subscription == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := s.syncSubscription(r.Context(), subscription, now); err != nil {
		log.Printf("console: billing webhook: event %s: %v", ev.ID, err)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
