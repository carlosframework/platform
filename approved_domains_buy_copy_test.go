package main

import (
	"os"
	"testing"
)

// Approved by delegation (Luna), 2026-11-02, plus the four controller rulings.
// Like approved_copy_test.go, compare decoded Go literals byte for byte.
func TestApprovedDomainsBuyCopy(t *testing.T) {
	rows := []struct{ key, path, want string }{
		// Approved by delegation (reviewer), 2026-11-03.
		{"browser.priceChanged", "internal/console/domainbuy_copy.go", "the price is different from the one you confirmed. confirm the new price to continue"},
		{"cli.confirmChanged", "domains_buy_copy.go", "buy this domain at the new price? [y/N] "},
		// Approved by delegation (Luna), 2026-11-03, including the controller's hint.
		{"browser.billingSetup", "internal/console/domainbuy_copy.go", "we could not set up billing for your account. try again later"},
		{"browser.currency", "internal/console/domainbuy_copy.go", "we could not find a price for this domain in your account currency"},
		{"billing.button.card", "internal/console/billingpage_copy.go", "Add a card"},
		{"billing.card.failed", "internal/console/billingpage_copy.go", "We could not open the card setup page. Try again later."},
		{"billing.card.hint", "internal/console/billingpage_copy.go", "Save a card for buying domains. Nothing is charged until you buy one."},
		{"browser.title", "internal/console/domainbuy_copy.go", "Buy a domain"},
		{"browser.name", "internal/console/domainbuy_copy.go", "Domain"},
		{"browser.check", "internal/console/domainbuy_copy.go", "Check availability"},
		{"browser.quote", "internal/console/domainbuy_copy.go", "Price for one year"},
		{"browser.paymentDetails", "internal/console/domainbuy_copy.go", "You will review the final payment details at checkout."},
		{"browser.background", "internal/console/domainbuy_copy.go", "Your purchase will continue in the background. Reload this page to check its progress."},
		{"browser.contact", "internal/console/domainbuy_copy.go", "Your contact details"},
		{"browser.pay", "internal/console/domainbuy_copy.go", "Continue to checkout"},
		{"browser.back", "internal/console/domainbuy_copy.go", "Back to domains"},
		{"browser.contactError", "internal/console/domainbuy_copy.go", "Enter your name, email address, postal address, country code and phone number. Use digits for the phone number and calling code, and two uppercase letters for the country."},
		{"browser.nameError", "internal/console/domainbuy_copy.go", "Enter a domain name that can be registered."},
		{"browser.unavailable", "internal/console/domainbuy_copy.go", "buying domains is unavailable right now"},
		{"browser.rate", "internal/console/domainbuy_copy.go", "Too many requests. Wait a minute and try again."},
		{"browser.refused", "internal/console/domainbuy_copy.go", "Refused"},
		{"browser.csrf", "internal/console/domainbuy_copy.go", "This request was blocked."},
		{"browser.notOffered", "internal/console/domainbuy_copy.go", "This domain ending is not offered."},
		{"browser.premium", "internal/console/domainbuy_copy.go", "Premium domains are not offered."},
		{"browser.taken", "internal/console/domainbuy_copy.go", "This domain is not available."},
		{"browser.progress", "internal/console/domainbuy_copy.go", "Your domain purchase"},
		{"browser.pollError", "internal/console/domainbuy_copy.go", "We could not check progress. We will try again shortly."},
		{"browser.awaiting_payment", "internal/console/domainbuy_copy.go", "Waiting for payment approval."},
		{"browser.authorised", "internal/console/domainbuy_copy.go", "Payment approved. Preparing your domain."},
		{"browser.zone_ready", "internal/console/domainbuy_copy.go", "Domain settings are ready."},
		{"browser.registering", "internal/console/domainbuy_copy.go", "Registering your domain."},
		{"browser.registered", "internal/console/domainbuy_copy.go", "Your domain is registered. Taking payment now."},
		{"browser.captured", "internal/console/domainbuy_copy.go", "Payment taken. Connecting your domain to your app."},
		{"browser.done", "internal/console/domainbuy_copy.go", "Your domain is connected. Waiting for HTTPS to be ready."},
		{"browser.live", "internal/console/domainbuy_copy.go", "Your domain is live."},
		{"browser.failed", "internal/console/domainbuy_copy.go", "We could not complete the purchase."},
		{"browser.expired", "internal/console/domainbuy_copy.go", "Checkout expired before you completed it. Nothing was charged. Start a new purchase to try again."},
		{"browser.unpaid", "internal/console/domainbuy_copy.go", "Your domain is registered, but the payment did not go through. We will contact you about paying for it."},
		{"browser.FirstName", "internal/console/domainbuy_copy.go", "First name"},
		{"browser.LastName", "internal/console/domainbuy_copy.go", "Last name"},
		{"browser.Company", "internal/console/domainbuy_copy.go", "Company (optional)"},
		{"browser.Email", "internal/console/domainbuy_copy.go", "Email"},
		{"browser.PhoneCountryCode", "internal/console/domainbuy_copy.go", "Phone country code"},
		{"browser.Phone", "internal/console/domainbuy_copy.go", "Phone number"},
		{"browser.Street", "internal/console/domainbuy_copy.go", "Street"},
		{"browser.HouseNumber", "internal/console/domainbuy_copy.go", "House number (optional)"},
		{"browser.City", "internal/console/domainbuy_copy.go", "City"},
		{"browser.State", "internal/console/domainbuy_copy.go", "State or region (optional)"},
		{"browser.PostalCode", "internal/console/domainbuy_copy.go", "Postal code"},
		{"browser.Country", "internal/console/domainbuy_copy.go", "Country (two uppercase letters)"},
		{"browser.dailyCap", "internal/console/domainbuy_copy.go", "You have reached today's domain purchase limit. Try again tomorrow."},
		{"browser.sharedRefused", "internal/console/appdomains.go", "Refused"},
		{"door.hostUnavailable", "internal/console/apidomains.go", "hostname unavailable"},
		{"door.customDomain", "internal/console/plancaps_copy.go", "custom domains need a paid plan. on this plan the app keeps its platform address"},
		{"door.planCheckFailed", "internal/console/plancaps_copy.go", "could not check this account's plan. Try again"},
		// approved by delegation (reviewer, 2026-11-03)
		{"cli.countryFlag", "domains_buy_copy.go", "country for the price check when no billing currency is set (two letters)"},
		{"cli.countryInvalid", "domains_buy_copy.go", "--country must be two letters a-z"},
		{"cli.help", "domains_buy_copy.go", "  check <name> [--country <cc>] [flags]\n                  check availability and the price for one year\n  buy <name> --app <a> [--contact-file contact.json] [--yes] [--no-wait] [flags]\n                  buy a domain and wait for it to serve the app\n\n"},
		{"cli.checkUsage", "domains_buy_copy.go", "usage: carlos domains check <name> [--country <cc>] [--account <a>] [--account-id <id>] [--console <origin>]\n"},
		{"cli.buyUsage", "domains_buy_copy.go", "usage: carlos domains buy <name> --app <a> [--contact-file contact.json] [--yes] [--no-wait] [--account <a>] [--account-id <id>] [--console <origin>]\n"},
		{"cli.appFlag", "domains_buy_copy.go", "app the domain will serve"},
		{"cli.accountFlag", "domains_buy_copy.go", "account (sqid or name)"},
		{"cli.accountIDFlag", "domains_buy_copy.go", "account sqid, matched as a sqid only"},
		{"cli.consoleFlag", "domains_buy_copy.go", "console to use (default: the only logged-in one)"},
		{"cli.contactFileFlag", "domains_buy_copy.go", "JSON file containing your contact details"},
		{"cli.yesFlag", "domains_buy_copy.go", "confirm the purchase without prompting"},
		{"cli.noWaitFlag", "domains_buy_copy.go", "print the checkout link and return without waiting"},
		{"cli.quote", "domains_buy_copy.go", "%s: %s, %s %s for one year\n"},
		{"cli.available", "domains_buy_copy.go", "available"},
		{"cli.unavailable", "domains_buy_copy.go", "unavailable"},
		{"cli.confirm", "domains_buy_copy.go", "buy this domain? [y/N] "},
		{"cli.confirmNonTTY", "domains_buy_copy.go", "use --yes to confirm the purchase when stdin is not a terminal"},
		{"cli.cancelled", "domains_buy_copy.go", "purchase cancelled"},
		{"cli.contactNonTTY", "domains_buy_copy.go", "%w; supply contact details with --contact-file contact.json"},
		{"cli.contactFile", "domains_buy_copy.go", "read --contact-file: %w"},
		{"cli.contactJSON", "domains_buy_copy.go", "--contact-file must contain one contact JSON object"},
		{"cli.contactSize", "domains_buy_copy.go", "--contact-file is too large (maximum 16 KiB)"},
		{"cli.contactPrompt", "domains_buy_copy.go", "enter your contact details"},
		{"cli.firstName", "domains_buy_copy.go", "first name: "},
		{"cli.lastName", "domains_buy_copy.go", "last name: "},
		{"cli.company", "domains_buy_copy.go", "company (optional): "},
		{"cli.email", "domains_buy_copy.go", "email: "},
		{"cli.phoneCountryCode", "domains_buy_copy.go", "phone country code (digits only): "},
		{"cli.phone", "domains_buy_copy.go", "phone number (digits only): "},
		{"cli.street", "domains_buy_copy.go", "street: "},
		{"cli.houseNumber", "domains_buy_copy.go", "house number (optional): "},
		{"cli.city", "domains_buy_copy.go", "city: "},
		{"cli.state", "domains_buy_copy.go", "state or province (optional): "},
		{"cli.postalCode", "domains_buy_copy.go", "postal code: "},
		{"cli.country", "domains_buy_copy.go", "country (two uppercase letters): "},
		{"cli.inputEnded", "domains_buy_copy.go", "input ended before the answer was complete"},
		{"cli.checkout", "domains_buy_copy.go", "checkout: %s\n"},
		{"cli.purchaseState", "domains_buy_copy.go", "purchase: %s\n"},
		{"cli.domainState", "domains_buy_copy.go", "domain: %s\n"},
		{"cli.failed", "domains_buy_copy.go", "purchase failed: %s. nothing was charged"},
		{"cli.background", "domains_buy_copy.go", "the domain will finish setting up in the background"},
		{"cli.missingID", "domains_buy_copy.go", "purchase response is missing its ID"},
		{"cli.unreadableCheck", "domains_buy_copy.go", "domains check: unreadable response: %w"},
		{"cli.unreadablePurchase", "domains_buy_copy.go", "domains buy: unreadable response: %w"},
		{"email.owner.unpaidSubject", "internal/console/domainbuy_copy.go", "Payment for %s needs attention"},
		{"email.owner.unpaidBody", "internal/console/domainbuy_copy.go", "Your domain is registered, but the payment did not go through. We will contact you about paying for it."},
		{"email.operator.subject", "internal/console/domainbuy_copy.go", "Domain purchase needs attention"},
		{"email.operator.body", "internal/console/domainbuy_copy.go", "Domain: %s\nPurchase: %s\nAccount: %s\nReason: %s\n"},
		{"operator.reason.registrar_balance", "internal/console/domainbuy.go", "registrar balance"},
		{"operator.reason.registering", "internal/console/domainbuy.go", "registering"},
		{"operator.reason.unconfirmed", "internal/console/domainbuy.go", "unconfirmed"},
		{"operator.reason.unpaid", "internal/console/domainbuy.go", "unpaid"},
		{"browser.ownership", "internal/console/domainbuy_copy.go", "The domain is registered in your name, so it is yours to keep or move."},
		{"browser.timing", "internal/console/domainbuy_copy.go", "Your domain usually works over HTTPS one to five minutes after payment."},
		{"cli.failedNoReason", "domains_buy_copy.go", "purchase failed. nothing was charged"},
		{"cli.expired", "domains_buy_copy.go", "checkout was not completed. nothing was charged"},
		{"cli.unpaid", "domains_buy_copy.go", "the domain is registered but the payment did not go through. we will contact you about paying"},
	}
	for _, row := range rows {
		t.Run(row.key, func(t *testing.T) {
			body, err := os.ReadFile(row.path)
			if err != nil {
				t.Fatal(err)
			}
			if !goLiteralMatches(body, func(s string) bool { return s == row.want }) {
				t.Errorf("%s: missing approved string %q", row.path, row.want)
			}
		})
	}
}
