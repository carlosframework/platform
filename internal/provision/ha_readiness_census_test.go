package provision

// haReadinessWriteCensusInventory is the record-write census for the HA
// readiness report (#2161, slice 1), layered on
// operatorRespondWriteCensusInventory. No record write is added. The branch
// author's reading of the source, for the branch's reviewer to check:
//
//   - var routeDecls, re-pinned: one new route, GET
//     /api/cli/system/ha-readiness, behind apiSystemRoller. Its handler reads
//     records, sidecar records and the platform's box reports, and writes
//     nothing.
//   - readAllRecords, re-pinned: it also returns how many listed records the
//     store did not return. The same reads.
//   - readAllRecordsJudged, re-pinned: the same count, in Coverage.Unread.
//     The same reads.
func haReadinessWriteCensusInventory() []censusEntry {
	repins := map[string]string{
		"internal/provision/reconcile.go:readAllRecords":            "ba4fc82f70306ec59e5f0f3ea5e754f9af54e8f026941f3b6d1d4e1c0a361fdf",
		"internal/provision/lifetime_judge.go:readAllRecordsJudged": "60d29fd1889661c2ea89e2dc4dea15207781dd9628d324df549adec01605c22d",
		"internal/console/routedecls.go:var routeDecls":             "bb78d4340471c58f171b590635a857a2e65d5b738b9055a980b2c53cd777bb8b",
	}
	entries := append([]censusEntry(nil), operatorRespondWriteCensusInventory()...)
	for i, e := range entries {
		id := e.File + ":" + e.Unit
		if digest, ok := repins[id]; ok {
			entries[i].Digest = digest
			delete(repins, id)
		}
	}
	if len(repins) != 0 {
		panic("ha-readiness re-pins an unlisted unit")
	}
	return entries
}
