package provision

// Record-write census entries for branch plans-6b-checkout-flow (checkout,
// team plans and the billing page), layered on
// nearestRegionScanWriteCensusInventory (main's newest at the merge
// of 3800b8bb). No record write is added, moved or reclassified: 6b's billing
// state lives in the console's own SQLite tables, never in a record.
//   - Server.registerCLIRoutes: registers POST /api/cli/billing/house
//     (apibillinghouse.go). Same "instances" and "sidecars" literals: still
//     key-site.
//   - NewServer: registers the billing page, /upgrade and the billing
//     confirm, checkout, continue, done, change, renewal, seats and portal
//     routes. Same "instances" literal: still key-site.
func plans6bWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), nearestRegionScanWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "c5994862b070edba9bdf909aa2b4e4249112939d99c1caacea8c8831cd50959a"},
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "05185bea2dd3952d16cbb6041b8c16d1ddd41b5752e10f923e40c5f168e2a341"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("plans-6b replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
