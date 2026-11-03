package console

// billingCopy is the billing page's copy (plans 6b): notices, buttons and
// the flashes the billing doors leave. Tests compare against this map, never
// literal text. These are the plan's drafts, verbatim; the Luna pass
// replaces them. House rules: no em dashes, plain words.
//
// The page itself (Task 8) and the change doors (Task 10) add their keys
// here. The change.* keys below are the plan's drafts for Task 10, declared
// here because Confirm now and the refusals of this task use them.
var billingCopy = map[string]string{
	// Approved by delegation (Luna), 2026-11-03: domain registration Plan 2, slice 1.
	"button.card": "Add a card",
	"card.failed": "We could not open the card setup page. Try again later.",
	"card.hint":   "Save a card for buying domains. Nothing is charged until you buy one.",

	"change.done":      "Your billing change is saved.",
	"change.pending":   "Your card didn't go through, so nothing changed. Pay from Payment and invoices to finish.",
	"change.declined":  "Your card was declined, so nothing changed.",
	"change.uncertain": "We couldn't confirm this payment yet. Check again in a few minutes.",
	"change.failed":    "We couldn't make that change. Try again in a minute.",
	"change.retry":     "Your plan just renewed. Try again in a minute.",
	"change.clock":     "We can't make that change right now. Try again in a few minutes.",

	// Pack changes, upgrades and renewal (Task 10).
	"confirm.title":       "Pay for this change?",
	"confirm.line":        "You'll pay about %s now for the rest of the year, plus any tax.",
	"change.no_estimate":  "Stripe charges the difference for the rest of the year.",
	"confirm.button":      "Pay now",
	"change.outstanding":  "Another change is still being confirmed or paid for. Finish or wait for it first.",
	"change.none":         "That's already your plan.",
	"change.book":         "This change isn't available at your current prices. An operator can make it at renewal.",
	"change.near_renewal": "Your plan renews within a day. Try again after it renews. The pack will then be a normal purchase.",
	"renewal.stopped":     "Renewal stopped. Your plan ends on %s.",
	"renewal.resumed":     "Renewal is back on.",
	// The billing doors' cross-site refusal.
	"refused.title": "Refused",
	"refused.csrf":  "Cross-site request blocked.",

	// The locked portal (Task 12).
	"portal.none":   "This account hasn't bought anything yet.",
	"portal.failed": "We couldn't open Payment and invoices. Try again in a minute.",

	// Team seats (Task 11).
	"seats.invite_line":       "When %s joins, the account pays about %s now for the rest of the year, plus any tax.",
	"seats.join_wait_title":   "Not yet",
	"seats.join_wait":         "This account can't add you yet because its payment didn't go through. Its owners can see this on their billing page. Try the link again later.",
	"seats.join_consent":      "This invitation doesn't cover a new paid seat. Ask an owner to invite you again.",
	"seats.join_busy":         "This account can't add you right now. Try the link again in a minute.",
	"seats.join_uncertain":    "We couldn't confirm the account's payment for your seat. Try the link again in a few minutes.",
	"seats.join_near_renewal": "This account renews within a day. Try the link again after it renews.",
	"seats.revoke_wait":       "This person's payment is still going through. Try again in a minute.",

	// Checkout (Task 9).
	"checkout.already":   "This account already has a paid plan, or a payment is finishing. Check back in a minute.",
	"checkout.failed":    "We couldn't start the payment. Try again in a minute.",
	"checkout.uncertain": "We couldn't confirm the payment yet. Check again in a few minutes.",
	"checkout.done":      "You're on %s.",
	"checkout.expired":   "That payment page has expired. Start again.",
	"billing.retiring":   "This account is being deleted.",

	// Account deletion's retirement gate (Task 13).
	"delete.renewing":   "This account renews on %s. Stop renewal first, then you can delete it.",
	"delete.collecting": "A payment for this account is still being collected. Settle it in Payment and invoices first.",
	"delete.pending":    "A change is still being confirmed or paid for. Finish it first.",
	"delete.checkout":   "A payment for this account is finishing. Try again in a few minutes.",
	"delete.unverified": "We couldn't check every subscription for this account. Try again later, or ask an operator.",
	// Fix round 1's draft: a confirmed deletion whose retirement ended while
	// the owner signed in again.
	"delete.retry": "Nothing was deleted. Try deleting the account again.",

	// The page (Task 8).
	"page.title":               "Billing",
	"notice.not_ready":         "Billing isn't available right now. Try again in a few minutes.",
	"notice.retiring":          "This account is being deleted, so nothing can be bought or changed.",
	"notice.problem":           "We're checking this purchase. Your plan hasn't changed yet, and nothing more will be charged.",
	"notice.seats_unpaid":      "This account has more members than it pays for. Remove members, or ask an operator.",
	"notice.unresolved":        "We couldn't confirm a recent change, and someone is checking it. Nothing more will be charged.",
	"notice.operator_plan":     "An operator set this account's plan, so there's nothing to buy here.",
	"notice.exempt":            "This is the deployment's own account. It has no plan, so there's nothing to buy here.", // draft 2026-10-28, awaiting copy review
	"notice.confirming":        "We're confirming a recent change. Nothing more will be charged.",
	"notice.settling":          "We're confirming your payment. This page shows your new plan once it's done.",
	"notice.pending_payment":   "A change is waiting for payment. Pay it from Payment and invoices, or it will be dropped after a day.",
	"notice.checkout_open":     "Your payment page is still open.",
	"notice.collecting":        "Your last payment didn't go through. Update your card in Payment and invoices. Your plan stays while we retry.",
	"notice.ending":            "Your plan ends on %s. After that the account moves to the free plan.",
	"notice.seat_drift":        "Your next renewal bills %d seats for %d members.",
	"notice.owners_only":       "Only an owner of this account can change its plan.",
	"currency.refused":         "We don't support %q. Choose USD, EUR or GBP.",
	"currency.refused_unshown": "We don't support that currency. Choose USD, EUR or GBP.",
	"currency.fixed":           "This account pays in %s. To change that, ask an operator.",
	"buy.title":                "Choose a plan",
	"buy.button":               "Continue to payment",
	"team.price":               "%s per member a year, for at least %d members",
	"team.members_one":         "%d member, %d seats paid for",
	"team.members_many":        "%d members, %d seats paid for",
	"renews":                   "Renews on %s",
	"button.confirm":           "Confirm now",
	"button.continue":          "Continue to payment",
	"button.start_over":        "Start over",
	"button.match_seats":       "Match seats to members",
	"button.portal":            "Payment and invoices",
	"upgrade.not_owner_title":  "Only owners can upgrade",
	"upgrade.not_owner":        "Only an owner of an account can upgrade it. Create an account of your own to choose a plan.",
	"pick.title":               "Which account?",

	// Task 8's own drafts, beyond the plan's list: labels the page needs.
	// The summary names each pack held on its own line (2026-10-28).
	"fact.pack_one":   "%d %s pack",
	"fact.pack_many":  "%d %s packs",
	"fact.currency":   "Pays in %s",
	"plan.price":      "%s a year",
	"pack.price":      "%s a year each",
	"team.total":      "Today that's %s a year.",
	"currency.legend": "Currency",
	"button.change":   "Change",
	"button.upgrade":  "Upgrade to %s",
	"button.stop":     "Stop renewal",
	"button.resume":   "Turn renewal back on",
	// Review fix round 1: the eyebrow, the not-owner page's link and the
	// read errors.
	"page.eyebrow":        "Account · %s",
	"upgrade.new_account": "Create an account",
	"error.title":         "Error",
	"page.read_failed":    "We couldn't read billing. Please try again.",
	"upgrade.read_failed": "We couldn't read your accounts. Please try again.",

	// The page's styling pass (2026-10-28): the summary's heading, the
	// packs heading and line, and the limits a plan card and a pack row
	// list, in the words `carlos accounts plan` uses. DRAFTS for copy
	// review.
	"summary.title":    "Your plan",
	"packs.title":      "Packs",
	"packs.lede":       "Optional. Each pack adds to the plan's limits.",
	"pack.adds":        "Adds %s",
	"limit.running":    "%s apps and instances",
	"limit.idle":       "Sleeps after %s",
	"limit.disk":       "%s disk per app",
	"limit.storage":    "%s object storage",
	"limit.email":      "%s emails a day",
	"limit.pdf":        "%s PDFs a month",
	"limit.bandwidth":  "%s bandwidth a month",
	"limit.domains":    "Custom domains",
	"limit.members":    "Up to %d members",
	"limit.unlimited":  "Unlimited", // in place of a number at the launch sponsorship's figure (plansponsor.go); DRAFT 2026-10-31
	"duration.second":  "%d second",
	"duration.seconds": "%d seconds",
	"duration.minute":  "%d minute",
	"duration.minutes": "%d minutes",
	"duration.hour":    "%d hour",
	"duration.hours":   "%d hours",

	// The success screen after a completed Checkout (2026-10-28, approved):
	// the heading, a line naming the account and its plan, the room the
	// plan gives (with or without custom domains), and the three links
	// every success screen carries.
	"welcome.title":        "Thank you for subscribing",
	"welcome.lede":         "%s is now on %s. Your new limits are ready to use.",
	"welcome.room":         "You have room for %s, with %s of disk each.",
	"welcome.room_domains": "You have room for %s, with %s of disk each. You can also use your own domains.",
	"welcome.packs":        "Add packs",
	"welcome.upgrade":      "Upgrade",
	"welcome.apps":         "Go to your apps",

	// The success screen after an upgrade or a pack raise the provider
	// applied (2026-10-29): its heading and line, and the flash the change
	// leaves in case the page can't show the screen. copy approved by Paul 2026-10-29.
	"done.upgrade.title": "You're now on %s",
	"done.upgrade.lede":  "The new limits for %s are ready to use.",
	"done.upgrade.flash": "You're now on %s.",
	"done.packs.title":   "Your packs are ready",
	"done.packs.lede":    "Your packs are ready to use on %s.",
	"done.packs.flash":   "Your packs are ready to use.",

	// The account's usage beside the packs and plan cards, from the
	// plan-limits pass (2026-10-29). copy approved by Paul 2026-10-30.
	"usage.of":              "%s of %s used",
	"usage.of_today":        "%s of %s used today",
	"usage.of_month":        "%s of %s used this month",
	"usage.pdf":             "%d of %d PDFs this month",
	"usage.unknown":         "Usage not known yet",
	"usage.disk":            "Up to %s per app",
	"usage.you_use":         "You use %s",
	"usage.as_of":           "Usage as of %s",
	"usage.label.running":   "Apps and instances",
	"usage.label.storage":   "Object storage",
	"usage.label.email":     "Email",
	"usage.label.pdf":       "PDFs",
	"usage.label.bandwidth": "Bandwidth",
}
