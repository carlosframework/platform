package provision

// hubHA1WriteCensusInventory is the record-write census for branch hub-ha-1
// (hub HA part 1, spec 2026-11-25-hub-ha-design.md), layered on
// markerLegs1682WriteCensusInventory (the inventory
// TestPlan9B8RecordWriteCensus used before this branch, after merging main). Reviewed by the branch author against the
// source. No record write is added, moved or reclassified; one site is
// re-pinned:
//
//   - Edge.serveDemoTraffic (Task 1, §3.3): its tenant-admission check
//     passes ArmNone to admissionRefuses, so a demo row is never exempt
//     from admission. Its one Put is still the gzip writer's return to
//     sync.Pool, not a record store: still nonrecord.
func hubHA1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), markerLegs1682WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/edge/demo_traffic.go", "Edge.serveDemoTraffic", "nonrecord", "sel:Put", "fa34f5d9bab39f952c37b6dc7e90884380230934f0eb674afc6667fbf71889f9"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("hub-ha-1 re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("hub-ha-1 re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
