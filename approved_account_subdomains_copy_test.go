package main

import (
	"os"
	"testing"
)

// accountSubdomainsCopyRecordPath is the account subdomains copy record: the
// CLI strings (accounts_subdomain_copy.go), the console's refusals
// (internal/console/subdomain_copy.go) and the settings page's row.
const accountSubdomainsCopyRecordPath = "docs/superpowers/plans/2026-11-11-account-subdomains-copy.json"

// accountSubdomainsCopyIDs is the record's inventory, pinned as a literal: a
// record that loses an entry fails here even though every entry left in it
// is applied.
var accountSubdomainsCopyIDs = []string{
	"cli.subdomain.short",
	"cli.subdomain.set.short",
	"cli.subdomain.remove.short",
	"cli.subdomain.show.short",
	"cli.subdomain.inventory.short",
	"cli.subdomain.flag.account",
	"cli.subdomain.set.done",
	"cli.subdomain.set.serving",
	"cli.subdomain.set.issuing",
	"cli.subdomain.remove.done",
	"cli.subdomain.show.none",
	"cli.subdomain.show.name",
	"cli.subdomain.show.foreign",
	"cli.subdomain.inventory.heading",
	"cli.subdomain.inventory.empty",
	"cli.subdomain.needs_console",
	"cli.subdomain.not_found",
	"refuse.shape",
	"refuse.sqid_shaped",
	"refuse.reserved",
	"refuse.held",
	"refuse.infrastructure",
	"refuse.occupied",
	"refuse.has_one",
	"refuse.unreadable",
	"refuse.rolled_back",
	"refuse.rollback_failed",
	"refuse.remove_blocked",
	"refuse.retired_cooldown",
	"refuse.not_operator",
	"refuse.host_claims",
	"refuse.create.unassigned",
	"refuse.create.other_account",
	"refuse.create.unreadable",
	"refuse.create.unassignable",
	"console.settings.subdomain.label",
	"console.settings.subdomain.none",
	"console.app.sqid_url.label",
}

// Every approved account subdomains string is present, byte for byte, in the
// file the record names.
func TestApprovedAccountSubdomainsCopy(t *testing.T) {
	raw, err := os.ReadFile(accountSubdomainsCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	checkApprovedCopy(t, raw, ".", accountSubdomainsCopyIDs, nil)
}
