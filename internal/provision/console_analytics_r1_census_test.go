package provision

// consoleAnalyticsR1WriteCensusInventory is the record-write census for
// branch console-analytics-r1 (console analytics release 1), layered on
// operatorDashboardR1WriteCensusInventory (main's newest layer after merging
// main on 2026-12-13), keeping every repin of that layer and the ones under
// it. Reviewed by the branch author against the source, and by the
// cross-model reviewer (Astra) with the branch. No record write is added or
// reclassified; one digest moves.
//
// Re-pinned, kinds and class unchanged:
//
//   - page.AppLinks lists an app's sections for the console's tabs. The
//     Analytics entry moves from seventh to second. It builds page links
//     and reads or writes nothing in the bucket.
//     key-site / lit:instances, as before.
func consoleAnalyticsR1WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/console/mobilenav.go", "page.AppLinks"}: "7ef4fc957e6771703392e996982754d9c0705e3454e853728dd29b6a5b0b8dd8",
	}
	classes := map[[2]string]string{
		{"internal/console/mobilenav.go", "page.AppLinks"}: "key-site",
	}
	base := operatorDashboardR1WriteCensusInventory()
	entries := make([]censusEntry, 0, len(base))
	for _, e := range base {
		id := [2]string{e.File, e.Unit}
		if d, ok := repins[id]; ok {
			if e.Class != classes[id] {
				panic("console-analytics-r1 re-pin changes the class of " + e.File + ":" + e.Unit)
			}
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("console-analytics-r1 re-pins an unlisted unit")
	}
	return entries
}
