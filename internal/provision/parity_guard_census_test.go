package provision

// Record-write census entries for the parity guard slice 3 (console route
// declarations), layered on gvisorDemosWriteCensusInventory. No record
// write is added or removed and no class or kind changes: the console's
// route registrations move, unchanged, from three registration functions
// into one declaration list, and the list carries the route literals the
// functions carried.
//   - var routeDecls (internal/console/routedecls.go, new): every console
//     route as a routeDecl, registered by Server.registerDecls. It holds the
//     /instances/ and /sidecars/ route patterns Server.registerCLIRoutes
//     held, so it is a key-site with the same kinds,
//     lit:instances,lit:sidecars. Like the functions it replaces it writes
//     nothing itself: each handler's own writes are listed under the
//     handler.
//   - Server.registerCLIRoutes (authcli.go): deleted; its registrations are
//     elements of routeDecls.
//   - Server.registerMovesPhase1Routes (apiinstancemove.go): deleted; its one
//     route is an element of routeDecls under gateMoves.
//   - NewServer (server.go): its registerRoute calls became elements of
//     routeDecls and it calls registerDecls instead, so it no longer names
//     an /instances/ route literal and has no write site to list.
func parityGuardWriteCensusInventory() []censusEntry {
	removed := []struct{ file, unit string }{
		{"internal/console/authcli.go", "Server.registerCLIRoutes"},
		{"internal/console/apiinstancemove.go", "Server.registerMovesPhase1Routes"},
		{"internal/console/server.go", "NewServer"},
	}
	entries := append([]censusEntry(nil), gvisorDemosWriteCensusInventory()...)
	for _, r := range removed {
		found := false
		for i, entry := range entries {
			if entry.File == r.file && entry.Unit == r.unit {
				entries = append(entries[:i], entries[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			panic("parity guard removal of an unlisted unit " + r.file + ":" + r.unit)
		}
	}
	return append(entries, censusEntry{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "f4bc18c9add976e612d1509bb1de84130173e824b9f1396b2225c9ff976f493f"})
}
