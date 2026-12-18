package provision

// The controller reviews these entries with the task-5 root census card.
// Task 7 re-pins NewServer for the public enrolment route. It admits no app
// record writes; host-claim consoles explicitly refuse it. Independent
// approval remains pending with the task-7 review package.
// NewServer supplies the lazy registry reader for managed reservations.
// The two earlier-task entries cover the managed system-config door and
// its route: operator-authorized writes of system/managed-fleets.json only.
// Managed history admission calls the already-inventoried WriteHostsState;
// preparation calls the already-inventoried Server.writeFleetOwner. Their
// new call sites are internal/console/managedhistory.go, witnessed by
// TestManagedBornExamined, TestManagedHistoryCASRace,
// TestManagedHistoryBeforeRegistry and TestManagedPreparationStorageDrift.
func managedFleets2aTask5WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), regionHADepartureWriteCensusInventory()...)
	// Task 8: create-only ready.json is a fleet readiness authorization, not
	// an app instance record. It is written only from the persisted publishing
	// state, verified before clearing the joining drain, and never replaced.
	// Independent approval remains the controller's responsibility.
	for _, next := range []censusEntry{
		{"internal/console/managedworker.go", "Server.verifyManagedPublication", "nonrecord", "sel:Put", "4d27f1b21aca865ac079b7327765997f088b8f93aa84350856019d8aa8c04e20"},
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "89e219e0c3fa5006a7848d6acb809a6b4ae4f53cc2483b4fadae67a6d9538761"},
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "4a26d98e0f1519a0f186c6a75a2d2a1713fe01cbb9713728b6eec67ee3d04472"},
		// #2010 checks account IDs and returns current names. The same
		// operator-only CAS writes just settings, without the names.
		{"internal/console/system_managedfleets.go", "Server.handleAPISystemManagedSet", "nonrecord", "sel:Put", "80b9c9537cfb2faf694585064709fd94bb6ae004072f27a885aadfcd38c4f454"},
	} {
		replaced := false
		for i, old := range entries {
			if old.File == next.File && old.Unit == next.Unit {
				if old.Class != next.Class || old.Kinds != next.Kinds {
					panic("managed task-5 census class changed")
				}
				entries[i] = next
				replaced = true
			}
		}
		if !replaced {
			entries = append(entries, next)
		}
	}
	return entries
}
