package console

// Copy for platform accounts (docs/superpowers/plans/2026-11-19-platform-
// accounts-1-platform-layer.md, "Copy table"). Approved: Luna pass + Paul
// 2026-11-19 (docs/superpowers/plans/LUNA-COPY-RESULT-PLATFORM-ACCOUNTS-1.md,
// with Paul's four changes), pinned by approved_platform_accounts_copy_test.go.
// Each key is the table's id; each text is the table's, byte for byte.
//
// The CLI prints the JSON errors as they come, so they are lowercase with no
// closing full stop, as the existing cli copy is. The audit.* rows are the
// account history's details.

var platformCopy = map[string]string{
	"grant.ops":          "the ops account can’t be a platform account",
	"grant.linked":       "a customer account can’t be a platform account",
	"grant.reason":       "--reason is required",
	"grant.max":          "--max-customers must be a whole number from 1 to 10000",
	"grant.plans":        "--plans must name plans in this console’s catalog, and --default-plan must be one of them",
	"grant.no_catalog":   "this console has no plan catalog, so a grant can’t name plans",
	"grant.not_platform": "this account isn’t a platform account",
	"grant.failed":       "could not save the grant. try again",

	"door.not_platform": "this account isn’t a platform account. an operator can make it one with carlos accounts platform",
	"door.revoked":      "this account’s platform access is turned off. ask the operator who granted it",
	"door.not_owner":    "only an owner of this account can manage its customer accounts",
	"door.rate":         "too many requests. wait a minute and try again",

	// The read doors' own failure rows, for a store error. Sentence case,
	// as Paul approved them (2026-11-19).
	"list.failed": "Couldn’t read the customer accounts. Try again in a moment.",
	"show.failed": "Couldn’t read that customer account. Try again in a moment.",

	"create.name":            "an account name appears in URLs and --account: 1-63 characters of a-z, 0-9 and hyphen, no leading or trailing hyphen",
	"create.ref":             "a customer reference is 1 to 64 letters, digits, dots, colons, hyphens or underscores",
	"create.plan":            "this platform can put customer accounts on these plans: %s",
	"create.no_catalog_plan": "this console has no plan catalog, so leave out the plan",
	"create.cap":             "this platform has %d customer accounts, the most its grant allows. ask the operator for more",
	"create.rate":            "too many customer accounts were created today. try again tomorrow, or ask the operator",
	"create.failed":          "could not create the customer account. try again",

	"update.empty":         "nothing to change. pass a new name, a new plan, or both",
	"update.operator_plan": "an operator set this account’s plan. ask them to change it",
	"update.failed":        "could not change the customer account. try again",

	"cred.role":   "a customer credential is publish for the whole account, or deploy for one app with its rungs",
	"cred.ttl":    "a customer credential lasts from 1 minute to 24 hours",
	"cred.failed": "could not mint the credential. try again",

	"host.not_static": "channel %s serves %s, which isn’t a static site, so it can’t be given a static host",

	"svc.platform_app": "a platform credential works for the whole platform account, so it takes no --app",
	"svc.not_platform": "only a platform account can hold a platform credential. an operator grants that with carlos accounts platform",

	"audit.grant":          "made this a platform account: up to %d customer accounts, plans %s, new ones on %s. reason: %s",
	"audit.grant_no_plans": "made this a platform account: up to %d customer accounts. reason: %s",
	"audit.revoke":         "turned off platform access. Credentials stopped: %d. Reason: %s",

	"audit.customer_create":     "created customer account %s (%s)",
	"audit.customer_created_by": "created by platform account %s",
	"audit.customer_rename":     "renamed customer account %s to %s",
	"audit.customer_plan":       "moved customer account %s to the %s plan",
	// A publish credential names the customer; a deploy credential names
	// the app in the customer, as the CLI's Minted lines do.
	"audit.credential_publish": "minted a publish credential for %s (%s), valid until %s",
	"audit.credential_deploy":  "minted a deploy credential for app %s in %s (%s), valid until %s",

	// Browser flashes on the account's Delete account (ownership.go),
	// sentence case as the rest of the browser copy is.
	"delete.platform_has_customers": "This account still has customer accounts linked to it, so it can’t be deleted.",
	"delete.linked":                 "This account is run by %s. Ask them to delete it.",
}
