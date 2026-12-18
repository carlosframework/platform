package provision

// regionalStoreGrantWriteCensusInventory is the record-write census for
// branch one-platform-p14-regional-store (regional object stores, one
// platform plan U5), layered on hostRetireFenceWriteCensusInventory (the
// inventory TestPlan9B8RecordWriteCensus used before this branch). No record
// write is added, and no write's key or body shape changes.
//
// Re-pinned (class and kinds unchanged):
//   - Server.runFrom (internal/console/apiinstanceseed.go): passes the
//     deployment to seedStoreTakenRefusal, so a seed refused under the store
//     lock for an environment whose store is declared in another region
//     (round 4, P1-1) aborts with the sentence naming that region. The
//     abort is the same SetRecordSeed (SeedAbortBecause) write; only its
//     reason's words differ. record-writer, as before.
func regionalStoreGrantWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), hostRetireFenceWriteCensusInventory()...)
	repins := map[[2]string]string{
		{"internal/console/apiinstanceseed.go", "Server.runFrom"}: "09ba522386ff4de7957ac937fffa0822565acde3752868490545a77d2b662740",
	}
	for i, e := range entries {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			entries[i].Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
	}
	if len(repins) != 0 {
		panic("regional-store-grant re-pins an unlisted unit")
	}
	return entries
}
