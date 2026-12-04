package provision

// secH2FlatTierWriteCensusInventory is the record-write census after the H2
// flat-tier branch: h3m6LeftoverWriteCensusInventory with two reviewed
// rows renewed. In each the only change is one log line's text ("the
// box's layout could not be decided" for "the box's layout intent could
// not be read"; a below-floor build defers on purpose). No record written
// or named differently: kinds and class unchanged, only the digest moves.
func secH2FlatTierWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), h3m6LeftoverWriteCensusInventory()...)
	reviewed := []censusEntry{
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:RecordKey", "8322589f8380df144cd8c83a5ea311ce790ab3f5c2738e0716825d75a952e6ca"},
		{"internal/provision/seedswap.go", "swapImport", "record-writer", "key:RecordKey,key:SetRecordSeed", "d68ef39be6d23299e6447e2d5da1cd1773936f6d5d0cf47d43a738eb66ce7a98"},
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
