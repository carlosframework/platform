package provision

// hiddenFilesWriteCensusInventory is the record-write census for branch
// hidden-files-refuse (#2137), layered on haStatelessBuildWriteCensusInventory.
// No record write is added or changed. Reviewed by the branch author against
// the source:
//
//   - movesWorker.offlineTakeSeal (internal/host/movesoffline_seal.go),
//     re-pinned: it hands the bucket's region to the question whether the
//     replica restores. The seal is written as before.
//   - PutRefusedBackup (internal/lease/leasetest/refused.go), new: a test
//     helper that puts backup files in the tests' bucket in memory.
func hiddenFilesWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), haStatelessBuildWriteCensusInventory()...)
	const seal = "internal/host/movesoffline_seal.go:movesWorker.offlineTakeSeal"
	found := false
	for i, e := range entries {
		if e.File+":"+e.Unit == seal {
			entries[i].Digest = "e110e333267c281ca5aa227109b5dafd4e395766253b9dea0ab3579e24e95f34"
			found = true
		}
	}
	if !found {
		panic("hidden-files-refuse re-pins an unlisted unit")
	}
	return append(entries, censusEntry{"internal/lease/leasetest/refused.go", "PutRefusedBackup", "testsupport", "sel:Put", "3d51cbd0d3e9749333093caa8f8905133259e599f9aed78dcc8525cdac2e3dea"})
}
