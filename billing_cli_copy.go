package main

// `carlos billing` strings (billing_cli.go). Approved by delegation (Luna),
// 2026-10-25: docs/superpowers/specs/LUNA-COPY-RESULT-PLANS-6A.md. Apply
// later edits through a copy pass, not by hand.
const (
	// Billing dashboard plan 1 (BDC-1) replaced the plans 6a usage.
	cliBillingCopyUsage        = "usage: carlos billing problems [-all] | revenue | payments [-month YYYY-MM] [-kind K] | close -id N -note \"...\" | house -account A -on|-off -note \"...\""
	cliBillingCopyFlagAll      = "include closed problems"
	cliBillingCopyFlagID       = "problem number from carlos billing problems"
	cliBillingCopyFlagNote     = "what you did in stripe. this note is kept with the problem"
	cliBillingCopyNoteRequired = "say what you did in stripe with -note"
	cliBillingCopyIDRequired   = "say which problem to close with -id"
	cliBillingCopyNoProblems   = "no open billing problems"
	cliBillingCopyClosed       = "problem %d closed"
	// Plans 6b drafts (Task 14), for carlos billing house; the Luna pass
	// replaces them.
	cliBillingCopyHouseOn           = "account %s is now the house: its checkout is free"
	cliBillingCopyHouseOff          = "account %s pays like everyone else"
	cliBillingCopyHouseOnOff        = "say -on or -off, one of them"
	cliBillingCopyHouseAccount      = "say which account with -account"
	cliBillingCopyHouseNoteRequired = "say why this account is the house with -note"
	cliBillingCopyFlagAccount       = "account to mark or clear"
	cliBillingCopyFlagOn            = "make the account a house account"
	cliBillingCopyFlagOff           = "clear the house mark"
	cliBillingCopyFlagHouseNote     = "why. this note is kept in the console log"
	cliBillingCopyNeedsConsole      = "billing works through a console, but this shell is in direct bucket mode\n(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). billing is kept by the console.\nunset the store env and run: carlos auth login --console <url>"
)

// `carlos billing revenue` and `carlos billing payments` strings. Approved by
// Paul, 2026-11-09: docs/superpowers/plans/2026-11-09-billing-dashboard-1-copy.md
// (BDC-2 to BDC-29). Apply later edits through a copy pass, not by hand. A
// revenue line is its label, two spaces and its value, or the label, two
// spaces and cliBillingCopyNotAvailable with the reason's text.
const (
	cliBillingCopyFlagMonth = "only payments in this month (UTC), as YYYY-MM"
	cliBillingCopyFlagKind  = "only this kind: subscription, once-off, refund, fee or unmatched"

	cliBillingCopyLabelARR       = "arr"
	cliBillingCopyARR            = "%s a year before tax (%s)"
	cliBillingCopyRateDay        = ", estimated at ecb rates of %s"
	cliBillingCopyLabelMRR       = "mrr"
	cliBillingCopyMRR            = "%s a month before tax"
	cliBillingCopyLabelPaying    = "paying"
	cliBillingCopyPaying         = "%d of %d accounts"
	cliBillingCopyLabelAttention = "needs attention"
	cliBillingCopyAttention      = "%d paying accounts with a failing renewal or a cancellation"
	cliBillingCopyNotAvailable   = "not available yet: %s"
	cliBillingCopyLabelGroups    = "groups"
	cliBillingCopyGroups         = "%d paying, %d free, %d sponsored, %d house, %d ours"
	cliBillingCopyTestMode       = "test mode: these come from stripe test payments, not real money"

	// The reasons, for the door's why codes facts, payments, rates and
	// amounts.
	cliBillingCopyWhyFacts    = "the hourly read of subscriptions from stripe is more than two hours old"
	cliBillingCopyWhyPayments = "the payment record has not caught up with stripe in the last two hours"
	cliBillingCopyWhyRates    = "there is no current ecb rate for one of the currencies"
	cliBillingCopyWhyAmounts  = "a paying account's yearly amount is not known yet"

	cliBillingCopyPaymentsHeader   = "when (utc)  account  kind  reason  charged  tax  settled  fee  detail"
	cliBillingCopyNoPayments       = "no payments to show"
	cliBillingCopyUnmatched        = "unmatched"
	cliBillingCopyKindSubscription = "subscription"
	cliBillingCopyKindOnceOff      = "once-off"
	cliBillingCopyKindRefund       = "refund"
	cliBillingCopyKindFee          = "fee"
	cliBillingCopyMonthFormat      = "give -month as YYYY-MM, for example 2026-11"
	cliBillingCopyKindFormat       = "give -kind as subscription, once-off, refund, fee or unmatched"
)
