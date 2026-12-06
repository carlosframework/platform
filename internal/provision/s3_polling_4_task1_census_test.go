package provision

// s3Polling4Task1WriteCensusInventory is S3 polling part 4, Task 1's review
// of the record-write census (spec 2026-11-27-s3-polling-4-design, plan
// 2026-11-27-s3-polling-4), layered on instanceSenders1WriteCensusInventory.
//
//   - readAllRecordsJudged is re-pinned: it now reads every listed body
//     first (a chunk at a time), lets a Selector choose which keys
//     to judge (selectForWalk), and runs ObserveWith on the prefetched body
//     of the chosen keys. It still parses every key with ParseRecordKey and
//     writes nothing; kinds and class unchanged, only the digest moves.
//   - internal/provision/judgediff is the test-only differential harness
//     (no binary imports it; TestJudgediffNotImportedByProduction).
//     Materialize writes a fixture's account manifests, record bodies and
//     slots through a caller-supplied Backend.Put into a fresh test store;
//     Backend is that function type; RecordSpec.Key builds a fixture
//     record's key with RecordKey. Test support, never a production write.
func s3Polling4Task1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), hubHA1WriteCensusInventory()...)
	reviewed := []censusEntry{
		{"internal/provision/lifetime_judge.go", "readAllRecordsJudged", "key-site", "key:ParseRecordKey,lit:instances", "a6aec97c67bc3eeb0255d46d34d228d41d21ee3cde2b53d99bffd5d33090fe0e"},
		{"internal/provision/judgediff/materialize.go", "Materialize", "testsupport", "sel:Put", "c74ac359703df7f2d101b2e7e1e39d73432a30ea379aec25fbbbec10e53c6650"},
		{"internal/provision/judgediff/materialize.go", "type Backend", "testsupport", "id:Put", "078856d9e127eb9ac190f7cedb3434230697c99f477865e3c3a28b784f7a1da0"},
		{"internal/provision/judgediff/spec.go", "RecordSpec.Key", "testsupport", "key:RecordKey", "ada7cd7e7ab301028436f52c54c81602c250be9d50eec8acb707c21b8c014108"},
	}
	for _, r := range reviewed {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("s3-polling-4 task 1 census: classification changed for " + r.File + ":" + r.Unit)
				}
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
