package provision

// onePlatformP15DoorCacheWriteCensusInventory is the record-write census for
// branch one-platform-p15-door-cache, layered on
// importNameReuseWriteCensusInventory (the inventory
// TestPlan9B8RecordWriteCensus used before this branch). No record write is
// added, moved or reclassified; one unit only re-digests:
//
//   - internal/edge Edge.maybeStore: also returns early, storing nothing,
//     for a request lruBypassed refuses (a held stream, or door traffic:
//     doorOriginated). Its one Put is still e.cache.Put, the edge's
//     in-memory response cache. nonrecord / sel:Put, as before.
func onePlatformP15DoorCacheWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), importNameReuseWriteCensusInventory()...)
	found := false
	for i, e := range entries {
		if e.File == "internal/edge/edge.go" && e.Unit == "Edge.maybeStore" {
			if e.Class != "nonrecord" || e.Kinds != "sel:Put" {
				panic("one-platform-p15-door-cache re-pin changes the class or kinds of Edge.maybeStore")
			}
			entries[i].Digest = "c1c91ae3adab008b912d2a64a717c86a3e2878933d4e843cf2ca6b570895c51e"
			found = true
		}
	}
	if !found {
		panic("one-platform-p15-door-cache re-pin of an unlisted unit internal/edge/edge.go:Edge.maybeStore")
	}
	return entries
}
