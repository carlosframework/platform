package provision

// s3Polling4Task7WriteCensusInventory is S3 polling part 4, Task 7's review
// of the record-write census (re-pinned in Task 9), layered on
// s3Polling4Task2WriteCensusInventory. One unit is re-pinned; its kinds and
// class are unchanged, only the digest moves, and it writes no record it
// did not write before:
//
//   - Server.migratePreLifetimeRecords walks with ListAllRecordsSelected and
//     migrationSelector (the pre-lifetime bodies) instead of
//     ListAllRecordsTolerantJudged, and calls the migrationPassWalked test
//     seam (nil in the console) with the walk's Coverage and candidates.
//     Its candidates, their order, the locked re-observation
//     (classifyLocked) and the migration's record writes are unchanged; its
//     one key site (RecordKey, ordering the candidates) is unchanged.
func s3Polling4Task7WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), s3Polling4Task2WriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/lifetimes_migrate.go", "Server.migratePreLifetimeRecords", "key-site", "key:RecordKey", "43717d8f42688b6c7d5a13799ed320e7d6419d0ad67b55e29a23863035965052"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("s3-polling-4 task 7 census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			panic("s3-polling-4 task 7 census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
