package provision

// noSavedCopy1969WriteCensusInventory is the record-write census for branch
// never-saved-start-1969 (an owner is asked before instances with no known
// saved copy are tied or moved, #1969), layered on
// edgeImageResize1WriteCensusInventory. No record write is added.
//
//   - apiSession.instanceLabel (the CLI), re-pinned: sends its request
//     through postAsking, which shows the instances a door names and sends
//     the same request again with that list. "instances" is part of the
//     door's URL, as before.
//   - Server.handleAPIInstanceList and Server.handleAppInstance, re-pinned:
//     add why an instance does not start to what they show. Reads only.
//   - Server.startFleetMaintenance and Server.endFleetMaintenance,
//     re-pinned: ask savedCopyGate before their first write. The record
//     writes still go through writeRelabelsLanded.
//   - Server.handleAPIInstanceLabel, re-pinned: the same gate, after its
//     checks and before provision.SetRecordFirstFleetBox, and the dry run
//     names the instance.
//   - Server.maintenanceBackPlan, new: the first half of
//     moveMaintenanceBack, so the end can ask about the moves before it
//     makes them. It looks the recorded moves up by key and writes nothing.
//     moveMaintenanceBack keeps the write, through writeRelabelsLanded, and
//     no longer mentions a key, so its row goes.
//   - writeNoSavedCopy, new: the 409. "instances" is the answer's JSON
//     field, not a key prefix.
func noSavedCopy1969WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"instances_cli.go", "apiSession.instanceLabel"}:                         "48a925fa29438e81f76a071b796ca95df7e64a61d1d6b6e48d76cf59426123e9",
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList"}:     "9a1fa451bc1ca5943a1cd5c84e837620187668d0db00ce1a9e032c430a0f0636",
		{"internal/console/fleetmaintenance.go", "Server.startFleetMaintenance"}: "8ea752033c01e0bb035de0a676b486df379353dfe1e25c8febb0264c2891905a",
		{"internal/console/fleetmaintenance.go", "Server.endFleetMaintenance"}:   "270414196c3ec93bc541b122d6e2dbf1db1495718bbd74fb1b7d7881e71fc5fc",
		{"internal/console/instancelabel.go", "Server.handleAPIInstanceLabel"}:   "eaa7425ce9ef40f46cdfd42aaec27df6a281c7b9fe7428e279c6a70a6741f97f",
		{"internal/console/instancepage.go", "Server.handleAppInstance"}:         "d0932cf08267f62ad25925c23c4f655b1beaf67b57dc3eabe12b9d69e359a541",
	}
	entries := []censusEntry{
		{"internal/console/fleetmaintenance.go", "Server.maintenanceBackPlan", "key-site", "key:replicaRecordKey", "70fe641350c8d258ec5ef3594483f162fe225af63418a1268878cac6bb5843a7"},
		{"internal/console/nosavedcopy.go", "writeNoSavedCopy", "key-site", "lit:instances", "21f9d8efc931d5b353239e1be3cab401c62b79622569f8ad55da8d8608a82817"},
	}
	split := false
	for _, e := range edgeImageResize1WriteCensusInventory() {
		id := [2]string{e.File, e.Unit}
		if id == [2]string{"internal/console/fleetmaintenance.go", "Server.moveMaintenanceBack"} {
			split = true
			continue
		}
		if d, ok := repins[id]; ok {
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if !split || len(repins) != 0 {
		panic("never-saved-start-1969 re-pins an unlisted unit")
	}
	return entries
}
