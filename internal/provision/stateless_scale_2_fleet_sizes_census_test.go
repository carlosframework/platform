package provision

// statelessScale2FleetSizesWriteCensusInventory is the record-write census
// for #892 S2, larger sizes on owned fleets (branch
// stateless-scale-2-fleet-sizes, plan 2026-11-22-892-s2-fleet-sizes),
// layered on fleetRestartWakeWriteCensusInventory (main's newest at
// c9dc5b8e). Reviewed by the branch author against the source of each unit
// and its diff from the branch base (0f58616d^). No class or site kind
// changes; four console units are re-pinned, each writing the same record
// it wrote before and no new field:
//
//   - Server.placeAppTarget (internal/console/fleets.go): #892 S2 adds the
//     fleet-size destination gate (appTargetRefusal) and the
//     FleetSizesFloor barrier (appTargetFloorBarrier) before the write,
//     under the app's name (policy) lock, taken after the app lock and held
//     through the placement row and the SetRecordRegion walk; the row write
//     moves to setAppPlacementIfNameLocked (the same UPDATE without taking
//     that lock again). On a host-claim console the gate and barrier run
//     before the claim operation. Same record write (SetRecordRegion over
//     RecordsPrefix), no new field written. Re-pinned for the code-health
//     fix: its two test seams moved into s.replicaFloorHooks (no
//     behaviour change).
//   - Server.createRecordMarkedLocked (internal/console/hostsused.go): #892
//     S2: copiesCreateCheck, which now runs the fleet-size destination gate
//     and the FleetSizesFloor barrier before the write, returns the
//     barrier's unlock, held (deferred) through the write. Same record write
//     (CreateRecord at RecordKey), no new field written.
//   - Server.createRecordWithLifetimeLocked
//     (internal/console/lifetimes_create.go): #892 S2: the same
//     copiesCreateCheck change as createRecordMarkedLocked, its unlock held
//     through the write. Same record write, no new field written.
//   - Server.reconcileReplicaApp (internal/console/replicaplacement.go):
//     #892 S2: before the first record it acts on, it judges the fleet's
//     boxes once per app with the fleet-size destination gate
//     (appDestinationsRefused into fleetView.DestRefused), which placement
//     candidates then exclude. Same record writes (the assignment writes
//     through applyReplicaAction), no new field written; replicaRecordKey
//     is still the in-memory map key only. Re-pinned for the CI fix: the
//     gate now answers from the policy the pass already read plus the
//     recorded row (withAppPolicyPublished), with no second policy GET; the
//     same writes.
func statelessScale2FleetSizesWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), fleetRestartWakeWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "93ef520d462b901a89540748d76a8bc008498f42eff04e934f6700e98a34283f"},
		{"internal/console/hostsused.go", "Server.createRecordMarkedLocked", "record-writer", "key:CreateRecord,key:RecordKey", "7ad4669821eb63368d50ba901580ad980181d9d814a8d3f64035866564bf60bd"},
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked", "key-site", "key:RecordKey", "0666e587d348137c533f0d64aa984efe031bf1cdb3d010bb56c85045310bd07b"},
		{"internal/console/replicaplacement.go", "Server.reconcileReplicaApp", "key-site", "key:replicaRecordKey", "221b60a9eb78ad3ea043fd4c27eda098617450014c9b3ae1c6bcfe4edc3b81be"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("stateless-scale-2-fleet-sizes census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			panic("stateless-scale-2-fleet-sizes census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
