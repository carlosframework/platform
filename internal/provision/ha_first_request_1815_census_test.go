package provision

// haFirstRequest1815WriteCensusInventory is the record-write census for
// branch ha-first-request-1815, layered on
// inferenceConsoleWriteCensusInventory (the inventory
// TestPlan9B8RecordWriteCensus used before this branch). No record write is
// added, moved or reclassified; one unit only re-digests:
//
//   - internal/edge Edge.maybeStore: also returns early, storing nothing,
//     when the request was relayed to the host's holder after this box's
//     wake met that box's lease (outcome.relayed, #1815): the holder served
//     the answer and stores it if it may. Its one Put is still e.cache.Put,
//     the edge's in-memory response cache. nonrecord / sel:Put, as before.
func haFirstRequest1815WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), inferenceConsoleWriteCensusInventory()...)
	found := false
	for i, e := range entries {
		if e.File == "internal/edge/edge.go" && e.Unit == "Edge.maybeStore" {
			if e.Class != "nonrecord" || e.Kinds != "sel:Put" {
				panic("ha-first-request-1815 re-pin changes the class or kinds of Edge.maybeStore")
			}
			entries[i].Digest = "227634a713cb452ccef1497aea74f956b6b6abc0cf5fce1d059977bad01cf08d"
			found = true
		}
	}
	if !found {
		panic("ha-first-request-1815 re-pin of an unlisted unit internal/edge/edge.go:Edge.maybeStore")
	}
	return entries
}
