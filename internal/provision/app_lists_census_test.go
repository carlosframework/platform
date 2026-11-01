package provision

// Record-write census entry for the app list's stars and Extend form
// (branch app-lists), layered on regionHAP2aTransfersWriteCensusInventory (main's
// newest at 322d2447). Reviewed by the branch author. No record write is
// added, moved or reclassified:
//   - NewServer: registers POST /a/{sqid}/apps/{app}/star and
//     POST /a/{sqid}/apps/{app}/extend (internal/console/applist.go). The
//     star writes the console's SQLite app_stars table; the Extend form
//     writes the apps row's expires_at through setAppTTL's store update.
//     Neither writes a bucket record. Same "instances" literal: still
//     key-site.
func appListsWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), regionHAP2aTransfersWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "4c82a24f2574a6c29de312add6cc8eaded45db5e15e88ea37677b76eb68d154e"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("app-lists re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("app-lists re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
