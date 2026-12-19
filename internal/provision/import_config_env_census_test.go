package provision

// importConfigEnvWriteCensusInventory is the record-write census for branch
// import-config-env (#2040), layered on regionalStoreGrantWriteCensusInventory
// (the inventory TestPlan9B8RecordWriteCensus used before this branch). No
// record write is added, and no write's key or body shape changes.
//
// Re-pinned (class and kinds unchanged):
//   - ImportPathsClear (internal/layout/importstorage.go): accepts a regular
//     file named exactly <host>.config.env at the data directory's top level,
//     config sync's own file for the address-backed route an import replaces.
//     The same walk over the same root, writing nothing. key-site on
//     lit:instances, as before.
//   - swapImport (internal/provision/seedswap.go): once the storage check is
//     clear, reads the registry for a route named <host>.config, whose
//     instance env would be the very <host>.config.env the check lets
//     through, and refuses the import when there is one. Its record writes
//     (RecordKey, SetRecordSeed) are unchanged. record-writer, as before.
//   - Registry.SwapForImport (internal/registry/importjournal.go): inside
//     its transaction, also refuses the swap when a route named
//     <host>.config exists, one that arrived after swapImport's check. It
//     writes no record; the journal's RecordKey column is as before.
//
// cleanUpImport is NOT re-pinned: the automatic rendered-config removal
// rounds 1 to 3 tried was cut (Paul, 2026-12-19), so it is main's source.
func importConfigEnvWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), regionalStoreGrantWriteCensusInventory()...)
	repins := map[[2]string]string{
		{"internal/layout/importstorage.go", "ImportPathsClear"}:         "73f66e71e5f57021c5abb83e01dd7df2ba6be77eb12990c8beb2fb1373ff3ac9",
		{"internal/provision/seedswap.go", "swapImport"}:                 "027612c64f98f6b14628728afe7f5015037e660c6b53c5043caef1f8a1ff8ce3",
		{"internal/registry/importjournal.go", "Registry.SwapForImport"}: "171371e5ced7d2eccb0c31fde124d19e3272d251f7096eb1000096d9a6e44c4c",
	}
	for i, e := range entries {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			entries[i].Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
	}
	if len(repins) != 0 {
		panic("import-config-env re-pins an unlisted unit")
	}
	return entries
}
