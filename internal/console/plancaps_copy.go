// Code generated from the approved copy reviews of 2026-10-22 (plans 3a)
// and 2026-10-25 (plans 3b).
// Apply later edits through copy review, not by hand.

package console

// capCopy holds the creation-cap refusals by copy-review id.
var capCopy = map[string]string{
	"browser.cap.running_things": "This account is running %d apps and instances, the most its plan allows. Delete one to make room, or move to a plan that allows more.",
	"browser.cap.restore":        "Restoring %s would take this account past the %d apps and instances its plan allows. Delete one first, or move to a plan that allows more.",
	"browser.cap.free_account":   "You already own a free account, and each person can own one. Use that account, or ask an operator for another.",
	"browser.cap.custom_domain":  "Custom domains need a paid plan. On this plan the app keeps its platform address.",
	"cli.cap.running_things":     "this account is running %d apps and instances, the most its plan allows. delete one to make room, or move to a plan that allows more",
	"cli.cap.restore":            "restoring %s would take this account past the %d apps and instances its plan allows. delete one first, or move to a plan that allows more",
	"cli.cap.sidecars":           "%s already has %d workers, the most its plan allows. remove one first, or move to a plan that allows more",
	"cli.cap.free_account":       "you already own a free account, and each person can own one. use that account, or ask an operator for another",
	"cli.cap.fleets":             "this account's plan does not include its own boxes (fleets). move to a plan that does to add one",
	"cli.cap.custom_domain":      "custom domains need a paid plan. on this plan the app keeps its platform address",
	"cli.cap.daemon":             "this release declares the daemon capability, which keeps an app running all the time. on shared boxes apps sleep when idle, so place the app on your own boxes (a fleet) to run it, or ship it without daemon",
	"cli.cap.always_on":          "on shared boxes apps sleep when idle, so sidecars cannot be set to stay awake. place the app on your own boxes (a fleet) to keep them running, or remove hibernate: false",
	"cli.cap.schedule":           "on shared boxes this plan runs schedules at most every %d minutes. choose a longer interval, place the app on your own boxes (a fleet), or move to a plan that allows more",
}

// planCheckFailedCopy is the approved answer when an account's plan could
// not be read (copy review 2026-10-22, cli.err.plan_check_failed).
const planCheckFailedCopy = "could not check this account's plan. Try again"
