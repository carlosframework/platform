package provision

// Reconcile now calls scanInstanceRecords for its existing judged collection
// phase. The parser and instances prefix moved there; Reconcile retains only
// RecordKey. Both remain key-sites, with no object-store record write.
// Reconcile and ReconcileSidecars call withdrawPools before their normal pass.
// That helper rereads the record around the stop/release proof and calls
// Registry.DeleteWithdrawnRoute, which deletes only a matching local SQL row
// without timers or an import journal. It does not write a bucket record and
// has no 9B8 site; its SQL reads and deletion are on the G2 root census card.
// These are author classifications; independent approval is controller-owned.
func regionHAG2FixesWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), agentStartDemo3WriteCensusInventory()...)
	for _, next := range []censusEntry{
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:RecordKey", "85efb4512f0c2c951200622c98bafec93611a5d0f5ce26742e37f13502f683a1"},
		{"internal/provision/sidecar_reconcile.go", "ReconcileSidecars", "key-site", "key:ParseSidecarKey,key:SidecarRecordKey,lit:sidecars", "627916fd3ec528b907ac29afc459240250bf2b745b2a10e3c66104a4d7937c2c"},
		{"internal/provision/reconcile.go", "scanInstanceRecords", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "a735d65ec321af3c04b01b8669b2552eed0d9291308722d3c85c9a7e19356974"},
	} {
		found := false
		for i, old := range entries {
			if old.File == next.File && old.Unit == next.Unit {
				entries[i] = next
				found = true
				break
			}
		}
		if !found {
			entries = append(entries, next)
		}
	}
	return entries
}
