package provision

// Import hostname reuse (#2002) adds a conditional write to hostname history.
// Instance record changes still go through the typed seed API.
func importNameReuseWriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		// SetRecordSeed rolls back the seed. A missing record leaves only the matching history mark to update.
		{"internal/console/apiinstanceimport.go", "Server.unbeginImport"}: "717d9fa58f1308fd82212928df4840136422d121cbd11b5441e91638d09e5e98",
		// RecordKey identifies the guarded deletion or retirement. The preceding rollback mark is separate.
		{"internal/console/seedfinish.go", "Server.finishSeedOnce"}: "1882ea78cb734199928d22c85a77b46992e3d843a84e0e441c74a2d58fde7e65",
		// The journal names the record. Leftover data triggers the existing SetRecordSeed refusal.
		{"internal/provision/seedswap.go", "swapImport"}: "65f7e49b3a977d7bd6476d37ca622e3137d92965567cbe23af5d2a9e0b983174",
	}
	entries := consolePlanGatesWriteCensusInventory()
	for i, e := range entries {
		key := [2]string{e.File, e.Unit}
		if digest, ok := repins[key]; ok {
			entries[i].Digest = digest
			delete(repins, key)
		}
	}
	if len(repins) != 0 {
		panic("import name reuse re-pins an unlisted unit")
	}
	return append(entries,
		// Checks listed record keys and reads sidecar bodies for a conflicting hostname.
		censusEntry{"internal/console/importhistory.go", "Server.importNameBlock", "key-site", "key:IsRecordKey,lit:sidecars", "0f241b8b1656df1720c692eb07555816c4ccceb279972be98fde8c8fd7f4adbc"},
		// Both admission and rollback Put only control/hosts-used/<host>.json with the observed ETag.
		censusEntry{"internal/console/importhistory.go", "Server.putImportMark", "nonrecord", "sel:Put", "fe6e0461c9c3f392279e7174c5df90657716b287522d5a03e8c79e643700a7a7"},
		// "instances" is a local directory checked for leftover data. No bucket access.
		censusEntry{"internal/layout/importstorage.go", "ImportPathsClear", "key-site", "lit:instances", "1cadb43c3907c917dda73503ccb8497cc74e1b53fcd4b5614cdb099d5732a373"},
	)
}
