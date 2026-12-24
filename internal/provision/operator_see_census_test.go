package provision

// operatorSeeWriteCensusInventory is the record-write census for the read-only
// operator doors (`carlos operator`, #2120 and #2121), layered on
// operatorQuotaWriteCensusInventory. No record write is added.
//
//   - var routeDecls, re-pinned: four new routes under /api/cli/operator/, all
//     GET, admitting only the moderator credential or a fleet operator. Their
//     handlers read the console's database and write nothing. "instances" and
//     "sidecars" are in other routes' paths, as before.
func operatorSeeWriteCensusInventory() []censusEntry {
	const routeDecls = "e5aeda4e4197ab703268c57b84b79cf60a58f6450d52ca152bdef9f2457a0487"
	var entries []censusEntry
	repinned := false
	for _, e := range operatorQuotaWriteCensusInventory() {
		if e.File == "internal/console/routedecls.go" && e.Unit == "var routeDecls" {
			e.Digest, repinned = routeDecls, true
		}
		entries = append(entries, e)
	}
	if !repinned {
		panic("operator-see re-pins var routeDecls, which the inventory lacks")
	}
	return entries
}
