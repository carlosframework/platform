package provision

// Record-write census entries for console-perf-hot-routes, layered on
// operatorPeopleDetailWriteCensusInventory (main's newest at 2d224b1e).
// Reviewed by the branch author; the census owner rules on #280. No record
// write is added anywhere, and no class or site kind changes: each unit
// below is re-pinned because its reads now run concurrently.
//   - Server.handleAPIInstanceList: the record listing, the rollout join's
//     box reports, the edges files and instances.json are read at once
//     (runConcurrently). Same "instances" literal: still key-site.
//   - Server.pageRecords: each listed host's record (and, judged, its slot
//     after it) is read ten hosts at a time, kept in host order. Same
//     RecordsPrefix listing: still key-site.
func consolePerfHotRoutesWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), operatorPeopleDetailWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList", "key-site", "lit:instances", "75fea29320ab769047d0e36e0a00ed2adbe9a2b4e6e45d1af7786ca3e8c0414d"},
		{"internal/console/remoteinstances.go", "Server.pageRecords", "key-site", "key:RecordsPrefix", "56021ef9c7f57a3dbbad6da4b61d11a06354e86d4d53199d193b6a9baf6968c9"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("console-perf-hot-routes replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
