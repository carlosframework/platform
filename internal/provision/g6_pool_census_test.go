package provision

// g6PoolWriteCensusInventory is the G6 pool path's (born-HA apps for
// allowed accounts) review of the record-write census, layered on member
// backups 2b's inventory (main's newest at the merge of ff4df989). Self-review only; the independent
// #280 verdict is the controller's.
//
//   - Server.placeAppTarget (G6 Task 4, bcfb3c00): the record walk is
//     unchanged: it still lists RecordsPrefix and stamps each record's
//     region through SetRecordRegion, under the same account-then-app locks
//     and with the same refusals. The change adds placeHARefusal (a born-HA
//     app's row carries ha_pool: 409, its region is its pool's) and an
//     incarnation read, once early and again under the locks. Both only
//     read the console's SQLite row and write nothing. It also makes the
//     SQLite placement write conditional on that incarnation and an empty
//     ha_pool (SetAppPlacementIfContext in place of SetAppPlacementContext).
//     The unit refuses more and writes no new record key and no new bucket
//     object. record-writer, kinds as before.
//   - No other unit: at the branch tip (89802a44) the census rejects
//     placeAppTarget alone, so no record writer is new or changed beyond it.
func g6PoolWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), memberBackups2bWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "0f5d1ea6cce906064cce62f686141d5c107333b86619921af0331bf64441f424"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			entries = append(entries, r)
		}
	}
	return entries
}
