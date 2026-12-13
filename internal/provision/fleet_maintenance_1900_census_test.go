package provision

// Record-write census entry for fleet-maintenance-1900 (#1900: fleet box
// maintenance), layered on emailUndeclareWriteCensusInventory (main's newest
// at 3105341e6). Reviewed by the branch author and the cross-model
// reviewer (Astra) with the branch. Every record write stays in a typed
// provision writer:
//   - Server.writeRelabels now delegates to the new
//     Server.writeRelabelsLanded, which holds its body unchanged (the one
//     SetRecordFleetBox write per planned relabel) and also answers the
//     record key of each write that landed, so maintenance end knows what
//     went back. record-writer, as writeRelabels was; writeRelabels itself
//     no longer has a write site and leaves the inventory.
//   - Server.applyReplicaAction keeps its three typed writers. Before
//     SetRecordReplicaAssignment it may add the record's key to the
//     console store's maintenance row (owed); that is not a record write.
//   - Server.reconcileReplicaFleet and Server.replicaNext read the
//     maintenance row and place through placeWithMaintenance, which
//     restricts or pins the candidates and enforces the floor; they write
//     nothing. key-site, as before.
//   - The new units in fleetmaintenance.go use replicaRecordKey only to name
//     records in the console store's maintenance row and in maps; record
//     writes go through writeRelabelsLanded (moveMaintenanceBack, the end's
//     one try at moving single instances back) and reconcileReplicaFleet.
//     key-site.
//   - var routeDecls registers the two maintenance doors beside the drain;
//     key-site / lit:instances,lit:sidecars, as before.
func fleetMaintenance1900WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/console/replicaplacement.go", "Server.applyReplicaAction"}:    "a89e615f4a5ac6922d5f9e5d306c5a05c6d34c0b67c3b02eeb48cc3970b5938b",
		{"internal/console/replicaplacement.go", "Server.reconcileReplicaFleet"}: "123778fe28b837f56adaaeb0209719030dce06eef75ad13c4f51d4e0e0ec222e",
		{"internal/console/replicaplacement.go", "Server.replicaNext"}:           "655becb2eda22c31a4d29943f07ce5be76f24306016a3eb927b112c8dc049376",
		{"internal/console/routedecls.go", "var routeDecls"}:                     "f71c78ca775ab9fade093161fab68a4959bbcb46050750dbca763ee937ee0da2",
	}
	removed := map[[2]string]bool{
		{"internal/console/fleetrelabel.go", "Server.writeRelabels"}: true,
	}
	added := []censusEntry{
		{"internal/console/fleetrelabel.go", "Server.writeRelabelsLanded", "record-writer", "key:SetRecordFleetBox,key:replicaRecordKey", "8a83c04ccb4d2593964ca13c924a138e51d42e04430f2bcc31c47419dbb204d9"},
		{"internal/console/fleetmaintenance.go", "maintenanceMayTake", "key-site", "key:replicaRecordKey", "7a9f160d062085b17550a28c79477af3a66b56abb7ed7906b7833a5165afdf97"},
		{"internal/console/fleetmaintenance.go", "maintenancePlacementFor", "key-site", "key:replicaRecordKey", "33528a1e2bf4e74036b12108bcbcf8b6df3e1be353c0b158203b06989947af41"},
		{"internal/console/fleetmaintenance.go", "Server.moveMaintenanceBack", "key-site", "key:replicaRecordKey", "10699c0e576bf5edd56d3cb59c175a2bd1b93805295a5ffb3e05f8a9be86737b"},
		{"internal/console/fleetmaintenance.go", "Server.endFleetMaintenance", "key-site", "key:replicaRecordKey", "c122bc08b1f62196c1fd6d3f212612c626563bcd76515085e289d4b566fb4e1e"},
		{"internal/console/fleetmaintenance.go", "Server.maintenanceCopyHealth", "key-site", "key:replicaRecordKey", "a165b638368ae2107f2a63f8b39ff371db8e5131e12035ba639eb57fede3892f"},
		{"internal/console/fleetmaintenance.go", "Server.settleMaintenanceOwed", "key-site", "key:replicaRecordKey", "4ae347347ebd6a4447c7f306aeeb6d4ca3f932c283ad2f6677891dd728fe63ea"},
		{"internal/console/fleetmaintenance.go", "Server.startFleetMaintenance", "key-site", "key:replicaRecordKey", "295a884eefe85622aa28e57aa46b53a8a311186ecc587c430a6fd8b2200cae10"},
	}
	base := emailUndeclareWriteCensusInventory()
	entries := make([]censusEntry, 0, len(base)+len(added))
	for _, e := range base {
		id := [2]string{e.File, e.Unit}
		if removed[id] {
			delete(removed, id)
			continue
		}
		if d, ok := repins[id]; ok {
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 || len(removed) != 0 {
		panic("fleet-maintenance-1900 re-pins or removes an unlisted unit")
	}
	return append(entries, added...)
}
