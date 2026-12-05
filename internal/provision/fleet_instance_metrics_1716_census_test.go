package provision

// Record-write census entry for #1716 (fleet boxes' instances, 48h
// mean/peak and requests per hour in `carlos status --instances`), layered
// on s3Polling5WriteCensusInventory (main's newest at 1693bf61c). Reviewed
// by the branch author and the cross-model reviewer (Astra) with the branch.
// No record write is added, moved or reclassified:
//   - Server.handleAPIStatusInstances keeps its one key site, the
//     "instances" JSON literal of its answer. Its body now also lists the
//     registry's fleets (read only), sweeps their metrics prefixes for this
//     answer (loadFleetMetrics, reads only) and reads the per-instance usage
//     days (statusRequestRates, reads only). It writes nothing.
func fleetInstanceMetrics1716WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), s3Polling5WriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/apistatusinstances.go", "Server.handleAPIStatusInstances", "key-site", "lit:instances", "af348c32b033777beea4f7bdb4f18c544b08e3dee1cf02275bf50f5c01f5f3c3"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("fleet-instance-metrics-1716 replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
