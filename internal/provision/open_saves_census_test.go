package provision

// openSavesWriteCensusInventory is the record-write census for branch
// mf-open-saves (a managed box's removal waits for last saves, #457). No
// record write is added.
//   - writeOpenSaves, new: the 409. "instances" is the answer's JSON field,
//     not a key prefix, as in writeNoSavedCopy.
func openSavesWriteCensusInventory() []censusEntry {
	return append([]censusEntry{
		{"internal/console/opensaves.go", "writeOpenSaves", "key-site", "lit:instances", "c78a8b62d56bbb89bbde3272a0e5100bc08efdb1d4ada2ea201f1e9ebfdfdfe3"},
	}, hiddenFilesWriteCensusInventory()...)
}
