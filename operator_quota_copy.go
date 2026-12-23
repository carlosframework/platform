package main

// The operator's limit and lookup commands, from the copy review of
// 2026-12-23. Apply later edits through copy review, not by hand.
const (
	cliCapCopyWhat        = "set how many emails an app can send a day. its owners are emailed when the limit goes up"
	cliCapCopyTo          = "emails a day"
	cliCapCopyHost        = "set only this instance's own sender"
	cliCapCopyDone        = "%s can now send %d emails a day"
	cliNoticeCopyFlag     = "don't email the owners about it"
	cliNoticeCopySent     = "emailed %s"
	cliNoticeCopyFailed   = "couldn't email %s. the new limit is in place"
	cliNoticeCopyNobody   = "nobody was emailed: this account has no owner"
	cliFindCopyWhat       = "find someone's accounts and apps by their email address"
	cliFindCopyNobody     = "nobody has signed in as %s"
	cliFindCopyNoAccounts = "%s isn't a member of any account"
)
