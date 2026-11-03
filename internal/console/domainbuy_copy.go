package console

import (
	"context"
	"errors"
	"log"
	"net/http"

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

	"title":            "Buy a domain",
	"name":             "Domain",
	"check":            "Check availability",
	"quote":            "Price for one year",
	"paymentDetails":   "You will review the final payment details at checkout.",
	"background":       "Your purchase will continue in the background. Reload this page to check its progress.",
	"contact":          "Your contact details",
	"pay":              "Continue to checkout",
	"continuePayment":  "continue to payment",
	"back":             "Back to domains",
	"contactError":     "Enter your name, email address, postal address, country code and phone number. Use digits for the phone number and calling code, and two uppercase letters for the country.",
	"nameError":        "Enter a domain name that can be registered.",
	"unavailable":      "buying domains is unavailable right now",
	"rate":             "Too many requests. Wait a minute and try again.",
	"refused":          "Refused",
	"csrf":             "This request was blocked.",
	"notOffered":       "This domain ending is not offered.",
	"premium":          "Premium domains are not offered.",
	"taken":            "This domain is not available.",
	"progress":         "Your domain purchase",
	"pollError":        "We could not check progress. We will try again shortly.",
	"awaiting_payment": "Waiting for payment approval.",
	"authorised":       "Payment approved. Preparing your domain.",
	"zone_ready":       "Domain settings are ready.",
	"registering":      "Registering your domain.",
	"registered":       "Your domain is registered. Taking payment now.",
	"captured":         "Payment taken. Connecting your domain to your app.",
	"done":             "Your domain is connected. Waiting for HTTPS to be ready.",
	"live":             "Your domain is live.",
	"failed":           "We could not complete the purchase.",
	"expired":          "Checkout expired before you completed it. Nothing was charged. Start a new purchase to try again.",
	"unpaid":           "Your domain is registered, but the payment did not go through. We will contact you about paying for it.",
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
	"timing":           "Your domain usually works over HTTPS one to five minutes after payment.",
}

func domainBuyErrorRefusal(err error) *doorRefusal {
	switch {
	case errors.Is(err, domainreg.ErrNotAvailable), errors.Is(err, registrar.ErrUnavailable):
		return claimRefusal("", domains.ErrHostUnavailable)
	case errors.Is(err, domainreg.ErrNotRegistrable):
		return &doorRefusal{http.StatusUnprocessableEntity, domainBuyCopy["nameError"]}
	case errors.Is(err, domainreg.ErrTLDNotOffered):
		return &doorRefusal{http.StatusUnprocessableEntity, domainBuyCopy["notOffered"]}
	case errors.Is(err, domainreg.ErrPremium):
		return &doorRefusal{http.StatusUnprocessableEntity, domainBuyCopy["premium"]}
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
	return &doorRefusal{status, domainBuyCopy[key]}
}

func (s *Server) domainBuyRegistrarRefusal(ctx context.Context, acct *Account, name string, err error) *doorRefusal {
	if errors.Is(err, registrar.ErrSetup) {
		s.purchaseRefusalAlert(ctx, acct, name, "registrar-setup", err.Error())
	}
	return domainBuyErrorRefusal(err)
}
