package provision

// egressNames1732WriteCensusInventory is the record-write census for
// branch egress-dns-1732 (egress allows by DNS name, #1732), layered on
// fleetMaintenance1900WriteCensusInventory (main's newest layer at the branch's
// last merge of main), keeping every repin of that layer and the ones
// under it.
// Reviewed by the branch author against the source, and the unit by
// Astra in review round 2 (ASTRA-FINDINGS-egress-names-1732-R2.md). No
// record write is added or reclassified; one digest moves.
//
// Re-pinned, kind and class unchanged:
//
//   - swapImport (provision, seedswap.go): the imported row's egress_allow
//     keeps the addresses the existing row's name tokens hold
//     (egressaddr.MergeNameAddrs), as every other policy converge does.
//     The record write (SetRecordSeed under RecordKey) is unchanged.
//     record-writer, as before.
func egressNames1732WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/provision/seedswap.go", "swapImport"}: "18611b49c9ace50c1614f1a5e563508e72ec088d826a042178b73078e19f45ec",
	}
	classes := map[[2]string]string{
		{"internal/provision/seedswap.go", "swapImport"}: "record-writer",
	}
	base := fleetMaintenance1900WriteCensusInventory()
	entries := make([]censusEntry, 0, len(base))
	for _, e := range base {
		id := [2]string{e.File, e.Unit}
		if d, ok := repins[id]; ok {
			if e.Class != classes[id] {
				panic("egress-dns-1732 re-pin changes the class of " + e.File + ":" + e.Unit)
			}
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("egress-dns-1732 re-pins an unlisted unit")
	}
	return entries
}
