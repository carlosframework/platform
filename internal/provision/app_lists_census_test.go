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
		// Domain-registration merge 3f58b539 self-review: retains star/extend,
		// initializes purchaseWake and registers the five domain-purchase
		// browser routes. These additions write no bucket record; the existing
		// instances route literals still make this a key-site.
		// PDF service Task 7c (R15), self-review: defaults and validates PDF
		// limits, initializes the limiter and timeout, and wires recordPDF to
		// RecordPDFRender's console SQL. The PDF config is retained in cfg;
		// the existing instances literal and bucket record writes are unchanged.
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "8881706f6235e73b03a8ebfb3d5548be8e494ceba54fba9583a3c24a505465fd"},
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
