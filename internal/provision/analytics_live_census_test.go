package provision

// Record-write census entry for analytics-live (the Analytics tab's live
// refresh and day view), layered on rootfsFleetFollowupsWriteCensusInventory
// (main's newest at d3908d93). Reviewed by the branch author. No record write
// is added, moved or reclassified:
//   - NewServer: registers GET /a/{sqid}/apps/{app}/analytics/live
//     (analyticslive.go), which reads the app's telemetry setting and its
//     analytics day files and renders HTML; it writes nothing. Same
//     "instances" literal: still key-site.
func analyticsLiveWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), rootfsFleetFollowupsWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "d33dc8423332f17c4a02a02d3c8a42a23621b3dfdbdddf5f34a905c3cd2fd7ae"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("analytics-live replacement reclassifies " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("analytics-live replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
