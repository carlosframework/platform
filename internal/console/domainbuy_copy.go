package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registrar"
)

// Approved by delegation (Luna), 2026-11-02:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-1.md, plus controller rulings
// on four flags. Apply later edits through a copy pass.
var domainBuyCopy = map[string]string{
	// Approved by delegation (reviewer), 2026-11-03.
	"priceChanged": "the price is different from the one you confirmed. confirm the new price to continue",
	"plan":         capMessage("cli.cap.custom_domain"), // Existing approved plan refusal.
	// Approved by delegation (Luna), 2026-11-03: domain registration Plan 2, slice 1.
	"billingSetup": "we could not set up billing for your account. try again later",
	"currency":     "we could not find a price for this domain in your account currency",
	// Platform accounts slice 1 (plan "Copy table", pending copy review).
	"platform": "buying a domain isn’t available on an account run by %s. attach a domain registered elsewhere instead",

	"title":            "Buy a domain",
	"name":             "Domain",
	"check":            "Check availability",
	"quote":            "Price for one year",
	"paymentDetails":   "You will review the final payment details at checkout.",
	"contact":          "Your contact details",
	"pay":              "Continue to checkout",
	"contactError":     "Enter your name, email address, postal address, country code and phone number. Use digits for the phone number and calling code, and two uppercase letters for the country.",
	"nameError":        "Enter a domain name that can be registered.",
	"unavailable":      "buying domains is unavailable right now",
	"rate":             "Too many requests. Wait a minute and try again.",
	"refused":          "Refused",
	"csrf":             "This request was blocked.",
	"notOffered":       "This domain ending is not offered.",
	"premium":          "Premium domains are not offered.",
	"taken":            "This domain is not available.",
	"FirstName":        "First name",
	"LastName":         "Last name",
	"Company":          "Company (optional)",
	"Email":            "Email",
	"PhoneCountryCode": "Phone country code",
	"Phone":            "Phone number",
	"Street":           "Street",
	"HouseNumber":      "House number (optional)",
	"City":             "City",
	"State":            "State or region (optional)",
	"PostalCode":       "Postal code",
	"Country":          "Country (two uppercase letters)",
	"ownership":        "The domain is registered in your name, so it is yours to keep or move.",
	// Draft, pending copy review.
	"publicWhois": "This domain ending has no WHOIS privacy. The registry may publish your name and contact details.",
	"timing":      "Your domain usually works over HTTPS one to five minutes after payment.",
	// approved by Paul (copy review 2026-11-03)
	"progressTitle":   "Setting up {domain}",
	"progressLede":    "Payment received, thanks. We're registering your domain and connecting it to {app}. It usually takes a minute or two, and you can leave this page.",
	"stepPaid":        "Payment received",
	"stepRegister":    "Registering your domain",
	"stepDNS":         "Pointing it at your app",
	"stepHTTPS":       "Securing it with HTTPS",
	"cardOwnership":   "It's registered in your name, so it's yours to keep or take elsewhere.",
	"liveTitle":       "{domain} is live",
	"liveLede":        "Your new domain is up and running, pointed at {app} and secured with HTTPS. Go and take a look.",
	"visit":           "Visit {domain}",
	"back":            "Back to domains",
	"awaitingTitle":   "Almost yours",
	"awaitingLede":    "Finish paying to claim {domain}. Your checkout stays open for an hour.",
	"continuePayment": "Continue to payment",
	"slowLede":        "This is taking a little longer than usual. It will finish on its own, so feel free to leave and check back later.",
	"pollError":       "We can't check on your domain just now. Setup carries on regardless, so try refreshing in a minute.",
	"failedTitle":     "We couldn't register {domain}",
	"failedLede":      "Nothing was charged, and the hold on your card has been released. You can try another name whenever you like.",
	"expiredTitle":    "Checkout timed out",
	"expiredLede":     "Nothing was charged. If you still want {domain}, start again and it'll take a minute.",
	"unpaidTitle":     "{domain} is yours, but the payment didn't go through",
	"unpaidLede":      "Your domain is registered and working. We'll be in touch about paying for it.",
}

