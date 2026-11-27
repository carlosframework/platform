package provision

// secH5EdgeAvailabilityWriteCensusInventory is the record-write census for
// branch sec-h5-edge-availability, layered on
// fleetFirstReconcileSpeed5WriteCensusInventory (the inventory
// TestPlan9B8RecordWriteCensus used before this branch). No record write is
// added, moved or reclassified; one unit only re-digests:
//
//   - internal/edge Edge.maybeStore: also returns early, storing nothing,
//     when the response varies on the forwarded proof header
//     (edgeproof.Header), which the edge signs afresh for every request, as
//     it already does for Vary: Cookie and Vary: *. Its one Put is still
//     e.cache.Put, the edge's in-memory response cache. nonrecord /
//     sel:Put, as before.
func secH5EdgeAvailabilityWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), fleetFirstReconcileSpeed5WriteCensusInventory()...)
	found := false
	for i, e := range entries {
		if e.File == "internal/edge/edge.go" && e.Unit == "Edge.maybeStore" {
			if e.Class != "nonrecord" || e.Kinds != "sel:Put" {
				panic("sec-h5-edge-availability re-pin changes the class or kinds of Edge.maybeStore")
			}
			entries[i].Digest = "f6a8b6bf4fe10586e573a190352dc88787bab6e780fa16ceb26181f6d6fe77a3"
			found = true
		}
	}
	if !found {
		panic("sec-h5-edge-availability re-pin of an unlisted unit internal/edge/edge.go:Edge.maybeStore")
	}
	return entries
}
