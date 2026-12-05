package provision

// Record-write census entry for #1716 (fleet boxes' instances, 48h
// mean/peak and requests per hour in `carlos status --instances`), layered
// on edgeRules1689WriteCensusInventory (main's newest at 358b1d507). Reviewed
// by the branch author and the cross-model reviewer (Astra) with the branch.
// No record write is added, moved or reclassified:
//   - Server.handleAPIStatusInstances keeps its one key site, the
//     "instances" JSON literal of its answer. Its body now also lists the
//     registry's fleets (read only), sweeps their metrics prefixes for this
//     answer (loadFleetMetrics, reads only, with the strict fleet-chunk
//     limits), reads the per-instance usage days (statusRequestRates, reads
//     only) and reports refused fleet boxes. It writes nothing.
func fleetInstanceMetrics1716WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), edgeRules1689WriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/apistatusinstances.go", "Server.handleAPIStatusInstances", "key-site", "lit:instances", "aef00a6a1698c923a24842ec0b78c5edf0eb7b1bc5729e0d414f9d115f9c2c6c"},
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
