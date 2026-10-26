package provision

// Record-write census entry for usage-attribution-390 (#390: console usage
// and billing attribute every box's readings by the box's tag or the
// hostname's account namespace, not the console box's registry), layered on
// nearestRegionBWriteCensusInventory (main's newest at d3c5601b). Reviewed
// by the branch author and the cross-model reviewer (Astra) with the branch.
// No record write is added, moved or reclassified:
//   - Server.handleAPIStatusInstances keeps its one key site, the
//     "instances" JSON literal of its answer. Its body now attributes each
//     reading through usageAttribution, reads the instance records (read
//     only, for the APP column) and marks an unattributed row. It writes
//     nothing.
func usageAttribution390WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), nearestRegionBWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/apistatusinstances.go", "Server.handleAPIStatusInstances", "key-site", "lit:instances", "f6f97ed6ce5d68f2dd8a7254409b9d26c64cda6dde78460812ea7f7603bd386d"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("usage-attribution-390 replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
