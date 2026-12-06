package provision

// Record-write census entries for #1733 (branch path-maps-followups-1733,
// the response LRU keyed to the selected route), layered on
// pathMaps1722WriteCensusInventory. Reviewed by the branch author against
// the source; the census approval is recorded on #280 with the root-read
// card (docs/superpowers/notes/census-proposal-path-maps-followups-1733.md).
// No record write is added.
//   - Edge.maybeStore (edge), re-pinned: stamps the response with the
//     recorder's served identity (the selected route's host, account and
//     app) before the same cache Put. A response cache entry, not a record:
//     nonrecord.
func pathMapsFollowups1733WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), pathMaps1722WriteCensusInventory()...)
	r := censusEntry{"internal/edge/edge.go", "Edge.maybeStore", "nonrecord", "sel:Put", "0803d030bb9d23d467a1afb0c5461c47d3c6da6baee9d37d8767917e99e86ad3"}
	for i, e := range entries {
		if e.File == r.File && e.Unit == r.Unit {
			if e.Class != r.Class || e.Kinds != r.Kinds {
				panic("path-maps-followups-1733 re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
			}
			entries[i] = r
			return entries
		}
	}
	panic("path-maps-followups-1733 re-pin of an unlisted unit " + r.File + ":" + r.Unit)
}
