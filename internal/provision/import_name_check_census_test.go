package provision

// importNameCheckWriteCensusInventory is the record-write census for branch
// import-name-check (#2084: the import door's name check walks apps/ by app
// instead of listing it whole), layered on pqCertKeysWriteCensusInventory,
// main's newest. No record field, record writer or write site is new.
//
// Re-pinned, class and kinds unchanged: Server.importNameBlock takes its
// keys from importRecordKeys, and refuses once its context is done. What it
// judges in the keys is unchanged, and it still only reads.
//
// New: importRecordKeys builds the listing prefixes of one host's instance
// record and of each app's sidecars. It lists keys and reads no body.
func importNameCheckWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), pqCertKeysWriteCensusInventory()...)
	found := false
	for i, e := range entries {
		if e.File == "internal/console/importhistory.go" && e.Unit == "Server.importNameBlock" {
			entries[i].Digest = "eff6966bf66f5e307d4fbc1e0d4548101341c9a017f6d1c9feda6f9eaef17999"
			found = true
		}
	}
	if !found {
		panic("import-name-check re-pins an unlisted unit")
	}
	return append(entries,
		censusEntry{"internal/console/importhistory.go", "importRecordKeys", "key-site", "lit:instances,lit:sidecars", "3006326b24e148d7f838f3c7401a94601dfcc0d97e90ac9324d3ff36f6004f62"},
	)
}
