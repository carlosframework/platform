package provision

// operatorDashboardR1WriteCensusInventory is the record-write census for
// branch operator-dashboard-r1 (operator dashboard release 1), layered on
// plainBackup1663WriteCensusInventory (main's newest layer after merging
// main on 2026-12-13), keeping every repin of that layer and the ones under
// it. Reviewed by the branch author against the source, and by the
// cross-model reviewer (Astra) with the branch. No record write is added or
// reclassified; one digest moves.
//
// Re-pinned, kinds and class unchanged:
//
//   - var routeDecls registers GET /fleet/accounts (handleOpAccounts) and
//     GET /fleet/apps (handleOpApps). Both are operator-only reads of the
//     console's SQLite store; neither reads or writes the bucket.
//     key-site / lit:instances,lit:sidecars, as before.
func operatorDashboardR1WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/console/routedecls.go", "var routeDecls"}: "d36ac28cd3339c240acf5396547dd0ca9d35b96f3be055f36162d59b41babfda",
	}
	classes := map[[2]string]string{
		{"internal/console/routedecls.go", "var routeDecls"}: "key-site",
	}
	base := plainBackup1663WriteCensusInventory()
	entries := make([]censusEntry, 0, len(base))
	for _, e := range base {
		id := [2]string{e.File, e.Unit}
		if d, ok := repins[id]; ok {
			if e.Class != classes[id] {
				panic("operator-dashboard-r1 re-pin changes the class of " + e.File + ":" + e.Unit)
			}
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("operator-dashboard-r1 re-pins an unlisted unit")
	}
	return entries
}
