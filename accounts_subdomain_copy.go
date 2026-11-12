package main

// Approved copy for `carlos accounts subdomain` (docs/superpowers/plans/
// 2026-11-11-account-subdomains-copy.json, the cli.* entries, whose File is
// this file). Byte for byte the record's Text: change the record and this
// file together, never one alone. Each constant names its record ID.
//
// The refusals are not here: the console's answer already carries the
// approved sentence (internal/console/subdomain_copy.go), and the CLI prints
// it as it comes.

const (
	// cli.subdomain.short
	cliSubdomainCopyShort = "give an account a readable name in its app addresses"
	// cli.subdomain.set.short
	cliSubdomainCopySetShort = "give the account a subdomain"
	// cli.subdomain.remove.short
	cliSubdomainCopyRemoveShort = "take the account's subdomain away"
	// cli.subdomain.show.short
	cliSubdomainCopyShowShort = "show the account's subdomain"
	// cli.subdomain.inventory.short
	cliSubdomainCopyInventoryShort = "list unused labels under the apps domain"
	// cli.subdomain.flag.account
	cliSubdomainCopyFlagAccount = "account sqid to change or show"
	// cli.subdomain.set.done
	cliSubdomainCopySetDone = "account %s has the subdomain %s. its apps answer at <app>.%s, and at their old addresses too"
	// cli.subdomain.set.serving
	cliSubdomainCopySetServing = "checked: %s answers over https"
	// cli.subdomain.set.issuing
	cliSubdomainCopySetIssuing = "the certificate for *.%s is still being issued. addresses under it should work in a minute or two"
	// cli.subdomain.remove.done
	cliSubdomainCopyRemoveDone = "account %s no longer has a subdomain. its apps answer only at their %s addresses"
	// cli.subdomain.show.none
	cliSubdomainCopyShowNone = "account %s has no subdomain"
	// cli.subdomain.show.name
	cliSubdomainCopyShowName = "account %s has the subdomain %s"
	// cli.subdomain.show.foreign
	cliSubdomainCopyShowForeign = "these hosts under it belong to other accounts:"
	// cli.subdomain.inventory.heading
	cliSubdomainCopyInventoryHeading = "unused labels under %s. give one to an account to add hosts under it:"
	// cli.subdomain.inventory.empty
	cliSubdomainCopyInventoryEmpty = "every label under %s is an account sqid or an assigned subdomain"
	// cli.subdomain.needs_console
	// A raw literal, so the record's line breaks are in the file as they are.
	cliSubdomainCopyNeedsConsole = `carlos accounts subdomain works through a console, and this shell is in direct bucket mode
(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). subdomains are kept by the console.
unset the store env and run: carlos auth login --console <url>`
	// cli.subdomain.not_found
	cliSubdomainCopyNotFound = "no account %s. check the sqid with carlos accounts list"
)
