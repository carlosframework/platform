package provision

// B3b exports the existing refusal. CopyManifest still writes only nonrecord
// files manifests; its checks, Put site and destinations are unchanged.
func durability3aBranchFix3bWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), durability3aBranchFix3WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/hostfiles/contract.go", "CopyManifest", "nonrecord", "sel:Put", "e2f5258a20aaa232c6b3ed297f820f8bab2189aa1ee8dbc8b1507d3a1a92ac54"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("durability 3a B3b re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("durability 3a B3b re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
