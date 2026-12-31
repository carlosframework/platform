package provision

// accountsMigrateOffWriteCensusInventory is the record-write census with
// `carlos accounts migrate`'s code gone, layered on
// reservedEndingsWriteCensusInventory. Seven units leave with it, two of them
// writers, and nothing takes their place: accounts.go's putOverwrite,
// accounts_record_sequence.go's putMigrationObject and
// validateMigrationRecords, accounts_hostsused.go's beforeRecord,
// refuseDataRecords and migrationRecordHost, and accounts_signin.go's
// refuseSigninRecords. Two units are re-pinned for a comment that named the
// command, with no code changed: runRoute (cli.go), key-site as before, and
// Signer.claimRawPromote (internal/release/release.go), nonrecord as before.
func accountsMigrateOffWriteCensusInventory() []censusEntry {
	removed := map[[2]string]bool{
		{"accounts.go", "putOverwrite"}:                             true,
		{"accounts_hostsused.go", "beforeRecord"}:                   true,
		{"accounts_hostsused.go", "migrationRecordHost"}:            true,
		{"accounts_hostsused.go", "refuseDataRecords"}:              true,
		{"accounts_record_sequence.go", "putMigrationObject"}:       true,
		{"accounts_record_sequence.go", "validateMigrationRecords"}: true,
		{"accounts_signin.go", "refuseSigninRecords"}:               true,
	}
	repins := map[[2]string]string{
		{"cli.go", "runRoute"}: "901f98b9e272e445f9733f369e692471e6f9381dba539f0161d2bd4ab4830ca4",
		{"internal/release/release.go", "Signer.claimRawPromote"}: "3de15614c9618e2e2d7ac9679f967636014af9724f5828ec807126de1aa5f3bd",
	}
	var entries []censusEntry
	for _, e := range reservedEndingsWriteCensusInventory() {
		if removed[[2]string{e.File, e.Unit}] {
			delete(removed, [2]string{e.File, e.Unit})
			continue
		}
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			e.Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("accounts-migrate-off re-pins an unlisted unit")
	}
	if len(removed) != 0 {
		panic("accounts-migrate-off removal of an unlisted unit")
	}
	return entries
}
