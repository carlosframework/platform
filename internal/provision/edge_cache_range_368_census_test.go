package provision

// edgeCacheRange368WriteCensusInventory is the record-write census for
// branch edge-cache-range-368 (#368), layered on
// openSavesWriteCensusInventory. No record write is added, moved or
// reclassified; one unit only re-digests:
//
//   - internal/edge Edge.maybeStore: also returns early, storing nothing,
//     for a request with a Range, a 206, or an answer with a Content-Range.
//     Its one Put is still e.cache.Put, the edge's in-memory response
//     cache. nonrecord / sel:Put, as before.
func edgeCacheRange368WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), openSavesWriteCensusInventory()...)
	found := false
	for i, e := range entries {
		if e.File == "internal/edge/edge.go" && e.Unit == "Edge.maybeStore" {
			if e.Class != "nonrecord" || e.Kinds != "sel:Put" {
				panic("edge-cache-range-368 re-pin changes the class or kinds of Edge.maybeStore")
			}
			entries[i].Digest = "82f647db0ad2c4d8152b9964ad87b1b2ce0a84d0e76f5c7f504e35add16e51b7"
			found = true
		}
	}
	if !found {
		panic("edge-cache-range-368 re-pins an unlisted unit")
	}
	return entries
}
