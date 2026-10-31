package provision

// Record-write census entry for fleet alerts plan 1 (the alert engine and
// connectors), layered on devboxModeWriteCensusInventory (main's newest at
// 5b328bf2). Reviewed by the branch author. No record write is added,
// moved or reclassified:
//   - NewServer: Task 8 renames the retired alert watcher's starter to
//     StartAlertEngine in the comment saying no goroutine starts there;
//     Task 10 registers the Alerts pages (GET /fleet/alerts, GET
//     /fleet/alerts/history and four methodless operator POST doors) and
//     the public alert links (confirm, unsubscribe and snooze, GET and POST
//     each, and GET /alerts/signing-key); the final fix wave (ruling R-37)
//     adds a fifth operator POST door, a connector's new confirm link. All
//     are in alertpages.go, which writes console.db alert tables and
//     nothing in the bucket. Same "instances" literal: still key-site.
//     Re-pinned after merging main at 5b328bf2: the digest now also covers
//     main's Protection routes (GET /fleet/protection and its data door, the
//     app Protection tab and its data door), reviewed on #280 with
//     consoleProtectionTabWriteCensusInventory.
func fleetAlertsWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), devboxModeWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "cb9f0839c4b17753ffea6325b8933cc24785fc7f1142a15e2c6ae8252f185dc8"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("fleet-alerts re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("fleet-alerts re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
