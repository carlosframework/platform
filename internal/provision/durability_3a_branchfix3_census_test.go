package provision

// B3 refuses raw-bearing baselines before CopyManifest can PUT.
// The target key, nonrecord class and write kinds stay unchanged.
func durability3aBranchFix3WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), durability3aBranchFix2bWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/hostfiles/contract.go", "CopyManifest", "nonrecord", "sel:Put", "117f1782821ba7cb7e77537cd7fb1283c4f23e6b1139afddca4a9620d0845102"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("durability-3a branch fix 3 re-pin changes class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("durability-3a branch fix 3 re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
