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
	// Managed boxes, approved 2026-12-28.
	"boxes.off":            "Managed boxes aren't on sale right now.",
	"boxes.not_allowed":    "Managed boxes aren't available to this account yet. Ask an operator.",
	"boxes.plan":           "Managed boxes need a paid plan that includes fleets.",
	"boxes.limit":          "That's more boxes than this account can have. Ask an operator to raise the limit.",
	"boxes.checkout_open":  "A payment page for boxes is still open. Finish it, or try again in an hour.",
	"boxes.unread":         "We couldn't check what this account already pays for, so nothing was charged. Try again in a few minutes.",
	"boxes.payment_due":    "This month's payment for your boxes hasn't gone through. Pay it from Payment and invoices first.",
	"boxes.outstanding":    "An earlier change to your boxes is still being confirmed or paid for. Wait for it first.",
	"boxes.ending":         "Your boxes are set to stop, so you can't add more. Ask an operator to keep them.",
	"boxes.fewer":          "To pay for fewer boxes, ask an operator.",
	"boxes.same":           "You already pay for that many.",
	"boxes.changed":        "Something changed while you were confirming, so nothing was charged. Check the amount and try again.",
	"boxes.none":           "This account doesn't pay for any boxes.",
	"boxes.done":           "Your boxes are paid for. You can create them now.",
	"boxes.stopped":        "You've stopped paying for boxes. Nothing changes until %s. You then have 7 days to move your apps. After that we can stop the boxes at any time.",
	"boxes.confirm_what":   "Your %s boxes go from %d to %d.",
	"boxes.title":          "Boxes",
	"boxes.lede":           "A box is a server we run for your fleets. Pay for as many as you need by the month, then anyone in this account can create them.",
	"boxes.price":          "%s a month each",
	"boxes.use":            "%d of %d in use",
	"boxes.use_none":       "None yet",
	"boxes.buy":            "Continue to payment",
	"boxes.change":         "Change",
	"boxes.renews":         "Renews every month, next on %s.",
	"boxes.state_open":     "You have a payment page open for %d %s. Buying again closes it and opens a new one.",
	"boxes.state_waiting":  "A change to your boxes is being confirmed or paid for. If your card didn't go through, pay from Payment and invoices.",
	"boxes.state_unpaid":   "This month's payment for your boxes didn't go through. They keep running while we retry, but you can't create new ones. Update your card in Payment and invoices.",
	"boxes.state_lapsed":   "Your boxes aren't paid for. Pay the open bill from Payment and invoices to keep them.",
	"boxes.stopped_unpaid": "You've stopped paying for boxes, so they won't renew.",
	"boxes.state_ending":   "Your boxes are set to stop. Nothing changes until %s. You then have 7 days to move your apps. After that we can stop the boxes at any time.",
	"boxes.state_no_plan":  "Your plan has ended. Your boxes keep running and renew every month until you stop them, but you can't buy or create more.",
	"boxes.state_off":      "You can't buy more boxes right now. The ones you pay for keep running.",
	"boxes.stop":           "Stop paying for boxes",
	"boxes.stop_hint":      "Nothing changes until %s. You then have 7 days to move your apps. After that we can stop the boxes at any time.",
	"boxes.stop_names":     "Your boxes are %s.",
	"boxes.confirm_line":   "You'll pay about %s now for the rest of this month, plus any tax.",
	"boxes.no_estimate":    "Stripe charges the difference for the rest of this month.",
	"boxes.state_ended":    "Nobody pays for these boxes any more. Pay for them again to keep them.",
	"boxes.use_unpaid":     "%d in use, not paid for",
	// While this month's payment is still being retried (monthKey).
	"boxes.stop_hint_retrying":    "Your boxes won't renew again. If this month's payment goes through, nothing changes until %s. If it doesn't, you have 7 days to move your apps once we stop retrying.",
	"boxes.stopped_retrying":      "You've stopped paying for boxes, so they won't renew again. If this month's payment goes through, nothing changes until %s. If it doesn't, you have 7 days to move your apps once we stop retrying.",
	"boxes.state_ending_retrying": "Your boxes are set to stop. If this month's payment goes through, nothing changes until %s. If it doesn't, you have 7 days to move your apps once we stop retrying.",
	"delete.boxes":                "This account still pays for managed boxes. Stop them, then delete the account after the paid month ends.",

	// The page (Task 8).
	"page.title":               "Billing",
	"notice.not_ready":         "Billing isn't available right now. Try again in a few minutes.",
	"notice.retiring":          "This account is being deleted, so nothing can be bought or changed.",
	"notice.problem":           "We're checking this purchase. Your plan hasn't changed yet, and nothing more will be charged.",
	"notice.unresolved":        "We couldn't confirm a recent change, and someone is checking it. Nothing more will be charged.",
	"notice.operator_plan":     "An operator set this account's plan, so there's nothing to buy here.",
	"notice.exempt":            "This is the deployment's own account. It has no plan, so there's nothing to buy here.", // draft 2026-10-28, awaiting copy review
	"notice.confirming":        "We're confirming a recent change. Nothing more will be charged.",
	"notice.settling":          "We're confirming your payment. This page shows your new plan once it's done.",
	"notice.pending_payment":   "A change is waiting for payment. Pay it from Payment and invoices, or it will be dropped after a day.",
	"notice.checkout_open":     "Your payment page is still open.",
	"notice.collecting":        "Your last payment didn't go through. Update your card in Payment and invoices. Your plan stays while we retry.",
	"notice.ending":            "Your plan ends on %s. After that the account moves to the free plan.",
	"notice.owners_only":       "Only an owner of this account can change its plan.",
	"currency.refused":         "We don't support %q. Choose USD, EUR or GBP.",
	"currency.refused_unshown": "We don't support that currency. Choose USD, EUR or GBP.",
	"currency.fixed":           "This account pays in %s. To change that, ask an operator.",
	"buy.title":                "Choose a plan",
	"buy.button":               "Continue to payment",
	"renews":                   "Renews on %s",
	"button.confirm":           "Confirm now",
	"button.continue":          "Continue to payment",
	"button.start_over":        "Start over",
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
	"limit.running":    "%s apps",
	"limit.idle":       "Sleeps after %s",
	"limit.disk":       "%s disk per app",
	"limit.storage":    "%s object storage",
	"limit.email":      "%s emails a day",
	"limit.pdf":        "%s PDFs a month",
	"limit.bandwidth":  "%s bandwidth a month",
	"limit.media":      "%s media minutes a month", // the media conversion copy deck, approved 2026-11-17
	"limit.domains":    "Custom domains",
	"limit.members":    "Up to %d people", // approved by Paul, 2026-11-14 (#1057)
	"limit.unlimited":  "Unlimited",       // in place of a number at the launch sponsorship's figure (plansponsor.go); DRAFT 2026-10-31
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
	"usage.media":           "%s of %s media minutes this month", // the media conversion copy deck, approved 2026-11-17
	"usage.unknown":         "Usage not known yet",
	"usage.disk":            "Up to %s per app",
	"usage.you_use":         "You use %s",
	"usage.as_of":           "Usage as of %s",
	"usage.label.running":   "Apps",
	"usage.label.storage":   "Object storage",
	"usage.label.email":     "Email",
	"usage.label.pdf":       "PDFs",
	"usage.label.media":     "Media minutes", // the media conversion copy deck, approved 2026-11-17
	"usage.label.bandwidth": "Bandwidth",

	// Platform accounts slice 1 (plan "Copy table", pending copy review): a
	// linked account's plan is its platform's, so it has nothing to buy.
	"notice.platform":         "Your plan is managed by %s.",
	"notice.platform_generic": "This account’s plan is managed by the platform account that runs it.",
}
