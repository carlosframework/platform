package provision

// Record-write census entries for managed fleets 2b-1, layered on
// instanceRestore658WriteCensusInventory (main's newest at 9622c65a).
// Reviewed by the branch author; independent approval is the controller's,
// with the 2b-1 census card. No app record write is added:
//   - Server.verifyManagedPublication no longer selects Put. Task 2's
//     freshness invariant moved the one create-only ready.json Put into
//     Server.managedPublishFresh, which issues it only after re-reading the
//     clock and finding all six persisted checks under 60 s old. Same key
//     (fleets/<fleet>/boxes/<label>/ready.json), same create-only Put
//     through s.cfg.Releases, same class as the 2a entry it replaces: a
//     fleet readiness authorization, never an app instance record, written
//     only from the persisted publishing state and never replaced.
//     Witnessed by TestManagedPublicationFreshnessWitness and
//     TestManagedPublicationFreshnessSim.
//   - var fleetDataPrefixes (internal/awsmanaged/policy.go, Task 4) holds
//     "instances/*" as an IAM resource pattern in a fleet user's inline
//     policy (a box's lease and replica data under its own fleet bucket).
//     It writes nothing and builds no record key: key-site, as
//     internal/layout's var platformNames is.
func managedFleets2b1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), instanceRestore658WriteCensusInventory()...)
	removed := []struct{ file, unit string }{
		{"internal/console/managedworker.go", "Server.verifyManagedPublication"},
	}
	for _, r := range removed {
		found := false
		for i, e := range entries {
			if e.File == r.file && e.Unit == r.unit {
				entries = append(entries[:i], entries[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			panic("managed-fleets-2b1 removal of an unlisted unit " + r.file + ":" + r.unit)
		}
	}
	return append(entries,
		censusEntry{"internal/console/managedworker.go", "Server.managedPublishFresh", "nonrecord", "sel:Put", "59d1f538f5fa22a7c57ed95bea837a39d719cc233372189e072474cd6e147364"},
		censusEntry{"internal/awsmanaged/policy.go", "var fleetDataPrefixes", "key-site", "lit:instances", "d834a7907e3d5257b9edab1b76d6fbaa008333e86ed3dd87b493b2c5a2f9ee67"},
	)
}
