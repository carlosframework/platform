package provision

// systemIncidentsWriteCensusInventory is the record-write census for branch
// system-incidents (GET /api/cli/system/incidents and `carlos system
// incidents`), layered on signinGateWriteCensusInventory. No record
// write is added.
//
//   - var routeDecls, re-pinned: one new route, GET
//     /api/cli/system/incidents, behind apiSystemRoller. Its handler reads
//     alert_incidents, the firing view and the job registry, and writes
//     nothing. "instances" and "sidecars" are in other routes' paths, as
//     before.
func systemIncidentsWriteCensusInventory() []censusEntry {
	const routeDecls = "bcf2a7c961220d3b4f1ebd902660d2287ebdb8ee81257d7ea6cf5edd56299e50"
	var entries []censusEntry
	repinned := false
	for _, e := range signinGateWriteCensusInventory() {
		if e.File == "internal/console/routedecls.go" && e.Unit == "var routeDecls" {
			e.Digest, repinned = routeDecls, true
		}
		entries = append(entries, e)
	}
	if !repinned {
		panic("system-incidents re-pins var routeDecls, which the inventory lacks")
	}
	return entries
}
