package main

// Copy for platform accounts on the command line (docs/superpowers/plans/
// 2026-11-19-platform-accounts-1-platform-layer.md, "Copy table", the CLI
// rows). Approved: Luna pass + Paul 2026-11-19, pinned by
// approved_platform_accounts_copy_test.go. Each constant is cliPlatformCopy
// plus the table's id, and its text is the table's, byte for byte.
//
// The console's refusals are not here: its JSON errors already carry their
// sentences (internal/console/platform_copy.go), and the CLI prints them as
// they come.

const (
	// PlatformHostUnreadable is the deploy's error for a platform-host
	// answer it cannot decode (deploy_platformhost.go).
	cliPlatformCopyPlatformHostUnreadable = "platform host: unreadable response: %w"

	cliPlatformCopyNeedsConsole = "carlos %s works through a console, and this shell is in direct bucket mode\n(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set).\nunset the store env, then run carlos auth login --console <url> or set CARLOS_SERVICE_TOKEN"

	// Usage is the line `carlos accounts` prints for platform (a row this
	// task adds).
	cliPlatformCopyUsage = "show or change an account’s platform grant (deployment operators)"

	cliPlatformCopyFlagAccount      = "platform account sqid to show or change"
	cliPlatformCopyFlagGrant        = "make the account a platform account, or change its grant"
	cliPlatformCopyFlagRevoke       = "turn the account’s platform access off"
	cliPlatformCopyFlagMaxCustomers = "how many customer accounts it may have"
	cliPlatformCopyFlagPlans        = "plans its customer accounts may be on, comma-separated"
	cliPlatformCopyFlagDefaultPlan  = "the plan new customer accounts start on"
	cliPlatformCopyFlagReason       = "why. it is kept with the change"

	cliPlatformCopyGrantAndRevoke  = "--grant and --revoke can’t be used together"
	cliPlatformCopyGrantFlagsAlone = "--max-customers, --plans and --default-plan go with --grant"
	// ReasonRequired is the console's grant.reason, said before anything is
	// sent (a row this task adds).
	cliPlatformCopyReasonRequired = "--reason is required"
	// ReasonAlone refuses --reason with neither --grant nor --revoke (a
	// row this task adds).
	cliPlatformCopyReasonAlone = "--reason goes with --grant or --revoke"

	cliPlatformCopyIsPlatform  = "%s is a platform account"
	cliPlatformCopyNotPlatform = "%s isn’t a platform account"

	cliPlatformCopyLabelStatus      = "status"
	cliPlatformCopyValueOn          = "on"
	cliPlatformCopyValueOff         = "off"
	cliPlatformCopyLabelCustomers   = "customers"
	cliPlatformCopyValueCustomers   = "%d of %d"
	cliPlatformCopyLabelPlans       = "customer plans"
	cliPlatformCopyLabelDefault     = "default plan"
	cliPlatformCopyLabelGrantedBy   = "granted by"
	cliPlatformCopyLabelTurnedOffBy = "turned off by"
	cliPlatformCopyValueByOn        = "%s on %s"
	cliPlatformCopyLabelReason      = "reason"

	cliPlatformCopyGranted = "%s is now a platform account"
	cliPlatformCopyRevoked = "turned off platform access for %s. credentials that stopped working: %d"

	// `carlos platform customers` and `carlos platform credentials` (Task
	// 11).
	// HelpLine is `platform`'s line in `carlos help` (a row Task 11 adds).
	cliPlatformCopyHelpLine = "customer accounts a platform runs: customers | credentials"

	cliPlatformCopyFlagPlatform = "your platform account’s sqid"
	cliPlatformCopyFlagCustomer = "the customer account’s sqid"
	cliPlatformCopyFlagRef      = "your own id for the customer, instead of --customer"
	cliPlatformCopyFlagName     = "the customer account’s name"
	cliPlatformCopyFlagPlan     = "plan to put the account on"
	cliPlatformCopyFlagRole     = "publish (the whole account) or deploy (one app)"
	cliPlatformCopyFlagApp      = "the app a deploy credential is for"
	cliPlatformCopyFlagRungs    = "the rungs a deploy credential may move, comma-separated"
	cliPlatformCopyFlagTTL      = "how long the credential works, 1m to 24h"
	cliPlatformCopyFlagJSON     = "print JSON for scripts"
	// FlagCreateRef is --ref on create, where it also makes a retry safe:
	// create is idempotent only on the ref (a row Task 11 adds).
	cliPlatformCopyFlagCreateRef = "your own id for the customer. pass it so a retried create returns the same account"
	// CreateRetry closes `carlos platform`'s usage (a row Task 11 adds).
	cliPlatformCopyCreateRetry = "a create retried without --ref can make a second account.\npass --ref so a retried create returns the same account"
	// SqidRequired and SqidInvalid refuse --platform or --customer before
	// anything is sent; %s is the flag (rows Task 11 adds, worded as
	// --account's existing refusals).
	cliPlatformCopySqidRequired = "%s requires an account sqid"
	cliPlatformCopySqidInvalid  = "%s %q is not an account sqid"

	cliPlatformCopyOneHandle = "pass --customer or --ref, not both"
	cliPlatformCopyNoHandle  = "pass --customer or --ref"
	cliPlatformCopyNoRef     = "no customer account has the reference %s"

	cliPlatformCopyListHeading = "%d of %d customer accounts"
	cliPlatformCopyListOver    = ", %d over a limit"
	cliPlatformCopyListNear    = ", %d near a limit"
	cliPlatformCopyListEmpty   = "no customer accounts yet. create one with carlos platform customers create"
	cliPlatformCopyColAccount  = "ACCOUNT"
	cliPlatformCopyColName     = "NAME"
	cliPlatformCopyColRef      = "REF"
	cliPlatformCopyColPlan     = "PLAN"
	cliPlatformCopyColOwned    = "CLAIMED"
	cliPlatformCopyColUsage    = "USAGE"
	cliPlatformCopyYes         = "yes"
	cliPlatformCopyNo          = "no"
	cliPlatformCopyUsageOK     = "ok"
	cliPlatformCopyUsageNear   = "near: %s"
	cliPlatformCopyUsageOver   = "over: %s"

	cliPlatformCopyShowHeading    = "%s (%s)"
	cliPlatformCopyShowOK         = "%s (%s) is within its limits"
	cliPlatformCopyShowNear       = "%s (%s) is near a limit"
	cliPlatformCopyShowOver       = "%s (%s) is over a limit"
	cliPlatformCopyLabelRef       = "ref"
	cliPlatformCopyLabelPlan      = "plan"
	cliPlatformCopyLabelOwned     = "claimed"
	cliPlatformCopyLabelCreated   = "created"
	cliPlatformCopyUsageHeading   = "usage"
	cliPlatformCopyUsageRow       = "%s of %s"
	cliPlatformCopyUsageNearLimit = "near the limit"
	cliPlatformCopyUsageOverLimit = "over, grace until %s"
	cliPlatformCopyCapPDF         = "PDFs a month"

	cliPlatformCopyCreated       = "created %s (%s) on the %s plan"
	cliPlatformCopyCreatedNoPlan = "created %s (%s)"
	cliPlatformCopyExists        = "%s (%s) already exists for reference %s"
	cliPlatformCopyRenamed       = "%s (%s) is now called %s"
	cliPlatformCopyReplanned     = "%s (%s) is now on the %s plan"

	// MintedPublish names the customer; MintedDeploy names the app in the
	// customer (Paul, 2026-11-19).
	cliPlatformCopyMintedPublish   = "minted a publish credential for %s (%s)"
	cliPlatformCopyMintedDeploy    = "minted a deploy credential for app %s in %s (%s)"
	cliPlatformCopyLabelValidUntil = "valid until"
	cliPlatformCopyMintedToken     = "token"
	cliPlatformCopyMintedUse       = "use it as CARLOS_SERVICE_TOKEN with --account %s"
)
