package provision

// edgeAssetCache3WriteCensusInventory is the record-write inventory for
// edge-asset-cache-3 (plan 3 of the edge asset cache: serve, and the status
// election of Task 12, #396), layered on
// nearestRegionAWriteCensusInventory (main's newest at the merge of
// origin/main 4dc5902d). Reviewed by the branch author; the census approval
// is recorded on #280 with the root-read card
// docs/superpowers/notes/census-proposal-edge-asset-cache-3.md.
//
//   - Server.handleAPIAssetsStatus (apiassets.go) is re-pinned in place,
//     key-site, kinds unchanged (lit:instances). Its record read is the same
//     judged listRecordsComplete of the app's records. What changed is how it
//     reads the edges files: s.homeAssets reads a snapshot
//     (readEdgesSnapshot) and elects through
//     edgesfile.ElectHomesForEveryReader, and a host the readers disagree on,
//     or a snapshot that is not complete or does not decode, is answered
//     PublishedUnknown. It writes no record, and no write site is added.
func edgeAssetCache3WriteCensusInventory() []censusEntry {
	repinned := []censusEntry{
		{"internal/console/apiassets.go", "Server.handleAPIAssetsStatus", "key-site", "lit:instances", "3a9f6444442b21813b6cffe44789c5eef4a27dc29d2807f953cfed1d86ca486b"},
	}
	entries := append([]censusEntry(nil), nearestRegionAWriteCensusInventory()...)
	for _, r := range repinned {
		found := false
		for i, entry := range entries {
			if entry.File == r.File && entry.Unit == r.Unit {
				if entry.Class != r.Class || entry.Kinds != r.Kinds {
					panic("edge asset cache 3 re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i] = r
				found = true
				break
			}
		}
		if !found {
			panic("edge asset cache 3 re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
