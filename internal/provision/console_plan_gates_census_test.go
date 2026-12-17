package provision

// consolePlanGatesWriteCensusInventory is the record-write census for branch
// console-plan-gates (the custom-domain plan gate and Check now), layered on
// systemIncidentsWriteCensusInventory (the inventory
// TestPlan9B8RecordWriteCensus used before this branch). No record write is
// added or changed. Reviewed by the branch author against the source:
//
//   - Server.handleAPIDomainAttach (internal/console/apidomains.go),
//     re-pinned: a catch-all attach the plan refuses answers with the code
//     "cap", as the plain attach does. An error body only. key-site, as before.
//   - var routeDecls (internal/console/routedecls.go), re-pinned: one route,
//     POST /a/{sqid}/domains/check/{domain}, a DNS lookup whose answers stay
//     in the console's memory. key-site, as before.
//     Re-pinned again after merging main, whose system-incidents branch
//     added GET /api/cli/system/incidents to the same table.
func consolePlanGatesWriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/console/apidomains.go", "Server.handleAPIDomainAttach"}: "b23b029f86e6b8dc8961701044a5b37b62d55f629f2dbdc680a91b3b4cac28ea",
		{"internal/console/routedecls.go", "var routeDecls"}:               "880ea4bddd3974d64d5e63834625313eb53a464780c59fa8e169edf09b7bd1f0",
	}
	base := systemIncidentsWriteCensusInventory()
	entries := make([]censusEntry, 0, len(base))
	for _, e := range base {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			e.Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("console-plan-gates re-pins an unlisted unit")
	}
	return entries
}
