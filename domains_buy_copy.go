package main

// Approved by delegation (Luna), 2026-11-02:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-1.md, plus controller rulings
// on four flags. Apply later edits through a copy pass.
// approved by delegation (reviewer, 2026-11-03)
const domainsBuyHelp = "  check <name> [--country <cc>] [flags]\n                  check availability and the price for one year\n  buy <name> --app <a> [--contact-file contact.json] [--yes] [--no-wait] [flags]\n                  buy a domain and wait for it to serve the app\n\n"

// approved by delegation (reviewer, 2026-11-03)
const domainsCheckUsage = "usage: carlos domains check <name> [--country <cc>] [--account <a>] [--account-id <id>] [--console <origin>]\n"

// approved by delegation (reviewer, 2026-11-03)
const domainsBuyUsage = "usage: carlos domains buy <name> --app <a> [--contact-file contact.json] [--yes] [--no-wait] [--account <a>] [--account-id <id>] [--console <origin>]\n"

var domainsBuyCopy = map[string]string{
	// approved by delegation (reviewer, 2026-11-03)
	"countryFlag":    "country for the price check when no billing currency is set (two letters)",
	"countryInvalid": "--country must be two letters a-z",
	// Approved by delegation (reviewer), 2026-11-03.
	"confirmChanged": "buy this domain at the new price? [y/N] ",
	// Draft for the Luna pass: domain registration Plan 2, slice 1.
	"purchaseID":         "purchase: %s\n",
	"appFlag":            "app the domain will serve",
	"accountFlag":        "account (sqid or name)",
	"accountIDFlag":      "account sqid, matched as a sqid only",
	"consoleFlag":        "console to use (default: the only logged-in one)",
	"contactFileFlag":    "JSON file containing your contact details",
	"yesFlag":            "confirm the purchase without prompting",
	"noWaitFlag":         "print the checkout link and return without waiting",
	"quote":              "%s: %s, %s %s for one year\n",
	"available":          "available",
	"unavailable":        "unavailable",
	"confirm":            "buy this domain? [y/N] ",
	"confirmNonTTY":      "use --yes to confirm the purchase when stdin is not a terminal",
	"cancelled":          "purchase cancelled",
	"contactNonTTY":      "%w; supply contact details with --contact-file contact.json",
	"contactFile":        "read --contact-file: %w",
	"contactJSON":        "--contact-file must contain one contact JSON object",
	"contactSize":        "--contact-file is too large (maximum 16 KiB)",
	"contactPrompt":      "enter your contact details",
	"firstName":          "first name: ",
	"lastName":           "last name: ",
	"company":            "company (optional): ",
	"email":              "email: ",
	"phoneCountryCode":   "phone country code (digits only): ",
	"phone":              "phone number (digits only): ",
	"street":             "street: ",
	"houseNumber":        "house number (optional): ",
	"city":               "city: ",
	"state":              "state or province (optional): ",
	"postalCode":         "postal code: ",
	"country":            "country (two uppercase letters): ",
	"inputEnded":         "input ended before the answer was complete",
	"checkout":           "checkout: %s\n",
	"purchaseState":      "purchase: %s\n",
	"domainState":        "domain: %s\n",
	"failed":             "purchase failed: %s. nothing was charged",
	"background":         "the domain will finish setting up in the background",
	"missingID":          "purchase response is missing its ID",
	"unreadableCheck":    "domains check: unreadable response: %w",
	"unreadablePurchase": "domains buy: unreadable response: %w",
	"failedNoReason":     "purchase failed. nothing was charged",
	"expired":            "checkout was not completed. nothing was charged",
	"unpaid":             "the domain is registered but the payment did not go through. we will contact you about paying",
}
