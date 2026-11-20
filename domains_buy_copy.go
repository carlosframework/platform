package main

// Approved by delegation (Luna), 2026-11-02:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-1.md, plus controller rulings
// on four flags. Apply later edits through a copy pass.

// Approved by delegation (Luna), 2026-11-19, with the controller's ruling
// on its flag: the approved --app form names --contact <id> too, and the
// --not-yet form (docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-2A.md,
// cli.help.buyNotYet) shares its entry, so help shows buy once. The joined
// description is Luna's: docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-2A-JOIN.md.
const domainsBuyHelp = `  check <name> [--country <cc>] [flags]
                  check availability and the price for one year
  buy <name> --app <a> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [flags]
  buy <name> --not-yet [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [flags]
                  buy a domain and wait for it to serve the app. with
                  --not-yet, buy a domain without pointing it at an app yet.
                  buy needs one of --app or --not-yet. --contact <id>
                  registers it to that saved contact; with neither contact
                  flag, buy uses the one used last

`

// approved by delegation (reviewer, 2026-11-03)
const domainsCheckUsage = "usage: carlos domains check <name> [--country <cc>] [--account <a>] [--account-id <id>] [--console <origin>]\n"

// Approved by delegation (Luna), 2026-11-19, with the controller's ruling:
// the --app line names --contact <id>, then cli.usage.buyNotYet.
const domainsBuyUsage = "usage: carlos domains buy <name> --app <a> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [--account <a>] [--account-id <id>] [--console <origin>]\n       carlos domains buy <name> --not-yet [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [--account <a>] [--account-id <id>] [--console <origin>]\nbuy needs --app or --not-yet. either accepts --contact <id> in place of --contact-file\n"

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

// Approved by delegation (Luna), 2026-11-19:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-2A.md. The account-wide
// list, point, saved contacts, and buying for no app.
const domainsAccountHelp = `  list   [--app <a> | --all] [flags]
                  an app's hostname claims, joined to the fleet's own
                  readings sweep (DNS/CERT-EXPIRES/WILDCARD/CATCHALL/DELEGATION).
                  without --app, the configured app or the account's only
                  app. with --all, or when no app is found, every domain
                  the account uses: bought here, being bought, or
                  registered elsewhere, each with its addresses
  point  <domain> --app <a> [flags]
                  point a domain bought here at an app. its domain and its
                  www serve the app. owners only
  contacts [list | add --file contact.json | edit <id> --file contact.json | remove <id>] [flags]
                  the contacts saved for registering domains. owners only
`

const domainsListUsage = "usage: carlos domains list [--app <a> | --all] [--account <a>] [--account-id <id>] [--console <origin>]\n"

const domainsPointUsage = "usage: carlos domains point <domain> --app <a> [--account <a>] [--account-id <id>] [--console <origin>]\n"

const domainsContactsUsage = "usage: carlos domains contacts [list | add --file contact.json | edit <id> --file contact.json | remove <id>] [--account <a>] [--account-id <id>] [--console <origin>]\n"

var domainsAccountCopy = map[string]string{
	"notYetFlag":         "buy the domain without pointing it at an app yet",
	"allFlag":            "list every domain the account uses, not just one app’s",
	"contactFlag":        "saved contact to use when registering the domain; list contacts with carlos domains contacts",
	"fileFlag":           "JSON file containing your contact details",
	"pointAppFlag":       "app to point the domain at",
	"contactUnknown":     "no saved contact %s. list them with carlos domains contacts",
	"confirmContact":     "buy this domain registered to %s? [y/N] ",
	"contactUsed":        "registered to %s\n",
	"notPointed":         "%s is yours and not pointed at an app yet. point it with: carlos domains point %s --app <app>",
	"appGone":            "%s went away before %s could be pointed at it. the domain is yours and not pointed at an app. point it with: carlos domains point %s --app <app>",
	"noDomains":          "no domains yet. buy one with carlos domains buy, or attach one to an app with carlos domains attach",
	"bought":             "bought here, expires %s",
	"boughtNoDate":       "bought here",
	"elsewhere":          "registered elsewhere",
	"buying":             "being bought: %s",
	"inTrash":            "%s (in Trash)",
	"unpointed":          "not pointed at an app. point it with: carlos domains point %s --app <app>",
	"pointed":            "%s now points at %s",
	"pointWaiting":       "saved %s for %s, but it is not live yet. its DNS records can take a few minutes to show. run this again when they do to finish",
	"hostState":          "%s: %s\n",
	"hostStateDetail":    "%s: %s (%s)\n",
	"noContacts":         "no saved contacts. add one with: carlos domains contacts add --file contact.json",
	"contactsHeader":     "ID\tNAME\tEMAIL\tCOUNTRY",
	"contactAdded":       "added contact %s\n",
	"contactSaved":       "saved contact %s\n",
	"contactRemoved":     "removed contact %s\n",
	"unreadableList":     "domains list: unreadable response: %w",
	"unreadableContacts": "domains contacts: unreadable response: %w",
	"unreadablePoint":    "domains point: unreadable response: %w",
	"fileRead":           "read --file: %w",
	"fileJSON":           "--file must contain one contact JSON object",
	"fileSize":           "--file is too large (maximum 16 KiB)",
}
