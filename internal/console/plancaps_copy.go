// Code generated from the approved copy reviews of 2026-10-22 (plans 3a)
// and 2026-10-25 (plans 3b).
// Apply later edits through copy review, not by hand.

package console

// capCopy holds the creation-cap refusals by copy-review id.
var capCopy = map[string]string{
	"browser.cap.running_things": "This account has %d apps, the most its plan allows. An extra instance of an app counts as another app. Delete one to make room, or move to a plan that allows more.",
	"browser.cap.restore":        "Restoring %s would take this account past the %d apps its plan allows. Delete one first, or move to a plan that allows more.",
	"browser.cap.free_account":   "You already own a free account, and each person can own one. Upgrade that account to create another, or ask an operator.",
	"browser.cap.custom_domain":  "Custom domains need a paid plan. On this plan the app keeps its platform address.",
	"cli.cap.running_things":     "this account has %d apps, the most its plan allows. an extra instance of an app counts as another app. delete one to make room, or move to a plan that allows more",
	"cli.cap.restore":            "restoring %s would take this account past the %d apps its plan allows. delete one first, or move to a plan that allows more",
	"cli.cap.sidecars":           "%s already has %d workers, the most its plan allows. remove one first, or move to a plan that allows more",
	"cli.cap.free_account":       "you already own a free account, and each person can own one. upgrade that account to create another, or ask an operator",
	"cli.cap.fleets":             "this account's plan does not include its own boxes (fleets). move to a plan that does to add one",
	"cli.cap.custom_domain":      "custom domains need a paid plan. on this plan the app keeps its platform address",
	"cli.cap.daemon":             "this release declares the daemon capability, which keeps an app running all the time. on shared boxes apps sleep when idle, so place the app on your own boxes (a fleet) to run it, or ship it without daemon",
	"cli.cap.always_on":          "on shared boxes apps sleep when idle, so sidecars cannot be set to stay awake. place the app on your own boxes (a fleet) to keep them running, or remove hibernate: false",
	"cli.cap.schedule":           "on shared boxes this plan runs schedules at most every %d minutes. choose a longer interval, place the app on your own boxes (a fleet), or move to a plan that allows more",
	"cli.cap.pdf_renders":        "this account has rendered %d PDFs this month, twice its monthly limit of %d. rendering starts again on the 1st of the UTC month, or move to a larger plan",
	// Media conversion: the media conversion copy deck
	// (docs/superpowers/notes/media-conversion-copy-deck.md), approved
	// 2026-11-17.
	"cli.cap.media_minutes": "this account has used %d media minutes this month, twice its monthly limit of %d. new conversions start again on the 1st of the UTC month. to convert sooner, buy a media pack or move to a larger plan",
	// Plans 6b: the member cap (Free's 3 people since #1033). Approved by
	// Paul, 2026-11-14 (#1057, copy review, no edits).
	"browser.cap.members":      "This plan has room for %d people. Move to a paid plan to add more.",
	"browser.cap.members_join": "This account is full on its plan. Ask an owner to move it to a paid plan.",
	"cli.cap.members":          "this plan has room for %d people. move to a paid plan to add more",
	"cli.cap.members_join":     "this account is full on its plan. ask an owner to move it to a paid plan",
	// DRAFT, pending Paul's copy review (branch console-plan-gates): the
	// custom-domain gate beside a switched-off control (plangate.go), the
	// link to the billing page from that gate and from a browser refusal,
	// and the CLI refusal's pointer to the same page (%s: its full URL).
	"browser.gate.custom_domain": "This account's plan does not include custom domains.",
	"browser.gate.unread":        "This account's plan can't be read right now, so custom domains can't be added. Try again later.",
	"browser.gate.upgrade":       "Upgrade plan",
	"cli.cap.upgrade":            "to upgrade, open %s",
	// Same review: a plan an operator assigned or sponsored (no upgrade
	// to buy), and the Settings form left on for platform addresses.
	"browser.gate.operator":      "Ask your operator to change this account's plan.",
	"cli.cap.operator":           "ask your operator to change this account's plan",
	"browser.gate.platform_only": "You can still attach a platform name ending in",
}

// planCheckFailedCopy is the approved answer when an account's plan could
// not be read (copy review 2026-10-22, cli.err.plan_check_failed).
const planCheckFailedCopy = "could not check this account's plan. Try again"

