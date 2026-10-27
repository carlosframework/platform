package main

// `carlos billing` strings (billing_cli.go). Approved by delegation (Luna),
// 2026-10-25: docs/superpowers/specs/LUNA-COPY-RESULT-PLANS-6A.md. Apply
// later edits through a copy pass, not by hand.
const (
	cliBillingCopyUsage        = "usage: carlos billing problems [-all] | close -id N -note \"...\" | house -account A -on|-off -note \"...\""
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
