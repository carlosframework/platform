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
	"purchaseID":      "purchase: %s\n",
	"appFlag":         "app the domain will serve",
	"accountFlag":     "account (sqid or name)",
	"accountIDFlag":   "account sqid, matched as a sqid only",
	"consoleFlag":     "console to use (default: the only logged-in one)",
	"contactFileFlag": "JSON file containing your contact details",
	"yesFlag":         "confirm the purchase without prompting",
	"noWaitFlag":      "print the checkout link and return without waiting",
	"quote":           "%s: %s, %s %s for one year\n",
	// Draft, pending copy review.
	"publicWhois":        "This domain ending has no WHOIS privacy. The registry may publish your name and contact details.",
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

	// The contact prompts' labels, in Title Case by Paul's ruling of
	// 2026-11-27 (the cli-contact-prompts brief): an exception to the
	// lower-case cli.* rule for these labels only. One Phone field replaces
	// the calling code and number pair, and Country is asked before it.
	"firstName":   "First Name",
	"lastName":    "Last Name",
	"company":     "Company (optional)",
	"email":       "Email",
	"street":      "Street",
	"houseNumber": "House Number (optional)",
	"city":        "City",
	"state":       "State or Province (optional)",
	"postalCode":  "Postal Code",
	"country":     "Country",
	"phone":       "Phone",

	// The form's other strings, approved by delegation (Luna), 2026-11-27:
	// docs/superpowers/specs/LUNA-COPY-RESULT-CONTACT-PROMPTS.md.
	// approved by delegation (Luna), 2026-11-27
	"contactField":        "%s: ",
	"contactFieldDefault": "%s [%s]: ",
	// approved by delegation (Luna), 2026-11-27
	"contactRequired": "enter a value for %s",
	// approved by delegation (Luna), 2026-11-27
	"contactPhoneRequired": "enter a phone number. domain registries require one. for example +353 87 123 4567",
	// approved by delegation (Luna), 2026-11-27
	"contactPhoneChars": "use digits, spaces, dashes, dots and brackets. for an international number, start with + and the calling code. for example +353 87 123 4567",
	// approved by delegation (Luna), 2026-11-27
	"contactPhoneCode": "start with + and the calling code. for example +353 87 123 4567",
	// approved by delegation (Luna), 2026-11-27
	"contactPhoneNumber": "enter the number after the calling code. for example +353 87 123 4567",
	// approved by delegation (Luna), 2026-11-27
	"contactPhoneLength": "that number is too short or too long. enter it with its calling code, for example +353 87 123 4567",
	// approved by delegation (Luna), 2026-11-27
	"contactEmailInvalid": "enter an email address. for example name@example.com",
	// approved by delegation (Luna), 2026-11-27
	"contactCountryInvalid": "use the country's two-letter code. for example IE",
	// approved by delegation (Luna), 2026-11-27
	"contactPickHeader": "saved contacts:",
	// approved by delegation (Luna), 2026-11-27
	"contactPickLine": "  %d  %s\n",
	// approved by delegation (Luna), 2026-11-27
	"contactPickPrompt": "choose a contact by number, or enter n for a new one [1]: ",
	// approved by delegation (Luna), 2026-11-27
	"contactPickInvalid": "enter a number from 1 to %d, or n for a new contact",
	// approved by delegation (Luna), 2026-11-27
	"contactSaveOffer": "save these details as a contact? [Y/n] ",
	// approved by delegation (Luna), 2026-11-27
	"contactSavedAs": "saved as contact %s. use it next time with --contact %s\n",
	// approved by delegation (Luna), 2026-11-27
	"contactSaveFailed": "could not save the contact: %v. save the details below as contact.json, then pass --contact-file contact.json next time:\n",
	// approved by delegation (Luna), 2026-11-27: the busy line's labels.
	"spinCheck":         "checking %s…",
	"spinStartBuy":      "starting the purchase…",
	"spinStartTransfer": "starting the transfer…",
	"spinSaveContact":   "saving the contact…",
	"spinWait":          "waiting for %s…",
}

