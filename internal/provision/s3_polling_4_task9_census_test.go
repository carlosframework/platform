package provision

// s3Polling4Task9WriteCensusInventory is the whole-branch review's re-pin of
// the record-write census (S3 polling part 4, Task 9 fixes, P2-1), layered
// on s3Polling4Task7WriteCensusInventory. One unit is re-pinned; its kinds
// and class are unchanged, only the digest moves, and it writes nothing:
//
//   - readAllRecordsJudged with a nil Selector reads and judges a chunk at a
//     time through j.Observe again (the walk before part 4), so a strict
//     walk stops at its first failing chunk; only a non-nil Selector
//     prefetches every body before selectForWalk. The judged chunks' tally
//     is one closure shared by both paths. It still parses every key with
//     ParseRecordKey.
func s3Polling4Task9WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), s3Polling4Task7WriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/provision/lifetime_judge.go", "readAllRecordsJudged", "key-site", "key:ParseRecordKey,lit:instances", "80618be3a553688b0eb5669efcac1395dc567786cfca482db71e71c3d20c27a7"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("s3-polling-4 task 9 census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			panic("s3-polling-4 task 9 census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
