package main

// The approved copy of carlos inference's console verbs (inference plan 4
// Task 9), verbatim from docs/superpowers/notes/inference-console-copy.md:
// section A, the one section B line the CLI checks before any request
// (b.reasoning_needs_cap), and the task 9 rows of "Follow-up 2". The
// comment on each constant is its key there; approved_inference_copy_test.go
// pins every one. Placeholders fill as the note's "How the placeholders
// fill" says.
const (
	// usage.alias
	infUsageAlias = "usage: carlos inference alias set <name> -vendor <v> -model <m> -input-cap <n> -max-tokens <n> -max-tokens-cap <n> [-reasoning -efforts <list> -reasoning-in-cap]"
	// usage.price
	infUsagePrice = "usage: carlos inference price set -alias <a> (-currency <c> | -vendor) -input <n> -output <n> [-cached-input <n>]"
	// usage.authority
	infUsageAuthority = "usage: carlos inference authority recover [-confirm]"
	// usage.enable
	infUsageEnable = "usage: carlos inference enable -app <app> [-account <sqid|name>] [-json]"
	// usage.disable
	infUsageDisable = "usage: carlos inference disable -app <app> [-account <sqid|name>] [-json]"
	// usage.status
	infUsageStatus = "usage: carlos inference status [-app <app>] [-account <sqid|name>] [-json]"
	// usage.models
	infUsageModels = "usage: carlos inference models [-account <sqid|name>] [-json]"
	// usage.credit
	infUsageCredit = "usage: carlos inference credit -account <sqid> -amount <n> [-currency <c>] [-note <text>] [-no-wait]"
	// flag.app
	infFlagApp = "the app's name"
	// flag.json
	infFlagJson = "print the console's answer as JSON"
	// flag.credit_account
	infFlagCreditAccount = "the account to credit, by its id"
	// flag.amount
	infFlagAmount = "amount in the account's currency, at most six decimal places; negative to correct an earlier credit"
	// flag.currency
	infFlagCurrency = "usd, eur or gbp; only for an account's first credit (default: its billing currency)"
	// flag.note
	infFlagNote = "a note kept with the credit, at most 200 bytes"
	// flag.no_wait
	infFlagNoWait = "do not wait for the gateway to apply the credit"
	// flag.vendor
	infFlagVendor = "the vendor that serves this alias, as named in the gateway's vendor key file"
	// flag.model
	infFlagModel = "the vendor's model id"
	// flag.input_cap
	infFlagInputCap = "the largest prompt a request may send, in tokens"
	// flag.max_tokens
	infFlagMaxTokens = "output tokens a request gets when it does not ask for a number"
	// flag.max_tokens_cap
	infFlagMaxTokensCap = "the most output tokens a request may ask for"
	// flag.reasoning
	infFlagReasoning = "the model reasons; needs -efforts and -reasoning-in-cap"
	// flag.efforts
	infFlagEfforts = "reasoning efforts a request may ask for: low, medium, high, comma-separated"
	// flag.reasoning_in_cap
	infFlagReasoningInCap = "confirm that the vendor counts reasoning tokens inside max_completion_tokens"
	// flag.price_alias
	infFlagPriceAlias = "the alias to price"
	// flag.price_currency
	infFlagPriceCurrency = "the currency this price sells in: usd, eur or gbp"
	// flag.price_vendor
	infFlagPriceVendor = "set what the vendor charges you, in usd, instead of a selling price"
	// flag.input
	infFlagInput = "price per million input tokens"
	// flag.cached_input
	infFlagCachedInput = "price per million cached input tokens (default: the input price)"
	// flag.output
	infFlagOutput = "price per million output tokens"
	// flag.confirm
	infFlagConfirm = "carry out the recovery; without it, only the plan is shown"
	// enable.done
	infEnableDone = "inference enabled for %s"
	// enable.already
	infEnableAlready = "inference is already enabled for %s; nothing changed"
	// label.identity
	infLabelIdentity = "identity"
	// label.delivered
	infLabelDelivered = "delivered"
	// enable.delivered_value
	infEnableDeliveredValue = "CARLOS_INFERENCE, in the app's config"
	// enable.next
	infEnableNext = "each route picks up the key when the platform restarts it with the new config; a hibernating route waits until it wakes. to follow it, run:"
	// enable.next_cmd
	infEnableNextCmd = "carlos inference status -app %s"
	// disable.done
	infDisableDone = "inference disabled for %s"
	// disable.already
	infDisableAlready = "inference is already disabled for %s; nothing changed"
	// disable.unset
	infDisableUnset = "CARLOS_INFERENCE is removed from the app's config"
	// status.head_enabled
	infStatusHeadEnabled = "inference for %s: enabled"
	// status.head_disabled
	infStatusHeadDisabled = "inference for %s: disabled"
	// status.head_not_enabled
	infStatusHeadNotEnabled = "inference for %s: not enabled"
	// status.enable_hint
	infStatusEnableHint = "to turn it on, run carlos inference enable -app %s"
	// status.turning_on
	infStatusTurningOn = "still turning on: the console finishes this within a few minutes"
	// status.turning_off
	infStatusTurningOff = "still turning off: the console finishes this within a few minutes"
	// status.cleanup_failing
	infStatusCleanupFailing = "updating the app's config failed at %s: %s; the console retries every 5 minutes"
	// label.enabled_at
	infLabelEnabledAt = "enabled at"
	// label.routes
	infLabelRoutes = "routes"
	// route.adopted
	infRouteAdopted = "adopted"
	// route.hibernating
	infRouteHibernating = "hibernating: picks up the key when it wakes"
	// route.restart_failed
	infRouteRestartFailed = "restart failed: %s"
	// route.pending
	infRoutePending = "pending: not running with this key yet"
	// route.agent_too_old
	infRouteAgentTooOld = "cannot report: its box runs an older agent"
	// route.no_delivery
	infRouteNoDelivery = "no delivery: this route cannot receive config files, so it cannot use the key"
	// status.no_routes
	infStatusNoRoutes = "no routes yet; the key waits in the app's config for the first one"
	// label.gateway
	infLabelGateway = "gateway"
	// label.gateway_box
	infLabelGatewayBox = "gateway box"
	// box.same
	infBoxSame = "%s, as expected"
	// box.other
	infBoxOther = "%s, but the console expects %s; the gateway serves nothing until they match"
	// box.unseen
	infBoxUnseen = "%s expected; no heartbeat from it yet"
	// box.unset
	infBoxUnset = "not set (CONSOLE_INFERENCE_BOX); heartbeats seen from %s"
	// box.unset_none
	infBoxUnsetNone = "not set (CONSOLE_INFERENCE_BOX); no heartbeat seen"
	// label.published
	infLabelPublished = "published"
	// published.value
	infPublishedValue = "revision %d at %s"
	// published.never
	infPublishedNever = "nothing yet"
	// status.publish_owed
	infStatusPublishOwed = "not yet published; the console retries every minute"
	// status.behind_since
	infStatusBehindSince = "behind since %s"
	// label.last_recover
	infLabelLastRecover = "last recover"
	// label.last_restore
	infLabelLastRestore = "last detected restore"
	// value.never
	infValueNever = "never"
	// value.none_detected
	infValueNoneDetected = "none"
	// acct.head
	infAcctHead = "inference for account %s"
	// label.currency
	infLabelCurrency = "currency"
	// acct.currency_unset
	infAcctCurrencyUnset = "not set yet; the first credit sets it"
	// label.balance
	infLabelBalance = "balance"
	// acct.balance_unknown
	infAcctBalanceUnknown = "unknown: the gateway has not written a heartbeat yet"
	// acct.stale
	infAcctStale = "the gateway's last heartbeat is over 15 minutes old, so these figures may be out of date"
	// label.open_grants
	infLabelOpenGrants = "open grants"
	// label.heartbeat
	infLabelHeartbeat = "heartbeat"
	// acct.heartbeat_value
	infAcctHeartbeatValue = "written %s ago by %s"
	// label.unapplied
	infLabelUnapplied = "not yet applied"
	// acct.unapplied_none
	infAcctUnappliedNone = "none"
	// acct.unknown
	infAcctUnknown = "%d credits are older than 90 days; the gateway no longer reports them, so whether they were applied is unknown"
	// label.apps
	infLabelApps = "apps"
	// app.adopted
	infAppAdopted = "enabled, %d of %d routes adopted"
	// app.no_routes
	infAppNoRoutes = "enabled, no routes yet"
	// app.disabled
	infAppDisabled = "disabled"
	// app.changing
	infAppChanging = "changing; see carlos inference status -app for details"
	// app.drifted
	infAppDrifted = "enabled, bundle drifted"
	// models.head
	infModelsHead = "models priced in %s, per million tokens"
	// models.billing_standin
	infModelsBillingStandin = "the account has no inference currency yet; these are priced in its billing currency, %s, which its first credit uses by default"
	// models.col_model
	infModelsColModel = "model"
	// models.col_input
	infModelsColInput = "input"
	// models.col_cached
	infModelsColCached = "cached"
	// models.col_output
	infModelsColOutput = "output"
	// models.col_max
	infModelsColMax = "max tokens"
	// models.col_efforts
	infModelsColEfforts = "reasoning"
	// models.max_value
	infModelsMaxValue = "%d (cap %d)"
	// models.no_reasoning
	infModelsNoReasoning = "none"
	// models.none_priced
	infModelsNonePriced = "no models are priced in %s yet"
	// credit.saved
	infCreditSaved = "saved credit %s: %s to account %s"
	// credit.waiting
	infCreditWaiting = "waiting up to 2 min for the gateway to apply it"
	// credit.applied
	infCreditApplied = "applied: the balance is now %s"
	// credit.refused
	infCreditRefused = "refused by the gateway: its currency is not the account's, so it is never applied"
	// credit.pending
	infCreditPending = "pending: the gateway has not applied it yet; check again with carlos inference credit wait %s"
	// alias.saved
	infAliasSaved = "alias %s saved"
	// label.vendor
	infLabelVendor = "vendor"
	// label.model
	infLabelModel = "model"
	// label.input_cap
	infLabelInputCap = "input cap"
	// alias.input_cap_value
	infAliasInputCapValue = "%d tokens"
	// label.max_tokens
	infLabelMaxTokens = "max tokens"
	// alias.max_tokens_value
	infAliasMaxTokensValue = "%d by default, up to %d"
	// label.reasoning
	infLabelReasoning = "reasoning"
	// alias.reasoning_value
	infAliasReasoningValue = "%s; counted inside max tokens"
	// alias.reasoning_none
	infAliasReasoningNone = "none"
	// price.saved
	infPriceSaved = "price for %s in %s saved"
	// price.vendor_saved
	infPriceVendorSaved = "vendor cost for %s saved, in usd"
	// label.input
	infLabelInput = "input"
	// label.cached_input
	infLabelCachedInput = "cached input"
	// label.output
	infLabelOutput = "output"
	// price.per_million
	infPricePerMillion = "%s per million tokens"
	// label.price_version
	infLabelPriceVersion = "price version"
	// pub.done
	infPubDone = "published: revision %d"
	// recover.plan_head
	infRecoverPlanHead = "recover plan: nothing has changed yet"
	// label.bucket_rev
	infLabelBucketRev = "bucket revision"
	// label.console_rev
	infLabelConsoleRev = "console revision"
	// label.publishes_as
	infLabelPublishesAs = "publishes as"
	// label.signed_object
	infLabelSignedObject = "signed list"
	// recover.obj_verified
	infRecoverObjVerified = "verified"
	// recover.obj_none
	infRecoverObjNone = "none in the bucket"
	// recover.obj_bad
	infRecoverObjBad = "does not verify, so it is treated as none and overwritten: %s"
	// recover.retire_head
	infRecoverRetireHead = "app keys it retires (%d); each owner must enable the app again:"
	// recover.import_head
	infRecoverImportHead = "credits it imports from the signed list (%d):"
	// recover.import_row
	infRecoverImportRow = "%d credits, %s in total"
	// recover.accounts_head
	infRecoverAccountsHead = "account currencies it imports (%d):"
	// recover.aliases_head
	infRecoverAliasesHead = "aliases it signs as they stand (%d):"
	// recover.prices_head
	infRecoverPricesHead = "prices it signs as they stand (version %s):"
	// recover.none
	infRecoverNone = "none"
	// recover.run
	infRecoverRun = "to recover, run:"
	// recover.confirm_cmd
	infRecoverConfirmCmd = "carlos inference authority recover -confirm"
	// recover.done
	infRecoverDone = "recovered: published revision %d"
	// recover.done_retired
	infRecoverDoneRetired = "%d app keys retired; tell each owner to run carlos inference enable -app <app>"
	// recover.done_imported
	infRecoverDoneImported = "%d credits imported"
	// recover.publish_failed
	infRecoverPublishFailed = "recovered, but publishing failed: %s; the console retries every minute"
	// cli.needs_console
	infCliNeedsConsole = "carlos inference %s needs a console; unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR, then set CARLOS_CONSOLE or run carlos auth login"
	// cli.needs_flag
	infCliNeedsFlag = "carlos inference %s needs %s"
	// cli.alias_needs_name
	infCliAliasNeedsName = "alias set needs the alias name first: carlos inference alias set <name> -vendor <v> ..."
	// cli.price_one_of
	infCliPriceOneOf = "price set needs -currency or -vendor, not both"
	// b.reasoning_needs_cap
	infBReasoningNeedsCap = "-reasoning needs -reasoning-in-cap: confirm that the vendor counts reasoning tokens inside max_completion_tokens"
	// usage.credit_wait
	infUsageCreditWait = "usage: carlos inference credit wait <id>"
	// label.refused
	infLabelRefused = "refused, never applied"
	// acct.balance_not_listed
	infAcctBalanceNotListed = "unknown: the gateway has not read this account's first credit or currency yet"
	// label.bucket_read (Task 13, awaiting a Luna pass)
	infLabelBucketRead = "last bucket read"
	// acct.bucket_read_value (Task 13, awaiting a Luna pass)
	infAcctBucketReadValue = "%s ago"
	// status.turning_off_rerun (Task 13, awaiting a Luna pass)
	infStatusTurningOffRerun = "still turning off: the console publishes nothing here, so run carlos inference disable -app %s again to finish"
	// status.cleanup_failed (Task 13, awaiting a Luna pass)
	infStatusCleanupFailed = "updating the app's config failed at %s: %s"
	// acct.lease_lapsed (Task 13, awaiting a Luna pass)
	infAcctLeaseLapsed = "the gateway's lease is no longer valid: it is serving no requests; ask an operator to check bucket access and console publishing"
)
