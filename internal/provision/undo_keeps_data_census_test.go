package provision

// undoKeepsDataWriteCensusInventory is the record-write census for branch
// undo-keeps-stored-data (#2113), layered on
// managedBoxPlacesWriteCensusInventory. No
// record write is added or changed. Reviewed by the branch author against the
// source:
//
//   - Server.finishSeedOnce (internal/console/seedfinish.go), re-pinned: it
//     looks at what is stored under the hostname instead of deleting it, and
//     sends one page after the record is gone. The record is deleted on the
//     same version as before.
//   - Server.runFrom (internal/console/apiinstanceseed.go), re-pinned: only
//     the words of the reason it leaves on the record (SD-N132).
func undoKeepsDataWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), managedBoxPlacesWriteCensusInventory()...)
	repinned := map[string]string{
		"internal/console/seedfinish.go:Server.finishSeedOnce": "3d7b6f9c7455f957f7af00435d560b95b3f975d1b72328bd3889496163a20f1f",
		"internal/console/apiinstanceseed.go:Server.runFrom":   "41edd4f4fa008fc9d146cfbab616a43383f17d09d6a289bec4320127c9da88a0",
	}
	for i, e := range entries {
		if d, ok := repinned[e.File+":"+e.Unit]; ok {
			entries[i].Digest = d
			delete(repinned, e.File+":"+e.Unit)
		}
	}
	if len(repinned) > 0 {
		panic("undo-keeps-stored-data re-pins an unlisted unit")
	}
	return entries
}