// Approved by delegation (Luna), 2026-11-19:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-2A.md. The account-wide
// list, point, saved contacts, and buying for no app. The list entry was
// rewritten for #2011 (list without --app is the account's domains) and
// waits on copy review.
const domainsAccountHelp = `  list   [--app <a> | --all] [flags]
                  every domain the account uses: bought here, being
                  bought, or registered elsewhere, each with its
                  addresses. with --app, or an app set in .carlos/config,
                  that app's hostname claims, joined to the fleet's own
                  readings sweep (DNS/CERT-EXPIRES/WILDCARD/CATCHALL/DELEGATION).
                  --all lists every domain even when an app is set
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
	// approved by delegation (Luna), 2026-11-22: a transfer in under way,
	// and a domain moved here whose DNS is hosted elsewhere.
	// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-2.md.
	"moving":       "moving here: %s",
	"dnsElsewhere": "its DNS is hosted elsewhere, so it cannot be pointed at an app here. attach its addresses to an app with: carlos domains attach --app <app> %s",
}

// carlos domains transfer (transfers in), approved by delegation (Luna), 2026-11-22:
// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-1.md.
// No registrar or DNS host is named; nothing says the domain renews.
const domainsTransferHelp = `  transfer <name> --auth-code <code|-> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [flags]
                  move a domain registered elsewhere here. it keeps the
                  nameservers it uses today, so its DNS and email do not
                  change. --auth-code - reads the transfer code from stdin.
                  waits until the move is done or fails. it can take up to
                  five days, or longer if the registrar does not answer.
                  owners only
`

// The usage, approved by delegation (Luna), 2026-11-22: docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-1.md.
const domainsTransferUsage = "usage: carlos domains transfer <name> --auth-code <code|-> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [--account <a>] [--account-id <id>] [--console <origin>]\n"

// The output, prompts and refusals, approved by delegation (Luna), 2026-11-22:
// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-1.md.
var domainsTransferCopy = map[string]string{
	"authCodeFlag":   "the transfer code from the current registrar, or - to read it from stdin",
	"yesFlag":        "confirm the transfer without prompting",
	"codePrompt":     "transfer code: ",
	"codeEmpty":      "--auth-code - read no transfer code from stdin",
	"quote":          "%s: %s %s to move it here, adding one year to its expiry\n",
	"nameservers":    "it keeps its current nameservers: %s\n",
	"confirm":        "move this domain here? [y/N] ",
	"confirmContact": "move this domain here, registered to %s? [y/N] ",
	"confirmChanged": "move this domain at the new price? [y/N] ",
	"confirmNonTTY":  "use --yes to confirm the transfer when stdin is not a terminal",
	"cancelled":      "transfer cancelled",
	"transferID":     "transfer id: %s\n",
	"state":          "transfer state: %s\n",
	"stateStage":     "transfer state: %s (%s)\n",
	"waitingNote":    "waiting for the current registrar to let it go, which can take up to five days or longer if the registrar does not answer. approve the transfer there to finish sooner. you can stop waiting: the move carries on, and carlos domains list --all shows it",
	"done":           "%s is registered here now. its DNS and email did not change",
	// failed is the general line, for a console that does not say what
	// happened to the money; the three after it say it as the card does.
	"failed":                "transfer failed: %s. the domain stays where it was. the hold on your card is released or your payment is refunded in full",
	"failedNotCharged":      "transfer failed: %s. the hold on your card has been released. the domain stays where it was, and its DNS and email did not change",
	"failedRefunded":        "transfer failed: %s. we refunded the %s to your card. it can take a few days to show. the domain stays where it was, and its DNS and email did not change",
	"failedRefundedOutside": "transfer failed: %s. we refunded the %s in full. the domain stays where it was, and its DNS and email did not change",
	"expired":               "nothing was charged and nothing was sent",
	"unpaid":                "the domain has moved here, but the payment did not go through. we will contact you about paying",
	"unreadableCheck":       "domains transfer: unreadable response: %w",
	"unreadableStart":       "domains transfer: unreadable response: %w",
	"redacted":              "[transfer code]",
	// approved by delegation (Luna), 2026-11-22: the wait gave up
	// after half an hour of failed status polls. %v is the last failure.
	// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-2.md.
	"pollGaveUp": "could not check on the move (%v). the move carries on. check on it with carlos domains list --all",
}

// domainsTransferFailureReason is a failed transfer's reason in plain
// words. An empty or unknown reason gets the generic line. Approved by delegation (Luna), 2026-11-22:
// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-1.md.
var domainsTransferFailureReason = map[string]string{
	"auth_code":      "the transfer code was wrong or out of date",
	"rejected":       "the current registrar turned the transfer down",
	"timeout":        "the current registrar did not answer in time",
	"locked":         "the domain was still locked at its current registrar",
	"recent":         "the domain was registered or moved in the last 60 days",
	"expired":        "the domain had expired too long ago to move",
	"not_registered": "the domain is not registered",
	"":               "the transfer did not go through",
}