// planNoticeCopy holds the plan warning and grace notices (plans 4a),
// approved by delegation: a Luna pass on the house rules (Paul, 2026-10-25;
// docs/superpowers/specs/LUNA-COPY-RESULT-PLANS-4A.md).
var planNoticeCopy = map[string]string{
	"cli.pdf_refused":      "this account has used twice its PDF allowance this month. new PDFs are refused until the 1st of the UTC month, or until it moves to a larger plan",
	"cli.pdf_over":         "this account is over its PDF allowance: %s. at twice the allowance, new PDFs are refused until %s. move to a larger plan for more",
	"banner.pdf_over":      "This account is over its PDF allowance: %s. At twice the allowance, new PDFs are refused until %s. Move to a larger plan for more.",
	"cli.media_over":       "this account is over its media allowance: %s. at twice the allowance, new conversions are refused until %s. buy a media pack or move to a larger plan for more",  // the media conversion copy deck, approved 2026-11-17
	"banner.media_over":    "This account is over its media allowance: %s. At twice the allowance, new conversions are refused until %s. Buy a media pack or move to a larger plan for more.", // the media conversion copy deck, approved 2026-11-17
	"usage.running_things": "%d of %d apps",
	"usage.storage":        "%s of %s object storage",
	"usage.email":          "%d of %d emails today",
	"usage.pdf":            "%d of %d PDFs this month",
	"usage.media":          "%s of %s media minutes this month", // the media conversion copy deck, approved 2026-11-17
	"usage.bandwidth":      "%s of %s bandwidth this month",
	"usage.awake_hours":    "%d of %d awake hours this month",
	"banner.warn":          "This account has used %s. If it goes over, nothing changes during the grace period.",
	"banner.over":          "This account is over its plan: %s. Nothing changes until %s. To stay within the plan, buy a pack, move to a bigger plan, or clean up.",
	"cli.warn":             "this account has used %s",
	"cli.over":             "this account is over its plan: %s. nothing changes until %s. buy a pack, move to a bigger plan, or clean up",
	"email.subject":        "[carlos] Account %s: plan usage",
	"email.intro":          "Account %s is near or over its plan limits:",
	"email.warn":           "- %s.",
	"email.over":           "- %s, over the limit. Nothing changes until %s.",
	"email.media_over":     "- This account is over its media allowance: %s. At twice the allowance, new conversions are refused until %s. Buy a media pack or move to a larger plan for more.",                  // the media conversion copy deck, pending a Luna pass
	"email.media_refused":  "- This account has used twice its media allowance this month. New conversions are refused until the 1st of the UTC month, or until it buys a media pack or moves to a larger plan.", // the media conversion copy deck, pending a Luna pass
	"email.ways_out":       "To stay within the plan, buy a pack, move to a bigger plan, or clean up.\n\nAccount settings:\n%s",
	// Plans 4b: an after-grace stage in force. Approved by delegation (Luna,
	// docs/superpowers/specs/LUNA-COPY-RESULT-PLANS-4B.md).
	"banner.email_paused":   "Email is paused until midnight UTC: this account sent %s.",
	"banner.pdf_refused":    "This account has used twice its PDF allowance this month. New PDFs are refused until the 1st of the UTC month, or until it moves to a larger plan.",
	"banner.media_refused":  "This account has used twice its media allowance this month. New conversions are refused until the 1st of the UTC month, or until it buys a media pack or moves to a larger plan.", // the media conversion copy deck, approved 2026-11-17
	"cli.media_refused":     "this account has used twice its media allowance this month. new conversions are refused until the 1st of the UTC month, or until it buys a media pack or moves to a larger plan",  // the media conversion copy deck, approved 2026-11-17
	"cli.email_paused":      "email is paused until midnight utc: this account sent %s",
	"banner.storage_denied": "New uploads to this account's storage are refused: %s. Downloads and deletes still work.",
	"cli.storage_denied":    "new uploads to this account's storage are refused: %s. downloads and deletes still work",
	// Plans 4c: the monthly throttle. Approved by delegation (Luna,
	// docs/superpowers/specs/LUNA-COPY-RESULT-PLANS-4C.md).
	"banner.bandwidth_throttled": "This account's apps are served more slowly until the month ends or the plan grows: it has used %s.",
	"cli.bandwidth_throttled":    "this account's apps are served more slowly until the month ends or the plan grows: it has used %s",
	"banner.awake_throttled":     "This account's apps are served more slowly and put to sleep after 15 minutes awake until the month ends or the plan grows: %s. Open live connections (WebSockets) are closed.",
	"cli.awake_throttled":        "this account's apps are served more slowly and put to sleep after 15 minutes awake until the month ends or the plan grows: %s. open live connections are closed",
	// Plans 4d: what a lapse turned off and back on, for the audit log.
	// Approved by delegation (Luna,
	// docs/superpowers/specs/LUNA-COPY-RESULT-PLANS-4D1.md), as are the
	// plans 4d strings below and planKeepCopy.
	"audit.turned_off":            "plan: %s turned off because %s",
	"audit.turned_on":             "plan: %s turned back on",
	"audit.reason.running_things": "the plan covers %d apps",
	"audit.reason.sidecars":       "the plan covers %d workers per app",
	"audit.reason.custom_domains": "the plan does not include custom domains",
	// Plans 4d: a lapse in grace, and what it turned off.
	"usage.sidecars":       "%d above the per-app worker limit of %d",
	"usage.custom_domains": "%d custom domains, all of which this plan does not include",
	"banner.lapse_grace":   "This account's plan no longer covers %s. On %s, anything not covered is turned off. For apps, instances and workers, the newest go first unless you choose what stays. Custom domains are all turned off when the plan does not include them. Settings and data are kept, and covered things come back within a few minutes. Only owners can choose.",
	"cli.lapse_grace":      "this account's plan no longer covers %s. on %s, anything not covered is turned off. apps, instances and workers go newest first unless you choose what stays. custom domains are all turned off when the plan does not include them. settings and data are kept. covered things come back within a few minutes. only owners can choose",
	"email.lapse_grace":    "- %s. On %s, anything not covered is turned off. Apps, instances and workers go newest first unless you choose what stays. Custom domains are all turned off when the plan does not include them. Settings and data are kept.",
	"banner.lapse_off":     "Turned off because this account's plan no longer covers them: %s. Settings and data are kept. Covered things come back within a few minutes. Only owners can choose what stays.",
	"cli.lapse_off":        "turned off because this account's plan no longer covers them: %s. settings and data are kept. covered things come back within a few minutes. only owners can choose what stays",
	"email.lapse_off":      "- Turned off: %s. Settings and data are kept. Covered things come back within a few minutes.",
	"email.lapse_off_list": "Turned off: %s.\n\nChoose what stays for apps, instances and workers:\n%s",
	// Boxes nobody pays for (managed box billing, slice 3). The email is its
	// own message: account, box names, date, Billing page.
	"usage.unpaid_boxes":  "%d unpaid boxes",
	"banner.boxes_grace":  "This account no longer pays for its boxes. They keep running until %s. After that we can stop them at any time. Pay for them again on the Billing page, or move your apps before then.",
	"cli.boxes_grace":     "this account no longer pays for its boxes. they keep running until %s. after that we can stop them at any time. an owner can pay for them again on the billing page, or move your apps before then",
	"banner.boxes_due":    "This account no longer pays for its boxes and its 7 days are over, so we can stop them at any time. To keep them, pay for them again on the Billing page.",
	"cli.boxes_due":       "this account no longer pays for its boxes and its 7 days are over, so we can stop them at any time. to keep them, an owner can pay for them again on the billing page",
	"email.boxes.subject": "[carlos] Account %s: your boxes aren't paid for",
	"email.boxes_grace":   "Account %s no longer pays for its boxes: %s.\n\nThey keep running until %s. After that we can stop them at any time. If we do, what's saved to your fleet's storage is kept, and everything else on them is lost.\n\nTo keep them, pay for them again before then. If your plan has ended too, buy one that includes fleets first:\n%s\n\nIf you don't need them, move your apps off them and remove them with carlos fleets boxes remove.",
	"email.boxes_due":     "Account %s no longer pays for its boxes: %s.\n\nThe 7 days ended on %s, so we can stop them at any time. If we do, what's saved to your fleet's storage is kept, and everything else on them is lost.\n\nTo keep them, pay for them again now. If your plan has ended too, buy one that includes fleets first:\n%s\n\nIf you don't need them, move your apps off them and remove them with carlos fleets boxes remove.",
	"email.boxes_stay":    "Your boxes are paid for separately. They keep running and renew every month until you stop them on the Billing page.",
	// Platform accounts slice 1 (plan "Copy table"; approved, Luna pass +
	// Paul 2026-11-19): a customer account's notices go to its platform's
	// owners, who manage it with carlos platform, not in the customer's
	// settings. Its lapse_grace line is email.lapse_grace without the keep
	// page's promise ("unless you choose what stays"): they cannot open it.
	"email.platform.subject":        "[carlos] Customer account %s (%s): plan usage",
	"email.platform.intro":          "Customer account %s (%s), run by %s, is near or over its plan limits:",
	"email.platform.lapse_grace":    "- %s. On %s, anything not covered is turned off. Apps, instances and workers go newest first. Custom domains are all turned off when the plan does not include them. Settings and data are kept.",
	"email.platform.lapse_off_list": "Turned off: %s.",
	"email.platform.ways_out":       "To stay within the plan, move the account to a bigger plan or clean it up.\n\nSee its usage:\n  carlos platform customers show --platform %s --customer %s\n\nChange its plan:\n  carlos platform customers update --platform %s --customer %s --plan <plan>",
}

// planKeepCopy holds the keep page's words (plans 4d): where an owner of a
// lapsed account chooses which running things stay. Approved by delegation
// (Luna, docs/superpowers/specs/LUNA-COPY-RESULT-PLANS-4D1.md).
var planKeepCopy = map[string]string{
	"keep.title":    "Choose what stays",
	"keep.intro":    "This account's plan covers %d apps, with a per-app limit of %d workers. An app comes with its first instance, and each extra instance counts as another app. Choose what stays. Anything else is turned off. For apps, instances and workers, the newest go first. Custom domains are all turned off when the plan does not include them. Settings and data are kept either way.",
	"keep.save":     "Save",
	"keep.too_many": "You chose %d, but the plan covers %d. Choose fewer and save again.",
	"keep.stale":    "Something you chose is no longer there. Look at the list again and save.",
	"keep.saved":    "Saved. The change reaches your apps within a few minutes.",
	"keep.nothing":  "Nothing to choose. This account's plan covers everything it runs.",
	"keep.link":     "Choose what stays",
	"keep.failed":   "Could not read what this account runs. Try again in a moment.",
	"keep.on":       "On",
	"keep.off":      "Turned off",
}
