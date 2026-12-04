package provision

// privateStoreScan1653WriteCensusInventory is #1653's review of the
// record-write census (private-store-scan-1653, Step 0's timing). claimName
// in internal/objstore/nameclaim.go counts each create-only write it makes
// on a create's trace (Trace.Writes) just before the Put, so the timing
// line can report claim writes, retries included. The write itself, its
// key (a name claim, not a record), its body and its one retry after a
// lost race are unchanged: kinds and class unchanged, only the digest
// moves.
func privateStoreScan1653WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), recordviewWalkStraysWriteCensusInventory()...)
	reviewed := []censusEntry{
		{"internal/objstore/nameclaim.go", "claimName", "nonrecord", "sel:Put", "b60eff0ab93c9a4ec9064ba61d31de6c47f7dca388a4af88c5d6e0dc5b70da07"},
	}
	for _, r := range reviewed {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			entries = append(entries, r)
		}
	}
	return entries
}
