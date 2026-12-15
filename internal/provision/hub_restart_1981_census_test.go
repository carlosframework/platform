package provision

// hubRestart1981WriteCensusInventory is the record-write census for branch
// hub-restart-1981 (an edge restart no longer relaunches every instance),
// layered on noSavedCopy1969WriteCensusInventory. No record write is added.
//
//   - claimLaunchFor (internal/host), re-pinned: ClaimUnits.Systemctl is
//     now instancectl.MarkingSystemctl over the same systemctl, so an
//     ordinary claim launch marks its start first. "instances" is the
//     claim's data path, as before.
//   - runRoute (the CLI), re-pinned: refuses --unit carlos-instance* (via
//     routeUnitRefusal) before its unit write. Its writes are unchanged.
func hubRestart1981WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/host/claimlaunch_production.go", "claimLaunchFor"}: "b0875552b8c447e08e33024752eff0cd4b71b9b65bc26c7ab049dbeccc2ee093",
		{"cli.go", "runRoute"}: "1114c250d7b27bdc44ab74d0e01661369c9bb107c956d244d554122ad19f93ad",
	}
	var entries []censusEntry
	for _, e := range noSavedCopy1969WriteCensusInventory() {
		id := [2]string{e.File, e.Unit}
		if d, ok := repins[id]; ok {
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("hub-restart-1981 re-pins an unlisted unit")
	}
	return entries
}
