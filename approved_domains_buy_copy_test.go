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
		{"browser.contact", "internal/console/domainbuy_copy.go", "Your contact details"},
		{"browser.pay", "internal/console/domainbuy_copy.go", "Continue to checkout"},
		{"browser.contactError", "internal/console/domainbuy_copy.go", "Enter your name, email address, postal address, country code and phone number. Use digits for the phone number and calling code, and two uppercase letters for the country."},
		{"browser.nameError", "internal/console/domainbuy_copy.go", "Enter a domain name that can be registered."},
		{"browser.unavailable", "internal/console/domainbuy_copy.go", "buying domains is unavailable right now"},
		{"browser.rate", "internal/console/domainbuy_copy.go", "Too many requests. Wait a minute and try again."},
		{"browser.refused", "internal/console/domainbuy_copy.go", "Refused"},
		{"browser.csrf", "internal/console/domainbuy_copy.go", "This request was blocked."},
		{"browser.notOffered", "internal/console/domainbuy_copy.go", "This domain ending is not offered."},
		{"browser.premium", "internal/console/domainbuy_copy.go", "Premium domains are not offered."},
		{"browser.taken", "internal/console/domainbuy_copy.go", "This domain is not available."},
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
		// cli.help and cli.buyUsage: re-approved by delegation (Luna),
		// 2026-11-19, with the controller's ruling (the --app form names
		// --contact <id>; the --not-yet form shares the entry). Pinned in
		// approved_account_domains_copy_test.go.
		{"cli.checkUsage", "domains_buy_copy.go", "usage: carlos domains check <name> [--country <cc>] [--account <a>] [--account-id <id>] [--console <origin>]\n"},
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
		// The contact prompt labels: Title Case by Paul's ruling, 2026-11-27
		// (cli-contact-prompts). One Phone field replaced the calling code
		// and number pair, so cli.phoneCountryCode is gone; the ": " moved
		// to the prompt's format (cli.contactField, a draft).
		{"cli.firstName", "domains_buy_copy.go", "First Name"},
		{"cli.lastName", "domains_buy_copy.go", "Last Name"},
		{"cli.company", "domains_buy_copy.go", "Company (optional)"},
		{"cli.email", "domains_buy_copy.go", "Email"},
		{"cli.phone", "domains_buy_copy.go", "Phone"},
		{"cli.street", "domains_buy_copy.go", "Street"},
		{"cli.houseNumber", "domains_buy_copy.go", "House Number (optional)"},
		{"cli.city", "domains_buy_copy.go", "City"},
		{"cli.state", "domains_buy_copy.go", "State or Province (optional)"},
		{"cli.postalCode", "domains_buy_copy.go", "Postal Code"},
		{"cli.country", "domains_buy_copy.go", "Country"},
		// The contact form's other strings and the busy line, approved by
		// delegation (Luna), 2026-11-27:
		// docs/superpowers/specs/LUNA-COPY-RESULT-CONTACT-PROMPTS.md.
		{"cli.contactField", "domains_buy_copy.go", "%s: "},
		{"cli.contactFieldDefault", "domains_buy_copy.go", "%s [%s]: "},
		{"cli.contactRequired", "domains_buy_copy.go", "enter a value for %s"},
		{"cli.contactPhoneRequired", "domains_buy_copy.go", "enter a phone number. domain registries require one. for example +353 87 123 4567"},
		{"cli.contactPhoneChars", "domains_buy_copy.go", "use digits, spaces, dashes, dots and brackets. for an international number, start with + and the calling code. for example +353 87 123 4567"},
		{"cli.contactPhoneCode", "domains_buy_copy.go", "start with + and the calling code. for example +353 87 123 4567"},
		{"cli.contactPhoneNumber", "domains_buy_copy.go", "enter the number after the calling code. for example +353 87 123 4567"},
		// Follow-up, approved by delegation (Luna), 2026-11-27: the same
		// spec, under its Follow-up heading.
		{"cli.contactPhoneLength", "domains_buy_copy.go", "that number is too short or too long. enter it with its calling code, for example +353 87 123 4567"},
		{"cli.contactEmailInvalid", "domains_buy_copy.go", "enter an email address. for example name@example.com"},
		{"cli.contactCountryInvalid", "domains_buy_copy.go", "use the country's two-letter code. for example IE"},
		{"cli.contactPickHeader", "domains_buy_copy.go", "saved contacts:"},
		{"cli.contactPickLine", "domains_buy_copy.go", "  %d  %s\n"},
		{"cli.contactPickPrompt", "domains_buy_copy.go", "choose a contact by number, or enter n for a new one [1]: "},
		{"cli.contactPickInvalid", "domains_buy_copy.go", "enter a number from 1 to %d, or n for a new contact"},
		{"cli.contactSaveOffer", "domains_buy_copy.go", "save these details as a contact? [Y/n] "},
		{"cli.contactSavedAs", "domains_buy_copy.go", "saved as contact %s. use it next time with --contact %s\n"},
		{"cli.contactSaveFailed", "domains_buy_copy.go", "could not save the contact: %v. save the details below as contact.json, then pass --contact-file contact.json next time:\n"},
		{"cli.spinCheck", "domains_buy_copy.go", "checking %s…"},
		{"cli.spinStartBuy", "domains_buy_copy.go", "starting the purchase…"},
		{"cli.spinStartTransfer", "domains_buy_copy.go", "starting the transfer…"},
		{"cli.spinSaveContact", "domains_buy_copy.go", "saving the contact…"},
		{"cli.spinWait", "domains_buy_copy.go", "waiting for %s…"},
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
		{"operator.reason.registrar_balance", "internal/console/domainpurchase_shared.go", "registrar balance"},
		{"operator.reason.registering", "internal/console/domainbuy.go", "registering"},
		{"operator.reason.unconfirmed", "internal/console/domainbuy.go", "unconfirmed"},
		{"operator.reason.unpaid", "internal/console/domainbuy.go", "unpaid"},
		{"browser.ownership", "internal/console/domainbuy_copy.go", "The domain is registered in your name, so it is yours to keep or move."},
		{"browser.timing", "internal/console/domainbuy_copy.go", "Your domain usually works over HTTPS one to five minutes after payment."},
		{"cli.failedNoReason", "domains_buy_copy.go", "purchase failed. nothing was charged"},
		{"cli.expired", "domains_buy_copy.go", "checkout was not completed. nothing was charged"},
		{"cli.unpaid", "domains_buy_copy.go", "the domain is registered but the payment did not go through. we will contact you about paying"},
		// approved by Paul (copy review 2026-11-03)
		{"browser.progressTitle", "internal/console/domainbuy_copy.go", "Setting up {domain}"},
		{"browser.progressLede", "internal/console/domainbuy_copy.go", "Payment received, thanks. We're registering your domain and connecting it to {app}. It usually takes a minute or two, and you can leave this page."},
		{"browser.stepPaid", "internal/console/domainbuy_copy.go", "Payment received"},
		{"browser.stepRegister", "internal/console/domainbuy_copy.go", "Registering your domain"},
		{"browser.stepDNS", "internal/console/domainbuy_copy.go", "Pointing it at your app"},
		{"browser.stepHTTPS", "internal/console/domainbuy_copy.go", "Securing it with HTTPS"},
		{"browser.cardOwnership", "internal/console/domainbuy_copy.go", "It's registered in your name, so it's yours to keep or take elsewhere."},
		{"browser.liveTitle", "internal/console/domainbuy_copy.go", "{domain} is live"},
		{"browser.liveLede", "internal/console/domainbuy_copy.go", "Your new domain is up and running, pointed at {app} and secured with HTTPS. Go and take a look."},
		{"browser.visit", "internal/console/domainbuy_copy.go", "Visit {domain}"},
		{"browser.back", "internal/console/domainbuy_copy.go", "Back to domains"},
		{"browser.awaitingTitle", "internal/console/domainbuy_copy.go", "Almost yours"},
		{"browser.awaitingLede", "internal/console/domainbuy_copy.go", "Finish paying to claim {domain}. Your checkout stays open for an hour."},
		{"browser.continuePayment", "internal/console/domainbuy_copy.go", "Continue to payment"},
		{"browser.slowLede", "internal/console/domainbuy_copy.go", "This is taking a little longer than usual. It will finish on its own, so feel free to leave and check back later."},
		{"browser.pollError", "internal/console/domainbuy_copy.go", "We can't check on your domain just now. Setup carries on regardless, so try refreshing in a minute."},
		{"browser.failedTitle", "internal/console/domainbuy_copy.go", "We couldn't register {domain}"},
		{"browser.failedLede", "internal/console/domainbuy_copy.go", "Nothing was charged, and the hold on your card has been released. You can try another name whenever you like."},
		{"browser.expiredTitle", "internal/console/domainbuy_copy.go", "Checkout timed out"},
		{"browser.expiredLede", "internal/console/domainbuy_copy.go", "Nothing was charged. If you still want {domain}, start again and it'll take a minute."},
		{"browser.unpaidTitle", "internal/console/domainbuy_copy.go", "{domain} is yours, but the payment didn't go through"},
		{"browser.unpaidLede", "internal/console/domainbuy_copy.go", "Your domain is registered and working. We'll be in touch about paying for it."},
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