func domainBuyErrorRefusal(err error) *doorRefusal {
	switch {
	case errors.Is(err, domainreg.ErrNotAvailable), errors.Is(err, registrar.ErrUnavailable):
		return claimRefusal("", domains.ErrHostUnavailable)
	case errors.Is(err, domainreg.ErrNotRegistrable):
		return &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainBuyCopy["nameError"]}
	case errors.Is(err, domainreg.ErrTLDNotOffered):
		return &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainBuyCopy["notOffered"]}
	case errors.Is(err, domainreg.ErrPremium):
		return &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainBuyCopy["premium"]}
	case errors.Is(err, domainreg.ErrCostAboveCeiling), errors.Is(err, registrar.ErrRefused), errors.Is(err, registrar.ErrIndeterminate):
		log.Printf("console: domain buy refused: %v", err)
	default:
		log.Printf("console: domain buy failed: %v", err)
	}
	return domainBuyUnavailable()
}

var domainPurchaseCopy = struct {
	DailyCap, UnpaidSubject, UnpaidBody, OperatorSubject, OperatorBody string
}{
	DailyCap:        "You have reached today's domain purchase limit. Try again tomorrow.",
	UnpaidSubject:   "Payment for %s needs attention",
	UnpaidBody:      "Your domain is registered, but the payment did not go through. We will contact you about paying for it.",
	OperatorSubject: "Domain purchase needs attention",
	OperatorBody:    "Domain: %s\nPurchase: %s\nAccount: %s\nReason: %s\n",
}

func domainBuyStateRefusal(key string, status int) *doorRefusal {
	return &doorRefusal{Status: status, Msg: domainBuyCopy[key]}
}

func (s *Server) domainBuyRegistrarRefusal(ctx context.Context, acct *Account, name string, err error) *doorRefusal {
	if errors.Is(err, registrar.ErrSetup) {
		s.purchaseRefusalAlert(ctx, acct, name, "registrar-setup", err.Error())
	}
	return domainBuyErrorRefusal(err)
}

// accountDomainsCopy is account deletion's refusal while the account holds
// registered domains or a purchase still under way (Plan 2a Task 6).
// Approved by delegation (Luna), 2026-11-19:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-2A.md. Named takes the
// domains, comma separated; Count is the store's own re-check, which knows
// only how many.
var accountDomainsCopy = struct{ Named, Count, Unreadable string }{
	Named:      "This account can’t be deleted while it holds domains it registered or is buying: %s.",
	Count:      "This account can’t be deleted while it holds domains it registered or is buying.",
	Unreadable: "Could not check whether this account holds domains. Nothing was deleted.",
}

// accountDomainsRefusal is the deletion refusal naming domains.
func accountDomainsRefusal(domains []string) string {
	return fmt.Sprintf(accountDomainsCopy.Named, strings.Join(domains, ", "))
}

// accountFleetsCopy is account deletion's refusal while the account has a
// managed box or an open managed operation. Named takes the fleets, comma
// separated; Count is the store's own re-check, which knows only how many.
// Approved by Paul, 2026-12-27.
var accountFleetsCopy = struct{ Named, Count, Unreadable string }{
	Named:      "This account can’t be deleted while its managed fleets have boxes: %s. Remove each one with carlos fleets remove, and wait until its boxes are terminated.",
	Count:      "This account can’t be deleted while its managed fleets have boxes.",
	Unreadable: "Could not check whether this account has managed fleets. Nothing was deleted.",
}

// accountFleetsRefusal is the deletion refusal naming managed fleets.
func accountFleetsRefusal(fleets []string) string {
	return fmt.Sprintf(accountFleetsCopy.Named, strings.Join(fleets, ", "))
}

// domainPointCopy is the point door's (Plan 2a Task 7). Approved by
// delegation (Luna), 2026-11-19:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-2A.md. Pointed and
// Waiting take {domain} and {app}; Waiting opens as the attach door's
// pending notice does.
var domainPointCopy = struct{ Pointed, Waiting, Buying, Unavailable string }{
	Pointed:     "{domain} now points at {app}.",
	Waiting:     "Saved {domain} for {app}, but it is not live yet. Its DNS records can take a few minutes to show. Point it again when they do to finish.",
	Buying:      "this domain is still being bought. point it once the purchase has finished",
	Unavailable: "could not point this domain right now. try again in a minute",
}
