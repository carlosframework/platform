package provision

// pqSlice1aWriteCensusInventory is the record-write census for branch
// pq-slice1a (post-quantum secrets slice 1a), layered on
// pdfHealth1870WriteCensusInventory (main's newest layer at d4274be26,
// merged into the branch). Reviewed by the branch author against the
// source. No record write is added, moved or reclassified; one reference
// is added.
//
//   - type Store (internal/secretstatus/report.go): release.Store's method
//     set, declared there so carlos secrets status does not import
//     internal/release (the code-health release-importers ratchet). Its Put
//     member is a declaration, not a call: the package calls only Get, List
//     and ListDirs (TestFleetKeyFPsIsReadOnly, TestBuildListsALocalStoreOnce
//     check the calls), and Put is listed only so a Store is assignable to
//     the release.Store the appconfig readers take. Classified as
//     release.Store's own declaration is: reference / id:Put.
func pqSlice1aWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), pdfHealth1870WriteCensusInventory()...)
	added := []censusEntry{
		// release.Store's method set for the read-only status walk: a Put
		// declared, never called (see above).
		{"internal/secretstatus/report.go", "type Store", "reference", "id:Put", "97c8cfb6209629ab8e9fa5b18f9fc39f38fa9e170d375a520efeb909f6744ec7"},
	}
	for _, a := range added {
		for _, e := range entries {
			if e.File == a.File && e.Unit == a.Unit {
				panic("pq-slice1a adds a unit the census already lists: " + a.File + ":" + a.Unit)
			}
		}
		entries = append(entries, a)
	}
	return entries
}
