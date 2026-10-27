package provision

// Record-write census entry for operator-people-detail (the operator person
// page), layered on rootfsApps4WriteCensusInventory (main's newest at 57aec0ad).
// Reviewed by the branch author. No record write is added, moved or
// reclassified:
//   - NewServer: registers GET /fleet/people/{address} (opperson.go), an
//     operator page that reads SQLite only. Same "instances" literal: still
//     key-site.
func operatorPeopleDetailWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), rootfsApps4WriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "e65dbac77bd84953ddb486b9d03a5c99de6df2464387d7cdfc711249bb219d6c"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("operator-people-detail replacement reclassifies " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("operator-people-detail replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
