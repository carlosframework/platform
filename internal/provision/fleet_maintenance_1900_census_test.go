package provision

// Record-write census entry for fleet-maintenance-1900 (#1900: fleet box
// maintenance), layered on pdfHealth1870WriteCensusInventory (main's newest
// at 0cbdc9b88). Reviewed by the branch author and the cross-model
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
//     console store's maintenance row (owed), and after it drop it; neither
//     is a record write.
//   - Server.reconcileReplicaFleet and Server.replicaNext read the
//     maintenance row and restrict the candidates placement may use; they
//     write nothing. key-site, as before.
//   - The new units in fleetmaintenance.go use replicaRecordKey only to name
//     records in the console store's maintenance row and in maps; record
//     writes go through writeRelabelsLanded and reconcileReplicaFleet.
//     key-site.
//   - var routeDecls registers the two maintenance doors beside the drain;
//     key-site / lit:instances,lit:sidecars, as before.
func fleetMaintenance1900WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/console/replicaplacement.go", "Server.applyReplicaAction"}:    "120b64c5ab175650433686da0329c5cb98814dc9b12d1e3fbbd4b10bc6449463",
		{"internal/console/replicaplacement.go", "Server.reconcileReplicaFleet"}: "863f7fbe47a7c675201c065fb98a6ce9ec8858b6a509acf18484a8db1f51d695",
		{"internal/console/replicaplacement.go", "Server.replicaNext"}:           "d9f042573fca5dc01e1299fffd8d6243f63abeb385556158251d17ad50af1710",
		{"internal/console/routedecls.go", "var routeDecls"}:                     "25455bec16c8f70368680eea57540bf860ad717f682c353a2398c24cefbcf6dc",
	}
	removed := map[[2]string]bool{
		{"internal/console/fleetrelabel.go", "Server.writeRelabels"}: true,
	}
	added := []censusEntry{
		{"internal/console/fleetrelabel.go", "Server.writeRelabelsLanded", "record-writer", "key:SetRecordFleetBox,key:replicaRecordKey", "8a83c04ccb4d2593964ca13c924a138e51d42e04430f2bcc31c47419dbb204d9"},
		{"internal/console/fleetmaintenance.go", "maintenanceMayTake", "key-site", "key:replicaRecordKey", "7a9f160d062085b17550a28c79477af3a66b56abb7ed7906b7833a5165afdf97"},
		{"internal/console/fleetmaintenance.go", "maintenancePlacementFor", "key-site", "key:replicaRecordKey", "94e37a91981f5668fc5ba60e4a30e01b22e5633ef1d6e56cfd4227d849b2bf86"},
		{"internal/console/fleetmaintenance.go", "Server.continueMaintenanceEnding", "key-site", "key:replicaRecordKey", "126aaddf4c6d77bd5a65269d4b113a3fe45c4fa162a0a88bc956aeb3146cf476"},
		{"internal/console/fleetmaintenance.go", "Server.endFleetMaintenance", "key-site", "key:replicaRecordKey", "c122bc08b1f62196c1fd6d3f212612c626563bcd76515085e289d4b566fb4e1e"},
		{"internal/console/fleetmaintenance.go", "Server.maintenanceCopyHealth", "key-site", "key:replicaRecordKey", "a165b638368ae2107f2a63f8b39ff371db8e5131e12035ba639eb57fede3892f"},
		{"internal/console/fleetmaintenance.go", "Server.settleMaintenanceOwed", "key-site", "key:replicaRecordKey", "16cd8d67b001e7bb707796329978992c6d6cfcc11ec864d5b920596dc875b26b"},
		{"internal/console/fleetmaintenance.go", "Server.startFleetMaintenance", "key-site", "key:replicaRecordKey", "295a884eefe85622aa28e57aa46b53a8a311186ecc587c430a6fd8b2200cae10"},
	}
	base := pdfHealth1870WriteCensusInventory()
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
