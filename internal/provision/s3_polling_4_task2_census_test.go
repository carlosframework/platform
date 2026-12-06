package provision

// s3Polling4Task2WriteCensusInventory is S3 polling part 4, Task 2's review
// of the record-write census, layered on s3Polling4Task1WriteCensusInventory.
// Two units are re-pinned; kinds and class are unchanged, only the digests
// move, and neither writes a record it did not write before:
//
//   - scanInstanceRecords takes a Selector: with one it reads every listed
//     body first, decodes each at its key (decodeRecordAt), lets the
//     selector choose the keys to judge and observes only those; with none
//     it reads and judges a chunk at a time as before. It still parses
//     every key with ParseRecordKey and names a duplicate's keys with
//     RecordKey in its log line.
//   - Reconcile's scan setup moved to instanceScan (the code-health
//     allowance; it writes no record and names no key): it passes each
//     scan the pass's selector (passSelector, nil unless JudgeSelected),
//     records the scan's Coverage in the report and takes the departure
//     family's completeness through Coverage.Certifies. Reconcile keeps a
//     row whose host the filtered scan skipped. Its one key site
//     (RecordKey, the claim record and the row's own key) is unchanged.
func s3Polling4Task2WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), s3Polling4Task1WriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:RecordKey", "64c8a620cc85a4c3c5d201a9de2c6b1fa0343f69cdc2027cc2fc2b337d25bcc4"},
		{"internal/provision/reconcile.go", "scanInstanceRecords", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "6a9520a3a8a6250693c4cc4cea8b29820c744156ff0813b0f5d86264d10de9cf"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("s3-polling-4 task 2 census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			panic("s3-polling-4 task 2 census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
