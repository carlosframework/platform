package provision

// Record-write census entry for nearest-region-scan (amadan #437: the box
// listing mapper skips the readiness probe's own directory), layered on
// operatorPagesWriteCensusInventory (main's newest at 81db4870).
// Reviewed by the branch author and the cross-model reviewer (Astra) with
// the branch. No record write is added, moved or reclassified:
//   - layout.HostsFromBoxListing keeps its one key site, the "instances"
//     directory literal. Its body now skips instances/<id> and
//     .instances/<id> when id is exactly instancectl.ProbeDirName, with
//     anything below them. It is a pure mapping and writes nothing.
func nearestRegionScanWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), operatorPagesWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/layout/hostsused.go", "HostsFromBoxListing", "key-site", "lit:instances", "3f1141229de70236eaa9fd97198edfd139ff7f5ffa6d6c6236bdfe7cbc2daa73"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("nearest-region-scan replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
