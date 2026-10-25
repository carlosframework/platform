package provision

// claimsCleanupR2WriteCensusInventory is the record-write inventory for
// claims cleanup R2 (amadan #404), which deletes the claim activation
// tooling. Removals only: each unit's file is gone from the tree, so none
// of these writes exists any more, and nothing is added or re-pinned.
// Layered on claimsCleanupR1WriteCensusInventory (main at cb23eb51).
func claimsCleanupR2WriteCensusInventory() []censusEntry {
	removed := []struct{ file, unit string }{
		{"internal/claimactivation/backfill.go", "Runner.backfillCollect"},
		{"internal/claimactivation/runner.go", "checkedStore.Put"},
		{"internal/host/activation_artifacts_linux.go", "putAttempts.Put"},
		{"internal/host/activation_console_report_linux.go", "publishActivationConsoleReport"},
	}
	entries := append([]censusEntry(nil), claimsCleanupR1WriteCensusInventory()...)
	for _, r := range removed {
		found := false
		for i, entry := range entries {
			if entry.File == r.file && entry.Unit == r.unit {
				entries = append(entries[:i], entries[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			panic("claims cleanup R2 removal of an unlisted unit " + r.file + ":" + r.unit)
		}
	}
	return entries
}
