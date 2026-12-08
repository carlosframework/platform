package provision

// overlapSizeRefusal892WriteCensusInventory is the record-write census for
// branch fleet-size-half-box-refusal (#892, plan 2026-12-08, overlap size
// refusal), layered on appPolicyPropagationWriteCensusInventory (main's newest layer
// when this branch merged origin/main at fd94fb772), keeping every repin
// of that layer and the ones under it. No record write is added, moved or
// reclassified; kinds and classes are unchanged, only one digest moves.
//
//   - Server.placeAppTarget (internal/console/fleets.go), re-pinned. Its
//     record writes are unchanged: the placement row
//     (setAppPlacementIfNameLocked), then SetRecordRegion over
//     RecordsPrefix, on the ordinary branch; the claim operation (Start)
//     on a host-claim console. What moved is before them: the app's name
//     lock and, for a fleet-sized app moving to a fleet, replicaFloorMu
//     are now taken before the HostClaim branch, so both branches run the
//     destination checks under them and the host-claim branch holds them
//     through Start's return; appTargetRefusal is now placementTargetCheck
//     (the overlap rule, then appTargetRefusal); and Start gets the
//     pending operation the overlap rule admitted a retry for, answering
//     503 sizeUnreadMsg, before anything is begun or written, when that
//     operation is no longer the pending one. No new field is written.
func overlapSizeRefusal892WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/console/fleets.go", "Server.placeAppTarget"}: "29801da314c0dac1e03b29bd4853bc3794b92ca2760e6d952ec503e17eac761e",
	}
	classes := map[[2]string]string{
		{"internal/console/fleets.go", "Server.placeAppTarget"}: "record-writer",
	}
	base := appPolicyPropagationWriteCensusInventory()
	entries := make([]censusEntry, 0, len(base))
	for _, e := range base {
		id := [2]string{e.File, e.Unit}
		if d, ok := repins[id]; ok {
			if e.Class != classes[id] {
				panic("overlap-size-refusal-892 re-pin changes the class of " + e.File + ":" + e.Unit)
			}
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("overlap-size-refusal-892 re-pins an unlisted unit")
	}
	return entries
}
